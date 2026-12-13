package config

import "testing"

func TestEmbeddingProviderCanDifferFromLLMProvider(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://localhost/test")
	t.Setenv("GIGACHAT_CREDENTIALS", "test-credentials")
	t.Setenv("EMBEDDING_PROVIDER", "gigachat")
	t.Setenv("EMBEDDING_MODEL", "EmbeddingsGigaR")
	t.Setenv("LLM_PROVIDER", "mock")
	t.Setenv("SPEECH_PROVIDER", "mock")

	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.EmbeddingProvider != "gigachat" || cfg.EmbeddingModel != "EmbeddingsGigaR" || cfg.LLMProvider != "mock" || cfg.SpeechProvider != "mock" {
		t.Fatalf("independent providers were not retained: %+v", cfg)
	}
}
