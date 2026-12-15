package domain

import (
	"context"
	"time"
)

type LLMScope struct{ UserID, MeetingID, Stage string }
type llmScopeKey struct{}
type llmRequestKey struct{}

func WithLLMScope(ctx context.Context, scope LLMScope) context.Context {
	return context.WithValue(ctx, llmScopeKey{}, scope)
}
func LLMRequestScope(ctx context.Context) LLMScope {
	scope, _ := ctx.Value(llmScopeKey{}).(LLMScope)
	return scope
}
func WithLLMRequest(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, llmRequestKey{}, id)
}
func LLMRequestID(ctx context.Context) string {
	id, _ := ctx.Value(llmRequestKey{}).(string)
	return id
}

type LLMOperation struct {
	ID, UserID, MeetingID, Kind, Stage string
	State, ExecutionID, Result         string
	Executions                         int
	UpdatedAt                          time.Time
}
