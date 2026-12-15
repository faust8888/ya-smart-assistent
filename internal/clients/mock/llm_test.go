package mock

import (
	"context"
	"strings"
	"testing"
)

func TestLLMSummarizeTrimsAndUsesFirstSentence(t *testing.T) {
	summary, err := NewLLM().Summarize(context.Background(), "  Delivery is Friday. More discussion follows.  ")
	if err != nil {
		t.Fatalf("Summarize() error = %v", err)
	}
	if summary != "Тестовая выжимка: Delivery is Friday." {
		t.Fatalf("Summarize() = %q, want first sentence", summary)
	}
}

func TestLLMSummarizeRejectsEmptyTranscript(t *testing.T) {
	if _, err := NewLLM().Summarize(context.Background(), " \n "); err == nil {
		t.Fatal("Summarize() succeeded for empty transcript")
	}
}

func TestLLMAnswerIncludesQuestionAndMeetingContext(t *testing.T) {
	answer, err := NewLLM().Answer(context.Background(), " Friday is the deadline. ", "  When is delivery?  ")
	if err != nil {
		t.Fatalf("Answer() error = %v", err)
	}
	if !strings.Contains(answer, "When is delivery?") || !strings.Contains(answer, "Friday is the deadline.") {
		t.Fatalf("Answer() = %q, want question and context", answer)
	}
}

func TestLLMAnswerRejectsEmptyQuestion(t *testing.T) {
	if _, err := NewLLM().Answer(context.Background(), "meeting context", " \t "); err == nil {
		t.Fatal("Answer() succeeded for empty question")
	}
}

func TestLLMMethodsHonorCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	llm := NewLLM()
	if _, err := llm.Summarize(ctx, "Transcript."); err != context.Canceled {
		t.Fatalf("Summarize() error = %v, want context.Canceled", err)
	}
	if _, err := llm.Answer(ctx, "Context.", "Question?"); err != context.Canceled {
		t.Fatalf("Answer() error = %v, want context.Canceled", err)
	}
}

func TestLLMTruncatesRussianTextAtCharacterBoundaries(t *testing.T) {
	text := "Я " + strings.Repeat("ё", 501)
	llm := NewLLM()
	summary, err := llm.Summarize(context.Background(), text)
	if err != nil || summary != "Тестовая выжимка: Я "+strings.Repeat("ё", 278)+"…" {
		t.Fatalf("unexpected summary %q, err %v", summary, err)
	}
	answer, err := llm.Answer(context.Background(), text, "Когда?")
	if err != nil || !strings.HasSuffix(answer, "Я "+strings.Repeat("ё", 498)+"…") {
		t.Fatalf("unexpected answer %q, err %v", answer, err)
	}
}
