// Command orbit-api serves the Orbit HTTP API and runs the transactional
// outbox publisher that delivers committed domain events to JetStream.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/orbit-platform/orbit/internal/bootstrap"
	"github.com/orbit-platform/orbit/internal/config"
	"github.com/orbit-platform/orbit/internal/outbox"
	"github.com/orbit-platform/orbit/internal/platform/nats"
	"github.com/orbit-platform/orbit/internal/platform/observability"
	"github.com/orbit-platform/orbit/internal/presence"
	"github.com/orbit-platform/orbit/internal/server"
)

func main() {
	cfg, err := config.Load("orbit-api")
	if err != nil {
		slog.Error("configuration error", "error", err.Error())
		os.Exit(2)
	}
	logger := observability.NewLogger("orbit-api", cfg.Environment, cfg.LogLevel, os.Stdout)
	for _, w := range cfg.Warnings {
		logger.Warn("configuration warning", "warning", w)
	}
	metrics := observability.NewMetrics()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	core, err := bootstrap.Open(ctx, cfg, logger, metrics)
	if err != nil {
		logger.Error("startup failed", "error", err.Error())
		os.Exit(1)
	}
	defer core.Close()

	app, err := server.New(ctx, cfg, core.Pool, core.Redis, logger, metrics, core.Agent)
	if err != nil {
		logger.Error("api initialization failed", "error", err.Error())
		os.Exit(1)
	}

	// Outbox publisher: optional in development because the API remains useful
	// for reads while NATS is down; production exits so operators notice.
	nc, nerr := nats.Connect(ctx, cfg.NATSURL, cfg.NATSStream, logger)
	if nerr != nil {
		logger.Error("nats connection failed; outbox publisher disabled", "error", nerr.Error())
		if cfg.IsProduction() {
			os.Exit(1)
		}
	} else {
		pub := nats.NewPublisher(nc, metrics, logger)
		publisher := outbox.New(core.Pool, pub, cfg.OutboxBatchSize, cfg.OutboxPollEvery, metrics, logger)
		beat := presence.New(core.Pool, presence.Outbox, cfg.Service+"-outbox", "dev", 10*time.Second, logger)
		go beat.Run(ctx)
		go func() {
			if err := publisher.Run(ctx); err != nil && ctx.Err() == nil {
				logger.Error("outbox publisher stopped", "error", err.Error())
			}
		}()
		go func() {
			defer nc.Close(context.Background())
			<-ctx.Done()
		}()
	}

	if err := app.Run(ctx); err != nil {
		logger.Error("api stopped with error", "error", err.Error())
		os.Exit(1)
	}
}
