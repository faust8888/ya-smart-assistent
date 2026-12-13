package httpretry

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestConfiguredRetriesAndCancellation(t *testing.T) {
	for _, retries := range []int{0, 2} {
		count := 0
		client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			count++
			return &http.Response{StatusCode: 503, Body: io.NopCloser(strings.NewReader("busy")), Header: make(http.Header)}, nil
		})}
		request, err := http.NewRequest(http.MethodPost, "https://example.test", strings.NewReader("payload"))
		if err != nil {
			t.Fatal(err)
		}
		cfg := DefaultConfig()
		cfg.MaxRetries, cfg.InitialBackoff = retries, time.Nanosecond
		response, err := Do(context.Background(), client, request, cfg)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if count != retries+1 {
			t.Fatalf("got %d requests, want %d", count, retries+1)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		cancel()
		return &http.Response{StatusCode: 503, Body: io.NopCloser(strings.NewReader("busy")), Header: make(http.Header)}, nil
	})}
	request, err := http.NewRequest(http.MethodGet, "https://example.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Do(ctx, client, request); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
}
