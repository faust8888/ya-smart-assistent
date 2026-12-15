package app

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"smart-assistent/internal/domain"
)

type workerRepository struct {
	repositoryFake
	mu          sync.Mutex
	pending     []domain.ProcessingTask
	statuses    map[string]domain.ProcessingStatus
	transcripts map[string]string
	summaries   map[string]string
	completed   chan string
	requeued    chan string
}

func newWorkerRepository(count int) *workerRepository {
	r := &workerRepository{statuses: make(map[string]domain.ProcessingStatus), transcripts: make(map[string]string), summaries: make(map[string]string), completed: make(chan string, count), requeued: make(chan string, count)}
	for i := 0; i < count; i++ {
		id := fmt.Sprintf("meeting-%d", i)
		r.pending = append(r.pending, domain.ProcessingTask{ID: id, MeetingID: id})
		r.statuses[id] = domain.StatusCreated
	}
	return r
}
func (r *workerRepository) ClaimNextTask(ctx context.Context) (domain.ProcessingTask, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return domain.ProcessingTask{}, false, err
	}
	if len(r.pending) == 0 {
		return domain.ProcessingTask{}, false, nil
	}
	task := r.pending[0]
	r.pending = r.pending[1:]
	r.statuses[task.MeetingID] = domain.StatusProcessing
	return task, true, nil
}
func (r *workerRepository) SaveTranscript(_ context.Context, id, text string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.statuses[id] = domain.StatusTranscribed
	r.transcripts[id] = text
	return nil
}
func (r *workerRepository) SaveSummary(_ context.Context, id, text string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.statuses[id] = domain.StatusSummarized
	r.summaries[id] = text
	return nil
}
func (r *workerRepository) CompleteTask(_ context.Context, id string) error {
	r.mu.Lock()
	r.statuses[id] = domain.StatusCompleted
	r.mu.Unlock()
	r.completed <- id
	return nil
}
func (r *workerRepository) RequeueTask(ctx context.Context, id, _ string) (domain.ProcessingStatus, bool, error) {
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	r.mu.Lock()
	previous := r.statuses[id]
	r.statuses[id] = domain.StatusCreated
	r.mu.Unlock()
	r.requeued <- id
	return previous, true, nil
}
func (r *workerRepository) FailTask(_ context.Context, id, _ string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.statuses[id] = domain.StatusFailed
	return nil
}

type speechFunc func(context.Context, string) (string, error)

func (f speechFunc) Transcribe(ctx context.Context, path string) (string, error) { return f(ctx, path) }

type summaryFunc func(context.Context, string) (string, error)

func (f summaryFunc) Summarize(ctx context.Context, text string) (string, error) { return f(ctx, text) }
func (f summaryFunc) Answer(context.Context, string, string) (string, error)     { return "answer", nil }

