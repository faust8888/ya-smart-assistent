package postgres

import (
	"context"
	"strings"
	"testing"

	"smart-assistent/internal/domain"
)

type fixtureEmbedder struct{}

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
	if _, ok, err := store.ClaimNextTask(ctx); err != nil || !ok {
		t.Fatalf("claim: %v, %v", ok, err)
	}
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
