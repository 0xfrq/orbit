// Command orbit-agent runs the authenticated gRPC runtime adapter that
// applies Orbit workloads to Kubernetes with server-side apply.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/orbit-platform/orbit/internal/agent"
	"github.com/orbit-platform/orbit/internal/config"
	"github.com/orbit-platform/orbit/internal/platform/admin"
	"github.com/orbit-platform/orbit/internal/platform/observability"
)

func main() {
	cfg, err := config.Load("orbit-agent")
	if err != nil {
		slog.Error("configuration error", "error", err.Error())
		os.Exit(2)
	}
	logger := observability.NewLogger("orbit-agent", cfg.Environment, cfg.LogLevel, os.Stdout)
	for _, w := range cfg.Warnings {
		logger.Warn("configuration warning", "warning", w)
	}
	metrics := observability.NewMetrics()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	kube, err := agent.NewKube(cfg.KubeConfig, cfg.NamespacePrefix, "", "", logger)
	if err != nil {
		logger.Error("kubernetes client setup failed", "error", err.Error())
		os.Exit(1)
	}
	go func() {
		// Best-effort startup readiness log; operations fail loudly if the API
		// server is unreachable later.
		c, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if err := kube.Ready(c); err != nil {
			logger.Warn("kubernetes API is not reachable; agent gRPC will still start", "error", err.Error())
		}
	}()
	adminErr := make(chan error, 1)
	go func() {
		adminErr <- admin.Serve(ctx, admin.Options{Addr: cfg.MetricsAddr, Token: cfg.MetricsToken, Metrics: metrics,
			Ready: func(c context.Context) error { return kube.Ready(c) }})
	}()
	startErr := make(chan error, 1)
	go func() {
		startErr <- agent.Start(ctx, kube, agent.ServerOptions{
			ListenAddr: cfg.AgentListenAddr, Token: cfg.AgentToken, TLSCert: cfg.AgentTLSCert, TLSKey: cfg.AgentTLSKey,
			AllowNoTLS: !cfg.IsProduction(), Logger: logger, Metrics: metrics,
		})
	}()
	select {
	case <-ctx.Done():
	case err := <-startErr:
		if err != nil && ctx.Err() == nil {
			logger.Error("agent stopped with error", "error", err.Error())
			os.Exit(1)
		}
	case err := <-adminErr:
		if err != nil && ctx.Err() == nil {
			logger.Error("agent admin server stopped with error", "error", err.Error())
			os.Exit(1)
		}
	}
}
