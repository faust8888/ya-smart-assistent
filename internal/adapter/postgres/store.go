package postgres

import (
	"context"
	"crypto/rand"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"smart-assistent/internal/app"
	"smart-assistent/internal/domain"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

type Store struct {
	pool *pgxpool.Pool
}

func Open(ctx context.Context, databaseURL string) (*Store, error) {
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		return nil, fmt.Errorf("creating PostgreSQL pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("%w: connecting to PostgreSQL: %w", app.ErrDatabaseUnavailable, err)
	}

	store := &Store{pool: pool}
	if err := store.migrate(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("applying database migrations: %w", err)
	}
	return store, nil
}

func (s *Store) Close() {
	s.pool.Close()
}

func (s *Store) Ping(ctx context.Context) error {
	if err := s.pool.Ping(ctx); err != nil {
		return fmt.Errorf("pinging PostgreSQL: %w", err)
	}
	return nil
}

func (s *Store) migrate(ctx context.Context) error {
	if _, err := s.pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version text PRIMARY KEY,
			applied_at timestamptz NOT NULL DEFAULT now()
		)
	`); err != nil {
		return fmt.Errorf("creating migration table: %w", err)
	}

	migrations, err := fs.ReadDir(migrationFiles, "migrations")
	if err != nil {
		return fmt.Errorf("listing migrations: %w", err)
	}
	for _, migration := range migrations {
		if migration.IsDir() || !strings.HasSuffix(migration.Name(), ".sql") {
			continue
		}
		if err := s.applyMigration(ctx, migration.Name()); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) applyMigration(ctx context.Context, filename string) error {
	version := strings.TrimSuffix(filename, ".sql")
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("starting migration %s: %w", version, err)
	}
	defer rollbackTransaction(ctx, tx)

	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(73492154)`); err != nil {
		return fmt.Errorf("locking migration runner: %w", err)
	}
	var applied bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE version = $1)`, version).Scan(&applied); err != nil {
		return fmt.Errorf("checking migration %s: %w", version, err)
	}
	if applied {
		return tx.Commit(ctx)
	}
	schema, err := migrationFiles.ReadFile("migrations/" + filename)
	if err != nil {
		return fmt.Errorf("reading migration %s: %w", version, err)
	}
	for _, statement := range strings.Split(string(schema), ";") {
		statement = strings.TrimSpace(statement)
		if statement == "" {
			continue
		}
		if _, err := tx.Exec(ctx, statement); err != nil {
			return fmt.Errorf("applying migration %s: %w", version, err)
		}
	}
	if _, err := tx.Exec(ctx, `INSERT INTO schema_migrations (version) VALUES ($1)`, version); err != nil {
		return fmt.Errorf("recording migration %s: %w", version, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("committing migration %s: %w", version, err)
	}
	return nil
}

func (s *Store) EnsureUser(ctx context.Context, externalID string) (domain.User, bool, error) {
	userID, err := newID()
	if err != nil {
		return domain.User{}, false, err
	}
	var user domain.User
	err = s.pool.QueryRow(ctx, `
		INSERT INTO users (id, external_id)
		VALUES ($1, $2)
		ON CONFLICT (external_id) DO NOTHING
		RETURNING id::text, external_id, created_at
	`, userID, externalID).Scan(&user.ID, &user.ExternalID, &user.CreatedAt)
	if err == nil {
		return user, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return domain.User{}, false, fmt.Errorf("inserting user: %w", err)
	}
	err = s.pool.QueryRow(ctx, `
		SELECT id::text, external_id, created_at
		FROM users
		WHERE external_id = $1
	`, externalID).Scan(&user.ID, &user.ExternalID, &user.CreatedAt)
	if err != nil {
		return domain.User{}, false, fmt.Errorf("loading existing user: %w", err)
	}
	return user, false, nil
}

func (s *Store) FindUser(ctx context.Context, externalID string) (domain.User, error) {
	var user domain.User
	err := s.pool.QueryRow(ctx, `
		SELECT id::text, external_id, created_at
		FROM users
		WHERE external_id = $1
	`, externalID).Scan(&user.ID, &user.ExternalID, &user.CreatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.User{}, app.ErrNotFound
		}
		return domain.User{}, fmt.Errorf("finding user: %w", err)
	}
	return user, nil
}

func (s *Store) CheckMeetingOwner(ctx context.Context, ownerID, meetingID string) error {
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM meetings WHERE user_id = $1 AND id = $2)`, ownerID, meetingID).Scan(&exists); err != nil {
		return fmt.Errorf("checking meeting owner: %w", err)
	}
	if !exists {
		return app.ErrNotFound
	}
	return nil
}

