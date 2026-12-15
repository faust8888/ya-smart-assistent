package postgres

import (
	"context"
	"fmt"
	"github.com/jackc/pgx/v5"
	"smart-assistent/internal/domain"
)

func guardAttempt(ctx context.Context, tx pgx.Tx, id string) error {
	attempt := domain.Attempt(ctx)
	if attempt <= 0 {
		return fmt.Errorf("processing attempt is required")
	}
	var ok bool
	if err := tx.QueryRow(ctx, `SELECT true FROM processing_tasks WHERE meeting_id=$1 AND attempt=$2 AND status IN ('processing','transcribed','summarized') FOR UPDATE`, id, attempt).Scan(&ok); err != nil {
		return fmt.Errorf("checking processing attempt %d: %w", attempt, err)
	}
	return nil
}
func (s *Store) Heartbeat(ctx context.Context, id string) error {
	res, err := s.pool.Exec(ctx, `UPDATE processing_tasks SET heartbeat_at=now() WHERE meeting_id=$1 AND attempt=$2 AND status IN ('processing','transcribed','summarized')`, id, domain.Attempt(ctx))
	if err == nil && res.RowsAffected() == 0 {
		return fmt.Errorf("processing attempt expired")
	}
	return err
}
func (s *Store) PlanChunks(ctx context.Context, id string, duration, step int64) ([]domain.AudioChunk, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer rollbackTransaction(ctx, tx)
	if err := guardAttempt(ctx, tx, id); err != nil {
		return nil, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO meeting_chunks(meeting_id,position,start_ms,end_ms) SELECT $1,(i/$3)::int,i,least(i+$3,$2) FROM generate_series(0::bigint,$2::bigint-1,$3::bigint) i WHERE NOT EXISTS (SELECT 1 FROM meeting_chunks WHERE meeting_id=$1)`, id, duration, step)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT position,start_ms,end_ms,transcript,summary FROM meeting_chunks WHERE meeting_id=$1 ORDER BY position`, id)
	if err != nil {
		return nil, err
	}
	parts, err := pgx.CollectRows(rows, pgx.RowToStructByPos[domain.AudioChunk])
	if err != nil {
		return nil, err
	}
	return parts, tx.Commit(ctx)
}
func (s *Store) SaveChunk(ctx context.Context, id string, part domain.AudioChunk) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer rollbackTransaction(ctx, tx)
	if err := guardAttempt(ctx, tx, id); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE meeting_chunks SET transcript=$3,summary=$4 WHERE meeting_id=$1 AND position=$2`, id, part.Position, part.Transcript, part.Summary)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}
