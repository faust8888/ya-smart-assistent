package postgres

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"smart-assistent/internal/adapter/filesystem"
	"smart-assistent/internal/app"
	"smart-assistent/internal/clients/gigachat"
	"smart-assistent/internal/clients/httpretry"
	"smart-assistent/internal/domain"
)

type cleanupTransport func(*http.Request) (*http.Response, error)

func (f cleanupTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type completingRepository struct {
	app.Repository
	done chan error
}

func (r completingRepository) CompleteTask(ctx context.Context, id string) error {
	err := r.Repository.CompleteTask(ctx, id)
	r.done <- err
	return err
}

type observedRemoteDeleter struct {
	app.RemoteFileDeleter
	done chan error
}

func (d observedRemoteDeleter) DeleteFile(ctx context.Context, id string) error {
	err := d.RemoteFileDeleter.DeleteFile(ctx, id)
	d.done <- err
	return err
}

func waitCleanupState(t *testing.T, ctx context.Context, store *Store, condition string) {
	t.Helper()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		var ready bool
		if err := store.pool.QueryRow(ctx, condition).Scan(&ready); err != nil {
			t.Fatal(err)
		}
		if ready {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-ticker.C:
		}
	}
}

func TestGigaChatCleanupFailureDoesNotRepeatRecognitionAfterRestart(t *testing.T) {
	ctx, store := newTestStore(t)
	uploadDir := t.TempDir()
	files, err := filesystem.New(uploadDir, 4096)
	if err != nil {
		t.Fatal(err)
	}
	var uploads, recognitions, deletions atomic.Int32
	var deletionAvailable atomic.Bool
	previous := http.DefaultTransport
	http.DefaultTransport = cleanupTransport(func(r *http.Request) (*http.Response, error) {
		status, body := http.StatusOK, "{}"
		switch r.URL.Path {
		case "/api/v2/oauth":
			body = fmt.Sprintf(`{"access_token":"test-token","expires_at":%d}`, time.Now().Add(time.Hour).UnixMilli())
		case "/v1/files":
			uploads.Add(1)
			body = `{"id":"remote-audio"}`
		case "/v1/chat/completions":
			recognitions.Add(1)
			body = `{"choices":[{"message":{"content":"recognized text"}}]}`
		case "/v1/files/remote-audio/delete":
			deletions.Add(1)
			if !deletionAvailable.Load() {
				status = http.StatusServiceUnavailable
			}
		default:
			t.Errorf("unexpected provider URL: %s", r.URL.Path)
			status = http.StatusBadRequest
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})
	t.Cleanup(func() { http.DefaultTransport = previous })
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	newClient := func() *gigachat.Client {
		t.Helper()
		cfg := httpretry.DefaultConfig()
		cfg.MaxRetries, cfg.InitialBackoff = 1, time.Nanosecond
		client, err := gigachat.NewWithEmbeddingModel("test-key", "scope", "model", "Embeddings", "", time.Second, cfg)
		if err != nil {
			t.Fatal(err)
		}
		client.UseAttachmentCleanup(store, logger)
		return client
	}
	start := func(w *app.Worker) func() {
		t.Helper()
		runCtx, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- w.Run(runCtx, 1) }()
		stopped := false
		stop := func() {
			t.Helper()
			if !stopped {
				stopped = true
				cancel()
				if err := awaitAttemptEvent(t, ctx, done); err != nil {
					t.Error(err)
				}
			}
		}
		t.Cleanup(stop)
		return stop
	}
	user, _, err := store.EnsureUser(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(uploadDir, "meeting.m4a")
	if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	meeting, err := store.CreateMeetingWithTask(ctx, user.ID, domain.UploadedFile{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	llm := &countingAttemptLLM{}
	repo := completingRepository{Repository: store, done: make(chan error, 1)}
	// Process first, then restart with cleanup enabled so each phase is deterministic.
	stopProcessing := start(app.NewWorker(repo, files, newClient(), llm, logger, time.Millisecond, time.Hour))
	if err := awaitAttemptEvent(t, ctx, repo.done); err != nil {
		t.Fatal(err)
	}
	stopProcessing()
	result, err := store.GetMeeting(ctx, user.ID, meeting.ID)
	if err != nil || result.Status != domain.StatusCompleted || result.Transcript != "recognized text" || result.Summary != "summary of recognized text" {
		t.Fatalf("recognition was not saved: %+v, err %v", result, err)
	}
	cleanupPass := func() (func(), <-chan error) {
		t.Helper()
		client := newClient() // A restarted process obtains a fresh OAuth token.
		observer := observedRemoteDeleter{RemoteFileDeleter: client, done: make(chan error, 1)}
		w := app.NewWorker(store, files, client, llm, logger, time.Millisecond, time.Hour)
		w.UseRemoteFileCleanup(gigachat.Provider, store, observer)
		return start(w), observer.done
	}
	stopFailedCleanup, failed := cleanupPass()
	if err := awaitAttemptEvent(t, ctx, failed); err == nil {
		t.Fatal("expected exhausted deletion retries")
	}
	waitCleanupState(t, ctx, store, `SELECT EXISTS(SELECT 1 FROM remote_file_deletions WHERE not_before>now())`)
	stopFailedCleanup()
	afterFailure, err := store.GetMeeting(ctx, user.ID, meeting.ID)
	if err != nil || afterFailure != result {
		t.Fatalf("cleanup failure changed completed result: %+v, err %v", afterFailure, err)
	}
	// Cleanup must survive deletion of the meeting as well as worker restart.
	if _, err := store.DeleteMeeting(ctx, user.ID, meeting.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.pool.Exec(ctx, `UPDATE remote_file_deletions SET not_before=now()-interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	deletionAvailable.Store(true)
	stopSuccessfulCleanup, succeeded := cleanupPass()
	if err := awaitAttemptEvent(t, ctx, succeeded); err != nil {
		t.Fatal(err)
	}
	waitCleanupState(t, ctx, store, `SELECT NOT EXISTS(SELECT 1 FROM remote_file_deletions)`)
	stopSuccessfulCleanup()
	if uploads.Load() != 1 || recognitions.Load() != 1 || llm.calls.Load() != 1 || deletions.Load() != 3 {
		t.Fatalf("calls: upload=%d, recognition=%d, LLM=%d, deletion=%d; want 1,1,1,3", uploads.Load(), recognitions.Load(), llm.calls.Load(), deletions.Load())
	}
}

func TestRemoteFileDeletionQueueDefersActiveFilesAndScopesProvider(t *testing.T) {
	ctx, store := newTestStore(t)
	for _, job := range []struct {
		provider, id string
		due          time.Time
	}{
		{"gigachat", "active", time.Now().Add(time.Hour)},
		{"gigachat", "ready", time.Now().Add(-time.Hour)},
		{"other", "ready", time.Now().Add(-time.Hour)},
	} {
		if err := store.QueueRemoteFileDeletion(ctx, job.provider, job.id, job.due); err != nil {
			t.Fatal(err)
		}
	}
	ids, err := store.PendingRemoteFileDeletions(ctx, "gigachat")
	if err != nil || len(ids) != 1 || ids[0] != "ready" {
		t.Fatalf("due jobs: %v, err %v", ids, err)
	}
	// Simulate a process crash: no release was recorded, but the fallback becomes due.
	if _, err := store.pool.Exec(ctx, `UPDATE remote_file_deletions SET not_before=now()-interval '1 second' WHERE file_id='active'`); err != nil {
		t.Fatal(err)
	}
	restarted := &Store{pool: store.pool}
	ids, err = restarted.PendingRemoteFileDeletions(ctx, "gigachat")
	if err != nil || len(ids) != 2 {
		t.Fatalf("fallback jobs: %v, err %v", ids, err)
	}
	for range 2 {
		if err := restarted.FinishRemoteFileDeletion(ctx, "gigachat", "ready"); err != nil {
			t.Fatal(err)
		}
	}
	ids, err = store.PendingRemoteFileDeletions(ctx, "other")
	if err != nil || len(ids) != 1 {
		t.Fatalf("other provider job lost: %v, err %v", ids, err)
	}
}