func (s *Store) CreateMeetingWithTask(ctx context.Context, userID string, file domain.UploadedFile) (domain.Meeting, error) {
	meetingID, err := newID()
	if err != nil {
		return domain.Meeting{}, err
	}
	taskID, err := newID()
	if err != nil {
		return domain.Meeting{}, err
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return domain.Meeting{}, fmt.Errorf("starting meeting transaction: %w", err)
	}
	defer rollbackTransaction(ctx, tx)

	var meeting domain.Meeting
	err = tx.QueryRow(ctx, `
		INSERT INTO meetings (id, user_id, source_path, original_filename, file_size_bytes)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING id::text, user_id::text, source_path, original_filename, file_size_bytes, created_at, updated_at
	`, meetingID, userID, file.Path, file.OriginalName, file.SizeBytes).Scan(
		&meeting.ID,
		&meeting.UserID,
		&meeting.SourcePath,
		&meeting.OriginalName,
		&meeting.FileSizeBytes,
		&meeting.CreatedAt,
		&meeting.StatusUpdatedAt,
	)
	if err != nil {
		return domain.Meeting{}, fmt.Errorf("creating meeting: %w", err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO processing_tasks (id, meeting_id, status) VALUES ($1, $2, $3)`, taskID, meetingID, domain.StatusCreated); err != nil {
		return domain.Meeting{}, fmt.Errorf("creating processing task: %w", err)
	}
	if err := appendStatusEvent(ctx, tx, taskID, domain.StatusCreated, ""); err != nil {
		return domain.Meeting{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.Meeting{}, fmt.Errorf("%w: committing meeting transaction: %w", app.ErrCommitOutcomeUnknown, err)
	}
	meeting.Status = domain.StatusCreated
	return meeting, nil
}

func (s *Store) ShareMeeting(ctx context.Context, ownerID, meetingID, sharedWithUserID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("starting meeting share transaction: %w", err)
	}
	defer rollbackTransaction(ctx, tx)

	var foundMeetingID string
	if err := tx.QueryRow(ctx, `
		SELECT id::text FROM meetings
		WHERE user_id = $1 AND id = $2
		FOR UPDATE
	`, ownerID, meetingID).Scan(&foundMeetingID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return app.ErrNotFound
		}
		return fmt.Errorf("checking meeting ownership for share: %w", err)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO meeting_shares (meeting_id, shared_with_user_id)
		VALUES ($1, $2)
		ON CONFLICT (meeting_id, shared_with_user_id) DO NOTHING
	`, meetingID, sharedWithUserID); err != nil {
		return fmt.Errorf("inserting meeting share: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("committing meeting share: %w", err)
	}
	return nil
}

func (s *Store) UnshareMeeting(ctx context.Context, ownerID, meetingID, sharedWithUserID string) error {
	result, err := s.pool.Exec(ctx, `
		DELETE FROM meeting_shares ms
		USING meetings meeting
		WHERE ms.meeting_id = meeting.id
		  AND meeting.user_id = $1 AND meeting.id = $2
		  AND ms.shared_with_user_id = $3
	`, ownerID, meetingID, sharedWithUserID)
	if err != nil {
		return fmt.Errorf("deleting meeting share: %w", err)
	}
	if result.RowsAffected() == 0 {
		return app.ErrShareNotFound
	}
	return nil
}

func (s *Store) ListMeetings(ctx context.Context, userID string) ([]domain.Meeting, error) {
	rows, err := s.pool.Query(ctx, meetingSelect+` WHERE m.user_id = $1
		OR EXISTS (SELECT 1 FROM meeting_shares ms WHERE ms.meeting_id = m.id AND ms.shared_with_user_id = $1)
		ORDER BY m.created_at DESC`, userID)
	if err != nil {
		return nil, fmt.Errorf("querying meetings: %w", err)
	}
	defer rows.Close()

	meetings := make([]domain.Meeting, 0)
	for rows.Next() {
		meeting, err := scanMeeting(rows)
		if err != nil {
			return nil, fmt.Errorf("scanning meeting: %w", err)
		}
		meetings = append(meetings, meeting)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating meetings: %w", err)
	}
	return meetings, nil
}

func (s *Store) GetMeeting(ctx context.Context, userID, meetingID string) (domain.Meeting, error) {
	meeting, err := scanMeeting(s.pool.QueryRow(ctx, meetingSelect+` WHERE m.id = $2 AND (m.user_id = $1
		OR EXISTS (SELECT 1 FROM meeting_shares ms WHERE ms.meeting_id = m.id AND ms.shared_with_user_id = $1))`, userID, meetingID))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Meeting{}, app.ErrNotFound
		}
		return domain.Meeting{}, fmt.Errorf("querying meeting: %w", err)
	}
	return meeting, nil
}

