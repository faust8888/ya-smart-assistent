package postgres

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"smart-assistent/internal/app"
	"smart-assistent/internal/domain"
)

func llmFixture(t *testing.T) (context.Context, *Store, domain.LLMOperation) {
	t.Helper()
	ctx, store := newTestStore(t)
	user, _, err := store.EnsureUser(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	meeting, err := store.CreateMeetingWithTask(ctx, user.ID, domain.UploadedFile{Path: "meeting.txt"})
	if err != nil {
		t.Fatal(err)
	}
	task, found, err := store.ClaimNextTask(ctx)
	if err != nil || !found {
		t.Fatalf("claim: %t %v", found, err)
	}
	return domain.WithAttempt(ctx, task.Attempt), store, domain.LLMOperation{ID: strings.Repeat("a", 64), UserID: user.ID, MeetingID: meeting.ID, Kind: "summary", Stage: "summary"}
}

func TestLLMOperationConcurrentAcquisitionAndOwnership(t *testing.T) {
	ctx, store, spec := llmFixture(t)
	var wg sync.WaitGroup
	results := make(chan bool, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, acquired, err := store.AcquireLLMOperation(ctx, spec, time.Minute)
			if err != nil {
				t.Error(err)
			}
			results <- acquired
		}()
	}
	wg.Wait()
	close(results)
	owners := 0
	for acquired := range results {
		if acquired {
			owners++
		}
	}
	if owners != 1 {
		t.Fatalf("executors=%d, want 1", owners)
	}
	bob, _, err := store.EnsureUser(ctx, "bob")
	if err != nil {
		t.Fatal(err)
	}
	foreign := spec
	foreign.UserID = bob.ID
	if _, _, err := store.AcquireLLMOperation(ctx, foreign, time.Minute); !errors.Is(err, app.ErrNotFound) {
		t.Fatalf("foreign summary acquired: %v", err)
	}
	if ops, err := store.ListLLMOperations(ctx, bob.ID); err != nil || len(ops) != 0 {
		t.Fatalf("foreign operations exposed: %v, %v", ops, err)
	}
	if err := store.RetryLLMOperation(ctx, bob.ID, spec.ID); !errors.Is(err, app.ErrNotFound) {
		t.Fatalf("foreign operation reset: %v", err)
	}
	if _, _, err := store.AcquireLLMOperation(domain.WithAttempt(ctx, 0), spec, time.Minute); err == nil {
		t.Fatal("summary dispatch without attempt was allowed")
	}
}

