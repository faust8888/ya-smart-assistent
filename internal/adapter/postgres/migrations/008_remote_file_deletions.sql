CREATE TABLE remote_file_deletions (
    provider text NOT NULL,
    file_id text NOT NULL,
    not_before timestamptz NOT NULL,
    PRIMARY KEY (provider, file_id)
);

CREATE INDEX idx_remote_file_deletions_due ON remote_file_deletions (provider, not_before);