func (s *Store) DeleteMeeting(ctx context.Context, userID, meetingID string) (string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", fmt.Errorf("starting meeting deletion transaction: %w", err)
	}
	defer rollbackTransaction(ctx, tx)

	var sourcePath string
	var status domain.ProcessingStatus
	err = tx.QueryRow(ctx, `
		SELECT meeting.source_path, task.status
		FROM meetings meeting
		JOIN processing_tasks task ON task.meeting_id = meeting.id
		WHERE meeting.user_id = $1 AND meeting.id = $2
		FOR UPDATE OF task
	`, userID, meetingID).Scan(&sourcePath, &status)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			// An earlier delete may have committed before file cleanup finished.
			err = tx.QueryRow(ctx, `SELECT source_path FROM file_deletions WHERE meeting_id = $1 AND user_id = $2`, meetingID, userID).Scan(&sourcePath)
			if errors.Is(err, pgx.ErrNoRows) {
				return "", app.ErrNotFound
			}
			return sourcePath, err
		}
		return "", fmt.Errorf("deleting meeting record: %w", err)
	}
	if status == domain.StatusProcessing || status == domain.StatusTranscribed || status == domain.StatusSummarized {
		return "", app.ErrMeetingProcessing
	}
	if _, err := tx.Exec(ctx, `INSERT INTO file_deletions (meeting_id, user_id, source_path) VALUES ($1,$2,$3)`, meetingID, userID, sourcePath); err != nil {
		return "", fmt.Errorf("queuing file deletion: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM meetings WHERE user_id = $1 AND id = $2`, userID, meetingID); err != nil {
		return "", fmt.Errorf("deleting meeting record: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return "", fmt.Errorf("committing meeting deletion: %w", err)
	}
	return sourcePath, nil
}

func (s *Store) PendingFileDeletions(ctx context.Context) ([]domain.FileDeletion, error) {
	rows, err := s.pool.Query(ctx, `SELECT meeting_id::text, source_path FROM file_deletions`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[domain.FileDeletion])
}

func (s *Store) FinishFileDeletion(ctx context.Context, meetingID string) error {
	_, err := s.pool.Exec(ctx, `DELETE FROM file_deletions WHERE meeting_id=$1`, meetingID)
	return err
}

func (s *Store) MeetingHistory(ctx context.Context, userID, meetingID string) ([]domain.ProcessingEvent, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT event.status, event.error_text, event.created_at
		FROM processing_task_events event
		JOIN processing_tasks task ON task.id = event.task_id
		JOIN meetings meeting ON meeting.id = task.meeting_id
		WHERE meeting.id = $2 AND (meeting.user_id = $1 OR EXISTS (
			SELECT 1 FROM meeting_shares ms WHERE ms.meeting_id = meeting.id AND ms.shared_with_user_id = $1
		))
		ORDER BY event.created_at, event.id
	`, userID, meetingID)
	if err != nil {
		return nil, fmt.Errorf("querying meeting status history: %w", err)
	}
	defer rows.Close()

	events := make([]domain.ProcessingEvent, 0)
	for rows.Next() {
		var event domain.ProcessingEvent
		if err := rows.Scan(&event.Status, &event.Message, &event.CreatedAt); err != nil {
			return nil, fmt.Errorf("scanning meeting status event: %w", err)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating meeting status history: %w", err)
	}
	if len(events) == 0 {
		return nil, app.ErrNotFound
	}
	return events, nil
}

func (s *Store) SaveQuestionAnswer(ctx context.Context, userID, meetingID, question, answer string) error {
	result, err := s.pool.Exec(ctx, `
		INSERT INTO meeting_question_history (meeting_id, question, answer)
		SELECT meeting.id, $3, $4
		FROM meetings meeting
		WHERE meeting.id = $2 AND (meeting.user_id = $1 OR EXISTS (
			SELECT 1 FROM meeting_shares ms WHERE ms.meeting_id = meeting.id AND ms.shared_with_user_id = $1
		))
	`, userID, meetingID, question, answer)
	if err != nil {
		return fmt.Errorf("inserting meeting question and answer: %w", err)
	}
	if result.RowsAffected() == 0 {
		return app.ErrNotFound
	}
	return nil
}

func (s *Store) QuestionAnswerHistory(ctx context.Context, userID, meetingID string) ([]domain.QuestionAnswer, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT history.question, history.answer, history.created_at
		FROM meeting_question_history history
		JOIN meetings meeting ON meeting.id = history.meeting_id
		WHERE meeting.id = $2 AND (meeting.user_id = $1 OR EXISTS (
			SELECT 1 FROM meeting_shares ms WHERE ms.meeting_id = meeting.id AND ms.shared_with_user_id = $1
		))
		ORDER BY history.created_at, history.id
	`, userID, meetingID)
	if err != nil {
		return nil, fmt.Errorf("querying meeting question history: %w", err)
	}
	defer rows.Close()

	history := make([]domain.QuestionAnswer, 0)
	for rows.Next() {
		var item domain.QuestionAnswer
		if err := rows.Scan(&item.Question, &item.Answer, &item.CreatedAt); err != nil {
			return nil, fmt.Errorf("scanning meeting question history: %w", err)
		}
		history = append(history, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating meeting question history: %w", err)
	}
	return history, nil
}

func (s *Store) RetryMeeting(ctx context.Context, userID, meetingID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("starting retry transaction: %w", err)
	}
	defer rollbackTransaction(ctx, tx)

	var taskID string
	var status domain.ProcessingStatus
	err = tx.QueryRow(ctx, `
		SELECT pt.id::text, pt.status
		FROM processing_tasks pt
		JOIN meetings m ON m.id = pt.meeting_id
		WHERE m.user_id = $1 AND m.id = $2
		FOR UPDATE OF pt
	`, userID, meetingID).Scan(&taskID, &status)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return app.ErrNotFound
		}
		return fmt.Errorf("loading meeting for retry: %w", err)
	}
	if status != domain.StatusFailed {
		return app.ErrNotRetryable
	}
	if _, err := tx.Exec(ctx, `
		UPDATE processing_tasks SET status = $1, error_text = '', updated_at = now() WHERE id = $2
	`, domain.StatusCreated, taskID); err != nil {
		return fmt.Errorf("resetting failed processing task: %w", err)
	}
	if err := appendStatusEvent(ctx, tx, taskID, domain.StatusCreated, "retry requested"); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE meetings SET updated_at = now() WHERE id = $1`, meetingID); err != nil {
		return fmt.Errorf("updating meeting timestamp: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("committing retry transaction: %w", err)
	}
	return nil
}

func (s *Store) FindMeetings(ctx context.Context, userID, query string) ([]domain.Meeting, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT m.id::text, m.user_id::text, m.source_path, m.original_filename, m.file_size_bytes, m.created_at,
		       pt.updated_at, pt.status, pt.error_text,
	       COALESCE(t.content, ''), COALESCE(sm.content, ''),
	       ts_headline(
	           'simple',
	           CASE WHEN to_tsvector('simple', COALESCE(t.content, '')) @@ plainto_tsquery('simple', $2)
	                THEN t.content ELSE sm.content END,
	           plainto_tsquery('simple', $2),
	           'StartSel=[[, StopSel=]], MaxWords=25, MinWords=8, MaxFragments=2'
	       )
		FROM meetings m
		JOIN processing_tasks pt ON pt.meeting_id = m.id
		LEFT JOIN transcripts t ON t.meeting_id = m.id
		LEFT JOIN summaries sm ON sm.meeting_id = m.id
		WHERE (m.user_id = $1 OR EXISTS (
			SELECT 1 FROM meeting_shares ms WHERE ms.meeting_id = m.id AND ms.shared_with_user_id = $1
		))
		  AND (
			to_tsvector('simple', t.content) @@ plainto_tsquery('simple', $2)
			OR to_tsvector('simple', sm.content) @@ plainto_tsquery('simple', $2)
		  )
		ORDER BY m.created_at DESC
	`, userID, query)
	if err != nil {
		return nil, fmt.Errorf("querying meeting search: %w", err)
	}
	defer rows.Close()

	meetings := make([]domain.Meeting, 0)
	for rows.Next() {
		var meeting domain.Meeting
		err := rows.Scan(
			&meeting.ID,
			&meeting.UserID,
			&meeting.SourcePath,
			&meeting.OriginalName,
			&meeting.FileSizeBytes,
			&meeting.CreatedAt,
			&meeting.StatusUpdatedAt,
			&meeting.Status,
			&meeting.Error,
			&meeting.Transcript,
			&meeting.Summary,
			&meeting.SearchSnippet,
		)
		if err != nil {
			return nil, fmt.Errorf("scanning search result: %w", err)
		}
		meetings = append(meetings, meeting)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating search results: %w", err)
	}
	return meetings, nil
}

