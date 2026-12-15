package app

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"
)

type remoteDeletionMemory struct {
	mu        sync.Mutex
	jobs      map[string]time.Time
	finishErr error
}

func (s *remoteDeletionMemory) QueueRemoteFileDeletion(_ context.Context, _, id string, due time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.jobs[id] = due
	return nil
}

func (s *remoteDeletionMemory) PendingRemoteFileDeletions(context.Context, string) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var ids []string
	for id, due := range s.jobs {
		if !due.After(time.Now()) {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

func (s *remoteDeletionMemory) FinishRemoteFileDeletion(_ context.Context, _, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.finishErr != nil {
		return s.finishErr
	}
	delete(s.jobs, id)
	return nil
}

type remoteDeleteFunc func(context.Context, string) error

func (f remoteDeleteFunc) DeleteFile(ctx context.Context, id string) error { return f(ctx, id) }

func TestRemoteCleanupSurvivesFailureAndRestart(t *testing.T) {
	for _, failFinish := range []bool{false, true} {
		t.Run(map[bool]string{false: "provider failure", true: "database acknowledgement failure"}[failFinish], func(t *testing.T) {
			ctx := context.Background()
			store := &remoteDeletionMemory{jobs: map[string]time.Time{"fixture": time.Now().Add(-time.Hour)}}
			if failFinish {
				store.finishErr = errors.New("database unavailable")
			}
			calls := 0
			makeWorker := func(fail bool) *Worker {
				w := &Worker{logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
				w.UseRemoteFileCleanup("gigachat", store, remoteDeleteFunc(func(context.Context, string) error {
					calls++
					if fail {
						return errors.New("service unavailable")
					}
					return nil
				}))
				return w
			}
			makeWorker(!failFinish).cleanRemoteFiles(ctx)
			if len(store.jobs) != 1 || calls != 1 {
				t.Fatalf("failed cleanup lost job: jobs=%v, calls=%d", store.jobs, calls)
			}
			if !failFinish && !store.jobs["fixture"].After(time.Now()) {
				t.Fatal("failed deletion was not postponed")
			}
			store.jobs["fixture"] = time.Now().Add(-time.Hour)
			store.finishErr = nil
			makeWorker(false).cleanRemoteFiles(ctx)
			if len(store.jobs) != 0 || calls != 2 {
				t.Fatalf("restart did not finish cleanup: jobs=%v, calls=%d", store.jobs, calls)
			}
		})
	}
}

func TestRemoteCleanupDoesNotBlockProcessingAndStopsWithWorker(t *testing.T) {
	r := newWorkerRepository(1)
	store := &remoteDeletionMemory{jobs: map[string]time.Time{"fixture": time.Now().Add(-time.Hour)}}
	started := make(chan struct{})
	w := NewWorker(r, &fileStorageFake{}, speechFunc(func(context.Context, string) (string, error) {
		return "transcript", nil
	}), &llmFake{}, slog.New(slog.NewTextHandler(io.Discard, nil)), time.Millisecond, time.Hour)
	w.UseRemoteFileCleanup("gigachat", store, remoteDeleteFunc(func(ctx context.Context, _ string) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx, 1) }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("cleanup did not start")
	}
	awaitWorkerEvent(t, r.completed)
	cancel()
	awaitWorkerStop(t, done)
	if len(store.jobs) != 1 {
		t.Fatal("shutdown lost cleanup job")
	}
}
