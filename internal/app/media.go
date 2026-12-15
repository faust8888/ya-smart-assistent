package app

import (
	"context"
	"fmt"
	"path/filepath"
	"smart-assistent/internal/domain"
	"strings"
	"time"
)

type AudioPreparer interface {
	Duration(context.Context, string) (int64, error)
	Extract(context.Context, string, int64, int64) (string, func(), error)
}
type ChunkStore interface {
	PlanChunks(context.Context, string, int64, int64) ([]domain.AudioChunk, error)
	SaveChunk(context.Context, string, domain.AudioChunk) error
	Heartbeat(context.Context, string) error
}

func (w *Worker) UseMedia(audio AudioPreparer, store ChunkStore, step time.Duration) {
	w.audio = audio
	w.chunks = store
	w.step = step
}

func (w *Worker) transcribe(ctx context.Context, task domain.ProcessingTask) (string, []domain.AudioChunk, error) {
	if w.audio == nil || strings.EqualFold(filepath.Ext(task.SourcePath), ".txt") {
		text, err := w.speech.Transcribe(ctx, task.SourcePath)
		return text, nil, err
	}
	duration, err := w.audio.Duration(ctx, task.SourcePath)
	if err != nil {
		return "", nil, err
	}
	if (duration-1)/w.step.Milliseconds() >= 10000 {
		return "", nil, fmt.Errorf("recording exceeds 10000 fragments")
	}
	parts, err := w.chunks.PlanChunks(ctx, task.MeetingID, duration, w.step.Milliseconds())
	if err != nil {
		return "", nil, err
	}
	var text strings.Builder
	for i := range parts {
		p := &parts[i]
		if p.Transcript == "" {
			path, cleanup, err := w.audio.Extract(ctx, task.SourcePath, p.StartMS, p.EndMS)
			if err != nil {
				return "", nil, fmt.Errorf("prepare fragment %d: %w", i+1, err)
			}
			p.Transcript, err = w.speech.Transcribe(ctx, path)
			cleanup()
			if err != nil {
				return "", nil, fmt.Errorf("transcribe fragment %d: %w", i+1, err)
			}
			if err = w.chunks.SaveChunk(ctx, task.MeetingID, *p); err != nil {
				return "", nil, err
			}
		}
		if len(parts) > 1 {
			fmt.Fprintf(&text, "[%s] ", time.Duration(p.StartMS)*time.Millisecond)
		}
		text.WriteString(p.Transcript)
		text.WriteByte('\n')
	}
	return strings.TrimSpace(text.String()), parts, nil
}

func (w *Worker) summarize(ctx context.Context, id, transcript string, parts []domain.AudioChunk) (string, error) {
	if len(parts) < 2 {
		return w.summarizeOperation(ctx, "summary", transcript)
	}
	summaries := make([]string, 0, len(parts))
	for _, p := range parts {
		if p.Summary == "" {
			var err error
			p.Summary, err = w.summarizeOperation(ctx, fmt.Sprintf("summary/chunk/%d", p.Position), p.Transcript)
			if err != nil {
				return "", fmt.Errorf("summarize fragment %d: %w", p.Position+1, err)
			}
			if err = w.chunks.SaveChunk(ctx, id, p); err != nil {
				return "", err
			}
		}
		summaries = append(summaries, p.Summary)
	}
	// Bound each synthesis request. Refuse non-shrinking output from the model.
	const budget = 32000
	level := 0
	for {
		joined := strings.Join(summaries, "\n")
		if len(joined) <= budget {
			return w.summarizeOperation(ctx, "summary/final", joined)
		}
		var next []string
		for len(summaries) > 0 {
			n, size := 0, 0
			for n < len(summaries) && size+len(summaries[n])+1 <= budget {
				size += len(summaries[n]) + 1
				n++
			}
			if n == 0 {
				return "", fmt.Errorf("fragment summary exceeds synthesis budget")
			}
			result, err := w.summarizeOperation(ctx, fmt.Sprintf("summary/reduce/%d/%d", level, len(next)), strings.Join(summaries[:n], "\n"))
			if err != nil {
				return "", err
			}
			next = append(next, result)
			summaries = summaries[n:]
		}
		if len(strings.Join(next, "\n")) >= len(joined) {
			return "", fmt.Errorf("model did not shorten intermediate summaries")
		}
		summaries = next
		level++
	}
}

func (w *Worker) summarizeOperation(ctx context.Context, stage, text string) (string, error) {
	scope := domain.LLMRequestScope(ctx)
	scope.Stage = stage
	return w.llm.Summarize(domain.WithLLMScope(ctx, scope), text)
}

func (w *Worker) maintainAttempt(ctx context.Context, task domain.ProcessingTask) (context.Context, func()) {
	ctx = domain.WithAttempt(ctx, task.Attempt)
	if w.chunks == nil || task.Attempt == 0 {
		return ctx, func() {}
	}
	active, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		timer := time.NewTicker(min(30*time.Second, w.taskRecoveryAfter/3))
		defer timer.Stop()
		for {
			select {
			case <-active.Done():
				return
			case <-timer.C:
				if err := w.chunks.Heartbeat(active, task.MeetingID); err != nil {
					cancel()
					return
				}
			}
		}
	}()
	return active, func() { cancel(); <-done }
}
