package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"smart-assistent/internal/domain"
)

var (
	ErrLLMOperationUnknown    = errors.New("LLM operation outcome is unknown; explicit retry is required")
	ErrLLMOperationBusy       = errors.New("LLM operation is still in progress")
	ErrLLMOperationNotUnknown = errors.New("only an unknown LLM operation can be explicitly retried")
	ErrInvalidLLMOperationID  = errors.New("invalid LLM operation ID")
)

type LLMOperationStore interface {
	AcquireLLMOperation(context.Context, domain.LLMOperation, time.Duration) (domain.LLMOperation, bool, error)
	HeartbeatLLMOperation(context.Context, string, string, time.Duration) error
	CompleteLLMOperation(context.Context, string, string, string) error
	MarkLLMOperationUnknown(context.Context, string, string) error
}

type LLMOperationManagement interface {
	ListLLMOperations(context.Context, string) ([]domain.LLMOperation, error)
	RetryLLMOperation(context.Context, string, string) error
}

// Change PromptVersion or Parameters whenever the effective request changes.
type LLMIdentity struct{ Provider, Endpoint, Model, PromptVersion, Parameters string }

type recordedLLM struct {
	store    LLMOperationStore
	client   LLMClient
	identity LLMIdentity
	timeout  time.Duration
}

func WithLLMOperations(store LLMOperationStore, client LLMClient, identity LLMIdentity, timeout time.Duration) LLMClient {
	identity.Provider = strings.ToLower(strings.TrimSpace(identity.Provider))
	identity.Endpoint = strings.TrimRight(strings.TrimSpace(identity.Endpoint), "/")
	identity.Model = strings.TrimSpace(identity.Model)
	return &recordedLLM{store: store, client: client, identity: identity, timeout: timeout}
}

func (c *recordedLLM) Summarize(ctx context.Context, text string) (string, error) {
	return c.run(ctx, "summary", []string{text}, func(callCtx context.Context) (string, error) { return c.client.Summarize(callCtx, text) })
}
func (c *recordedLLM) Answer(ctx context.Context, materials, question string) (string, error) {
	return c.run(ctx, "answer", []string{materials, question}, func(callCtx context.Context) (string, error) { return c.client.Answer(callCtx, materials, question) })
}

func llmOperationID(scope domain.LLMScope, kind string, identity LLMIdentity, inputs []string) string {
	// Canonical field boundaries prevent concatenation collisions; secrets are excluded.
	data, _ := json.Marshal(struct {
		Scope    domain.LLMScope
		Kind     string
		Identity LLMIdentity
		Inputs   []string
	}{scope, kind, identity, inputs})
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

func (c *recordedLLM) run(parent context.Context, kind string, inputs []string, call func(context.Context) (string, error)) (string, error) {
	scope := domain.LLMRequestScope(parent)
	if scope.UserID == "" || kind == "summary" && scope.MeetingID == "" {
		return "", fmt.Errorf("LLM operation requires an authenticated user and meeting scope for summaries")
	}
	if scope.Stage == "" {
		scope.Stage = kind
	}
	op := domain.LLMOperation{ID: llmOperationID(scope, kind, c.identity, inputs), UserID: scope.UserID, MeetingID: scope.MeetingID, Kind: kind, Stage: scope.Stage}
	ctx, cancel := context.WithTimeout(parent, c.timeout)
	defer cancel()
	lease := max(30*time.Second, c.timeout+10*time.Second)
	for {
		current, acquired, err := c.store.AcquireLLMOperation(ctx, op, lease)
		if err != nil {
			return "", fmt.Errorf("acquiring LLM operation %s: %w", op.ID, err)
		}
		if acquired {
			return c.execute(ctx, current, lease, call)
		}
		switch current.State {
		case "succeeded":
			return current.Result, nil
		case "unknown":
			return "", fmt.Errorf("%w: %s", ErrLLMOperationUnknown, op.ID)
		case "in_progress":
			if !sleep(ctx, 100*time.Millisecond) {
				return "", fmt.Errorf("%w: %s", ErrLLMOperationBusy, op.ID)
			}
		default:
			return "", fmt.Errorf("unexpected LLM operation state %q", current.State)
		}
	}
}

func (c *recordedLLM) execute(ctx context.Context, op domain.LLMOperation, lease time.Duration, call func(context.Context) (string, error)) (string, error) {
	active, cancel := context.WithCancel(domain.WithLLMRequest(ctx, op.ID))
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(min(5*time.Second, lease/3))
		defer ticker.Stop()
		for {
			select {
			case <-active.Done():
				return
			case <-ticker.C:
				if err := c.store.HeartbeatLLMOperation(active, op.ID, op.ExecutionID, lease); err != nil {
					cancel()
					return
				}
			}
		}
	}()
	result, callErr := call(active)
	cancel()
	<-done
	// Persist a received result even during shutdown; the next worker can reuse it.
	persist, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer stop()
	if callErr == nil && result != "" {
		if err := c.store.CompleteLLMOperation(persist, op.ID, op.ExecutionID, result); err == nil {
			return result, nil
		} else {
			callErr = fmt.Errorf("saving received LLM answer: %w", err)
		}
	}
	if err := c.store.MarkLLMOperationUnknown(persist, op.ID, op.ExecutionID); err != nil {
		return "", fmt.Errorf("%w: %s (persisting state failed: %v)", ErrLLMOperationUnknown, op.ID, err)
	}
	if callErr != nil {
		return "", fmt.Errorf("%w: %s (%v)", ErrLLMOperationUnknown, op.ID, callErr)
	}
	return "", fmt.Errorf("%w: %s (empty answer)", ErrLLMOperationUnknown, op.ID)
}
