package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Remote cleanup has no meeting foreign key: deleting a meeting must not lose it.
func (s *Store) QueueRemoteFileDeletion(ctx context.Context, provider, fileID string, notBefore time.Time) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO remote_file_deletions(provider,file_id,not_before) VALUES($1,$2,$3)
		ON CONFLICT(provider,file_id) DO UPDATE SET not_before=EXCLUDED.not_before`, provider, fileID, notBefore)
	if err != nil {
		return fmt.Errorf("queueing remote file deletion: %w", err)
	}
	return nil
}

func (s *Store) PendingRemoteFileDeletions(ctx context.Context, provider string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT file_id FROM remote_file_deletions WHERE provider=$1 AND not_before<=now() ORDER BY not_before,file_id LIMIT 100`, provider)
	if err != nil {
		return nil, fmt.Errorf("listing remote file deletions: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (s *Store) FinishRemoteFileDeletion(ctx context.Context, provider, fileID string) error {
	if _, err := s.pool.Exec(ctx, `DELETE FROM remote_file_deletions WHERE provider=$1 AND file_id=$2`, provider, fileID); err != nil {
		return fmt.Errorf("finishing remote file deletion: %w", err)
	}
	return nil
}
