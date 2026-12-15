package postgres

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"smart-assistent/internal/app"
	"smart-assistent/internal/domain"
)

// Pause at the repository boundary, after speech has returned to the worker.
type pausedTranscriptRepository struct {
	app.Repository
	ready     chan int64
	release   chan struct{}
	saved     chan error
	failed    chan error
	completed chan error
}

func (r *pausedTranscriptRepository) SaveTranscript(ctx context.Context, id, text string) error {
	r.ready <- domain.Attempt(ctx)
	select {
	case <-r.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	err := r.Repository.SaveTranscript(ctx, id, text)
	r.saved <- err
	return err
}

func (r *pausedTranscriptRepository) FailTask(ctx context.Context, id, message string) error {
	err := r.Repository.FailTask(ctx, id, message)
	r.failed <- err
	return err
}

func (r *pausedTranscriptRepository) CompleteTask(ctx context.Context, id string) error {
	err := r.Repository.CompleteTask(ctx, id)
	r.completed <- err
	return err
}

type countingAttemptSpeech struct{ calls atomic.Int32 }

func (c *countingAttemptSpeech) Transcribe(ctx context.Context, _ string) (string, error) {
	c.calls.Add(1)
	return fmt.Sprintf("transcript from attempt %d", domain.Attempt(ctx)), nil
}

type countingAttemptLLM struct {
	app.LLMClient
	calls atomic.Int32
}

func (c *countingAttemptLLM) Summarize(_ context.Context, text string) (string, error) {
	c.calls.Add(1)
	return "summary of " + text, nil
}

func awaitAttemptEvent[T any](t *testing.T, ctx context.Context, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-ctx.Done():
		t.Fatal(ctx.Err())
		var zero T
		return zero
	}
}

func TestWorkersDiscardDelayedSpeechResultAfterReclaim(t *testing.T) {
	ctx, store := newTestStore(t)
	user, _, err := store.EnsureUser(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	meeting, err := store.CreateMeetingWithTask(ctx, user.ID, domain.UploadedFile{Path: "meeting.txt"})
	if err != nil {
		t.Fatal(err)
	}
	speech := &countingAttemptSpeech{}
	llm := &countingAttemptLLM{}
	start := func() *pausedTranscriptRepository {
		t.Helper()
		repo := &pausedTranscriptRepository{
			Repository: store, ready: make(chan int64, 1), release: make(chan struct{}),
			saved: make(chan error, 1), failed: make(chan error, 1), completed: make(chan error, 1),
		}
		worker := app.NewWorker(repo, nil, speech, llm, slog.New(slog.NewTextHandler(io.Discard, nil)), time.Millisecond, time.Hour)
		runCtx, stop := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- worker.Run(runCtx, 1) }()
		t.Cleanup(func() {
			stop()
			if err := awaitAttemptEvent(t, ctx, done); err != nil {
				t.Error(err)
			}
		})
		return repo
	}
	first := start()
	firstAttempt := awaitAttemptEvent(t, ctx, first.ready)
	// Age the lease explicitly to avoid timing-dependent sleeps.
	if _, err := store.pool.Exec(ctx, `UPDATE processing_tasks SET updated_at=now()-interval '2 hours', heartbeat_at=now()-interval '2 hours' WHERE meeting_id=$1`, meeting.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := store.RecoverStaleTasks(ctx, time.Now().Add(-time.Hour)); err != nil || n != 1 {
		t.Fatalf("recover: count %d, err %v", n, err)
	}
	second := start()
	secondAttempt := awaitAttemptEvent(t, ctx, second.ready)
	if firstAttempt <= 0 || secondAttempt <= firstAttempt {
		t.Fatalf("invalid attempts: %d -> %d", firstAttempt, secondAttempt)
	}
	before, err := store.GetMeeting(ctx, user.ID, meeting.ID)
	if err != nil || before.Status != domain.StatusProcessing {
		t.Fatalf("second attempt: %+v, err %v", before, err)
	}
	historyBefore, err := store.MeetingHistory(ctx, user.ID, meeting.ID)
	if err != nil {
		t.Fatal(err)
	}
	close(first.release)
	if err := awaitAttemptEvent(t, ctx, first.saved); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("old transcript write: %v", err)
	}
	if err := awaitAttemptEvent(t, ctx, first.failed); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("old failure write: %v", err)
	}
	after, err := store.GetMeeting(ctx, user.ID, meeting.ID)
	if err != nil || after != before {
		t.Fatalf("old worker changed meeting: before %+v, after %+v, err %v", before, after, err)
	}
	historyAfter, err := store.MeetingHistory(ctx, user.ID, meeting.ID)
	if err != nil || !reflect.DeepEqual(historyAfter, historyBefore) {
		t.Fatalf("old worker changed history: %v, err %v", historyAfter, err)
	}
	close(second.release)
	if err := awaitAttemptEvent(t, ctx, second.completed); err != nil {
		t.Fatalf("second worker completion: %v", err)
	}
	got, err := store.GetMeeting(ctx, user.ID, meeting.ID)
	wantTranscript := fmt.Sprintf("transcript from attempt %d", secondAttempt)
	if err != nil || got.Status != domain.StatusCompleted || got.Transcript != wantTranscript || got.Summary != "summary of "+wantTranscript || got.Error != "" {
		t.Fatalf("final meeting: %+v, err %v", got, err)
	}
	if speech.calls.Load() != 2 || llm.calls.Load() != 1 {
		t.Fatalf("client calls: speech=%d, LLM=%d; want 2 and 1", speech.calls.Load(), llm.calls.Load())
	}
}

