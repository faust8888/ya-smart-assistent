package postgres

import (
	"context"
	"testing"
	"time"

	"smart-assistent/internal/domain"
)

func TestGuardAttemptRejectsMissingOrInvalidAttempt(t *testing.T) {
	for _, attempt := range []int64{0, -1} {
		ctx := domain.WithAttempt(context.Background(), attempt)
		if err := guardAttempt(ctx, nil, "fixture"); err == nil {
			t.Fatalf("attempt %d bypassed the guard", attempt)
		}
	}
}

func TestChunkCheckpointsSurviveRecoveryAndFenceOldWorker(t *testing.T) {
	ctx, store := newTestStore(t)
	user, _, err := store.EnsureUser(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	meeting, err := store.CreateMeetingWithTask(ctx, user.ID, domain.UploadedFile{Path: "meeting.mp4"})
	if err != nil {
		t.Fatal(err)
	}
	claim := func() domain.ProcessingTask {
		t.Helper()
		task, found, err := store.ClaimNextTask(ctx)
		if err != nil || !found {
			t.Fatalf("claim: %v %v", found, err)
		}
		return task
	}
	first := domain.WithAttempt(ctx, claim().Attempt)
	parts, err := store.PlanChunks(first, meeting.ID, 3600000, 300000)
	if err != nil || len(parts) != 12 {
		t.Fatalf("plan length %d: %v", len(parts), err)
	}
	parts[0].Transcript = "first"
	if err := store.SaveChunk(first, meeting.ID, parts[0]); err != nil {
		t.Fatal(err)
	}
	if err := store.Heartbeat(first, meeting.ID); err != nil {
		t.Fatal(err)
	}
	m, err := store.GetMeeting(ctx, user.ID, meeting.ID)
	if err != nil || m.ChunksDone != 1 || m.ChunksTotal != 12 || m.DurationMS != 3600000 {
		t.Fatalf("progress: %+v, %v", m, err)
	}
	if n, err := store.RecoverStaleTasks(ctx, time.Now().Add(time.Hour)); err != nil || n != 1 {
		t.Fatalf("recover %d: %v", n, err)
	}
	second := domain.WithAttempt(ctx, claim().Attempt)
	if err := store.FailTask(first, meeting.ID, "old attempt"); err == nil {
		t.Fatal("old attempt changed status")
	}
	parts[0].Transcript = "outdated"
	if err := store.SaveChunk(first, meeting.ID, parts[0]); err == nil {
		t.Fatal("old attempt replaced transcript")
	}
	parts, err = store.PlanChunks(second, meeting.ID, 3600000, 600000)
	if err != nil || len(parts) != 12 || parts[0].Transcript != "first" {
		t.Fatalf("checkpoint lost: %v", err)
	}
}
