CREATE TABLE IF NOT EXISTS meeting_shares (
    meeting_id uuid NOT NULL REFERENCES meetings(id) ON DELETE CASCADE,
    shared_with_user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (meeting_id, shared_with_user_id)
);

CREATE INDEX IF NOT EXISTS idx_meeting_shares_recipient_meeting
    ON meeting_shares (shared_with_user_id, meeting_id);
