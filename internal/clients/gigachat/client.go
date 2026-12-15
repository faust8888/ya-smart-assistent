package gigachat

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"smart-assistent/internal/clients/httpretry"
	"smart-assistent/internal/clients/openai_compatible"
)

const apiURL = "https://api.giga.chat/v1"
const oauthURL = "https://ngw.devices.sberbank.ru:9443/api/v2/oauth"

type Client struct {
	attachments                               AttachmentCleanupQueue
	logger                                    *slog.Logger
	retry                                     httpretry.Config
	credentials, scope, model, embeddingModel string
	http                                      *http.Client
	tokenLock                                 chan struct{}
	token                                     string
	expiry                                    time.Time
}

func New(credentials, scope, model, caFile string, timeout time.Duration) (*Client, error) {
	return NewWithEmbeddingModel(credentials, scope, model, "Embeddings", caFile, timeout)
}

func NewWithEmbeddingModel(credentials, scope, model, embeddingModel, caFile string, timeout time.Duration, retries ...httpretry.Config) (*Client, error) {
	retry := httpretry.DefaultConfig()
	if len(retries) > 0 {
		retry = retries[0]
	}
	if err := retry.Validate(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(credentials) == "" {
		return nil, fmt.Errorf("задайте GIGACHAT_CREDENTIALS")
	}
	httpClient := &http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if caFile != "" {
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("GIGACHAT_CA_FILE: %w", err)
		}
		roots, err := x509.SystemCertPool()
		if err != nil {
			return nil, fmt.Errorf("loading system certificates: %w", err)
		}
		if !roots.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("GIGACHAT_CA_FILE: файл не содержит сертификатов PEM")
		}
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.TLSClientConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
		httpClient.Transport = transport
	}
	return &Client{tokenLock: make(chan struct{}, 1), retry: retry, credentials: strings.TrimSpace(credentials), scope: scope, model: model, embeddingModel: embeddingModel, http: httpClient}, nil
}

func (c *Client) accessToken(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	select {
	case c.tokenLock <- struct{}{}:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	defer func() { <-c.tokenLock }()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if time.Now().Add(time.Minute).Before(c.expiry) {
		return c.token, nil
	}
	form := url.Values{"scope": {c.scope}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, oauthURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}
	id[6] = id[6]&15 | 64
	id[8] = id[8]&63 | 128
	req.Header.Set("RqUID", fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:]))
	req.Header.Set("Authorization", "Basic "+c.credentials)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	var result struct {
		Token   string `json:"access_token"`
		Expires int64  `json:"expires_at"`
	}
	if err := c.send(req, &result); err != nil {
		return "", fmt.Errorf("GigaChat OAuth: %w", err)
	}
	expiry := time.UnixMilli(result.Expires)
	if result.Token == "" || !expiry.After(time.Now()) {
		return "", fmt.Errorf("invalid GigaChat token response")
	}
	c.token, c.expiry = result.Token, expiry
	return c.token, nil
}

func (c *Client) send(req *http.Request, result any) error {
	resp, err := httpretry.Do(req.Context(), c.http, req, c.retry)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return c.responseError(req, resp)
	}
	if result == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(result)
}

func (c *Client) chat(ctx context.Context) (*openai_compatible.Client, error) {
	token, err := c.accessToken(ctx)
	if err != nil {
		return nil, err
	}
	return openai_compatible.NewWithClient(apiURL, token, c.model, c.http, c.retry)
}
func (c *Client) Summarize(ctx context.Context, transcript string) (string, error) {
	chat, err := c.chat(ctx)
	if err != nil {
		return "", err
	}
	return chat.Summarize(ctx, transcript)
}
func (c *Client) Answer(ctx context.Context, materials, question string) (string, error) {
	chat, err := c.chat(ctx)
	if err != nil {
		return "", err
	}
	return chat.Answer(ctx, materials, question)
}
func (c *Client) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	token, err := c.accessToken(ctx)
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(map[string]any{"model": c.embeddingModel, "input": texts})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL+"/embeddings", bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	var result struct {
		Data []struct {
			Index     int
			Embedding []float32
		}
	}
	if err := c.send(req, &result); err != nil {
		return nil, err
	}
	vectors := make([][]float32, len(texts))
	if len(result.Data) != len(texts) {
		return nil, fmt.Errorf("incomplete GigaChat embeddings response")
	}
	for _, item := range result.Data {
		if item.Index < 0 || item.Index >= len(texts) || vectors[item.Index] != nil || len(item.Embedding) == 0 {
			return nil, fmt.Errorf("invalid GigaChat embedding")
		}
		vectors[item.Index] = item.Embedding
	}
	for _, vector := range vectors {
		if len(vector) != len(vectors[0]) {
			return nil, fmt.Errorf("inconsistent GigaChat embedding dimensions")
		}
	}
	return vectors, nil
}
