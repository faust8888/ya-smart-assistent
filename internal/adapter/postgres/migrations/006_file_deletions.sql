CREATE TABLE file_deletions (
    meeting_id uuid PRIMARY KEY,
    user_id uuid NOT NULL,
    source_path text NOT NULL
);
