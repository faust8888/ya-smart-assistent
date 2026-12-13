package openai_audio

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"smart-assistent/internal/app"
	"smart-assistent/internal/clients/httpretry"
)

const (
	maxAudioBytes    = 25_000_000
	maxResponseBytes = 8 << 20
)

type Client struct {
	retry    httpretry.Config
	endpoint string
	apiKey   string
	model    string
	http     *http.Client
}

func New(baseURL, apiKey, model string, retries ...httpretry.Config) (*Client, error) {
	retry := httpretry.DefaultConfig()
	if len(retries) > 0 {
		retry = retries[0]
	}
	if err := retry.Validate(); err != nil {
		return nil, err
	}
	parsedURL, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		return nil, fmt.Errorf("invalid speech base URL")
	}
	if parsedURL.Hostname() == "" || parsedURL.User != nil || parsedURL.RawQuery != "" || parsedURL.Fragment != "" {
		return nil, fmt.Errorf("speech base URL must contain a host and must not contain credentials, query, or fragment")
	}
	switch strings.ToLower(parsedURL.Scheme) {
	case "https":
	case "http":
		if !isLoopbackHost(parsedURL.Hostname()) {
			return nil, fmt.Errorf("unencrypted HTTP is allowed only for a loopback speech endpoint")
		}
	default:
		return nil, fmt.Errorf("speech base URL scheme must be https (or http on loopback)")
	}
	if strings.TrimSpace(model) == "" {
		return nil, fmt.Errorf("speech model must not be empty")
	}
	return &Client{retry: retry,
		endpoint: strings.TrimRight(parsedURL.String(), "/") + "/audio/transcriptions",
		apiKey:   strings.TrimSpace(apiKey),
		model:    strings.TrimSpace(model),
		http: &http.Client{CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		}},
	}, nil
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	parsed := net.ParseIP(host)
	return parsed != nil && parsed.IsLoopback()
}

func (c *Client) Transcribe(ctx context.Context, sourcePath string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if strings.EqualFold(filepath.Ext(sourcePath), ".txt") {
		return readTranscript(sourcePath)
	}

	file, err := os.Open(sourcePath)
	if err != nil {
		return "", fmt.Errorf("opening audio file: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", fmt.Errorf("reading audio file metadata: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("audio source is not a regular file")
	}
	if info.Size() > maxAudioBytes {
		return "", fmt.Errorf("audio file exceeds the %d-byte provider limit", maxAudioBytes)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("model", c.model); err != nil {
		return "", fmt.Errorf("writing speech model field: %w", err)
	}
	if err := writer.WriteField("response_format", "json"); err != nil {
		return "", fmt.Errorf("writing speech response format: %w", err)
	}
	contentType := mime.TypeByExtension(strings.ToLower(filepath.Ext(sourcePath)))
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	fileHeader := make(textproto.MIMEHeader)
	disposition := mime.FormatMediaType("form-data", map[string]string{
		"name":     "file",
		"filename": filepath.Base(sourcePath),
	})
	fileHeader.Set("Content-Disposition", disposition)
	fileHeader.Set("Content-Type", contentType)
	part, err := writer.CreatePart(fileHeader)
	if err != nil {
		return "", fmt.Errorf("creating speech audio field: %w", err)
	}
	audioBytes, err := io.Copy(part, io.LimitReader(contextReader{ctx: ctx, reader: file}, maxAudioBytes+1))
	if err != nil {
		return "", fmt.Errorf("writing speech audio field: %w", err)
	}
	if audioBytes > maxAudioBytes {
		return "", fmt.Errorf("audio file exceeds the %d-byte provider limit", maxAudioBytes)
	}
	if err := writer.Close(); err != nil {
		return "", fmt.Errorf("finishing speech request: %w", err)
	}
	if body.Len() > maxAudioBytes+(64<<10) {
		return "", fmt.Errorf("speech request exceeds the provider size limit")
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, &body)
	if err != nil {
		return "", fmt.Errorf("creating speech request: %w", err)
	}
	request.Header.Set("Content-Type", writer.FormDataContentType())
	request.Header.Set("Accept", "application/json")
	if c.apiKey != "" {
		request.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	response, err := httpretry.Do(ctx, c.http, request, c.retry)
	if err != nil {
		return "", fmt.Errorf("sending speech request: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return "", fmt.Errorf("speech provider returned HTTP %d", response.StatusCode)
	}
	responseBody, err := io.ReadAll(io.LimitReader(response.Body, maxResponseBytes+1))
	if err != nil {
		return "", fmt.Errorf("reading speech response: %w", err)
	}
	if len(responseBody) > maxResponseBytes {
		return "", fmt.Errorf("speech response exceeds the %d-byte limit", maxResponseBytes)
	}
	var result struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(responseBody, &result); err != nil {
		return "", fmt.Errorf("decoding speech response: %w", err)
	}
	transcript := strings.TrimSpace(result.Text)
	if transcript == "" {
		return "", fmt.Errorf("speech provider returned an empty transcript")
	}
	return transcript, nil
}

func readTranscript(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("opening test transcript: %w", err)
	}
	defer file.Close()
	content, err := io.ReadAll(io.LimitReader(file, maxAudioBytes+1))
	if err != nil {
		return "", fmt.Errorf("reading test transcript: %w", err)
	}
	if len(content) > maxAudioBytes {
		return "", fmt.Errorf("test transcript exceeds the %d-byte limit", maxAudioBytes)
	}
	transcript := strings.TrimSpace(string(content))
	if transcript == "" {
		return "", fmt.Errorf("test transcript is empty")
	}
	return transcript, nil
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r contextReader) Read(buffer []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(buffer)
}

var _ app.SpeechClient = (*Client)(nil)
