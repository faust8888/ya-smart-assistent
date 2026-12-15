CREATE TABLE llm_operations (
    id text PRIMARY KEY CHECK (length(id)=64),
    user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    meeting_id uuid REFERENCES meetings(id) ON DELETE CASCADE,
    kind text NOT NULL CHECK (kind IN ('summary','answer')),
    stage text NOT NULL,
    state text NOT NULL DEFAULT 'pending' CHECK (state IN ('pending','in_progress','succeeded','unknown')),
    execution_id uuid,
    executions integer NOT NULL DEFAULT 0,
    lease_until timestamptz,
    result text NOT NULL DEFAULT '',
    updated_at timestamptz NOT NULL DEFAULT now(),
    CHECK (kind <> 'summary' OR meeting_id IS NOT NULL),
    CHECK (state <> 'in_progress' OR (execution_id IS NOT NULL AND lease_until IS NOT NULL)),
    CHECK (state <> 'succeeded' OR result <> '')
);
CREATE INDEX idx_llm_operations_user ON llm_operations(user_id, updated_at DESC);
