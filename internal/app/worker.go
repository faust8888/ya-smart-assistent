package app

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"smart-assistent/internal/domain"
)

type TranscriptIndex interface {
	IndexMeeting(context.Context, string, string) error
}

func (w *Worker) UseTranscriptIndex(index TranscriptIndex) { w.index = index }

type Worker struct {
	remoteFiles       *remoteFileCleanup
	audio             AudioPreparer
	chunks            ChunkStore
	step              time.Duration
	index             TranscriptIndex
	files             FileStorage
	repository        Repository
	speech            SpeechClient
	llm               LLMClient
	logger            *slog.Logger
	interval          time.Duration
	taskRecoveryAfter time.Duration
}

func NewWorker(repository Repository, files FileStorage, speech SpeechClient, llm LLMClient, logger *slog.Logger, interval, taskRecoveryAfter time.Duration) *Worker {
	return &Worker{
		files:             files,
		repository:        repository,
		speech:            speech,
		llm:               llm,
		logger:            logger,
		interval:          interval,
		taskRecoveryAfter: taskRecoveryAfter,
	}
}

func (w *Worker) Run(ctx context.Context, concurrency int) error {
	if concurrency < 1 {
		return fmt.Errorf("worker concurrency must be positive")
	}
	if w.taskRecoveryAfter <= 0 {
		return fmt.Errorf("task recovery age must be positive")
	}
	if ctx.Err() != nil {
		return nil
	}
	if err := w.recoverStaleTasks(ctx); err != nil {
		return err
	}

	var workers sync.WaitGroup
	workers.Add(concurrency + 1)
	if w.remoteFiles != nil {
		workers.Add(1)
		go func() {
			defer workers.Done()
			w.cleanRemoteFilesLoop(ctx)
		}()
	}
	for index := 0; index < concurrency; index++ {
		go func(workerID int) {
			defer workers.Done()
			w.runWorker(ctx, workerID)
		}(index + 1)
	}
	go func() {
		defer workers.Done()
		w.recoverStaleTasksLoop(ctx)
	}()
	<-ctx.Done()
	workers.Wait()
	return nil
}

func (w *Worker) recoverStaleTasksLoop(ctx context.Context) {
	w.cleanFiles(ctx)
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.cleanFiles(ctx)
			if err := w.recoverStaleTasks(ctx); err != nil && ctx.Err() == nil {
				w.logger.Error("recovering stale processing tasks failed", "error", err)
			}
		}
	}
}

func (w *Worker) recoverStaleTasks(ctx context.Context) error {
	count, err := w.repository.RecoverStaleTasks(ctx, time.Now().Add(-w.taskRecoveryAfter))
	if err != nil {
		return fmt.Errorf("recovering processing tasks: %w", err)
	}
	if count > 0 {
		w.logger.Warn("processing status changed",
			"to_status", domain.StatusCreated,
			"reason", "stale task recovery",
			"count", count,
		)
	}
	return nil
}

func (w *Worker) runWorker(ctx context.Context, workerID int) {
	for {
		if ctx.Err() != nil {
			return
		}

		task, found, err := w.repository.ClaimNextTask(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			w.logger.Error("claiming processing task failed", "worker_id", workerID, "error", err)
			if !sleep(ctx, time.Second) {
				return
			}
			continue
		}
		if !found {
			if !sleep(ctx, w.interval) {
				return
			}
			continue
		}

		w.process(ctx, workerID, task)
	}
}

