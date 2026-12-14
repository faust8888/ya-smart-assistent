ALTER TABLE processing_tasks ADD COLUMN attempt bigint NOT NULL DEFAULT 0;
ALTER TABLE processing_tasks ADD COLUMN heartbeat_at timestamptz;
CREATE TABLE meeting_chunks (
 meeting_id uuid NOT NULL REFERENCES meetings(id) ON DELETE CASCADE,
 position integer NOT NULL,
 start_ms bigint NOT NULL,
 end_ms bigint NOT NULL,
 transcript text NOT NULL DEFAULT '',
 summary text NOT NULL DEFAULT '',
 PRIMARY KEY(meeting_id,position)
);
