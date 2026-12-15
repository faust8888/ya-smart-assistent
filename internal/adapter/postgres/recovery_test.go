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
				ctx = domain.WithAttempt(ctx, task.Attempt)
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

func TestTaskWritesRequireCurrentAttemptAfterRecovery(t *testing.T) {
	for _, stage := range []domain.ProcessingStatus{domain.StatusProcessing, domain.StatusTranscribed, domain.StatusSummarized} {
		t.Run(string(stage), func(t *testing.T) {
			ctx, store := newTestStore(t)
			user, _, err := store.EnsureUser(ctx, "alice")
			if err != nil {
				t.Fatal(err)
			}
			meeting, err := store.CreateMeetingWithTask(ctx, user.ID, domain.UploadedFile{Path: "meeting.txt"})
			if err != nil {
				t.Fatal(err)
			}
			claim := func() domain.ProcessingTask {
				t.Helper()
				task, found, err := store.ClaimNextTask(ctx)
				if err != nil || !found || task.MeetingID != meeting.ID {
					t.Fatalf("claim: %+v, found %t, err %v", task, found, err)
				}
				return task
			}
			first := claim()
			oldCtx := domain.WithAttempt(ctx, first.Attempt)
			// The original worker may already have persisted results before recovery.
			if stage != domain.StatusProcessing {
				if err := store.SaveTranscript(oldCtx, meeting.ID, "first attempt transcript"); err != nil {
					t.Fatal(err)
				}
			}
			if stage == domain.StatusSummarized {
				if err := store.SaveSummary(oldCtx, meeting.ID, "first attempt summary"); err != nil {
					t.Fatal(err)
				}
			}
			if n, err := store.RecoverStaleTasks(ctx, time.Now().Add(time.Hour)); err != nil || n != 1 {
				t.Fatalf("recover: count %d, err %v", n, err)
			}
			second := claim()
			if second.ID != first.ID || second.MeetingID != first.MeetingID {
				t.Fatalf("reclaimed a different task: first %+v, second %+v", first, second)
			}
			if second.Attempt <= first.Attempt {
				t.Fatalf("attempt did not advance: %d -> %d", first.Attempt, second.Attempt)
			}
			currentCtx := domain.WithAttempt(ctx, second.Attempt)
			if stage != domain.StatusProcessing {
				if err := store.SaveTranscript(currentCtx, meeting.ID, "current transcript"); err != nil {
					t.Fatal(err)
				}
			}
			if stage == domain.StatusSummarized {
				if err := store.SaveSummary(currentCtx, meeting.ID, "current summary"); err != nil {
					t.Fatal(err)
				}
			}
			// Include timestamps and history so rejected writes cannot leave side effects.
			snapshot := func() string {
				t.Helper()
				var state string
				err := store.pool.QueryRow(ctx, `SELECT jsonb_build_object(
					'task', to_jsonb(pt), 'meeting', to_jsonb(m),
					'transcript', (SELECT to_jsonb(t) FROM transcripts t WHERE t.meeting_id=m.id),
					'summary', (SELECT to_jsonb(s) FROM summaries s WHERE s.meeting_id=m.id),
					'events', (SELECT jsonb_agg(to_jsonb(e) ORDER BY e.id) FROM processing_task_events e WHERE e.task_id=pt.id)
				)::text FROM meetings m JOIN processing_tasks pt ON pt.meeting_id=m.id WHERE m.id=$1`, meeting.ID).Scan(&state)
				if err != nil {
					t.Fatal(err)
				}
				return state
			}
			before := snapshot()
			writes := []struct {
				name string
				run  func(context.Context) error
			}{
				{"transcript", func(c context.Context) error { return store.SaveTranscript(c, meeting.ID, "outdated transcript") }},
				{"summary", func(c context.Context) error { return store.SaveSummary(c, meeting.ID, "outdated summary") }},
				{"completion", func(c context.Context) error { return store.CompleteTask(c, meeting.ID) }},
				{"failure", func(c context.Context) error { return store.FailTask(c, meeting.ID, "outdated error") }},
				{"requeue", func(c context.Context) error {
					_, requeued, err := store.RequeueTask(c, meeting.ID, "outdated requeue")
					if requeued {
						t.Error("expired attempt requeued task")
					}
					return err
				}},
			}
			for _, attempt := range []struct {
				name string
				ctx  context.Context
			}{{"expired", oldCtx}, {"missing", ctx}} {
				for _, write := range writes {
					t.Run(attempt.name+"/"+write.name, func(t *testing.T) {
						if err := write.run(attempt.ctx); err == nil {
							t.Fatal("write without a current attempt succeeded")
						}
						if after := snapshot(); after != before {
							t.Fatalf("rejected write changed persisted state:\nbefore: %s\nafter: %s", before, after)
						}
					})
				}
			}
			// A rejected stale write must not prevent the current worker from finishing.
			if stage == domain.StatusProcessing {
				if err := store.SaveTranscript(currentCtx, meeting.ID, "current transcript"); err != nil {
					t.Fatal(err)
				}
			}
			if stage != domain.StatusSummarized {
				if err := store.SaveSummary(currentCtx, meeting.ID, "current summary"); err != nil {
					t.Fatal(err)
				}
			}
			if err := store.CompleteTask(currentCtx, meeting.ID); err != nil {
				t.Fatal(err)
			}
			// Read back the actual result, rather than only checking rejected writes.
			result, err := store.GetMeeting(ctx, user.ID, meeting.ID)
			if err != nil {
				t.Fatal(err)
			}
			if result.Status != domain.StatusCompleted || result.Transcript != "current transcript" || result.Summary != "current summary" || result.Error != "" || result.UserID != user.ID {
				t.Fatalf("result does not belong to the current attempt: %+v", result)
			}
			var storedAttempt int64
			if err := store.pool.QueryRow(ctx, `SELECT attempt FROM processing_tasks WHERE id=$1`, second.ID).Scan(&storedAttempt); err != nil {
				t.Fatal(err)
			}
			if storedAttempt != second.Attempt {
				t.Fatalf("result completed under attempt %d, want %d", storedAttempt, second.Attempt)
			}
		})
	}
}
