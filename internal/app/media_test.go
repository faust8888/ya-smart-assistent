package app

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"smart-assistent/internal/adapter/media"
	"smart-assistent/internal/domain"
)

type memoryChunks struct{ parts []domain.AudioChunk }

func (m *memoryChunks) PlanChunks(_ context.Context, _ string, ms, step int64) ([]domain.AudioChunk, error) {
	if len(m.parts) == 0 {
		for start := int64(0); start < ms; start += step {
			m.parts = append(m.parts, domain.AudioChunk{Position: len(m.parts), StartMS: start, EndMS: min(ms, start+step)})
		}
	}
	return append([]domain.AudioChunk(nil), m.parts...), nil
}
func (m *memoryChunks) SaveChunk(_ context.Context, _ string, p domain.AudioChunk) error {
	m.parts[p.Position] = p
	return nil
}
func (m *memoryChunks) Heartbeat(context.Context, string) error { return nil }

func TestVideoResumesAfterFragmentFailure(t *testing.T) {
	for _, tool := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " unavailable")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	path := os.Getenv("SMART_TEST_HOUR_VIDEO")
	step := time.Second
	want := 3
	if path == "" {
		path = filepath.Join(t.TempDir(), "meeting.mp4")
		if output, err := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-f", "lavfi", "-i", "anullsrc=r=16000:cl=mono", "-t", "2.5", "-c:a", "aac", path).CombinedOutput(); err != nil {
			t.Fatalf("fixture: %v %s", err, output)
		}
	} else {
		step = 5 * time.Minute
		want = 12
	}
	store := &memoryChunks{}
	calls := 0
	w := Worker{llm: &llmFake{}, speech: speechFunc(func(_ context.Context, path string) (string, error) {
		calls++
		if stat, err := os.Stat(path); err != nil || stat.Size() == 0 || filepath.Ext(path) != ".mp3" {
			t.Fatal("missing encoded audio")
		}
		if calls == 2 {
			return "", errors.New("temporary failure")
		}
		return "слова встречи", nil
	})}
	w.UseMedia(media.Audio{Timeout: time.Minute, Bitrate: "64k", ChunkMaxBytes: 20000000}, store, step)
	task := domain.ProcessingTask{MeetingID: "test", SourcePath: path}
	if _, _, err := w.transcribe(ctx, task); err == nil {
		t.Fatal("expected second request to fail")
	}
	text, parts, err := w.transcribe(ctx, task)
	if err != nil {
		t.Fatal(err)
	}
	if len(parts) != want || calls != want+1 || strings.Count(text, "слова встречи") != want {
		t.Fatalf("%d chunks, %d calls", len(parts), calls)
	}
	if summary, err := w.summarize(ctx, task.MeetingID, text, parts); err != nil || summary == "" {
		t.Fatalf("summary: %q, %v", summary, err)
	}
	for _, part := range store.parts {
		if part.Summary == "" {
			t.Fatal("missing saved summary")
		}
	}
}
