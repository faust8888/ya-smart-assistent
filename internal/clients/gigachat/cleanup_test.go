package gigachat

import (
	"context"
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

type cleanupQueue struct {
	files  map[string]time.Time
	calls  int
	failAt int
}

func (q *cleanupQueue) QueueRemoteFileDeletion(ctx context.Context, provider, fileID string, notBefore time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	q.calls++
	if q.calls == q.failAt {
		return errors.New("database unavailable")
	}
	if q.files == nil {
		q.files = make(map[string]time.Time)
	}
	q.files[provider+":"+fileID] = notBefore
	return nil
}

func TestTranscribeKeepsTextWhenDeletionFails(t *testing.T) {
	for _, failAt := range []int{0, 2} {
		t.Run(fmt.Sprintf("queue_failure_at_%d", failAt), func(t *testing.T) {
			testTranscribeKeepsText(t, failAt)
		})
	}
}

func testTranscribeKeepsText(t *testing.T, failAt int) {
	t.Helper()
	c, err := New("test-key", "scope", "model", "", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c.token, c.expiry = "test-token", time.Now().Add(time.Hour)
	queue := &cleanupQueue{failAt: failAt}
	c.UseAttachmentCleanup(queue, nil)
	c.retry.InitialBackoff = time.Nanosecond
	recognitions, deletions := 0, 0
	c.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		status, body := http.StatusOK, "{}"
		switch r.URL.Path {
		case "/v1/files":
			body = `{"id":"fixture"}`
		case "/v1/chat/completions":
			recognitions++
			if when, ok := queue.files[Provider+":fixture"]; !ok || !when.After(time.Now()) {
				t.Fatal("attachment not protected by a durable deferred cleanup job")
			}
			body = `{"choices":[{"message":{"content":"transcript"}}]}`
		case "/v1/files/fixture/delete":
			deletions++
			status = http.StatusServiceUnavailable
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
		t.Fatalf("successful recognition lost: text=%q, err=%v", got, err)
	}
	if recognitions != 1 || deletions != 0 {
		t.Fatalf("recognitions=%d, inline deletions=%d; want 1 and 0", recognitions, deletions)
	}
	when, ok := queue.files[Provider+":fixture"]
	if !ok || (failAt == 0 && when.After(time.Now())) || (failAt == 2 && !when.After(time.Now())) {
		t.Fatal("cleanup job was lost or incorrectly scheduled")
	}
	if err := c.DeleteFile(context.Background(), "fixture"); err == nil {
		t.Fatal("expected cleanup failure")
	}
	if recognitions != 1 || deletions != c.retry.MaxRetries+1 {
		t.Fatalf("recognitions=%d, deletions=%d", recognitions, deletions)
	}
}

func TestTranscribeDoesNotRecognizeWithoutDurableCleanup(t *testing.T) {
	c, err := New("test-key", "scope", "model", "", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c.UseAttachmentCleanup(&cleanupQueue{failAt: 1}, nil)
	c.token, c.expiry = "test-token", time.Now().Add(time.Hour)
	deletions := 0
	c.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body := `{"id":"fixture"}`
		switch r.URL.Path {
		case "/v1/files":
		case "/v1/files/fixture/delete":
			deletions++
			body = "{}"
		default:
			t.Errorf("unexpected paid recognition: %s", r.URL.Path)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})
	path := filepath.Join(t.TempDir(), "meeting.m4a")
	if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Transcribe(context.Background(), path); err == nil || !strings.Contains(err.Error(), "registering GigaChat attachment cleanup") {
		t.Fatalf("expected cleanup registration failure, got %v", err)
	}
	if deletions != 1 {
		t.Fatalf("untracked attachment deletion calls=%d, want 1", deletions)
	}
}

func TestDeleteFileRefreshesTokenAndAcceptsMissingFile(t *testing.T) {
	c, err := New("test-key", "scope", "model", "", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c.token, c.expiry = "expired-token", time.Now().Add(-time.Hour)
	authCalls, deletions := 0, 0
	c.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		status, body := http.StatusOK, "{}"
		if r.URL.String() == oauthURL {
			authCalls++
			body = fmt.Sprintf(`{"access_token":"fresh-token","expires_at":%d}`, time.Now().Add(time.Hour).UnixMilli())
		} else {
			deletions++
			if r.Header.Get("Authorization") != "Bearer fresh-token" {
				t.Error("cleanup reused an expired bearer token")
			}
			status = http.StatusNotFound
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})
	if err := c.DeleteFile(context.Background(), "fixture"); err != nil || authCalls != 1 || deletions != 1 {
		t.Fatalf("cleanup err=%v, auth=%d, deletions=%d", err, authCalls, deletions)
	}
}

func TestTranscribeSchedulesCleanupAfterFailureOrCancellation(t *testing.T) {
	for _, canceled := range []bool{false, true} {
		t.Run(fmt.Sprintf("canceled_%t", canceled), func(t *testing.T) {
			c, err := New("test-key", "scope", "model", "", time.Second)
			if err != nil {
				t.Fatal(err)
			}
			queue := &cleanupQueue{}
			c.UseAttachmentCleanup(queue, nil)
			c.token, c.expiry = "test-token", time.Now().Add(time.Hour)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			c.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				status, body := http.StatusOK, `{"id":"fixture"}`
				if r.URL.Path == "/v1/chat/completions" {
					if canceled {
						cancel()
						return nil, ctx.Err()
					}
					status, body = http.StatusBadRequest, `{"message":"recognition rejected"}`
				}
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
			})
			path := filepath.Join(t.TempDir(), "meeting.m4a")
			if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
				t.Fatal(err)
			}
			_, err = c.Transcribe(ctx, path)
			if err == nil || canceled && !errors.Is(err, context.Canceled) || !canceled && !strings.Contains(err.Error(), "recognition rejected") {
				t.Fatalf("original recognition failure lost: %v", err)
			}
			if when, ok := queue.files[Provider+":fixture"]; !ok || when.After(time.Now()) {
				t.Fatal("failed recognition lost its cleanup job")
			}
		})
	}
}
