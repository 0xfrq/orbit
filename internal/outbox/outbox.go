// Package outbox implements the transactional outbox publisher. Rows inserted
// in the same transaction as deployment state changes are published to NATS
// JetStream at least once; JetStream deduplicates by Nats-Msg-Id for the
// duplicate window, and consumers are idempotent regardless.
package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/orbit-platform/orbit/internal/platform/nats"
	"github.com/orbit-platform/orbit/internal/platform/observability"
)

// Publisher drains unpublished outbox rows in bounded batches.
type Publisher struct {
	pool    *pgxpool.Pool
	pub     *nats.Publisher
	batch   int
	poll    time.Duration
	metrics *observability.Metrics
	logger  *slog.Logger
	// Retain is how long published rows and dedupe records are kept.
	Retain time.Duration
}

// New builds a Publisher.
func New(pool *pgxpool.Pool, pub *nats.Publisher, batch int, poll time.Duration, metrics *observability.Metrics, logger *slog.Logger) *Publisher {
	if batch < 1 {
		batch = 50
	}
	if batch > 500 {
		batch = 500
	}
	if poll <= 0 {
		poll = 500 * time.Millisecond
	}
	return &Publisher{pool: pool, pub: pub, batch: batch, poll: poll, metrics: metrics, logger: logger, Retain: 7 * 24 * time.Hour}
}

type row struct {
	ID          uuid.UUID
	EventType   string
	Subject     string
	AggregateID uuid.UUID
	Aggregate   string
	Payload     json.RawMessage
	Attempts    int
	CreatedAt   time.Time
}

// Run polls until ctx is cancelled. A publish failure never blocks other rows:
// the row is rescheduled with bounded exponential backoff.
func (p *Publisher) Run(ctx context.Context) error {
	t := time.NewTicker(p.poll)
	defer t.Stop()
	for {
		if err := p.drain(ctx); err != nil && ctx.Err() == nil && p.logger != nil {
			p.logger.Warn("outbox drain error", "error", err.Error())
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

func (p *Publisher) drain(ctx context.Context) error {
	if p.pub == nil {
		return errors.New("outbox publisher: NATS publisher not configured")
	}
	var processed int
	for processed < p.batch*4 {
		if ctx.Err() != nil {
			return nil
		}
		n, err := p.publishBatch(ctx)
		if err != nil {
			return err
		}
		processed += n
		if n == 0 {
			break
		}
	}
	p.gauge(ctx)
	return nil
}

func (p *Publisher) publishBatch(ctx context.Context) (int, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, `SELECT id, event_type, subject, aggregate_id, aggregate_type, payload, attempts, created_at
		FROM outbox_events WHERE published_at IS NULL AND available_at <= now()
		ORDER BY created_at, id LIMIT $1 FOR UPDATE SKIP LOCKED`, p.batch)
	if err != nil {
		return 0, err
	}
	batch := make([]row, 0, p.batch)
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.ID, &r.EventType, &r.Subject, &r.AggregateID, &r.Aggregate, &r.Payload, &r.Attempts, &r.CreatedAt); err != nil {
			rows.Close()
			return 0, err
		}
		batch = append(batch, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(batch) == 0 {
		return 0, tx.Commit(ctx)
	}
	for _, r := range batch {
		env := nats.Envelope{EventID: r.ID.String(), EventType: r.EventType, EventVersion: nats.EventVersion, AggregateID: r.AggregateID.String(), OccurredAt: r.CreatedAt.UTC(), Payload: r.Payload}
		if err := p.pub.Publish(ctx, r.Subject, env); err != nil {
			attempts := r.Attempts + 1
			backoff := time.Duration(1<<min(attempts, 7)) * 500 * time.Millisecond
			if backoff > 60*time.Second {
				backoff = 60 * time.Second
			}
			if _, uerr := tx.Exec(ctx, `UPDATE outbox_events SET attempts = $2, last_error = $3, available_at = now() + $4 * interval '1 millisecond' WHERE id = $1`,
				r.ID, attempts, truncate(err.Error(), 500), backoff.Milliseconds()); uerr != nil {
				return 0, uerr
			}
			if p.metrics != nil {
				p.metrics.OutboxPublish.WithLabelValues("error").Inc()
			}
			continue
		}
		if _, err := tx.Exec(ctx, `UPDATE outbox_events SET published_at = now(), attempts = attempts + 1, last_error = '' WHERE id = $1`, r.ID); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return len(batch), nil
}

// Cleanup deletes old published rows and dedupe records. Called by the
// reconciler periodically.
func (p *Publisher) Cleanup(ctx context.Context) error {
	if p.pool == nil {
		return nil
	}
	cutoff := time.Now().Add(-p.Retain)
	if _, err := p.pool.Exec(ctx, `DELETE FROM outbox_events WHERE published_at IS NOT NULL AND published_at < $1`, cutoff); err != nil {
		return err
	}
	_, err := p.pool.Exec(ctx, `DELETE FROM processed_messages WHERE processed_at < $1`, cutoff)
	return err
}

func (p *Publisher) gauge(ctx context.Context) {
	if p.metrics == nil || p.pool == nil {
		return
	}
	var pending int64
	if err := p.pool.QueryRow(ctx, `SELECT count(*) FROM outbox_events WHERE published_at IS NULL`).Scan(&pending); err == nil {
		p.metrics.OutboxPending.Set(float64(pending))
	}
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

var _ = fmt.Sprintf
