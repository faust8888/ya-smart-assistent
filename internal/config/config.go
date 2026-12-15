package config

import (
	"fmt"
	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/env/v2"
	"github.com/knadh/koanf/providers/file"
	"github.com/knadh/koanf/v2"
	"net"
	"os"
	"smart-assistent/internal/adapter/media"
	"smart-assistent/internal/clients/httpretry"
	"strconv"
	"strings"
	"time"
)

// Config is loaded once at startup, with environment overriding YAML and defaults.
type Config struct {
	Media             media.Audio      `koanf:"media"`
	GigaCredentials   string           `koanf:"gigachat_credentials"`
	GigaScope         string           `koanf:"gigachat_scope"`
	GigaModel         string           `koanf:"gigachat_model"`
	GigaCAFile        string           `koanf:"gigachat_ca_file"`
	EmbeddingProvider string           `koanf:"embedding_provider"`
	EmbeddingModel    string           `koanf:"embedding_model"`
	DatabaseURL       string           `koanf:"database_url"`
	UserID            string           `koanf:"smart_assistant_user_id"`
	WorkerConcurrency int              `koanf:"worker_concurrency"`
	UploadDir         string           `koanf:"upload_dir"`
	MaxUploadBytes    int64            `koanf:"max_upload_bytes"`
	SpeechProvider    string           `koanf:"speech_provider"`
	SpeechBaseURL     string           `koanf:"speech_base_url"`
	SpeechAPIKey      string           `koanf:"speech_api_key"`
	SpeechModel       string           `koanf:"speech_model"`
	LLMProvider       string           `koanf:"llm_provider"`
	LLMBaseURL        string           `koanf:"llm_base_url"`
	LLMAPIKey         string           `koanf:"llm_api_key"`
	LLMModel          string           `koanf:"llm_model"`
	ClientTimeout     time.Duration    `koanf:"client_timeout"`
	TaskRecoveryAfter time.Duration    `koanf:"task_recovery_after"`
	PprofAddr         string           `koanf:"pprof_addr"`
	Retry             httpretry.Config `koanf:"retry"`
}

func Load() (Config, error) {
	k := koanf.New(".")
	path := os.Getenv("CONFIG_FILE")
	explicit := path != ""
	if !explicit {
		path = "config.yaml"
	}
	if _, err := os.Stat(path); err == nil {
		if err := k.Load(file.Provider(path), yaml.Parser()); err != nil {
			return Config{}, fmt.Errorf("loading config %s: %w", path, err)
		}
	} else if explicit || !os.IsNotExist(err) {
		return Config{}, fmt.Errorf("reading config %s: %w", path, err)
	}
	keys := map[string]string{
		"MEDIA_ENABLED":             "media.enabled",
		"MEDIA_CHUNK_DURATION":      "media.chunk_duration",
		"MEDIA_CHUNK_MAX_BYTES":     "media.chunk_max_bytes",
		"MEDIA_AUDIO_BITRATE":       "media.audio_bitrate",
		"MEDIA_PREPARATION_TIMEOUT": "media.preparation_timeout",
		"GIGACHAT_CREDENTIALS":      "gigachat_credentials",
		"GIGACHAT_SCOPE":            "gigachat_scope",
		"GIGACHAT_MODEL":            "gigachat_model",
		"GIGACHAT_CA_FILE":          "gigachat_ca_file",
		"EMBEDDING_PROVIDER":        "embedding_provider",
		"EMBEDDING_MODEL":           "embedding_model",
		"DATABASE_URL":              "database_url",
		"SMART_ASSISTANT_USER_ID":   "smart_assistant_user_id",
		"WORKER_CONCURRENCY":        "worker_concurrency",
		"UPLOAD_DIR":                "upload_dir",
		"MAX_UPLOAD_BYTES":          "max_upload_bytes",
		"SPEECH_PROVIDER":           "speech_provider",
		"SPEECH_BASE_URL":           "speech_base_url",
		"SPEECH_API_KEY":            "speech_api_key",
		"SPEECH_MODEL":              "speech_model",
		"LLM_PROVIDER":              "llm_provider",
		"LLM_BASE_URL":              "llm_base_url",
		"LLM_API_KEY":               "llm_api_key",
		"LLM_MODEL":                 "llm_model",
		"CLIENT_TIMEOUT":            "client_timeout",
		"TASK_RECOVERY_AFTER":       "task_recovery_after",
		"PPROF_ADDR":                "pprof_addr",
		"RETRY_MAX_RETRIES":         "retry.max_retries",
		"RETRY_INITIAL_BACKOFF":     "retry.initial_backoff",
		"RETRY_MAX_RETRY_AFTER":     "retry.max_retry_after",
		"RETRY_MAX_DISCARDED_BODY":  "retry.max_discarded_body",
	}
	if err := k.Load(env.Provider(".", env.Opt{TransformFunc: func(key, value string) (string, any) {
		return keys[key], value
	}}), nil); err != nil {
		return Config{}, fmt.Errorf("loading environment: %w", err)
	}
	cfg := Config{
		Media:  media.Audio{Enabled: true, ChunkDuration: 5 * time.Minute, ChunkMaxBytes: 20000000, Bitrate: "64k", Timeout: 15 * time.Minute},
		UserID: "local", UploadDir: "./data/uploads", WorkerConcurrency: 2, MaxUploadBytes: 2 << 30,
		GigaScope: "GIGACHAT_API_PERS", GigaModel: "GigaChat-2-Pro", EmbeddingModel: "Embeddings",
		ClientTimeout: 2 * time.Minute, TaskRecoveryAfter: 5 * time.Minute, Retry: httpretry.DefaultConfig(),
	}
	if err := k.Unmarshal("", &cfg); err != nil {
		return Config{}, fmt.Errorf("invalid configuration types")
	}
	provider, embedding := "mock", "none"
	if strings.TrimSpace(cfg.GigaCredentials) != "" {
		provider, embedding = "gigachat", "gigachat"
	}
	if !k.Exists("speech_provider") {
		cfg.SpeechProvider = provider
	}
	if !k.Exists("llm_provider") {
		cfg.LLMProvider = provider
	}
	if !k.Exists("embedding_provider") {
		cfg.EmbeddingProvider = embedding
	}
	cfg.SpeechProvider = strings.ToLower(strings.TrimSpace(cfg.SpeechProvider))
	cfg.LLMProvider = strings.ToLower(strings.TrimSpace(cfg.LLMProvider))
	cfg.EmbeddingProvider = strings.ToLower(strings.TrimSpace(cfg.EmbeddingProvider))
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
	if cfg.WorkerConcurrency < 1 || cfg.MaxUploadBytes < 1 || cfg.ClientTimeout <= 0 {
		return Config{}, fmt.Errorf("worker_concurrency, max_upload_bytes and client_timeout must be positive")
	}
	if err := cfg.Media.Validate(); err != nil {
		return Config{}, err
	}
	if err := cfg.Retry.Validate(); err != nil {
		return Config{}, err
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
