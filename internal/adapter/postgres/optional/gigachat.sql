CREATE EXTENSION IF NOT EXISTS vector;

CREATE TABLE IF NOT EXISTS semantic_chunks (
    meeting_id uuid NOT NULL REFERENCES meetings(id) ON DELETE CASCADE,
    model_id text NOT NULL,
    position integer NOT NULL,
    content text NOT NULL,
    embedding halfvec NOT NULL,
    PRIMARY KEY (meeting_id, model_id, position)
);

CREATE INDEX IF NOT EXISTS idx_semantic_chunks_model_meeting
    ON semantic_chunks (model_id, meeting_id);

-- Preserve vectors written by earlier versions of the application.
DO $$
BEGIN
    IF to_regclass('gigachat_chunks') IS NOT NULL THEN
        INSERT INTO semantic_chunks (meeting_id, model_id, position, content, embedding)
        SELECT meeting_id, 'gigachat:Embeddings', position, content, embedding::halfvec
        FROM gigachat_chunks
        ON CONFLICT DO NOTHING;
    END IF;
END $$;