func (w *Worker) process(ctx context.Context, workerID int, task domain.ProcessingTask) {
	parent := ctx
	ctx, stop := w.maintainAttempt(ctx, task)
	defer stop()
	ctx = domain.WithLLMScope(ctx, domain.LLMScope{UserID: task.UserID, MeetingID: task.MeetingID})
	logger := w.logger.With("trace_id", task.ID, "worker_id", workerID, "meeting_id", task.MeetingID)
	logger.Info("processing meeting started")
	w.logStatusChange(logger, domain.StatusCreated, domain.StatusProcessing)
	transcript, parts := task.Transcript, task.Chunks
	if transcript == "" {
		logger.Info("speech client request started")
		speechStartedAt := time.Now()
		var err error
		transcript, parts, err = w.transcribe(ctx, task)
		if err != nil {
			if ctx.Err() != nil {
				logger.Info("speech client request canceled", "duration_ms", time.Since(speechStartedAt).Milliseconds())
			} else {
				logger.Error("speech client request failed", "duration_ms", time.Since(speechStartedAt).Milliseconds(), "error", err)
			}
			w.handleProcessingError(ctx, logger, task.MeetingID, domain.StatusProcessing, fmt.Errorf("transcribing meeting: %w", err))
			return
		}
		logger.Info("speech client request completed", "duration_ms", time.Since(speechStartedAt).Milliseconds())
	} else {
		logger.Info("saved transcript reused")
	}
	if err := w.repository.SaveTranscript(ctx, task.MeetingID, transcript); err != nil {
		w.handleProcessingError(ctx, logger, task.MeetingID, domain.StatusProcessing, fmt.Errorf("saving transcript: %w", err))
		return
	}
	w.logStatusChange(logger, domain.StatusProcessing, domain.StatusTranscribed)
	summary := task.Summary
	if summary == "" {
		logger.Info("LLM summary request started")
		llmStartedAt := time.Now()
		var err error
		summary, err = w.summarize(ctx, task.MeetingID, transcript, parts)
		if err != nil {
			if ctx.Err() != nil {
				logger.Info("LLM summary request canceled", "duration_ms", time.Since(llmStartedAt).Milliseconds())
			} else {
				logger.Error("LLM summary request failed", "duration_ms", time.Since(llmStartedAt).Milliseconds(), "error", err)
			}
			w.handleProcessingError(ctx, logger, task.MeetingID, domain.StatusTranscribed, fmt.Errorf("summarizing meeting: %w", err))
			return
		}
		logger.Info("LLM summary request completed", "duration_ms", time.Since(llmStartedAt).Milliseconds())
	} else {
		logger.Info("saved summary reused")
	}
	if err := w.repository.SaveSummary(ctx, task.MeetingID, summary); err != nil {
		w.handleProcessingError(ctx, logger, task.MeetingID, domain.StatusTranscribed, fmt.Errorf("saving summary: %w", err))
		return
	}
	w.logStatusChange(logger, domain.StatusTranscribed, domain.StatusSummarized)
	if err := w.repository.CompleteTask(ctx, task.MeetingID); err != nil {
		w.handleProcessingError(ctx, logger, task.MeetingID, domain.StatusSummarized, fmt.Errorf("completing processing task: %w", err))
		return
	}
	w.logStatusChange(logger, domain.StatusSummarized, domain.StatusCompleted)
	stop()
	if w.index != nil && parent.Err() == nil {
		if err := w.index.IndexMeeting(parent, task.MeetingID, transcript); err != nil {
			logger.Error("indexing transcript failed; search will retry", "error", err)
		}
	}
}

func (w *Worker) handleProcessingError(ctx context.Context, logger *slog.Logger, meetingID string, currentStatus domain.ProcessingStatus, cause error) {
	if ctx.Err() == nil {
		w.fail(ctx, logger, meetingID, currentStatus, cause)
		return
	}

	requeueContext, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	fromStatus, requeued, err := w.repository.RequeueTask(requeueContext, meetingID, "worker shutdown")
	if err != nil {
		logger.Error("requeueing canceled processing task failed", "error", err)
		return
	}
	if requeued {
		w.logStatusChange(logger, fromStatus, domain.StatusCreated)
		logger.Info("processing task requeued after worker shutdown")
	}
}

func (w *Worker) fail(parent context.Context, logger *slog.Logger, meetingID string, currentStatus domain.ProcessingStatus, cause error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), 3*time.Second)
	defer cancel()
	if err := w.repository.FailTask(ctx, meetingID, cause.Error()); err != nil {
		logger.Error("saving failed processing status", "error", err)
	} else {
		w.logStatusChange(logger, currentStatus, domain.StatusFailed)
	}
	logger.Error("meeting processing failed", "error", cause)
}

func (w *Worker) logStatusChange(logger *slog.Logger, from, to domain.ProcessingStatus) {
	logger.Info("processing status changed", "from_status", from, "to_status", to)
}

func sleep(ctx context.Context, duration time.Duration) bool {
	timer := time.NewTimer(duration)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (w *Worker) cleanFiles(ctx context.Context) {
	jobs, err := w.repository.PendingFileDeletions(ctx)
	if err != nil {
		if ctx.Err() == nil {
			w.logger.Error("loading pending file deletions", "error", err)
		}
		return
	}
	for _, job := range jobs {
		if ctx.Err() != nil {
			return
		}
		if err := removeQueuedFile(ctx, w.repository, w.files, job); err != nil && ctx.Err() == nil {
			w.logger.Error("file cleanup pending", "meeting_id", job.MeetingID, "error", err)
		}
	}
}
