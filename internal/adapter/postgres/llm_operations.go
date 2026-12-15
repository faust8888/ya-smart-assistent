package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"smart-assistent/internal/app"
	"smart-assistent/internal/domain"
)

func (s *Store) AcquireLLMOperation(ctx context.Context, requested domain.LLMOperation, lease time.Duration) (domain.LLMOperation, bool, error) {
	if requested.Kind == "summary" && domain.Attempt(ctx) <= 0 {
		return domain.LLMOperation{}, false, fmt.Errorf("summary operation requires a processing attempt")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return domain.LLMOperation{}, false, err
	}
	defer rollbackTransaction(ctx, tx)
	var meeting any
	if requested.MeetingID != "" {
		meeting = requested.MeetingID
		if domain.Attempt(ctx) > 0 {
			if err := guardAttempt(ctx, tx, requested.MeetingID); err != nil {
				return domain.LLMOperation{}, false, err
			}
		}
		var allowed bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM meetings m WHERE m.id=$1 AND (m.user_id=$2 OR ($3='answer' AND EXISTS(SELECT 1 FROM meeting_shares ms WHERE ms.meeting_id=m.id AND ms.shared_with_user_id=$2))))`, meeting, requested.UserID, requested.Kind).Scan(&allowed); err != nil {
			return domain.LLMOperation{}, false, err
		}
		if !allowed {
			return domain.LLMOperation{}, false, app.ErrNotFound
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO llm_operations(id,user_id,meeting_id,kind,stage) VALUES($1,$2,$3,$4,$5) ON CONFLICT(id) DO NOTHING`, requested.ID, requested.UserID, meeting, requested.Kind, requested.Stage); err != nil {
		return domain.LLMOperation{}, false, err
	}
	var op domain.LLMOperation
	var expired bool
	err = tx.QueryRow(ctx, `SELECT id,user_id::text,COALESCE(meeting_id::text,''),kind,stage,state,COALESCE(execution_id::text,''),result,executions,updated_at,COALESCE(lease_until<=now(),false) FROM llm_operations WHERE id=$1 AND user_id=$2 FOR UPDATE`, requested.ID, requested.UserID).Scan(&op.ID, &op.UserID, &op.MeetingID, &op.Kind, &op.Stage, &op.State, &op.ExecutionID, &op.Result, &op.Executions, &op.UpdatedAt, &expired)
	if err != nil {
		return domain.LLMOperation{}, false, err
	}
	if op.MeetingID != requested.MeetingID || op.Kind != requested.Kind || op.Stage != requested.Stage {
		return domain.LLMOperation{}, false, fmt.Errorf("LLM operation scope mismatch")
	}
	if op.State == "in_progress" && expired {
		if _, err := tx.Exec(ctx, `UPDATE llm_operations SET state='unknown',updated_at=now() WHERE id=$1`, op.ID); err != nil {
			return domain.LLMOperation{}, false, err
		}
		op.State = "unknown"
	}
	acquired := op.State == "pending"
	if acquired {
		token, err := newID()
		if err != nil {
			return domain.LLMOperation{}, false, err
		}
		if _, err := tx.Exec(ctx, `UPDATE llm_operations SET state='in_progress',execution_id=$2,executions=executions+1,lease_until=now()+$3::bigint*interval '1 millisecond',updated_at=now() WHERE id=$1`, op.ID, token, lease.Milliseconds()); err != nil {
			return domain.LLMOperation{}, false, err
		}
		op.State, op.ExecutionID = "in_progress", token
		op.Executions++
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.LLMOperation{}, false, err
	}
	return op, acquired, nil
}

func (s *Store) HeartbeatLLMOperation(ctx context.Context, id, execution string, lease time.Duration) error {
	res, err := s.pool.Exec(ctx, `UPDATE llm_operations SET lease_until=now()+$3::bigint*interval '1 millisecond',updated_at=now() WHERE id=$1 AND execution_id=$2 AND state='in_progress' AND lease_until>now()`, id, execution, lease.Milliseconds())
	if err == nil && res.RowsAffected() == 0 {
		return fmt.Errorf("LLM operation execution expired")
	}
	return err
}

