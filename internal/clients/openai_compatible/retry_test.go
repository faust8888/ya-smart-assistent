package openai_compatible

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"smart-assistent/internal/clients/httpretry"
	"smart-assistent/internal/domain"
)

type retryTransport func(*http.Request) (*http.Response, error)

func (f retryTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRecordedLLMCallDoesNotRepeatHTTP503(t *testing.T) {
	count := 0
	cfg := httpretry.DefaultConfig()
	cfg.InitialBackoff = time.Nanosecond
	client, err := NewWithClient("https://example.test/v1", "", "model", &http.Client{Transport: retryTransport(func(*http.Request) (*http.Response, error) {
		count++
		return &http.Response{StatusCode: 503, Body: io.NopCloser(strings.NewReader("busy")), Header: make(http.Header)}, nil
	})}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Summarize(domain.WithLLMRequest(context.Background(), "stable-operation"), "input"); err == nil {
		t.Fatal("expected provider error")
	}
	if count != 1 {
		t.Fatalf("paid HTTP requests=%d, want 1", count)
	}
}
