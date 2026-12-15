ALTER TABLE meetings
    ADD COLUMN IF NOT EXISTS original_filename text NOT NULL DEFAULT '';

ALTER TABLE meetings
    ADD COLUMN IF NOT EXISTS file_size_bytes bigint NOT NULL DEFAULT 0
    CHECK (file_size_bytes >= 0);
