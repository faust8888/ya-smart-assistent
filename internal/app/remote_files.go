package app

import (
	"context"
	"time"
)

type RemoteFileDeletionStore interface {
	QueueRemoteFileDeletion(context.Context, string, string, time.Time) error
	PendingRemoteFileDeletions(context.Context, string) ([]string, error)
	FinishRemoteFileDeletion(context.Context, string, string) error
}

type RemoteFileDeleter interface {
	DeleteFile(context.Context, string) error
}

type remoteFileCleanup struct {
	provider string
	store    RemoteFileDeletionStore
	client   RemoteFileDeleter
}

func (w *Worker) UseRemoteFileCleanup(provider string, store RemoteFileDeletionStore, client RemoteFileDeleter) {
	w.remoteFiles = &remoteFileCleanup{provider: provider, store: store, client: client}
}

func (w *Worker) cleanRemoteFilesLoop(ctx context.Context) {
	w.cleanRemoteFiles(ctx)
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.cleanRemoteFiles(ctx)
		}
	}
}

func (w *Worker) cleanRemoteFiles(ctx context.Context) {
	cleanup := w.remoteFiles
	files, err := cleanup.store.PendingRemoteFileDeletions(ctx, cleanup.provider)
	if err != nil {
		if ctx.Err() == nil {
			w.logger.Error("loading remote file cleanup jobs failed", "provider", cleanup.provider, "error", err)
		}
		return
	}
	for _, fileID := range files {
		if ctx.Err() != nil {
			return
		}
		callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := cleanup.client.DeleteFile(callCtx, fileID)
		cancel()
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			w.logger.Error("remote file cleanup pending", "provider", cleanup.provider, "file_id", fileID, "error", err)
			if err := cleanup.store.QueueRemoteFileDeletion(ctx, cleanup.provider, fileID, time.Now().Add(30*time.Second)); err != nil {
				w.logger.Error("postponing remote file cleanup failed", "error", err)
			}
			continue
		}
		if err := cleanup.store.FinishRemoteFileDeletion(ctx, cleanup.provider, fileID); err != nil {
			w.logger.Error("finishing remote file cleanup failed", "provider", cleanup.provider, "file_id", fileID, "error", err)
		}
	}
}
