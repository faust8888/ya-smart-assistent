package postgres

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"smart-assistent/internal/adapter/filesystem"
	"smart-assistent/internal/app"
	"smart-assistent/internal/clients/mock"
	"smart-assistent/internal/domain"
)

func processTestMeeting(t *testing.T, content string, want domain.ProcessingStatus) (context.Context, *app.Service, domain.Meeting) {
	t.Helper()
	ctx, store := newTestStore(t)
	files, err := filesystem.New(t.TempDir(), 4096)
	if err != nil {
		t.Fatal(err)
	}
	llm := mock.NewLLM()
	svc := app.NewService(store, files, llm, slog.Default())
	path := filepath.Join(t.TempDir(), "meeting.txt")
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	m, err := svc.Load(ctx, "alice", path)
	if err != nil || m.Status != domain.StatusCreated {
		t.Fatalf("load: %+v, %v", m, err)
	}
	worker := app.NewWorker(store, files, mock.NewSpeech(), llm, slog.Default(), 10*time.Millisecond, time.Hour)
	runCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- worker.Run(runCtx, 1) }()
	defer func() {
		stop()
		if err := <-done; err != nil {
			t.Errorf("worker: %v", err)
		}
	}()
	for {
		current, err := svc.Status(ctx, "alice", m.ID)
		if err != nil {
			t.Fatal(err)
		}
		if current.Status == domain.StatusFailed || current.Status == domain.StatusCompleted {
			if current.Status != want {
				t.Fatalf("status = %s, error = %s", current.Status, current.Error)
			}
			return ctx, svc, current
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func TestMeetingLifecycleAndAccess(t *testing.T) {
	const transcript = "Поставка назначена на пятницу."
	ctx, svc, m := processTestMeeting(t, transcript, domain.StatusCompleted)
	events, err := svc.History(ctx, "alice", m.ID)
	if err != nil {
		t.Fatal(err)
	}
	var statuses []domain.ProcessingStatus
	for _, e := range events {
		statuses = append(statuses, e.Status)
	}
	if !slices.Equal(statuses, []domain.ProcessingStatus{domain.StatusCreated, domain.StatusProcessing, domain.StatusTranscribed, domain.StatusSummarized, domain.StatusCompleted}) {
		t.Fatalf("history: %v", statuses)
	}
	checkAccess := func(user string, allowed bool) {
		t.Helper()
		lists, err := svc.List(ctx, user)
		if err != nil {
			t.Fatal(err)
		}
		found, err := svc.Find(ctx, user, "пятницу")
		if err != nil {
			t.Fatal(err)
		}
		for _, results := range [][]domain.Meeting{lists, found} {
			if allowed && (len(results) != 1 || results[0].ID != m.ID) || !allowed && len(results) != 0 {
				t.Fatalf("%s: unexpected meetings %+v", user, results)
			}
		}
		_, statusErr := svc.Status(ctx, user, m.ID)
		text, textErr := svc.Transcript(ctx, user, m.ID)
		summary, summaryErr := svc.Summary(ctx, user, m.ID)
		answer, chatErr := svc.Chat(ctx, user, "Когда поставка?")
		if allowed {
			if statusErr != nil || textErr != nil || summaryErr != nil || chatErr != nil || text != transcript || !strings.Contains(summary, transcript) || !strings.Contains(answer, transcript) {
				t.Fatalf("%s: text=%q summary=%q answer=%q errors=%v", user, text, summary, answer, []error{statusErr, textErr, summaryErr, chatErr})
			}
		} else if !errors.Is(statusErr, app.ErrNotFound) || !errors.Is(textErr, app.ErrNotFound) || !errors.Is(summaryErr, app.ErrNotFound) || !errors.Is(chatErr, app.ErrNoMeetingContext) {
			t.Fatalf("%s: unexpected access errors: %v", user, []error{statusErr, textErr, summaryErr, chatErr})
		}
	}
	checkAccess("alice", true)
	checkAccess("bob", false)
	if err := svc.Share(ctx, "alice", m.ID, "bob"); err != nil {
		t.Fatal(err)
	}
	checkAccess("bob", true)
	if err := svc.Unshare(ctx, "alice", m.ID, "bob"); err != nil {
		t.Fatal(err)
	}
	checkAccess("bob", false)
	checkAccess("alice", true)
}

func TestProcessingFailureIsPersisted(t *testing.T) {
	ctx, svc, m := processTestMeeting(t, "  \n", domain.StatusFailed)
	history, err := svc.History(ctx, "alice", m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if m.Error == "" || len(history) != 3 || history[2].Status != domain.StatusFailed || history[2].Message != m.Error {
		t.Fatalf("failure=%q history=%+v", m.Error, history)
	}
}