func TestLLMOperationExpiredLeaseNeverAutomaticallyDispatchesAgain(t *testing.T) {
	ctx, store, spec := llmFixture(t)
	first, acquired, err := store.AcquireLLMOperation(ctx, spec, time.Minute)
	if err != nil || !acquired {
		t.Fatalf("first acquisition: %t %v", acquired, err)
	}
	if err := store.HeartbeatLLMOperation(ctx, spec.ID, first.ExecutionID, time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := store.pool.Exec(ctx, `UPDATE llm_operations SET lease_until=now()-interval '1 second' WHERE id=$1`, spec.ID); err != nil {
		t.Fatal(err)
	}
	second, acquired, err := store.AcquireLLMOperation(ctx, spec, time.Minute)
	if err != nil || acquired || second.State != "unknown" || second.Executions != 1 {
		t.Fatalf("expired operation dispatched again: %+v, %t, %v", second, acquired, err)
	}
	if err := store.HeartbeatLLMOperation(ctx, spec.ID, first.ExecutionID, time.Minute); err == nil {
		t.Fatal("expired heartbeat revived operation")
	}
	// A late answer may resolve uncertainty until an explicit retry changes ownership.
	if err := store.CompleteLLMOperation(ctx, spec.ID, first.ExecutionID, "late but known answer"); err != nil {
		t.Fatal(err)
	}
	op, acquired, err := store.AcquireLLMOperation(ctx, spec, time.Minute)
	if err != nil || acquired || op.State != "succeeded" || op.Result != "late but known answer" {
		t.Fatalf("late answer lost: %+v, %t, %v", op, acquired, err)
	}
	if err := store.MarkLLMOperationUnknown(ctx, spec.ID, first.ExecutionID); err != nil {
		t.Fatal(err)
	}
	ops, err := store.ListLLMOperations(ctx, spec.UserID)
	if err != nil || len(ops) != 1 || ops[0].State != "succeeded" || ops[0].Result != "" {
		t.Fatalf("invalid operation listing: %+v, %v", ops, err)
	}
}

func TestLLMOperationExplicitRetryFencesLateAnswerAndRequeuesMeeting(t *testing.T) {
	ctx, store, spec := llmFixture(t)
	first, _, err := store.AcquireLLMOperation(ctx, spec, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.MarkLLMOperationUnknown(ctx, spec.ID, first.ExecutionID); err != nil {
		t.Fatal(err)
	}
	if err := store.FailTask(ctx, spec.MeetingID, "LLM outcome unknown"); err != nil {
		t.Fatal(err)
	}
	// Ordinary retry must leave the uncertain operation blocked.
	if err := store.RetryMeeting(ctx, spec.UserID, spec.MeetingID); err != nil {
		t.Fatal(err)
	}
	task, ok, err := store.ClaimNextTask(ctx)
	if err != nil || !ok {
		t.Fatalf("claim: %t %v", ok, err)
	}
	currentCtx := domain.WithAttempt(ctx, task.Attempt)
	if op, acquired, err := store.AcquireLLMOperation(currentCtx, spec, time.Minute); err != nil || acquired || op.State != "unknown" {
		t.Fatalf("ordinary retry bypassed unknown: %+v %t %v", op, acquired, err)
	}
	if err := store.RetryLLMOperation(ctx, spec.UserID, spec.ID); !errors.Is(err, app.ErrNotRetryable) {
		t.Fatalf("reset active meeting: %v", err)
	}
	if err := store.FailTask(currentCtx, spec.MeetingID, "LLM outcome still unknown"); err != nil {
		t.Fatal(err)
	}
	if err := store.RetryLLMOperation(ctx, spec.UserID, spec.ID); err != nil {
		t.Fatal(err)
	}
	task, ok, err = store.ClaimNextTask(ctx)
	if err != nil || !ok {
		t.Fatalf("requeued claim: %t %v", ok, err)
	}
	currentCtx = domain.WithAttempt(ctx, task.Attempt)
	second, acquired, err := store.AcquireLLMOperation(currentCtx, spec, time.Minute)
	if err != nil || !acquired || second.ExecutionID == first.ExecutionID || second.Executions != 2 {
		t.Fatalf("explicit retry failed: %+v %t %v", second, acquired, err)
	}
	if err := store.CompleteLLMOperation(ctx, spec.ID, first.ExecutionID, "old result"); err == nil {
		t.Fatal("old executor replaced new result")
	}
	if err := store.CompleteLLMOperation(ctx, spec.ID, second.ExecutionID, "new result"); err != nil {
		t.Fatal(err)
	}
	op, acquired, err := store.AcquireLLMOperation(currentCtx, spec, time.Minute)
	if err != nil || acquired || op.Result != "new result" {
		t.Fatalf("wrong final result: %+v %t %v", op, acquired, err)
	}
}

func TestLLMAnswerOperationsAreIsolatedByUserAndRevokedSharing(t *testing.T) {
	ctx, store, spec := llmFixture(t)
	bob, _, err := store.EnsureUser(ctx, "bob")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ShareMeeting(ctx, spec.UserID, spec.MeetingID, bob.ID); err != nil {
		t.Fatal(err)
	}
	answer := domain.LLMOperation{ID: strings.Repeat("b", 64), UserID: bob.ID, MeetingID: spec.MeetingID, Kind: "answer", Stage: "ask"}
	answerCtx := domain.WithAttempt(ctx, 0)
	op, acquired, err := store.AcquireLLMOperation(answerCtx, answer, time.Minute)
	if err != nil || !acquired {
		t.Fatalf("shared answer: %t %v", acquired, err)
	}
	if err := store.MarkLLMOperationUnknown(ctx, answer.ID, op.ExecutionID); err != nil {
		t.Fatal(err)
	}
	if err := store.UnshareMeeting(ctx, spec.UserID, spec.MeetingID, bob.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.AcquireLLMOperation(answerCtx, answer, time.Minute); !errors.Is(err, app.ErrNotFound) {
		t.Fatalf("revoked answer acquired: %v", err)
	}
	if err := store.RetryLLMOperation(ctx, bob.ID, answer.ID); !errors.Is(err, app.ErrNotFound) {
		t.Fatalf("revoked answer reset: %v", err)
	}
	chat := domain.LLMOperation{ID: strings.Repeat("c", 64), UserID: bob.ID, Kind: "answer", Stage: "chat"}
	if _, acquired, err := store.AcquireLLMOperation(answerCtx, chat, time.Minute); err != nil || !acquired {
		t.Fatalf("user chat: %t %v", acquired, err)
	}
}