func (s *Store) ProcessingMetrics(ctx context.Context, userID string) (domain.ProcessingMetrics, error) {
	rows, err := s.pool.Query(ctx, `
		WITH user_tasks AS (
			SELECT pt.id, pt.status
			FROM processing_tasks pt
			JOIN meetings m ON m.id = pt.meeting_id
			WHERE m.user_id = $1
		), status_counts AS (
			SELECT status, count(*) AS task_count
			FROM user_tasks
			GROUP BY status
		), task_events AS (
			SELECT event.task_id,
				MAX(event.created_at) FILTER (WHERE event.status = $2) AS latest_processing_at,
				MAX(event.created_at) FILTER (WHERE event.status = $3) AS completed_at,
				COUNT(*) FILTER (WHERE event.status = $4) AS failure_count
			FROM processing_task_events event
			JOIN user_tasks task ON task.id = event.task_id
			GROUP BY event.task_id
		), summary AS (
			SELECT
				COALESCE(EXTRACT(EPOCH FROM AVG(events.completed_at - events.latest_processing_at)
					FILTER (WHERE events.completed_at IS NOT NULL)), 0)::double precision AS average_seconds,
				COALESCE(SUM(events.failure_count), 0)::bigint AS error_count,
				COUNT(*) FILTER (WHERE task.status = $3)::bigint AS processed_files
			FROM user_tasks task
			LEFT JOIN task_events events ON events.task_id = task.id
		)
		SELECT statuses.status, COALESCE(counts.task_count, 0)::bigint,
		       summary.average_seconds, summary.error_count, summary.processed_files
		FROM (VALUES ($5::text), ($6::text), ($7::text), ($8::text), ($9::text), ($10::text)) AS statuses(status)
		LEFT JOIN status_counts counts ON counts.status = statuses.status
		CROSS JOIN summary
		ORDER BY statuses.status
	`, userID,
		domain.StatusProcessing,
		domain.StatusCompleted,
		domain.StatusFailed,
		domain.StatusCreated,
		domain.StatusProcessing,
		domain.StatusTranscribed,
		domain.StatusSummarized,
		domain.StatusCompleted,
		domain.StatusFailed,
	)
	if err != nil {
		return domain.ProcessingMetrics{}, fmt.Errorf("querying processing metrics: %w", err)
	}
	defer rows.Close()

	metrics := domain.ProcessingMetrics{
		ByStatus: make(map[domain.ProcessingStatus]int64, 6),
	}
	for rows.Next() {
		var status domain.ProcessingStatus
		var count int64
		if err := rows.Scan(
			&status,
			&count,
			&metrics.AverageProcessingSeconds,
			&metrics.ErrorCount,
			&metrics.ProcessedFiles,
		); err != nil {
			return domain.ProcessingMetrics{}, fmt.Errorf("scanning processing metrics: %w", err)
		}
		metrics.ByStatus[status] = count
	}
	if err := rows.Err(); err != nil {
		return domain.ProcessingMetrics{}, fmt.Errorf("iterating processing metrics: %w", err)
	}
	return metrics, nil
}

