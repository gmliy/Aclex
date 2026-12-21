package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/gmliy/aclex/apps/api/pkg/config"
	"github.com/gmliy/aclex/apps/api/pkg/database"
	"github.com/gmliy/aclex/apps/api/pkg/queue"
	"github.com/gmliy/aclex/apps/api/pkg/scheduler"
)

func main() {
	cfg := config.Load()
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: config.ParseLogLevel(cfg.LogLevel)}))
	if err := cfg.ValidateForService("scheduler"); err != nil {
		logger.Error("invalid production configuration", "error", err)
		os.Exit(1)
	}

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	db, err := database.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		logger.Error("scheduler failed to connect to postgres", "error", err)
		os.Exit(1)
	}
	defer db.Close()

	q, err := queue.Connect(ctx, cfg.RedisURL)
	if err != nil {
		logger.Error("scheduler failed to connect to redis", "error", err)
		os.Exit(1)
	}
	defer q.Close()

	runner := scheduler.NewRunner(cfg, db, q, logger)
	runner.Start(ctx)
}
