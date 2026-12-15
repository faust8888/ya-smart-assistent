package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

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

func TestYAMLOverridesDefaultsAndEnvironmentOverridesYAML(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("database_url: postgres://localhost/file\nworker_concurrency: 4\nclient_timeout: 7s\nspeech_provider: mock\nllm_provider: mock\nembedding_provider: none\nretry:\n  max_retries: 0\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CONFIG_FILE", path)
	t.Setenv("WORKER_CONCURRENCY", "6")
	t.Setenv("DATABASE_URL", "postgres://localhost/env")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DatabaseURL != "postgres://localhost/env" || cfg.WorkerConcurrency != 6 || cfg.ClientTimeout != 7*time.Second || cfg.Retry.MaxRetries != 0 || cfg.Retry.InitialBackoff != 250*time.Millisecond {
		t.Fatalf("unexpected merged configuration: %+v", cfg)
	}
}

func TestExplicitMissingConfigFails(t *testing.T) {
	t.Setenv("CONFIG_FILE", filepath.Join(t.TempDir(), "missing.yaml"))
	if _, err := Load(); err == nil {
		t.Fatal("expected missing file error")
	}
}

func TestInvalidRetryEnvironmentFails(t *testing.T) {
	t.Setenv("CONFIG_FILE", filepath.Join(t.TempDir(), "config.yaml"))
	if err := os.WriteFile(os.Getenv("CONFIG_FILE"), []byte("database_url: postgres://localhost/test\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RETRY_MAX_RETRIES", "-1")
	if _, err := Load(); err == nil {
		t.Fatal("expected invalid retry error")
	}
}
