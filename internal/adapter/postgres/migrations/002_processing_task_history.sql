CREATE TABLE IF NOT EXISTS processing_task_events (
    id bigserial PRIMARY KEY,
    task_id uuid NOT NULL REFERENCES processing_tasks(id) ON DELETE CASCADE,
    status text NOT NULL CHECK (status IN ('created', 'processing', 'transcribed', 'summarized', 'completed', 'failed')),
    error_text text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_processing_task_events_task_created
    ON processing_task_events (task_id, created_at);

INSERT INTO processing_task_events (task_id, status, error_text, created_at)
SELECT id, status, error_text, updated_at
FROM processing_tasks
ON CONFLICT DO NOTHING;
