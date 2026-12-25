// Command orbit-reconciler repairs stale deployments, settles cancelled ones
// and observes running workloads for drift and telemetry.
package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/orbit-platform/orbit/internal/bootstrap"
	"github.com/orbit-platform/orbit/internal/config"
	"github.com/orbit-platform/orbit/internal/platform/admin"
	"github.com/orbit-platform/orbit/internal/platform/observability"
	"github.com/orbit-platform/orbit/internal/presence"
	"github.com/orbit-platform/orbit/internal/reconciler"
)

func main() {
	cfg, err := config.Load("orbit-reconciler")
	if err != nil {
		slog.Error("configuration error", "error", err.Error())
		os.Exit(2)
	}
	logger := observability.NewLogger("orbit-reconciler", cfg.Environment, cfg.LogLevel, os.Stdout)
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
	beat := presence.New(core.Pool, presence.Reconciler, "", "dev", 10*time.Second, logger)
	go beat.Run(ctx)
	var ag reconciler.Agent
	if core.Agent != nil {
		ag = core.Agent
	}
	rec := reconciler.New(cfg, core.Pool, core.Deploys, ag, logger, metrics)
	adminErr := make(chan error, 1)
	go func() {
		adminErr <- admin.Serve(ctx, admin.Options{Addr: cfg.MetricsAddr, Token: cfg.MetricsToken, Metrics: metrics,
			Ready: func(c context.Context) error { return core.Pool.Ping(c) }})
	}()
	runErr := make(chan error, 1)
	go func() { runErr <- rec.Run(ctx) }()
	select {
	case <-ctx.Done():
	case err := <-runErr:
		if err != nil && !errors.Is(err, context.Canceled) {
			logger.Error("reconciler stopped with error", "error", err.Error())
			os.Exit(1)
		}
	case err := <-adminErr:
		if err != nil && ctx.Err() == nil {
			logger.Error("reconciler admin server stopped with error", "error", err.Error())
			os.Exit(1)
		}
	}
}