func (s *Store) RecoverStaleTasks(ctx context.Context, staleBefore time.Time) (int, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("starting stale task recovery: %w", err)
	}
	defer rollbackTransaction(ctx, tx)

	rows, err := tx.Query(ctx, `
		SELECT id::text, meeting_id::text
		FROM processing_tasks
		WHERE status IN ($1, $2, $3) AND greatest(updated_at,heartbeat_at) < $4
		FOR UPDATE SKIP LOCKED
	`, domain.StatusProcessing, domain.StatusTranscribed, domain.StatusSummarized, staleBefore)
	if err != nil {
		return 0, fmt.Errorf("selecting stale processing tasks: %w", err)
	}
	type staleTask struct {
		id        string
		meetingID string
	}
	var staleTasks []staleTask
	for rows.Next() {
		var task staleTask
		if err := rows.Scan(&task.id, &task.meetingID); err != nil {
			rows.Close()
			return 0, fmt.Errorf("scanning stale processing task: %w", err)
		}
		staleTasks = append(staleTasks, task)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, fmt.Errorf("iterating stale processing tasks: %w", err)
	}
	rows.Close()

	for _, task := range staleTasks {
		if _, err := tx.Exec(ctx, `
			UPDATE processing_tasks
			SET status = $1, error_text = '', updated_at = now()
			WHERE id = $2
		`, domain.StatusCreated, task.id); err != nil {
			return 0, fmt.Errorf("requeueing stale processing task: %w", err)
		}
		if err := appendStatusEvent(ctx, tx, task.id, domain.StatusCreated, "recovered after worker interruption"); err != nil {
			return 0, err
		}
		if _, err := tx.Exec(ctx, `UPDATE meetings SET updated_at = now() WHERE id = $1`, task.meetingID); err != nil {
			return 0, fmt.Errorf("updating recovered meeting timestamp: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("committing stale task recovery: %w", err)
	}
	return len(staleTasks), nil
}

func (s *Store) ChatContext(ctx context.Context, userID string, limit int) (string, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT m.id::text, COALESCE(sm.content, ''), COALESCE(t.content, '')
		FROM meetings m
		JOIN processing_tasks pt ON pt.meeting_id = m.id
		LEFT JOIN summaries sm ON sm.meeting_id = m.id
		LEFT JOIN transcripts t ON t.meeting_id = m.id
		WHERE (m.user_id = $1 OR EXISTS (
			SELECT 1 FROM meeting_shares ms WHERE ms.meeting_id = m.id AND ms.shared_with_user_id = $1
		)) AND pt.status = $2
		ORDER BY m.created_at DESC
		LIMIT $3
	`, userID, domain.StatusCompleted, limit)
	if err != nil {
		return "", fmt.Errorf("querying chat context: %w", err)
	}
	defer rows.Close()

	var contextBuilder strings.Builder
	for rows.Next() {
		var meetingID, summary, transcript string
		if err := rows.Scan(&meetingID, &summary, &transcript); err != nil {
			return "", fmt.Errorf("scanning chat context: %w", err)
		}
		fmt.Fprintf(&contextBuilder, "Встреча %s. Выжимка: %s. Транскрипция: %s\n", meetingID, summary, transcript)
	}
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("iterating chat context: %w", err)
	}
	return strings.TrimSpace(contextBuilder.String()), nil
}

func (s *Store) ClaimNextTask(ctx context.Context) (domain.ProcessingTask, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return domain.ProcessingTask{}, false, fmt.Errorf("starting task claim: %w", err)
	}
	defer rollbackTransaction(ctx, tx)

	var task domain.ProcessingTask
	err = tx.QueryRow(ctx, `
		SELECT pt.id::text, m.id::text, m.user_id::text, m.source_path, COALESCE(t.content, ''), COALESCE(sm.content, '')
		FROM processing_tasks pt
		JOIN meetings m ON m.id = pt.meeting_id
		LEFT JOIN transcripts t ON t.meeting_id = m.id
		LEFT JOIN summaries sm ON sm.meeting_id = m.id
		WHERE pt.status = $1
		ORDER BY pt.created_at
		LIMIT 1
		FOR UPDATE OF pt SKIP LOCKED
	`, domain.StatusCreated).Scan(&task.ID, &task.MeetingID, &task.UserID, &task.SourcePath, &task.Transcript, &task.Summary)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ProcessingTask{}, false, nil
		}
		return domain.ProcessingTask{}, false, fmt.Errorf("selecting next task: %w", err)
	}
	if task.Transcript != "" && task.Summary == "" {
		rows, err := tx.Query(ctx, `SELECT position,start_ms,end_ms,transcript,summary FROM meeting_chunks WHERE meeting_id=$1 ORDER BY position`, task.MeetingID)
		if err != nil {
			return domain.ProcessingTask{}, false, fmt.Errorf("loading task chunks: %w", err)
		}
		task.Chunks, err = pgx.CollectRows(rows, pgx.RowToStructByPos[domain.AudioChunk])
		if err != nil {
			return domain.ProcessingTask{}, false, fmt.Errorf("scanning task chunks: %w", err)
		}
	}
	var taskID string
	if err := tx.QueryRow(ctx, `UPDATE processing_tasks SET status = $1, error_text = '', updated_at = now(), heartbeat_at=now(), attempt=attempt+1 WHERE id = $2 RETURNING id::text,attempt`, domain.StatusProcessing, task.ID).Scan(&taskID, &task.Attempt); err != nil {
		return domain.ProcessingTask{}, false, fmt.Errorf("marking task processing: %w", err)
	}
	if err := appendStatusEvent(ctx, tx, taskID, domain.StatusProcessing, ""); err != nil {
		return domain.ProcessingTask{}, false, err
	}
	if _, err := tx.Exec(ctx, `UPDATE meetings SET updated_at = now() WHERE id = $1`, task.MeetingID); err != nil {
		return domain.ProcessingTask{}, false, fmt.Errorf("updating meeting timestamp: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.ProcessingTask{}, false, fmt.Errorf("committing task claim: %w", err)
	}
	return task, true, nil
}

func (s *Store) SaveTranscript(ctx context.Context, meetingID, transcript string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("starting transcript transaction: %w", err)
	}
	defer rollbackTransaction(ctx, tx)
	if err := guardAttempt(ctx, tx, meetingID); err != nil {
		return err
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO transcripts (meeting_id, content) VALUES ($1, $2)
		ON CONFLICT (meeting_id) DO UPDATE SET content = EXCLUDED.content, created_at = now()
	`, meetingID, transcript); err != nil {
		return fmt.Errorf("saving transcript: %w", err)
	}
	if err := updateStatus(ctx, tx, meetingID, domain.StatusProcessing, domain.StatusTranscribed); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE meetings SET updated_at = now() WHERE id = $1`, meetingID); err != nil {
		return fmt.Errorf("updating meeting timestamp: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("committing transcript transaction: %w", err)
	}
	return nil
}

func (s *Store) SaveSummary(ctx context.Context, meetingID, summary string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("starting summary transaction: %w", err)
	}
	defer rollbackTransaction(ctx, tx)
	if err := guardAttempt(ctx, tx, meetingID); err != nil {
		return err
	}

	if _, err := tx.Exec(ctx, `
		INSERT INTO summaries (meeting_id, content) VALUES ($1, $2)
		ON CONFLICT (meeting_id) DO UPDATE SET content = EXCLUDED.content, created_at = now()
	`, meetingID, summary); err != nil {
		return fmt.Errorf("saving summary: %w", err)
	}
	if err := updateStatus(ctx, tx, meetingID, domain.StatusTranscribed, domain.StatusSummarized); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE meetings SET updated_at = now() WHERE id = $1`, meetingID); err != nil {
		return fmt.Errorf("updating meeting timestamp: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("committing summary transaction: %w", err)
	}
	return nil
}

