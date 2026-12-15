package openai_compatible

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"

	"smart-assistent/internal/app"
	"smart-assistent/internal/clients/httpretry"
	"smart-assistent/internal/domain"
)

const (
	PromptVersion    = "meeting-prompts-v1"
	maxRequestBytes  = 2 << 20
	maxResponseBytes = 4 << 20
)

type Client struct {
	retry    httpretry.Config
	endpoint string
	apiKey   string
	model    string
	http     *http.Client
}

func New(baseURL, apiKey, model string, retries ...httpretry.Config) (*Client, error) {
	return NewWithClient(baseURL, apiKey, model, &http.Client{
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, retries...)
}

func NewWithClient(baseURL, apiKey, model string, httpClient *http.Client, retries ...httpretry.Config) (*Client, error) {
	retry := httpretry.DefaultConfig()
	if len(retries) > 0 {
		retry = retries[0]
	}
	if err := retry.Validate(); err != nil {
		return nil, err
	}
	parsedURL, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		return nil, fmt.Errorf("invalid LLM base URL")
	}
	if parsedURL.Hostname() == "" || parsedURL.User != nil || parsedURL.RawQuery != "" || parsedURL.Fragment != "" {
		return nil, fmt.Errorf("LLM base URL must contain a host and must not contain credentials, query, or fragment")
	}
	switch strings.ToLower(parsedURL.Scheme) {
	case "https":
	case "http":
		if !isLoopbackHost(parsedURL.Hostname()) {
			return nil, fmt.Errorf("unencrypted HTTP is allowed only for a loopback LLM endpoint")
		}
	default:
		return nil, fmt.Errorf("LLM base URL scheme must be https (or http on loopback)")
	}
	if strings.TrimSpace(model) == "" {
		return nil, fmt.Errorf("LLM model must not be empty")
	}
	endpoint := strings.TrimRight(parsedURL.String(), "/") + "/chat/completions"
	return &Client{retry: retry,
		endpoint: endpoint,
		apiKey:   strings.TrimSpace(apiKey),
		model:    strings.TrimSpace(model),
		http:     httpClient,
	}, nil
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	parsed := net.ParseIP(host)
	return parsed != nil && parsed.IsLoopback()
}

func (c *Client) Summarize(ctx context.Context, transcript string) (string, error) {
	return c.complete(ctx,
		"Ты помогаешь конспектировать встречи. Составь краткую выжимку на языке исходного текста. Укажи ключевые решения, договорённости и задачи, если они есть. Не добавляй факты, которых нет в транскрипции.",
		"Транскрипция встречи:\n"+transcript,
	)
}

func (c *Client) Answer(ctx context.Context, contextText, question string) (string, error) {
	return c.complete(ctx,
		"Отвечай на вопрос только по материалам встреч в контексте. Если ответа в материалах нет, скажи об этом прямо. Не выдумывай факты.",
		"Материалы встреч:\n"+contextText+"\n\nВопрос:\n"+question,
	)
}

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatRequest struct {
	Model    string        `json:"model"`
	Messages []chatMessage `json:"messages"`
}

type chatResponse struct {
	Choices []struct {
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	} `json:"choices"`
}

func (c *Client) complete(ctx context.Context, systemPrompt, userPrompt string) (string, error) {
	if len(systemPrompt)+len(userPrompt)+len(c.model) > maxRequestBytes {
		return "", fmt.Errorf("LLM request exceeds the %d-byte limit", maxRequestBytes)
	}
	payload, err := json.Marshal(chatRequest{
		Model: c.model,
		Messages: []chatMessage{
			{Role: "system", Content: systemPrompt},
			{Role: "user", Content: userPrompt},
		},
	})
	if err != nil {
		return "", fmt.Errorf("encoding LLM request: %w", err)
	}
	if len(payload) > maxRequestBytes {
		return "", fmt.Errorf("LLM request exceeds the %d-byte limit", maxRequestBytes)
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(payload))
	if err != nil {
		return "", fmt.Errorf("creating LLM request: %w", err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	if c.apiKey != "" {
		request.Header.Set("Authorization", "Bearer "+c.apiKey)
	}

	retry := c.retry
	if domain.LLMRequestID(ctx) != "" {
		// The operation ledger owns retry decisions; a single dispatch may be paid.
		retry.MaxRetries = 0
	}
	response, err := httpretry.Do(ctx, c.http, request, retry)
	if err != nil {
		return "", fmt.Errorf("sending LLM request: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return "", fmt.Errorf("LLM provider returned HTTP %d", response.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
	if err != nil {
		return "", fmt.Errorf("reading LLM response: %w", err)
	}
	if len(body) > maxResponseBytes {
		return "", fmt.Errorf("LLM response exceeds the %d-byte limit", maxResponseBytes)
	}
	var result chatResponse
	if err := json.Unmarshal(body, &result); err != nil {
		return "", fmt.Errorf("decoding LLM response: %w", err)
	}
	if len(result.Choices) == 0 {
		return "", fmt.Errorf("LLM response contains no choices")
	}
	content, err := decodeContent(result.Choices[0].Message.Content)
	if err != nil {
		return "", err
	}
	content = strings.TrimSpace(content)
	if content == "" {
		return "", fmt.Errorf("LLM response contains empty content")
	}
	return content, nil
}

func decodeContent(raw json.RawMessage) (string, error) {
	var content string
	if err := json.Unmarshal(raw, &content); err == nil {
		return content, nil
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &parts); err != nil {
		return "", fmt.Errorf("LLM response content has an unsupported format")
	}
	var result strings.Builder
	for _, part := range parts {
		if part.Type == "text" || part.Type == "output_text" {
			result.WriteString(part.Text)
		}
	}
	return result.String(), nil
}

var _ app.LLMClient = (*Client)(nil)
