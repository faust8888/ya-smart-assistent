package mock

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSpeechTranscribeReadsAndTrimsTextFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "transcript.txt")
	if err := os.WriteFile(path, []byte("  Team agreed on Friday.\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	transcript, err := NewSpeech().Transcribe(context.Background(), path)
	if err != nil {
		t.Fatalf("Transcribe() error = %v", err)
	}
	if transcript != "Team agreed on Friday." {
		t.Fatalf("Transcribe() = %q, want trimmed transcript", transcript)
	}
}

func TestSpeechTranscribeRejectsEmptyTextFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "empty.txt")
	if err := os.WriteFile(path, []byte(" \n\t "), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewSpeech().Transcribe(context.Background(), path); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Fatalf("Transcribe() error = %v, want empty transcript error", err)
	}
}

func TestSpeechTranscribeUsesPreparedTranscriptForAudio(t *testing.T) {
	transcript, err := NewSpeech().Transcribe(context.Background(), filepath.Join(t.TempDir(), "meeting.mp3"))
	if err != nil {
		t.Fatalf("Transcribe() error = %v", err)
	}
	if !strings.Contains(transcript, "Тестовая встреча") {
		t.Fatalf("Transcribe() = %q, want prepared test transcript", transcript)
	}
}

func TestSpeechTranscribeHonorsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := NewSpeech().Transcribe(ctx, "meeting.mp3"); err != context.Canceled {
		t.Fatalf("Transcribe() error = %v, want context.Canceled", err)
	}
}