func (s *Store) CompleteTask(ctx context.Context, meetingID string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("starting completion transaction: %w", err)
	}
	defer rollbackTransaction(ctx, tx)
	if err := guardAttempt(ctx, tx, meetingID); err != nil {
		return err
	}

	if err := updateStatus(ctx, tx, meetingID, domain.StatusSummarized, domain.StatusCompleted); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE meetings SET updated_at = now() WHERE id = $1`, meetingID); err != nil {
		return fmt.Errorf("updating meeting timestamp: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("committing completion transaction: %w", err)
	}
	return nil
}

func (s *Store) FailTask(ctx context.Context, meetingID, message string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("starting failure transaction: %w", err)
	}
	defer rollbackTransaction(ctx, tx)
	if err := guardAttempt(ctx, tx, meetingID); err != nil {
		return err
	}

	var taskID string
	err = tx.QueryRow(ctx, `
		UPDATE processing_tasks SET status = $1, error_text = $2, updated_at = now()
		WHERE meeting_id = $3 AND status <> $4
		RETURNING id::text
	`, domain.StatusFailed, message, meetingID, domain.StatusCompleted).Scan(&taskID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("no active processing task for meeting %s", meetingID)
		}
		return fmt.Errorf("saving failed task status: %w", err)
	}
	if err := appendStatusEvent(ctx, tx, taskID, domain.StatusFailed, message); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE meetings SET updated_at = now() WHERE id = $1`, meetingID); err != nil {
		return fmt.Errorf("updating meeting timestamp: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("committing failed status: %w", err)
	}
	return nil
}