type pausedSummaryRepository struct {
	*pausedTranscriptRepository
	persistBeforePause bool
}

func (r *pausedSummaryRepository) SaveTranscript(ctx context.Context, id, text string) error {
	return r.Repository.SaveTranscript(ctx, id, text)
}

func (r *pausedSummaryRepository) SaveSummary(ctx context.Context, id, text string) error {
	if r.persistBeforePause {
		if err := r.Repository.SaveSummary(ctx, id, text); err != nil {
			return err
		}
	}
	r.ready <- domain.Attempt(ctx)
	select {
	case <-r.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	var err error
	if !r.persistBeforePause {
		err = r.Repository.SaveSummary(ctx, id, text)
	}
	r.saved <- err
	return err
}

func TestWorkersResumeSummaryAfterRecovery(t *testing.T) {
	for _, saved := range []bool{false, true} {
		t.Run(fmt.Sprintf("summary_saved_%t", saved), func(t *testing.T) {
			ctx, store := newTestStore(t)
			user, _, err := store.EnsureUser(ctx, "alice")
			if err != nil {
				t.Fatal(err)
			}
			meeting, err := store.CreateMeetingWithTask(ctx, user.ID, domain.UploadedFile{Path: "meeting.txt"})
			if err != nil {
				t.Fatal(err)
			}
			speech := &countingAttemptSpeech{}
			llm := &countingAttemptLLM{}
			recorded := app.WithLLMOperations(store, llm, app.LLMIdentity{Provider: "fixture", Model: "model", PromptVersion: "v1"}, 2*time.Second)
			start := func(persistBeforePause bool) *pausedSummaryRepository {
				t.Helper()
				repo := &pausedSummaryRepository{pausedTranscriptRepository: &pausedTranscriptRepository{
					Repository: store, ready: make(chan int64, 1), release: make(chan struct{}),
					saved: make(chan error, 1), failed: make(chan error, 1), completed: make(chan error, 1),
				}, persistBeforePause: persistBeforePause}
				worker := app.NewWorker(repo, nil, speech, recorded, slog.New(slog.NewTextHandler(io.Discard, nil)), time.Millisecond, time.Hour)
				runCtx, stop := context.WithCancel(ctx)
				done := make(chan error, 1)
				go func() { done <- worker.Run(runCtx, 1) }()
				t.Cleanup(func() {
					stop()
					if err := awaitAttemptEvent(t, ctx, done); err != nil {
						t.Error(err)
					}
				})
				return repo
			}
			first := start(saved)
			firstAttempt := awaitAttemptEvent(t, ctx, first.ready)
			if n, err := store.RecoverStaleTasks(ctx, time.Now().Add(time.Hour)); err != nil || n != 1 {
				t.Fatalf("recover: count %d, err %v", n, err)
			}
			second := start(false)
			secondAttempt := awaitAttemptEvent(t, ctx, second.ready)
			if firstAttempt <= 0 || secondAttempt <= firstAttempt {
				t.Fatalf("invalid attempts: %d -> %d", firstAttempt, secondAttempt)
			}
			before, err := store.GetMeeting(ctx, user.ID, meeting.ID)
			if err != nil || before.Status != domain.StatusTranscribed {
				t.Fatalf("second attempt: %+v, err %v", before, err)
			}
			close(first.release)
			writeErr := awaitAttemptEvent(t, ctx, first.saved)
			if saved && writeErr != nil || !saved && !errors.Is(writeErr, pgx.ErrNoRows) {
				t.Fatalf("old summary write: %v", writeErr)
			}
			if err := awaitAttemptEvent(t, ctx, first.failed); !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("old failure write: %v", err)
			}
			after, err := store.GetMeeting(ctx, user.ID, meeting.ID)
			if err != nil || after != before {
				t.Fatalf("old worker changed meeting: before %+v, after %+v, err %v", before, after, err)
			}
			close(second.release)
			if err := awaitAttemptEvent(t, ctx, second.completed); err != nil {
				t.Fatalf("second worker completion: %v", err)
			}
			got, err := store.GetMeeting(ctx, user.ID, meeting.ID)
			wantTranscript := fmt.Sprintf("transcript from attempt %d", firstAttempt)
			if err != nil || got.Status != domain.StatusCompleted || got.Transcript != wantTranscript || got.Summary != "summary of "+wantTranscript || got.Error != "" {
				t.Fatalf("final meeting: %+v, err %v", got, err)
			}
			// Even before SaveSummary, the received answer is in the operation ledger.
			wantLLM := int32(1)
			if speech.calls.Load() != 1 || llm.calls.Load() != wantLLM {
				t.Fatalf("client calls: speech=%d, LLM=%d; want 1 and %d", speech.calls.Load(), llm.calls.Load(), wantLLM)
			}
		})
	}
}
