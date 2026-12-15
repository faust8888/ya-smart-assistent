package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"smart-assistent/internal/adapter/filesystem"
	"smart-assistent/internal/adapter/postgres"
	"smart-assistent/internal/app"
	"smart-assistent/internal/cli"
	"smart-assistent/internal/clients"
	"smart-assistent/internal/clients/gigachat"
	"smart-assistent/internal/clients/openai_compatible"
	"smart-assistent/internal/config"
	"smart-assistent/internal/profiling"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	slog.SetDefault(logger)
	if cli.HelpRequested(os.Args[1:]) {
		cli.PrintUsage(os.Stdout)
		logger.Info("application stopped", "reason", "help requested")
		return
	}

	if err := run(logger, os.Args[1:]); err != nil {
		if errors.Is(err, context.Canceled) {
			logger.Info("application stopped", "reason", "context canceled")
			return
		}
		logger.Error("application failed", "error", err)
		fmt.Fprintln(os.Stderr, cli.UserFacingError(err))
		os.Exit(1)
	}
	logger.Info("application stopped")
}

func run(logger *slog.Logger, args []string) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	var giga *gigachat.Client
	if cfg.LLMProvider == "gigachat" || cfg.SpeechProvider == "gigachat" || cfg.EmbeddingProvider == "gigachat" {
		giga, err = gigachat.NewWithEmbeddingModel(cfg.GigaCredentials, cfg.GigaScope, cfg.GigaModel, cfg.EmbeddingModel, cfg.GigaCAFile, cfg.ClientTimeout, cfg.Retry)
		if err != nil {
			return err
		}
	}
	var speechClient app.SpeechClient = giga
	if cfg.SpeechProvider != "gigachat" {
		speechClient, err = clients.NewSpeech(cfg.SpeechProvider, clients.SpeechOptions{Retry: &cfg.Retry, BaseURL: cfg.SpeechBaseURL, APIKey: cfg.SpeechAPIKey, Model: cfg.SpeechModel})
		if err != nil {
			return err
		}
	}
	var llmClient app.LLMClient = giga
	if cfg.LLMProvider != "gigachat" {
		llmClient, err = clients.NewLLM(cfg.LLMProvider, clients.LLMOptions{Retry: &cfg.Retry, BaseURL: cfg.LLMBaseURL, APIKey: cfg.LLMAPIKey, Model: cfg.LLMModel})
		if err != nil {
			return err
		}
	}
	speechClient = clients.WithSpeechTimeout(speechClient, cfg.ClientTimeout)
	llmClient = clients.WithLLMTimeout(llmClient, cfg.ClientTimeout)
	logger.Info("external clients configured", "speech_provider", cfg.SpeechProvider, "llm_provider", cfg.LLMProvider, "request_timeout", cfg.ClientTimeout)
	fileStorage, err := filesystem.New(cfg.UploadDir, cfg.MaxUploadBytes)
	if err != nil {
		return err
	}

	rootContext, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if cfg.PprofAddr != "" {
		profiler, err := profiling.Start(cfg.PprofAddr, logger)
		if err != nil {
			return err
		}
		defer func() {
			shutdownContext, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := profiler.Shutdown(shutdownContext); err != nil {
				logger.Error("pprof server shutdown failed", "error", err)
			}
		}()
	}
	openContext, cancel := context.WithTimeout(rootContext, 10*time.Second)
	store, err := postgres.Open(openContext, cfg.DatabaseURL)
	cancel()
	if err != nil {
		return err
	}
	defer store.Close()
	if giga != nil {
		giga.UseAttachmentCleanup(store, logger)
	}
	identity := app.LLMIdentity{Provider: cfg.LLMProvider, Endpoint: cfg.LLMBaseURL, Model: cfg.LLMModel, PromptVersion: openai_compatible.PromptVersion, Parameters: "{}"}
	if cfg.LLMProvider == "gigachat" {
		identity.Endpoint, identity.Model = "https://api.giga.chat/v1", cfg.GigaModel
	}
	llmClient = app.WithLLMOperations(store, llmClient, identity, cfg.ClientTimeout)

	worker := app.NewWorker(store, fileStorage, speechClient, llmClient, logger, 500*time.Millisecond, cfg.TaskRecoveryAfter)
	if giga != nil {
		worker.UseRemoteFileCleanup(gigachat.Provider, store, giga)
	}
	if cfg.Media.Enabled {
		worker.UseMedia(cfg.Media, store, cfg.Media.ChunkDuration)
	}
	service := app.NewService(store, fileStorage, llmClient, logger)
	service.UseLLMOperations(store)
	if cfg.EmbeddingProvider == "gigachat" {
		setupCtx, stopSetup := context.WithTimeout(rootContext, 10*time.Second)
		search, err := store.NewSemanticSearch(setupCtx, giga, "gigachat:"+cfg.EmbeddingModel)
		stopSetup()
		if err != nil {
			return err
		}
		service.UseContextSearch(search)
		worker.UseTranscriptIndex(search)
	}
	runner := cli.Runner{
		Service:       service,
		Worker:        worker,
		Concurrency:   cfg.WorkerConcurrency,
		DefaultUserID: cfg.UserID,
		Logger:        logger,
		Out:           os.Stdout,
		Err:           os.Stderr,
		In:            os.Stdin,
	}
	return runner.Run(rootContext, args)
}
