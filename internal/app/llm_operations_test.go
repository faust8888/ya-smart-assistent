package app

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"smart-assistent/internal/domain"
)

type memoryLLMOperations struct {
	mu           sync.Mutex
	ops          map[string]domain.LLMOperation
	acquired     chan struct{}
	failComplete bool
}

func (s *memoryLLMOperations) AcquireLLMOperation(_ context.Context, requested domain.LLMOperation, _ time.Duration) (domain.LLMOperation, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ops == nil {
		s.ops = make(map[string]domain.LLMOperation)
	}
	op, exists := s.ops[requested.ID]
	owned := !exists || op.State == "pending"
	if owned {
		requested.Executions = op.Executions + 1
		requested.ExecutionID = fmt.Sprint(requested.Executions)
		requested.State = "in_progress"
		op = requested
		s.ops[op.ID] = op
	}
	if s.acquired != nil {
		select {
		case s.acquired <- struct{}{}:
		default:
		}
	}
	return op, owned, nil
}
func (s *memoryLLMOperations) HeartbeatLLMOperation(context.Context, string, string, time.Duration) error {
	return nil
}
func (s *memoryLLMOperations) CompleteLLMOperation(ctx context.Context, id, execution, result string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failComplete {
		return errors.New("commit unavailable")
	}
	op := s.ops[id]
	if op.ExecutionID != execution {
		return errors.New("old execution")
	}
	op.State, op.Result = "succeeded", result
	s.ops[id] = op
	return nil
}
func (s *memoryLLMOperations) MarkLLMOperationUnknown(ctx context.Context, id, execution string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	op := s.ops[id]
	if op.ExecutionID == execution && op.State == "in_progress" {
		op.State = "unknown"
		s.ops[id] = op
	}
	return nil
}

func operationTestContext() context.Context {
	return domain.WithLLMScope(domain.WithAttempt(context.Background(), 1), domain.LLMScope{UserID: "alice", MeetingID: "meeting", Stage: "summary/chunk/0"})
}