func (s *Store) RequeueTask(ctx context.Context, meetingID, reason string) (domain.ProcessingStatus, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", false, fmt.Errorf("starting task requeue transaction: %w", err)
	}
	defer rollbackTransaction(ctx, tx)
	if err := guardAttempt(ctx, tx, meetingID); err != nil {
		return "", false, err
	}

	var taskID string
	var currentStatus domain.ProcessingStatus
	if err := tx.QueryRow(ctx, `
		SELECT id::text, status
		FROM processing_tasks
		WHERE meeting_id = $1
		FOR UPDATE
	`, meetingID).Scan(&taskID, &currentStatus); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", false, app.ErrNotFound
		}
		return "", false, fmt.Errorf("loading task to requeue: %w", err)
	}
	if currentStatus != domain.StatusProcessing && currentStatus != domain.StatusTranscribed && currentStatus != domain.StatusSummarized {
		return currentStatus, false, nil
	}
	if _, err := tx.Exec(ctx, `
		UPDATE processing_tasks
		SET status = $1, error_text = '', updated_at = now()
		WHERE id = $2
	`, domain.StatusCreated, taskID); err != nil {
		return "", false, fmt.Errorf("resetting canceled task: %w", err)
	}
	if err := appendStatusEvent(ctx, tx, taskID, domain.StatusCreated, reason); err != nil {
		return "", false, err
	}
	if _, err := tx.Exec(ctx, `UPDATE meetings SET updated_at = now() WHERE id = $1`, meetingID); err != nil {
		return "", false, fmt.Errorf("updating requeued meeting timestamp: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return "", false, fmt.Errorf("committing task requeue: %w", err)
	}
	return currentStatus, true, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

const meetingSelect = `
	SELECT m.id::text, m.user_id::text, m.source_path, m.original_filename, m.file_size_bytes, m.created_at,
	       pt.updated_at, pt.status, pt.error_text,
	       COALESCE(t.content, ''), COALESCE(sm.content, ''), (SELECT count(*) FROM meeting_chunks WHERE meeting_id=m.id AND transcript<>''),(SELECT count(*) FROM meeting_chunks WHERE meeting_id=m.id),(SELECT coalesce(max(end_ms),0) FROM meeting_chunks WHERE meeting_id=m.id)
	FROM meetings m
	JOIN processing_tasks pt ON pt.meeting_id = m.id
	LEFT JOIN transcripts t ON t.meeting_id = m.id
	LEFT JOIN summaries sm ON sm.meeting_id = m.id
`

func scanMeeting(row rowScanner) (domain.Meeting, error) {
	var meeting domain.Meeting
	err := row.Scan(
		&meeting.ID,
		&meeting.UserID,
		&meeting.SourcePath,
		&meeting.OriginalName,
		&meeting.FileSizeBytes,
		&meeting.CreatedAt,
		&meeting.StatusUpdatedAt,
		&meeting.Status,
		&meeting.Error,
		&meeting.Transcript,
		&meeting.Summary, &meeting.ChunksDone, &meeting.ChunksTotal, &meeting.DurationMS,
	)
	return meeting, err
}

func updateStatus(ctx context.Context, tx pgx.Tx, meetingID string, current, next domain.ProcessingStatus) error {
	var taskID string
	err := tx.QueryRow(ctx, `
		UPDATE processing_tasks SET status = $1, error_text = '', updated_at = now()
		WHERE meeting_id = $2 AND status = $3
		RETURNING id::text
	`, next, meetingID, current).Scan(&taskID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("meeting %s was not in expected status %s", meetingID, current)
		}
		return fmt.Errorf("updating status from %s to %s: %w", current, next, err)
	}
	return appendStatusEvent(ctx, tx, taskID, next, "")
}

func appendStatusEvent(ctx context.Context, tx pgx.Tx, taskID string, status domain.ProcessingStatus, errorText string) error {
	if _, err := tx.Exec(ctx, `
		INSERT INTO processing_task_events (task_id, status, error_text)
		VALUES ($1, $2, $3)
	`, taskID, status, errorText); err != nil {
		return fmt.Errorf("recording processing status %s: %w", status, err)
	}
	return nil
}

func newID() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", fmt.Errorf("generating identifier: %w", err)
	}
	value[6] = (value[6] & 0x0f) | 0x40
	value[8] = (value[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", value[0:4], value[4:6], value[6:8], value[8:10], value[10:16]), nil
}

var _ app.Repository = (*Store)(nil)
