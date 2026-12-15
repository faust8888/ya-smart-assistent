package postgres

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"smart-assistent/internal/domain"
)

type fixtureEmbedder struct{}

type embedderFunc func(context.Context, []string) ([][]float32, error)

func (f embedderFunc) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	return f(ctx, texts)
}

func TestIndexMeetingRejectsMismatchedEmbeddingBatch(t *testing.T) {
	for _, tc := range []struct {
		name   string
		offset int
		delta  int
	}{
		{name: "first batch missing vector", offset: 0, delta: -1},
		{name: "first batch extra vector", offset: 0, delta: 1},
		{name: "final batch missing vector", offset: 16, delta: -1},
		{name: "final batch extra vector", offset: 16, delta: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			client := embedderFunc(func(_ context.Context, texts []string) ([][]float32, error) {
				offset := calls * 16
				calls++
				wantInputs := 16
				if offset == 16 {
					wantInputs = 1
				}
				if len(texts) != wantInputs {
					t.Fatalf("batch at offset %d: got %d texts, want %d", offset, len(texts), wantInputs)
				}
				count := len(texts)
				if offset == tc.offset {
					count += tc.delta
				}
				return make([][]float32, count), nil
			})
			// No store is needed: invalid batches must be rejected before database access.
			search := &SemanticSearch{client: client}
			err := search.IndexMeeting(context.Background(), "fixture", strings.Repeat("a", 480*17))
			wantInputs := 16
			if tc.offset == 16 {
				wantInputs = 1
			}
			wantErr := fmt.Sprintf("embedding batch at offset %d: got %d vectors, want %d", tc.offset, wantInputs+tc.delta, wantInputs)
			if err == nil || err.Error() != wantErr {
				t.Fatalf("error = %v, want %q", err, wantErr)
			}
			if calls != tc.offset/16+1 {
				t.Fatalf("got %d embedding calls, want %d", calls, tc.offset/16+1)
			}
		})
	}
}

type sizedEmbedder int

func (e sizedEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	vectors := make([][]float32, len(texts))
	for i := range texts {
		vectors[i] = make([]float32, int(e))
		vectors[i][0] = 1
	}
	return vectors, nil
}

func (fixtureEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	vectors := make([][]float32, len(texts))
	for i := range texts {
		vectors[i] = make([]float32, 1024)
		vectors[i][0] = 1
	}
	return vectors, nil
}
func TestSemanticContextHonorsSharingAndRevocation(t *testing.T) {
	ctx, store := newTestStore(t)
	var available bool
	if err := store.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_available_extensions WHERE name='vector')`).Scan(&available); err != nil {
		t.Fatal(err)
	}
	if !available {
		t.Skip("install pgvector for semantic search integration test")
	}
	search, err := store.NewSemanticSearch(ctx, fixtureEmbedder{}, "fixture:model")
	if err != nil {
		t.Fatal(err)
	}
	owner, _, err := store.EnsureUser(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	viewer, _, err := store.EnsureUser(ctx, "bob")
	if err != nil {
		t.Fatal(err)
	}
	m, err := store.CreateMeetingWithTask(ctx, owner.ID, domain.UploadedFile{Path: "fixture.txt"})
	if err != nil {
		t.Fatal(err)
	}
	task, ok, err := store.ClaimNextTask(ctx)
	if err != nil || !ok {
		t.Fatalf("claim: %v, %v", ok, err)
	}
	ctx = domain.WithAttempt(ctx, task.Attempt)
	if err := store.SaveTranscript(ctx, m.ID, "Перенесли релиз на март"); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveSummary(ctx, m.ID, "Релиз в марте"); err != nil {
		t.Fatal(err)
	}
	if err := store.CompleteTask(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	check := func(user string, allowed bool) {
		t.Helper()
		for _, scope := range []string{"", m.ID} {
			result, err := search.Context(ctx, user, scope, "Когда релиз?")
			if err != nil || allowed && !strings.Contains(result, "на март") || !allowed && result != "" {
				t.Fatalf("context=%q err=%v", result, err)
			}
		}
	}
	check(owner.ID, true)
	check(viewer.ID, false)
	if err := store.ShareMeeting(ctx, owner.ID, m.ID, viewer.ID); err != nil {
		t.Fatal(err)
	}
	check(viewer.ID, true)
	if err := store.UnshareMeeting(ctx, owner.ID, m.ID, viewer.ID); err != nil {
		t.Fatal(err)
	}
	check(viewer.ID, false)

	otherModel, err := store.NewSemanticSearch(ctx, sizedEmbedder(2560), "fixture:larger-model")
	if err != nil {
		t.Fatal(err)
	}
	contextText, err := otherModel.Context(ctx, owner.ID, m.ID, "Когда релиз?")
	if err != nil || !strings.Contains(contextText, "на март") {
		t.Fatalf("larger model context = %q, err = %v", contextText, err)
	}
	var modelCount int
	if err := store.pool.QueryRow(ctx, `SELECT count(DISTINCT model_id) FROM semantic_chunks WHERE meeting_id=$1`, m.ID).Scan(&modelCount); err != nil || modelCount != 2 {
		t.Fatalf("indexed models = %d, err = %v", modelCount, err)
	}
}