func TestLLMOperationsDeduplicateConcurrentCallsAndReuseAcrossAttempts(t *testing.T) {
	store := &memoryLLMOperations{acquired: make(chan struct{}, 8)}
	var calls atomic.Int32
	entered, release := make(chan struct{}), make(chan struct{})
	client := summaryFunc(func(ctx context.Context, _ string) (string, error) {
		calls.Add(1)
		if domain.LLMRequestID(ctx) == "" {
			t.Error("HTTP retry protection context was lost")
		}
		close(entered)
		select {
		case <-release:
			return "saved answer", nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	})
	identity := LLMIdentity{Provider: "fixture", Model: "model", PromptVersion: "v1"}
	ctx, cancel := context.WithTimeout(operationTestContext(), 3*time.Second)
	defer cancel()
	results := make(chan string, 2)
	run := func(attempt int64) {
		text, err := WithLLMOperations(store, client, identity, 2*time.Second).Summarize(domain.WithAttempt(ctx, attempt), "same input")
		if err != nil {
			text = err.Error()
		}
		results <- text
	}
	go run(1)
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	<-store.acquired
	go run(2)
	select {
	case <-store.acquired:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if calls.Load() != 1 {
		t.Fatalf("concurrent calls=%d, want 1", calls.Load())
	}
	close(release)
	for range 2 {
		select {
		case got := <-results:
			if got != "saved answer" {
				t.Fatalf("result=%q", got)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	got, err := WithLLMOperations(store, client, identity, time.Second).Summarize(domain.WithAttempt(ctx, 3), "same input")
	if err != nil || got != "saved answer" || calls.Load() != 1 {
		t.Fatalf("cache result=%q err=%v calls=%d", got, err, calls.Load())
	}
}

func TestLLMOperationsBlockUnknownAndRequireExplicitReset(t *testing.T) {
	for _, failCommit := range []bool{false, true} {
		t.Run(fmt.Sprintf("result_commit_failure_%t", failCommit), func(t *testing.T) {
			store := &memoryLLMOperations{failComplete: failCommit}
			calls := 0
			client := summaryFunc(func(context.Context, string) (string, error) {
				calls++
				if !failCommit && calls == 1 {
					return "", errors.New("connection lost after dispatch")
				}
				return "answer", nil
			})
			llm := WithLLMOperations(store, client, LLMIdentity{Model: "model"}, time.Second)
			for range 2 {
				if _, err := llm.Summarize(operationTestContext(), "input"); !errors.Is(err, ErrLLMOperationUnknown) {
					t.Fatalf("expected unknown, got %v", err)
				}
			}
			if calls != 1 {
				t.Fatalf("unknown operation was automatically repeated %d times", calls)
			}
			// Simulate the separately authorized reset; SQL ownership is tested in PostgreSQL.
			store.failComplete = false
			for id, op := range store.ops {
				op.State = "pending"
				store.ops[id] = op
			}
			if got, err := llm.Summarize(operationTestContext(), "input"); err != nil || got != "answer" || calls != 2 {
				t.Fatalf("explicit retry result=%q err=%v calls=%d", got, err, calls)
			}
		})
	}
}

func TestLLMOperationsPersistReceivedAnswerDuringShutdown(t *testing.T) {
	store := &memoryLLMOperations{}
	ctx, cancel := context.WithCancel(operationTestContext())
	defer cancel()
	calls := 0
	client := summaryFunc(func(context.Context, string) (string, error) {
		calls++
		cancel()
		return "received before shutdown", nil
	})
	llm := WithLLMOperations(store, client, LLMIdentity{Model: "model"}, time.Second)
	if _, err := llm.Summarize(ctx, "input"); err != nil {
		t.Fatal(err)
	}
	got, err := llm.Summarize(operationTestContext(), "input")
	if err != nil || got != "received before shutdown" || calls != 1 {
		t.Fatalf("lost shutdown checkpoint: %q, %v, calls=%d", got, err, calls)
	}
}

func TestLLMOperationKeySeparatesLogicalRequests(t *testing.T) {
	scope := domain.LLMScope{UserID: "alice", MeetingID: "one", Stage: "summary/chunk/0"}
	identity := LLMIdentity{Provider: "fixture", Endpoint: "https://example.test/v1", Model: "model", PromptVersion: "v1", Parameters: "{}"}
	key := llmOperationID(scope, "summary", identity, []string{"ab", "c"})
	for _, change := range []func(*domain.LLMScope, *LLMIdentity){
		func(s *domain.LLMScope, _ *LLMIdentity) { s.UserID = "bob" },
		func(s *domain.LLMScope, _ *LLMIdentity) { s.MeetingID = "two" },
		func(s *domain.LLMScope, _ *LLMIdentity) { s.Stage = "summary/chunk/1" },
		func(_ *domain.LLMScope, i *LLMIdentity) { i.Provider = "other" },
		func(_ *domain.LLMScope, i *LLMIdentity) { i.Endpoint = "https://other.test/v1" },
		func(_ *domain.LLMScope, i *LLMIdentity) { i.Model = "other" },
		func(_ *domain.LLMScope, i *LLMIdentity) { i.PromptVersion = "v2" },
		func(_ *domain.LLMScope, i *LLMIdentity) { i.Parameters = `{"temperature":0}` },
	} {
		s, i := scope, identity
		change(&s, &i)
		if llmOperationID(s, "summary", i, []string{"ab", "c"}) == key {
			t.Fatal("distinct operation reused the same key")
		}
	}
	if llmOperationID(scope, "summary", identity, []string{"a", "bc"}) == key || llmOperationID(scope, "answer", identity, []string{"ab", "c"}) == key {
		t.Fatal("request boundaries or kinds collided")
	}
}

type failedOperationHeartbeat struct{ *memoryLLMOperations }

func (failedOperationHeartbeat) HeartbeatLLMOperation(context.Context, string, string, time.Duration) error {
	return errors.New("lease storage unavailable")
}

func TestLLMOperationCancelsCallWhenHeartbeatFails(t *testing.T) {
	memory := &memoryLLMOperations{}
	op, _, err := memory.AcquireLLMOperation(context.Background(), domain.LLMOperation{ID: "fixture"}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c := &recordedLLM{store: failedOperationHeartbeat{memory}}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, err = c.execute(ctx, op, 3*time.Millisecond, func(callCtx context.Context) (string, error) { <-callCtx.Done(); return "", callCtx.Err() })
	if !errors.Is(err, ErrLLMOperationUnknown) || memory.ops[op.ID].State != "unknown" {
		t.Fatalf("heartbeat loss did not stop dispatch: %v, %+v", err, memory.ops[op.ID])
	}
}
