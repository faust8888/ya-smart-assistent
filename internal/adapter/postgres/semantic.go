package postgres

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"strconv"
	"strings"
	"unicode/utf8"
)

//go:embed optional/gigachat.sql
var semanticSchema string

type Embedder interface {
	// Embed returns one vector per input text, in input order, on success.
	Embed(context.Context, []string) ([][]float32, error)
}
type SemanticSearch struct {
	store   *Store
	client  Embedder
	modelID string
}

func (s *Store) NewSemanticSearch(ctx context.Context, client Embedder, modelID string) (*SemanticSearch, error) {
	if strings.TrimSpace(modelID) == "" {
		return nil, fmt.Errorf("embedding model identifier is empty")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer rollbackTransaction(ctx, tx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(73492154)`); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, semanticSchema); err != nil {
		return nil, fmt.Errorf("initializing pgvector: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &SemanticSearch{store: s, client: client, modelID: modelID}, nil
}

const scopeSQL = ` FROM meetings m JOIN processing_tasks pt ON pt.meeting_id=m.id
 WHERE pt.status='completed' AND ($2::uuid IS NULL OR m.id=$2)
 AND (m.user_id=$1 OR EXISTS (SELECT 1 FROM meeting_shares ms WHERE ms.meeting_id=m.id AND ms.shared_with_user_id=$1))`

// Context indexes previously completed meetings on demand, including older uploads.
func (s *SemanticSearch) Context(ctx context.Context, user, meeting, question string) (string, error) {
	var scope any
	if meeting != "" {
		scope = meeting
	}
	for {
		var id, transcript string
		err := s.store.pool.QueryRow(ctx, `SELECT m.id::text, (SELECT content FROM transcripts WHERE meeting_id=m.id)`+scopeSQL+`
 AND NOT EXISTS (SELECT 1 FROM semantic_chunks c WHERE c.meeting_id=m.id AND c.model_id=$3) ORDER BY m.id LIMIT 1`, user, scope, s.modelID).Scan(&id, &transcript)
		if errors.Is(err, pgx.ErrNoRows) {
			break
		}
		if err != nil {
			return "", err
		}
		if err := s.IndexMeeting(ctx, id, transcript); err != nil {
			return "", err
		}
	}
	vec, err := s.client.Embed(ctx, []string{question})
	if err != nil {
		return "", err
	}
	if len(vec) != 1 || len(vec[0]) == 0 {
		return "", fmt.Errorf("embedding provider returned an empty query vector")
	}
	rows, err := s.store.pool.Query(ctx, `SELECT meeting_id::text,position,content FROM semantic_chunks
 WHERE model_id=$4 AND vector_dims(embedding)=$5 AND meeting_id IN (SELECT m.id`+scopeSQL+`) ORDER BY embedding <=> $3::halfvec,meeting_id,position LIMIT 5`, user, scope, vectorLiteral(vec[0]), s.modelID, len(vec[0]))
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var contextText strings.Builder
	for rows.Next() {
		var id, content string
		var pos int
		if err := rows.Scan(&id, &pos, &content); err != nil {
			return "", err
		}
		fmt.Fprintf(&contextText, "Встреча %s, фрагмент %d: %s\n", id, pos+1, content)
	}
	return contextText.String(), rows.Err()
}

func vectorLiteral(v []float32) string {
	var b strings.Builder
	b.WriteByte('[')
	for i, x := range v {
		if i != 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatFloat(float64(x), 'g', -1, 32))
	}
	b.WriteByte(']')
	return b.String()
}

func (s *SemanticSearch) IndexMeeting(ctx context.Context, id, transcript string) error {
	// Keep each input under the model's 512-token window even for byte-level tokens.
	var chunks []string
	for len(transcript) > 0 {
		end := min(480, len(transcript))
		if end < len(transcript) {
			for !utf8.RuneStart(transcript[end]) {
				end--
			}
			if space := strings.LastIndexAny(transcript[:end], " \n\t"); space > end/2 {
				end = space + 1
			}
		}
		chunks = append(chunks, transcript[:end])
		transcript = transcript[end:]
	}
	if len(chunks) == 0 {
		return fmt.Errorf("empty meeting transcript")
	}
	var vectors [][]float32
	for i := 0; i < len(chunks); i += 16 {
		inputs := chunks[i:min(i+16, len(chunks))]
		batch, err := s.client.Embed(ctx, inputs)
		if err != nil {
			return err
		}
		if len(batch) != len(inputs) {
			return fmt.Errorf("embedding batch at offset %d: got %d vectors, want %d", i, len(batch), len(inputs))
		}
		vectors = append(vectors, batch...)
	}
	tx, err := s.store.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer rollbackTransaction(ctx, tx)
	for i, chunk := range chunks {
		if len(vectors[i]) == 0 || len(vectors[i]) > 4000 {
			return fmt.Errorf("embedding dimension %d is outside pgvector halfvec range", len(vectors[i]))
		}
		if _, err := tx.Exec(ctx, `INSERT INTO semantic_chunks(meeting_id,model_id,position,content,embedding) VALUES($1,$2,$3,$4,$5::halfvec) ON CONFLICT DO NOTHING`, id, s.modelID, i, chunk, vectorLiteral(vectors[i])); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
