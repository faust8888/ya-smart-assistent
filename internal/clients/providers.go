package clients

import (
	"fmt"
	"strings"

	"smart-assistent/internal/app"
	"smart-assistent/internal/clients/mock"
	"smart-assistent/internal/clients/openai_audio"
	"smart-assistent/internal/clients/openai_compatible"
)

type SpeechOptions struct {
	BaseURL string
	APIKey  string
	Model   string
}

func NewSpeech(provider string, options SpeechOptions) (app.SpeechClient, error) {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "mock":
		return mock.NewSpeech(), nil
	case "openai-audio":
		return openai_audio.New(options.BaseURL, options.APIKey, options.Model)
	default:
		return nil, fmt.Errorf("speech provider %q is not configured; available providers: mock, openai-audio", provider)
	}
}

type LLMOptions struct {
	BaseURL string
	APIKey  string
	Model   string
}

func NewLLM(provider string, options LLMOptions) (app.LLMClient, error) {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "mock":
		return mock.NewLLM(), nil
	case "openai-compatible":
		return openai_compatible.New(options.BaseURL, options.APIKey, options.Model)
	default:
		return nil, fmt.Errorf("LLM provider %q is not configured; available providers: mock, openai-compatible", provider)
	}
}
