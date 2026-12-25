// Command orbit-worker consumes deployment.requested/cancelled events and
// drives builds, pushes, runtime applies and readiness observation.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/orbit-platform/orbit/internal/bootstrap"
	"github.com/orbit-platform/orbit/internal/config"
	"github.com/orbit-platform/orbit/internal/events"
	"github.com/orbit-platform/orbit/internal/platform/admin"
	"github.com/orbit-platform/orbit/internal/platform/nats"
	"github.com/orbit-platform/orbit/internal/platform/observability"
	"github.com/orbit-platform/orbit/internal/presence"
	"github.com/orbit-platform/orbit/internal/worker"
)

func main() {
	cfg, err := config.Load("orbit-worker")
	if err != nil {
		slog.Error("configuration error", "error", err.Error())
		os.Exit(2)
	}
	logger := observability.NewLogger("orbit-worker", cfg.Environment, cfg.LogLevel, os.Stdout)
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

	beat := presence.New(core.Pool, presence.Worker, "", "dev", 10*time.Second, logger)
	go beat.Run(ctx)

	var ag worker.Agent
	if core.Agent != nil {
		ag = core.Agent
	}
	wsvc := worker.New(cfg, core.Deploys, ag, core.Cipher, beat.ID(), logger, metrics)

	nc, err := nats.Connect(ctx, cfg.NATSURL, cfg.NATSStream, logger)
	if err != nil {
		logger.Error("nats connection failed", "error", err.Error())
		os.Exit(1)
	}
	defer func() { _ = nc.Close(context.Background()) }()

	handler := func(hctx context.Context, msg nats.Message) error {
		var p struct {
			DeploymentID string `json:"deployment_id"`
		}
		if err := json.Unmarshal(msg.Envelope.Payload, &p); err != nil {
			return nats.ErrPermanent
		}
		id, err := uuid.Parse(p.DeploymentID)
		if err != nil {
			return nats.ErrPermanent
		}
		if msg.Envelope.EventType == events.TypeDeploymentCancelled {
			return wsvc.HandleCancelled(hctx, id)
		}
		return wsvc.HandleRequested(hctx, id)
	}
	consumer, err := nats.NewConsumer(ctx, nc, nats.ConsumerOptions{
		Stream: cfg.NATSStream, Durable: "orbit-worker",
		Subjects:    []string{nats.SubjectDeploymentRequested, nats.SubjectDeploymentCancelled},
		Concurrency: cfg.WorkerConcurrency, AckWait: cfg.WorkerAckWait, MaxDeliver: cfg.WorkerMaxDeliver,
		DLQSubject: cfg.NATSDLQSubject, DrainTimeout: cfg.ShutdownWindow,
	}, handler, metrics, logger)
	if err != nil {
		logger.Error("consumer setup failed", "error", err.Error())
		os.Exit(1)
	}
	adminErr := make(chan error, 1)
	go func() {
		adminErr <- admin.Serve(ctx, admin.Options{Addr: cfg.MetricsAddr, Token: cfg.MetricsToken, Metrics: metrics,
			Ready: func(c context.Context) error { return core.Pool.Ping(c) }})
	}()
	runErr := make(chan error, 1)
	go func() { runErr <- consumer.Run(ctx) }()
	select {
	case <-ctx.Done():
	case err := <-runErr:
		if err != nil && !errors.Is(err, context.Canceled) {
			logger.Error("worker stopped with error", "error", err.Error())
			os.Exit(1)
		}
	case err := <-adminErr:
		if err != nil && ctx.Err() == nil {
			logger.Error("worker admin server stopped with error", "error", err.Error())
			os.Exit(1)
		}
	}
}
