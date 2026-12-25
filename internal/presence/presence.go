// Package presence periodically records component heartbeats so operators can
// see live workers without depending solely on logs or NATS.
package presence

import (
	"context"
	"log/slog"
	"os"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Component names must match the worker_heartbeats table constraint.
const (
	Worker     = "worker"
	Outbox     = "outbox"
	Reconciler = "reconciler"
)

// Beater upserts one heartbeat row on an interval.
type Beater struct {
	pool      *pgxpool.Pool
	workerID  string
	component string
	version   string
	interval  time.Duration
	logger    *slog.Logger
	jobs      atomic.Int64
}

// New builds a Beater; interval defaults to 10 seconds when invalid.
func New(pool *pgxpool.Pool, component, workerID, version string, interval time.Duration, logger *slog.Logger) *Beater {
	if interval <= 0 {
		interval = 10 * time.Second
	}
	if workerID == "" {
		workerID = component + "-" + hostname()
	}
	return &Beater{pool: pool, workerID: workerID, component: component, version: version, interval: interval, logger: logger}
}

func hostname() string {
	h, err := os.Hostname()
	if err != nil || h == "" {
		return "unknown"
	}
	return h
}

// ID returns the configured worker identifier.
func (b *Beater) ID() string { return b.workerID }

// Inc increments the processed jobs counter written on the next beat.
func (b *Beater) Inc() { b.jobs.Add(1) }

// Run beats until ctx is cancelled.
func (b *Beater) Run(ctx context.Context) {
	if b == nil || b.pool == nil {
		return
	}
	beat := func() {
		c, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		_, err := b.pool.Exec(c, `INSERT INTO worker_heartbeats (worker_id, component, started_at, last_heartbeat_at, processed_jobs, version)
			VALUES ($1, $2, now(), now(), $3, $4)
			ON CONFLICT (worker_id) DO UPDATE SET last_heartbeat_at = now(), processed_jobs = EXCLUDED.processed_jobs, version = EXCLUDED.version`,
			b.workerID, b.component, b.jobs.Load(), b.version)
		if err != nil && ctx.Err() == nil && b.logger != nil {
			b.logger.Warn("presence heartbeat failed", "component", b.component, "worker_id", b.workerID, "error", err.Error())
		}
	}
	beat()
	t := time.NewTicker(b.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			beat()
		}
	}
}
