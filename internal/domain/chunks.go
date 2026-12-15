package domain

import "context"

type AudioChunk struct {
	Position            int
	StartMS, EndMS      int64
	Transcript, Summary string
}
type attemptKey struct{}

func WithAttempt(ctx context.Context, attempt int64) context.Context {
	return context.WithValue(ctx, attemptKey{}, attempt)
}
func Attempt(ctx context.Context) int64 { v, _ := ctx.Value(attemptKey{}).(int64); return v }
