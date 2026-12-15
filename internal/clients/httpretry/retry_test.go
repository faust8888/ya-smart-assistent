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

func TestRetryRequestBodies(t *testing.T) {
	for _, tc := range []struct {
		name    string
		body    io.Reader
		payload string
		wantErr error
	}{
		{name: "nil body"},
		{name: "NoBody", body: http.NoBody},
		{name: "replayable body", body: strings.NewReader("payload"), payload: "payload"},
		{name: "non-replayable body", body: io.NopCloser(strings.NewReader("payload")), payload: "payload", wantErr: http.ErrBodyNotAllowed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			count := 0
			client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				count++
				var payload []byte
				if r.Body != nil {
					var err error
					payload, err = io.ReadAll(r.Body)
					if err != nil {
						t.Fatal(err)
					}
					_ = r.Body.Close()
				}
				if string(payload) != tc.payload {
					t.Fatalf("attempt %d: body = %q, want %q", count, payload, tc.payload)
				}
				status := http.StatusOK
				if count == 1 {
					status = http.StatusServiceUnavailable
				}
				return &http.Response{StatusCode: status, Body: http.NoBody, Header: make(http.Header)}, nil
			})}
			request, err := http.NewRequest(http.MethodPost, "https://example.test", tc.body)
			if err != nil {
				t.Fatal(err)
			}
			cfg := DefaultConfig()
			cfg.InitialBackoff = time.Nanosecond
			response, err := Do(context.Background(), client, request, cfg)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("error = %v, want %v", err, tc.wantErr)
			}
			wantCount := 2
			if tc.wantErr != nil {
				wantCount = 1
			} else {
				defer response.Body.Close()
				if response.StatusCode != http.StatusOK {
					t.Fatalf("status = %d, want 200", response.StatusCode)
				}
			}
			if count != wantCount {
				t.Fatalf("got %d requests, want %d", count, wantCount)
			}
		})
	}
}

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
