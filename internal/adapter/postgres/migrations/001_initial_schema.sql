CREATE TABLE IF NOT EXISTS users (
    id uuid PRIMARY KEY,
    external_id text NOT NULL UNIQUE,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS meetings (
    id uuid PRIMARY KEY,
    user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    source_path text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS processing_tasks (
    id uuid PRIMARY KEY,
    meeting_id uuid NOT NULL UNIQUE REFERENCES meetings(id) ON DELETE CASCADE,
    status text NOT NULL CHECK (status IN ('created', 'processing', 'transcribed', 'summarized', 'completed', 'failed')),
    error_text text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS transcripts (
    meeting_id uuid PRIMARY KEY REFERENCES meetings(id) ON DELETE CASCADE,
    content text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS summaries (
    meeting_id uuid PRIMARY KEY REFERENCES meetings(id) ON DELETE CASCADE,
    content text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_meetings_user_created ON meetings (user_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_processing_tasks_status_created ON processing_tasks (status, created_at);
CREATE INDEX IF NOT EXISTS idx_transcripts_content_search ON transcripts USING gin (to_tsvector('simple', content));
CREATE INDEX IF NOT EXISTS idx_summaries_content_search ON summaries USING gin (to_tsvector('simple', content));
