package main

import (
	"context"
	"github.com/tokpath/tokstudio/backend/internal/platform/db"
	"github.com/tokpath/tokstudio/backend/internal/platform/logx"
	"github.com/tokpath/tokstudio/backend/internal/platform/otelx"
	"github.com/tokpath/tokstudio/backend/internal/portal"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--healthcheck" {
		if portal.Healthcheck(os.Getenv("TOKENHUB_WORKER_HTTP_ADDR"), "8081") {
			return
		}
		os.Exit(1)
	}
	cfg, err := portal.LoadConfig()
	if err != nil {
		panic(logx.ErrorMessage(err))
	}
	logger := logx.New(cfg.LogLevel, os.Stdout)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	telemetryShutdown, err := otelx.Setup(ctx, "tokenhub-worker", cfg.OTELEndpoint)
	if err != nil {
		logger.Fatal().Str("error", logx.ErrorMessage(err)).Msg("telemetry_configuration_failed")
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = telemetryShutdown(cleanup)
	}()
	gdb, err := db.Open(cfg.DatabaseURL)
	if err != nil {
		logger.Fatal().Str("error", logx.ErrorMessage(err)).Msg("postgres_open_failed")
	}
	if len(os.Args) == 3 && os.Args[1] == "--read-model-diagnostic" {
		readCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		store, err := portal.NewObjectStore(readCtx, cfg)
		if err != nil {
			logger.Fatal().Msg("diagnostic_store_unavailable")
		}
		if err := portal.ReadModelDiagnostic(readCtx, gdb, store, os.Args[2], os.Stdout); err != nil {
			logger.Fatal().Str("error", logx.ErrorMessage(err)).Msg("model_diagnostic_read_failed")
		}
		return
	}
	application, err := portal.New(ctx, cfg, gdb)
	if err != nil {
		logger.Fatal().Str("error", logx.ErrorMessage(err)).Msg("worker_not_ready")
	}
	defer application.Close()
	if len(os.Args) == 2 && os.Args[1] == "--release-check" {
		check, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		if err := application.ReleaseCheck(check); err != nil {
			logger.Fatal().Str("error", logx.ErrorMessage(err)).Msg("release_check_failed")
		}
		logger.Info().Msg("release_check_passed")
		return
	}
	addr := os.Getenv("TOKENHUB_WORKER_HTTP_ADDR")
	if addr == "" {
		addr = ":8081"
	}
	server := &http.Server{Addr: addr, Handler: application.InternalRouter(), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second}
	go func() {
		if e := server.ListenAndServe(); e != nil && e != http.ErrServerClosed {
			logger.Error().Msg("worker_health_listener_failed")
			stop()
		}
	}()
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(cleanup)
	}()
	concurrency, _ := strconv.Atoi(os.Getenv("TOKENHUB_WORKER_CONCURRENCY"))
	logger.Info().Msg("worker_ready")
	application.RunWorker(ctx, concurrency, func(kind string, _ error) {
		logger.Error().Str("task", kind).Msg("worker_task_requires_retry_or_review")
	})
}
