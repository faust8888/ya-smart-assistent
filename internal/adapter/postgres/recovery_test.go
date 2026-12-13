package postgres

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"smart-assistent/internal/domain"
)

func newTestStore(t *testing.T) (context.Context, *Store) {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set TEST_DATABASE_URL to run with PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	id, err := newID()
	if err != nil {
		t.Fatal(err)
	}
	schema := pgx.Identifier{"integration_" + id}.Sanitize()
	cfg.ConnConfig.RuntimeParams["search_path"] = schema + ", public"
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	store := &Store{pool: pool}
	if err := store.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	return ctx, store
}

func TestRecoverStaleIntermediateTasks(t *testing.T) {
	ctx, store := newTestStore(t)
	user, _, err := store.EnsureUser(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	for _, stage := range []domain.ProcessingStatus{domain.StatusTranscribed, domain.StatusSummarized} {
		t.Run(string(stage), func(t *testing.T) {
			m, err := store.CreateMeetingWithTask(ctx, user.ID, domain.UploadedFile{Path: "meeting.txt"})
			if err != nil {
				t.Fatal(err)
			}
			claim := func() {
				t.Helper()
				task, found, err := store.ClaimNextTask(ctx)
				if err != nil || !found || task.MeetingID != m.ID {
					t.Fatalf("claim: %+v, found %t, err %v", task, found, err)
				}
			}
			claim()
			if err := store.SaveTranscript(ctx, m.ID, "текст"); err != nil {
				t.Fatal(err)
			}
			if stage == domain.StatusSummarized {
				if err := store.SaveSummary(ctx, m.ID, "выжимка"); err != nil {
					t.Fatal(err)
				}
			}
			if n, err := store.RecoverStaleTasks(ctx, time.Time{}); err != nil || n != 0 {
				t.Fatalf("fresh: count %d, err %v", n, err)
			}
			cutoff := time.Now().Add(time.Hour)
			if n, err := store.RecoverStaleTasks(ctx, cutoff); err != nil || n != 1 {
				t.Fatalf("stale: count %d, err %v", n, err)
			}
			claim()
			if err := store.SaveTranscript(ctx, m.ID, "текст"); err != nil {
				t.Fatal(err)
			}
			if err := store.SaveSummary(ctx, m.ID, "выжимка"); err != nil {
				t.Fatal(err)
			}
			if err := store.CompleteTask(ctx, m.ID); err != nil {
				t.Fatal(err)
			}
			if n, err := store.RecoverStaleTasks(ctx, cutoff); err != nil || n != 0 {
				t.Fatalf("completed: count %d, err %v", n, err)
			}
		})
	}
}