func startTestWorker(t *testing.T, r *workerRepository, speech SpeechClient, llm LLMClient, concurrency int) (context.CancelFunc, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	w := NewWorker(r, &fileStorageFake{}, speech, llm, slog.New(slog.NewJSONHandler(io.Discard, nil)), time.Millisecond, time.Hour)
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx, concurrency) }()
	return cancel, done
}
func awaitWorkerEvent(t *testing.T, ch <-chan string) string {
	t.Helper()
	select {
	case id := <-ch:
		return id
	case <-time.After(2 * time.Second):
		t.Fatal("worker event timed out")
		return ""
	}
}
func awaitWorkerStop(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not stop")
	}
}
func TestWorkerLimitsParallelismAndCompletesQueuedTasks(t *testing.T) {
	r := newWorkerRepository(5)
	entered := make(chan string, 5)
	release := make(chan struct{})
	var mu sync.Mutex
	active, maximum := 0, 0
	speech := speechFunc(func(ctx context.Context, _ string) (string, error) {
		mu.Lock()
		active++
		maximum = max(maximum, active)
		mu.Unlock()
		defer func() { mu.Lock(); active--; mu.Unlock() }()
		entered <- "started"
		select {
		case <-release:
			return "transcript", nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	})
	cancel, done := startTestWorker(t, r, speech, &llmFake{}, 2)
	awaitWorkerEvent(t, entered)
	awaitWorkerEvent(t, entered)
	select {
	case <-entered:
		t.Fatal("more than two tasks started before a slot was released")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	for i := 0; i < 5; i++ {
		awaitWorkerEvent(t, r.completed)
	}
	cancel()
	awaitWorkerStop(t, done)
	if maximum != 2 {
		t.Fatalf("maximum concurrency=%d, want 2", maximum)
	}
	for id, status := range r.statuses {
		if status != domain.StatusCompleted {
			t.Fatalf("%s: %s", id, status)
		}
	}
}
func TestWorkerShutdownRequeuesTaskDuringExternalCall(t *testing.T) {
	for _, stage := range []string{"speech", "summary"} {
		t.Run(stage, func(t *testing.T) {
			r := newWorkerRepository(1)
			entered := make(chan string, 1)
			block := func(ctx context.Context, _ string) (string, error) {
				entered <- "started"
				<-ctx.Done()
				return "", ctx.Err()
			}
			speech := speechFunc(func(context.Context, string) (string, error) { return "transcript", nil })
			llm := summaryFunc(func(context.Context, string) (string, error) { return "summary", nil })
			if stage == "speech" {
				speech = speechFunc(block)
			} else {
				llm = summaryFunc(block)
			}
			cancel, done := startTestWorker(t, r, speech, llm, 1)
			awaitWorkerEvent(t, entered)
			cancel()
			id := awaitWorkerEvent(t, r.requeued)
			awaitWorkerStop(t, done)
			if r.statuses[id] != domain.StatusCreated {
				t.Fatalf("status=%s, want created", r.statuses[id])
			}
			select {
			case <-r.completed:
				t.Fatal("interrupted task completed")
			default:
			}
		})
	}
}

func TestWorkerReusesDurableCheckpoints(t *testing.T) {
	for _, tc := range []struct {
		name      string
		summary   string
		chunks    []domain.AudioChunk
		wantInput string
		wantCalls int
	}{
		{name: "saved transcript", wantInput: "saved transcript", wantCalls: 1},
		{name: "saved final summary", summary: "saved summary"},
		{name: "saved chunk summaries", chunks: []domain.AudioChunk{
			{Position: 0, Transcript: "part one", Summary: "summary one"},
			{Position: 1, Transcript: "part two", Summary: "summary two"},
		}, wantInput: "summary one\nsummary two", wantCalls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newWorkerRepository(1)
			task := r.pending[0]
			task.Transcript, task.Summary, task.Chunks = "saved transcript", tc.summary, tc.chunks
			speechCalls, llmCalls := 0, 0
			speech := speechFunc(func(context.Context, string) (string, error) {
				speechCalls++
				return "unexpected transcript", nil
			})
			llm := summaryFunc(func(_ context.Context, text string) (string, error) {
				llmCalls++
				if text != tc.wantInput {
					t.Errorf("LLM input = %q, want %q", text, tc.wantInput)
				}
				return "new summary", nil
			})
			w := NewWorker(r, nil, speech, llm, slog.New(slog.NewTextHandler(io.Discard, nil)), time.Millisecond, time.Hour)
			w.process(context.Background(), 1, task)
			if speechCalls != 0 || llmCalls != tc.wantCalls {
				t.Fatalf("calls: speech=%d, LLM=%d; want 0 and %d", speechCalls, llmCalls, tc.wantCalls)
			}
			wantSummary := tc.summary
			if wantSummary == "" {
				wantSummary = "new summary"
			}
			if r.statuses[task.MeetingID] != domain.StatusCompleted || r.transcripts[task.MeetingID] != task.Transcript || r.summaries[task.MeetingID] != wantSummary {
				t.Fatalf("unexpected result: status=%s, transcript=%q, summary=%q", r.statuses[task.MeetingID], r.transcripts[task.MeetingID], r.summaries[task.MeetingID])
			}
		})
	}
}
