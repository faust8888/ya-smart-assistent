package mock

import (
	"context"
	"fmt"
	"strings"

	"smart-assistent/internal/textutil"
)

type LLM struct{}

func NewLLM() *LLM {
	return &LLM{}
}

func (*LLM) Summarize(ctx context.Context, transcript string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	transcript = strings.TrimSpace(transcript)
	if transcript == "" {
		return "", fmt.Errorf("cannot summarize an empty transcript")
	}

	if end := strings.IndexAny(transcript, ".!?\n"); end >= 0 {
		transcript = transcript[:end+1]
	}
	transcript = textutil.Truncate(transcript, 280)
	return "Тестовая выжимка: " + transcript, nil
}

func (*LLM) Answer(ctx context.Context, contextText, question string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	question = strings.TrimSpace(question)
	if question == "" {
		return "", fmt.Errorf("question is empty")
	}
	contextText = strings.TrimSpace(contextText)
	contextText = textutil.Truncate(contextText, 500)
	return fmt.Sprintf("Тестовый ответ на вопрос «%s». Использованный контекст: %s", question, contextText), nil
}