func (s *Store) CompleteLLMOperation(ctx context.Context, id, execution, result string) error {
	// An original executor may resolve unknown, until a user explicitly resets it.
	res, err := s.pool.Exec(ctx, `UPDATE llm_operations SET state='succeeded',result=$3,lease_until=NULL,updated_at=now() WHERE id=$1 AND execution_id=$2 AND state IN ('in_progress','unknown')`, id, execution, result)
	if err == nil && res.RowsAffected() == 0 {
		return fmt.Errorf("LLM operation execution no longer owns the result")
	}
	return err
}

func (s *Store) MarkLLMOperationUnknown(ctx context.Context, id, execution string) error {
	_, err := s.pool.Exec(ctx, `UPDATE llm_operations SET state='unknown',updated_at=now() WHERE id=$1 AND execution_id=$2 AND state='in_progress'`, id, execution)
	return err
}

func (s *Store) ListLLMOperations(ctx context.Context, userID string) ([]domain.LLMOperation, error) {
	rows, err := s.pool.Query(ctx, `SELECT id,COALESCE(meeting_id::text,''),kind,stage,CASE WHEN state='in_progress' AND lease_until<=now() THEN 'unknown' ELSE state END,executions,updated_at FROM llm_operations WHERE user_id=$1 ORDER BY updated_at DESC,id LIMIT 100`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ops []domain.LLMOperation
	for rows.Next() {
		var op domain.LLMOperation
		if err := rows.Scan(&op.ID, &op.MeetingID, &op.Kind, &op.Stage, &op.State, &op.Executions, &op.UpdatedAt); err != nil {
			return nil, err
		}
		ops = append(ops, op)
	}
	return ops, rows.Err()
}

func (s *Store) RetryLLMOperation(ctx context.Context, userID, id string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer rollbackTransaction(ctx, tx)
	var meetingID, kind string
	if err := tx.QueryRow(ctx, `SELECT COALESCE(meeting_id::text,''),kind FROM llm_operations WHERE id=$1 AND user_id=$2`, id, userID).Scan(&meetingID, &kind); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return app.ErrNotFound
		}
		return err
	}
	var taskID string
	if kind == "answer" && meetingID != "" {
		var allowed bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM meetings m WHERE m.id=$1 AND (m.user_id=$2 OR EXISTS(SELECT 1 FROM meeting_shares ms WHERE ms.meeting_id=m.id AND ms.shared_with_user_id=$2)))`, meetingID, userID).Scan(&allowed); err != nil {
			return err
		}
		if !allowed {
			return app.ErrNotFound
		}
	}
	if kind == "summary" {
		var status domain.ProcessingStatus
		// Match the task-then-operation lock order used during acquisition.
		if err := tx.QueryRow(ctx, `SELECT pt.id::text,pt.status FROM processing_tasks pt JOIN meetings m ON m.id=pt.meeting_id WHERE pt.meeting_id=$1 AND m.user_id=$2 FOR UPDATE OF pt`, meetingID, userID).Scan(&taskID, &status); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return app.ErrNotFound
			}
			return err
		}
		if status != domain.StatusFailed {
			return app.ErrNotRetryable
		}
	}
	var state string
	var expired bool
	if err := tx.QueryRow(ctx, `SELECT state,COALESCE(lease_until<=now(),false) FROM llm_operations WHERE id=$1 AND user_id=$2 FOR UPDATE`, id, userID).Scan(&state, &expired); err != nil {
		return err
	}
	if state != "unknown" && !(state == "in_progress" && expired) {
		return app.ErrLLMOperationNotUnknown
	}
	if _, err := tx.Exec(ctx, `UPDATE llm_operations SET state='pending',execution_id=NULL,lease_until=NULL,result='',updated_at=now() WHERE id=$1`, id); err != nil {
		return err
	}
	if kind == "summary" {
		if _, err := tx.Exec(ctx, `UPDATE processing_tasks SET status=$2,error_text='',updated_at=now() WHERE id=$1`, taskID, domain.StatusCreated); err != nil {
			return err
		}
		if err := appendStatusEvent(ctx, tx, taskID, domain.StatusCreated, "explicitly authorized LLM retry; duplicate charge possible"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE meetings SET updated_at=now() WHERE id=$1`, meetingID); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
