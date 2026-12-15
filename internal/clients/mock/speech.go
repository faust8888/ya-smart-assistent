package mock

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type Speech struct {
	preparedTranscript string
}

func NewSpeech() *Speech {
	return &Speech{preparedTranscript: "Тестовая встреча. Обсудили план проекта, сроки выполнения задач и распределение ответственности между участниками."}
}

func (s *Speech) Transcribe(ctx context.Context, sourcePath string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}

	if strings.EqualFold(filepath.Ext(sourcePath), ".txt") {
		file, err := os.Open(sourcePath)
		if err != nil {
			return "", fmt.Errorf("opening test transcript: %w", err)
		}
		defer file.Close()

		content, err := io.ReadAll(file)
		if err != nil {
			return "", fmt.Errorf("reading test transcript: %w", err)
		}
		transcript := strings.TrimSpace(string(content))
		if transcript == "" {
			return "", fmt.Errorf("test transcript is empty")
		}
		return transcript, nil
	}

	return s.preparedTranscript, nil
}
