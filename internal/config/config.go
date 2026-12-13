package config

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config contains runtime settings loaded from the process environment.
type Config struct {
	GigaCredentials, GigaScope, GigaModel, GigaCAFile string
	EmbeddingProvider, EmbeddingModel                 string
	DatabaseURL                                       string
	UserID                                            string
	WorkerConcurrency                                 int
	UploadDir                                         string
	MaxUploadBytes                                    int64
	SpeechProvider                                    string
	SpeechBaseURL                                     string
	SpeechAPIKey                                      string
	SpeechModel                                       string
	LLMProvider                                       string
	LLMBaseURL                                        string
	LLMAPIKey                                         string
	LLMModel                                          string
	ClientTimeout                                     time.Duration
	TaskRecoveryAfter                                 time.Duration
	PprofAddr                                         string
}

func Load() (Config, error) {
	provider := "mock"
	embeddingProvider := "none"
	if os.Getenv("GIGACHAT_CREDENTIALS") != "" {
		provider = "gigachat"
		embeddingProvider = "gigachat"
	}
	cfg := Config{
		GigaCAFile:        os.Getenv("GIGACHAT_CA_FILE"),
		EmbeddingProvider: strings.ToLower(strings.TrimSpace(envOr("EMBEDDING_PROVIDER", embeddingProvider))),
		EmbeddingModel:    envOr("EMBEDDING_MODEL", "Embeddings"),
		GigaCredentials:   os.Getenv("GIGACHAT_CREDENTIALS"), GigaScope: envOr("GIGACHAT_SCOPE", "GIGACHAT_API_PERS"), GigaModel: envOr("GIGACHAT_MODEL", "GigaChat-2-Pro"),
		DatabaseURL:       os.Getenv("DATABASE_URL"),
		UserID:            envOr("SMART_ASSISTANT_USER_ID", "local"),
		WorkerConcurrency: 2,
		UploadDir:         envOr("UPLOAD_DIR", "./data/uploads"),
		MaxUploadBytes:    100 << 20,
		SpeechProvider:    strings.ToLower(strings.TrimSpace(envOr("SPEECH_PROVIDER", provider))),
		SpeechBaseURL:     os.Getenv("SPEECH_BASE_URL"),
		SpeechAPIKey:      os.Getenv("SPEECH_API_KEY"),
		SpeechModel:       os.Getenv("SPEECH_MODEL"),
		LLMProvider:       strings.ToLower(strings.TrimSpace(envOr("LLM_PROVIDER", provider))),
		LLMBaseURL:        os.Getenv("LLM_BASE_URL"),
		LLMAPIKey:         os.Getenv("LLM_API_KEY"),
		LLMModel:          os.Getenv("LLM_MODEL"),
		PprofAddr:         strings.TrimSpace(os.Getenv("PPROF_ADDR")),
		ClientTimeout:     2 * time.Minute,
		TaskRecoveryAfter: 5 * time.Minute,
	}
	if cfg.EmbeddingProvider != "none" && cfg.EmbeddingProvider != "gigachat" {
		return Config{}, fmt.Errorf("EMBEDDING_PROVIDER должен быть none или gigachat")
	}
	if cfg.EmbeddingProvider == "gigachat" && strings.TrimSpace(cfg.GigaCredentials) == "" {
		return Config{}, fmt.Errorf("для EMBEDDING_PROVIDER=gigachat задайте GIGACHAT_CREDENTIALS")
	}
	if cfg.EmbeddingProvider == "gigachat" && strings.TrimSpace(cfg.EmbeddingModel) == "" {
		return Config{}, fmt.Errorf("задайте EMBEDDING_MODEL")
	}
	if cfg.DatabaseURL == "" {
		return Config{}, fmt.Errorf("переменная DATABASE_URL не задана")
	}
	if err := parsePositiveInt("WORKER_CONCURRENCY", &cfg.WorkerConcurrency); err != nil {
		return Config{}, err
	}
	if raw := os.Getenv("MAX_UPLOAD_BYTES"); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || parsed < 1 {
			return Config{}, fmt.Errorf("MAX_UPLOAD_BYTES должен быть положительным целым числом")
		}
		cfg.MaxUploadBytes = parsed
	}
	if raw := os.Getenv("CLIENT_TIMEOUT"); raw != "" {
		timeout, err := time.ParseDuration(raw)
		if err != nil || timeout <= 0 {
			return Config{}, fmt.Errorf("CLIENT_TIMEOUT должен быть положительной длительностью, например 30s или 2m")
		}
		cfg.ClientTimeout = timeout
	}
	if raw := os.Getenv("TASK_RECOVERY_AFTER"); raw != "" {
		after, err := time.ParseDuration(raw)
		if err != nil || after <= 0 {
			return Config{}, fmt.Errorf("TASK_RECOVERY_AFTER должен быть положительной длительностью, например 5m")
		}
		cfg.TaskRecoveryAfter = after
	}
	if cfg.TaskRecoveryAfter <= cfg.ClientTimeout || cfg.TaskRecoveryAfter-cfg.ClientTimeout < time.Minute {
		return Config{}, fmt.Errorf("TASK_RECOVERY_AFTER должен превышать CLIENT_TIMEOUT минимум на 1m")
	}
	if cfg.PprofAddr != "" {
		if err := validatePprofAddr(cfg.PprofAddr); err != nil {
			return Config{}, err
		}
	}
	if strings.EqualFold(strings.TrimSpace(cfg.LLMProvider), "openai-compatible") {
		if cfg.LLMBaseURL == "" || cfg.LLMModel == "" {
			return Config{}, fmt.Errorf("для LLM_PROVIDER=openai-compatible задайте LLM_BASE_URL и LLM_MODEL")
		}
	}
	if strings.EqualFold(strings.TrimSpace(cfg.SpeechProvider), "openai-audio") {
		if cfg.SpeechBaseURL == "" || cfg.SpeechModel == "" {
			return Config{}, fmt.Errorf("для SPEECH_PROVIDER=openai-audio задайте SPEECH_BASE_URL и SPEECH_MODEL")
		}
	}
	return cfg, nil
}

func validatePprofAddr(address string) error {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("PPROF_ADDR должен быть адресом loopback в формате host:port")
	}
	if !strings.EqualFold(host, "localhost") {
		ip := net.ParseIP(host)
		if ip == nil || !ip.IsLoopback() {
			return fmt.Errorf("PPROF_ADDR разрешён только на loopback-интерфейсе")
		}
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil || portNumber < 1 || portNumber > 65535 {
		return fmt.Errorf("PPROF_ADDR должен содержать TCP-порт от 1 до 65535")
	}
	return nil
}

func parsePositiveInt(name string, target *int) error {
	raw := os.Getenv(name)
	if raw == "" {
		return nil
	}
	parsed, err := strconv.Atoi(raw)
	if err != nil || parsed < 1 {
		return fmt.Errorf("%s должен быть положительным целым числом", name)
	}
	*target = parsed
	return nil
}

func envOr(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
