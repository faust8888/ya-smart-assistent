package gigachat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestTranscribeRetriesAttachmentDeletionAfterServiceUnavailable(t *testing.T) {
	c, err := New("test-key", "scope", "model", "", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c.token = "test-token"
	c.expiry = time.Now().Add(time.Hour)
	c.retry.InitialBackoff = time.Nanosecond
	deletions := 0
	c.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		status, body := http.StatusOK, "{}"
		switch r.URL.Path {
		case "/v1/files":
			body = `{"id":"fixture"}`
		case "/v1/chat/completions":
			body = `{"choices":[{"message":{"content":"transcript"}}]}`
		case "/v1/files/fixture/delete":
			deletions++
			if r.Method != http.MethodPost || (r.Body != nil && r.Body != http.NoBody) {
				t.Fatal("expected deletion POST without a body")
			}
			if r.Header.Get("Authorization") != "Bearer test-token" {
				t.Fatal("missing bearer token on deletion")
			}
			if deletions == 1 {
				status = http.StatusServiceUnavailable
			}
		default:
			t.Fatalf("unexpected URL %s", r.URL)
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})
	path := filepath.Join(t.TempDir(), "meeting.m4a")
	if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := c.Transcribe(context.Background(), path); err != nil || got != "transcript" {
		t.Fatalf("transcribe: %q, %v", got, err)
	}
	if deletions != 2 {
		t.Fatalf("got %d deletion attempts, want 2", deletions)
	}
}

func TestMeetingRequestsUseSharedOAuthToken(t *testing.T) {
	c, err := New("test-key", "GIGACHAT_API_PERS", "test-model", "", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		paths = append(paths, r.URL.Path)
		body := ""
		if r.URL.String() == oauthURL {
			if r.Header.Get("Authorization") != "Basic test-key" || r.FormValue("scope") != "GIGACHAT_API_PERS" || r.Header.Get("RqUID") == "" {
				t.Fatal("invalid oauth request")
			}
			body = fmt.Sprintf(`{"access_token":"test-token","expires_at":%d}`, time.Now().Add(time.Hour).UnixMilli())
		} else {
			if r.Header.Get("Authorization") != "Bearer test-token" {
				t.Fatal("missing bearer token")
			}
			switch r.URL.Path {
			case "/v1/files":
				if r.FormValue("purpose") != "general" {
					t.Fatal("invalid file purpose")
				}
				file, header, err := r.FormFile("file")
				if err != nil {
					t.Fatal(err)
				}
				_ = file.Close()
				if header.Header.Get("Content-Type") != "audio/x-m4a" {
					t.Fatalf("audio MIME type = %q", header.Header.Get("Content-Type"))
				}
				body = `{"id":"fixture"}`
			case "/v1/files/fixture/delete":
				body = "{}"
			case "/v1/chat/completions":
				var payload struct {
					Model    string
					Messages []struct {
						Content     string
						Attachments []string
					}
				}
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload.Model != "test-model" || len(payload.Messages) == 0 {
					t.Fatal("invalid generation request")
				}
				if len(payload.Messages) == 1 && (len(payload.Messages[0].Attachments) != 1 || payload.Messages[0].Attachments[0] != "fixture") {
					t.Fatal("missing attachment")
				}
				body = `{"choices":[{"message":{"content":"результат"}}]}`
			case "/v1/embeddings":
				var payload struct {
					Model string
					Input []string
				}
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || payload.Model != "Embeddings" || len(payload.Input) != 1 {
					t.Fatal("invalid embeddings request")
				}
				body = `{"data":[{"index":0,"embedding":[1` + strings.Repeat(",0", 1023) + `]}]}`
			default:
				t.Fatalf("unexpected URL %s", r.URL)
			}
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})
	old := http.DefaultTransport
	http.DefaultTransport = transport
	t.Cleanup(func() { http.DefaultTransport = old })
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "meeting.m4a")
	if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := c.Transcribe(ctx, path); err != nil || got != "результат" {
		t.Fatalf("transcribe: %q, %v", got, err)
	}
	if got, err := c.Summarize(ctx, "запись"); err != nil || got != "результат" {
		t.Fatalf("summarize: %q, %v", got, err)
	}
	if got, err := c.Answer(ctx, "материалы", "когда?"); err != nil || got != "результат" {
		t.Fatalf("answer: %q, %v", got, err)
	}
	if got, err := c.Embed(ctx, []string{"встреча"}); err != nil || len(got) != 1 || len(got[0]) != 1024 {
		t.Fatalf("embed: %v", err)
	}
	if len(paths) != 7 {
		t.Fatalf("unexpected requests: %v", paths)
	}
}

func TestTokenWaitHonorsCancellationAndSharesRefresh(t *testing.T) {
	c, err := New("test-key", "scope", "model", "", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	c.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		close(started)
		select {
		case <-release:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
		body := fmt.Sprintf(`{"access_token":"shared","expires_at":%d}`, time.Now().Add(time.Hour).UnixMilli())
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})
	ctx, stop := context.WithTimeout(context.Background(), 2*time.Second)
	defer stop()
	first := make(chan error, 1)
	go func() { _, err := c.accessToken(ctx); first <- err }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	waitCtx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	waiter := make(chan error, 1)
	go func() { _, err := c.accessToken(waitCtx); waiter <- err }()
	select {
	case err := <-waiter:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("waiting error=%v", err)
		}
	case <-ctx.Done():
		t.Fatal("token waiter ignored deadline")
	}
	close(release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if token, err := c.accessToken(ctx); err != nil || token != "shared" {
		t.Fatalf("cached token=%q, err=%v", token, err)
	}
	canceled, cancelNow := context.WithCancel(ctx)
	cancelNow()
	if _, err := c.accessToken(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled cached request: %v", err)
	}
}

func TestUploadRejectionIncludesProviderDiagnosticAndRedactsSecrets(t *testing.T) {
	c, err := New("test-credentials", "scope", "model", "", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c.token = "test-access-token"
	c.expiry = time.Now().Add(time.Hour)
	c.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/v1/files" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		if r.FormValue("purpose") != "general" {
			t.Fatal("missing purpose")
		}
		part, header, err := r.FormFile("file")
		if err != nil {
			t.Fatal(err)
		}
		defer part.Close()
		if header.Header.Get("Content-Type") != "audio/mpeg" {
			t.Fatal("incorrect MIME")
		}
		return &http.Response{StatusCode: 400, Body: io.NopCloser(strings.NewReader(
			`{"message":"Invalid audio: test-access-token test-credentials","code":400}`)),
			Header: http.Header{"X-Request-Id": []string{"upload-123"}}}, nil
	})
	path := filepath.Join(t.TempDir(), "part.mp3")
	if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	_, err = c.Transcribe(context.Background(), path)
	var apiErr *HTTPError
	if !errors.As(err, &apiErr) || apiErr.Status != 400 || apiErr.RequestID != "upload-123" || !strings.Contains(err.Error(), "Invalid audio") {
		t.Fatalf("missing diagnostic: %v", err)
	}
	if strings.Contains(err.Error(), "test-access-token") || strings.Contains(err.Error(), "test-credentials") {
		t.Fatalf("secret in error: %v", err)
	}
}
