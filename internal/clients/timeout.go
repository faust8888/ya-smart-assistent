package clients

import (
	"context"
	"time"

	"smart-assistent/internal/app"
)

type timeoutSpeechClient struct {
	client  app.SpeechClient
	timeout time.Duration
}

type timeoutLLMClient struct {
	client  app.LLMClient
	timeout time.Duration
}

// WithSpeechTimeout bounds each speech request while preserving caller cancellation.
func WithSpeechTimeout(client app.SpeechClient, timeout time.Duration) app.SpeechClient {
	return timeoutSpeechClient{client: client, timeout: timeout}
}

func (c timeoutSpeechClient) Transcribe(ctx context.Context, sourcePath string) (string, error) {
	requestContext, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	return c.client.Transcribe(requestContext, sourcePath)
}

// WithLLMTimeout bounds each LLM request while preserving caller cancellation.
func WithLLMTimeout(client app.LLMClient, timeout time.Duration) app.LLMClient {
	return timeoutLLMClient{client: client, timeout: timeout}
}

func (c timeoutLLMClient) Summarize(ctx context.Context, transcript string) (string, error) {
	requestContext, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	return c.client.Summarize(requestContext, transcript)
}

func (c timeoutLLMClient) Answer(ctx context.Context, contextText, question string) (string, error) {
	requestContext, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	return c.client.Answer(requestContext, contextText, question)
}
