CREATE TABLE IF NOT EXISTS meeting_question_history (
    id bigserial PRIMARY KEY,
    meeting_id uuid NOT NULL REFERENCES meetings(id) ON DELETE CASCADE,
    question text NOT NULL CHECK (length(btrim(question)) > 0),
    answer text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_meeting_question_history_meeting_created
    ON meeting_question_history (meeting_id, created_at, id);
