package postgres

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"smart-assistent/internal/adapter/filesystem"
	"smart-assistent/internal/app"
	"smart-assistent/internal/domain"
)

type unavailableStorage struct{ app.FileStorage }

func (unavailableStorage) Delete(context.Context, string) error { return os.ErrPermission }

func TestDeleteProtectsActiveStagesAndRetriesCleanup(t *testing.T) {
	ctx, store := newTestStore(t)
	files, err := filesystem.New(t.TempDir(), 4096)
	if err != nil {
		t.Fatal(err)
	}
	svc := app.NewService(store, files, nil, nil)
	path := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(path, []byte("notes"), 0600); err != nil {
		t.Fatal(err)
	}
	meeting, err := svc.Load(ctx, "alice", path)
	if err != nil {
		t.Fatal(err)
	}
	task, ok, err := store.ClaimNextTask(ctx)
	if err != nil || !ok {
		t.Fatalf("claim: %v, %v", ok, err)
	}
	ctx = domain.WithAttempt(ctx, task.Attempt)
	checkProtected := func() {
		t.Helper()
		if err := svc.Delete(ctx, "alice", meeting.ID); !errors.Is(err, app.ErrMeetingProcessing) {
			t.Fatalf("delete: %v", err)
		}
		if _, err := os.Stat(meeting.SourcePath); err != nil {
			t.Fatal(err)
		}
		if jobs, err := store.PendingFileDeletions(ctx); err != nil || len(jobs) != 0 {
			t.Fatalf("pending: %v, %v", jobs, err)
		}
	}
	checkProtected()
	if err := store.SaveTranscript(ctx, meeting.ID, "text"); err != nil {
		t.Fatal(err)
	}
	checkProtected()
	if err := store.SaveSummary(ctx, meeting.ID, "summary"); err != nil {
		t.Fatal(err)
	}
	checkProtected()
	if err := store.CompleteTask(ctx, meeting.ID); err != nil {
		t.Fatal(err)
	}
	broken := app.NewService(store, unavailableStorage{files}, nil, nil)
	if err := broken.Delete(ctx, "alice", meeting.ID); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("cleanup: %v", err)
	}
	if _, err := svc.Status(ctx, "alice", meeting.ID); !errors.Is(err, app.ErrNotFound) {
		t.Fatalf("deleted meeting: %v", err)
	}
	if err := svc.Delete(ctx, "bob", meeting.ID); !errors.Is(err, app.ErrNotFound) {
		t.Fatalf("foreign retry: %v", err)
	}
	jobs, err := store.PendingFileDeletions(ctx)
	if err != nil || len(jobs) != 1 || jobs[0] != (domain.FileDeletion{MeetingID: meeting.ID, SourcePath: meeting.SourcePath}) {
		t.Fatalf("pending: %v, %v", jobs, err)
	}
	if err := svc.Delete(ctx, "alice", meeting.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(meeting.SourcePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stored file: %v", err)
	}
	if jobs, err := store.PendingFileDeletions(ctx); err != nil || len(jobs) != 0 {
		t.Fatalf("pending: %v, %v", jobs, err)
	}
}
