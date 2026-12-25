// Package nats wires Orbit to NATS JetStream: durable stream setup, a
// publisher used by the transactional outbox, and bounded-concurrency pull
// consumers with explicit acks, ack-wait heartbeats, retries and a DLQ.
package nats

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/orbit-platform/orbit/internal/platform/observability"
)

// Client wraps a NATS connection and its JetStream context.
type Client struct {
	Conn   *natsgo.Conn
	JS     jetstream.JetStream
	Stream string
	logger *slog.Logger
}

// Connect dials NATS, enables unlimited reconnects with backoff, ensures the
// versioned stream exists, and returns a Client. JetStream file storage is used
// so durably acknowledged messages survive broker restarts.
func Connect(ctx context.Context, url, stream string, logger *slog.Logger) (*Client, error) {
	if logger == nil {
		logger = slog.Default()
	}
	nc, err := natsgo.Connect(url,
		natsgo.Name("orbit"),
		natsgo.RetryOnFailedConnect(true),
		natsgo.MaxReconnects(-1),
		natsgo.ReconnectWait(2*time.Second),
		natsgo.ReconnectBufSize(8*1024*1024),
		natsgo.PingInterval(20*time.Second),
		natsgo.MaxPingsOutstanding(3),
		natsgo.DisconnectErrHandler(func(_ *natsgo.Conn, err error) {
			logger.Warn("nats disconnected", "error", err)
		}),
		natsgo.ReconnectHandler(func(_ *natsgo.Conn) {
			logger.Info("nats reconnected")
		}),
	)
	if err != nil {
		return nil, fmt.Errorf("connect nats: %w", err)
	}
	js, err := jetstream.New(nc)
	if err != nil {
		nc.Close()
		return nil, fmt.Errorf("create jetstream context: %w", err)
	}
	if _, err := js.CreateOrUpdateStream(ctx, jetstream.StreamConfig{
		Name:        stream,
		Description: "Orbit domain events (outbox-fed)",
		Subjects:    []string{"orbit.>"},
		Retention:   jetstream.LimitsPolicy,
		Storage:     jetstream.FileStorage,
		Discard:     jetstream.DiscardOld,
		MaxAge:      72 * time.Hour,
		Duplicates:  2 * time.Minute,
	}); err != nil {
		nc.Close()
		return nil, fmt.Errorf("ensure stream %s: %w", stream, err)
	}
	return &Client{Conn: nc, JS: js, Stream: stream, logger: logger}, nil
}

// Healthy reports whether the NATS connection is currently connected.
func (c *Client) Healthy() bool { return c != nil && c.Conn != nil && c.Conn.IsConnected() }

// Close drains the connection (flushing pending publishes) within ctx.
func (c *Client) Close(ctx context.Context) error {
	if c == nil || c.Conn == nil {
		return nil
	}
	done := make(chan struct{})
	go func() {
		_ = c.Conn.Drain()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		c.Conn.Close()
		return ctx.Err()
	}
}

// Publisher publishes outbox envelopes with a stable Nats-Msg-Id so JetStream's
// duplicate window collapses repeated outbox deliveries. Outbox delivery is
// at-least-once: consumers must still be idempotent.
type Publisher struct {
	client  *Client
	metrics *observability.Metrics
	logger  *slog.Logger
	timeout time.Duration
}

// NewPublisher builds a publisher with a per-publish timeout.
func NewPublisher(client *Client, metrics *observability.Metrics, logger *slog.Logger) *Publisher {
	return &Publisher{client: client, metrics: metrics, logger: logger, timeout: 10 * time.Second}
}

// Publish sends env to subject. The context deadline bounds the publish; the
// broker's PubAck confirms durable storage in the stream.
func (p *Publisher) Publish(ctx context.Context, subject string, env Envelope) error {
	if err := env.Validate(); err != nil {
		return fmt.Errorf("publish invalid envelope: %w", err)
	}
	if subject == "" {
		return errors.New("publish subject is required")
	}
	body, err := json.Marshal(env)
	if err != nil {
		return fmt.Errorf("marshal envelope: %w", err)
	}
	msg := &natsgo.Msg{Subject: subject, Data: body, Header: natsgo.Header{}}
	msg.Header.Set("Nats-Msg-Id", env.EventID)
	msg.Header.Set("Orbit-Event-Type", env.EventType)
	msg.Header.Set("Orbit-Event-Version", fmt.Sprintf("%d", env.EventVersion))
	if env.CorrelationID != "" {
		msg.Header.Set("Orbit-Correlation-Id", env.CorrelationID)
	}
	pubCtx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	if _, err := p.client.JS.PublishMsg(pubCtx, msg, jetstream.WithMsgID(env.EventID)); err != nil {
		if p.metrics != nil {
			p.metrics.OutboxPublish.WithLabelValues("error").Inc()
		}
		return fmt.Errorf("jetstream publish to %s: %w", subject, err)
	}
	if p.metrics != nil {
		p.metrics.OutboxPublish.WithLabelValues("ok").Inc()
	}
	return nil
}

// Message is a delivered JetStream message with decoded envelope.
type Message struct {
	Envelope     Envelope
	Subject      string
	NumDelivered uint64
	StreamSeq    uint64
}

// Handler processes a message. Returning nil acknowledges it. Returning an
// error triggers redelivery (or DLQ once MaxDeliver is reached). Handlers must
// be idempotent: delivery is at-least-once.
type Handler func(ctx context.Context, msg Message) error

// ConsumerOptions configures a durable pull consumer.
type ConsumerOptions struct {
	Stream        string
	Durable       string
	Subjects      []string
	Concurrency   int
	AckWait       time.Duration
	MaxDeliver    int
	MaxAckPending int
	DLQSubject    string
	FetchWait     time.Duration
	// DrainTimeout bounds how long in-flight handlers may keep running after
	// shutdown begins. Handlers that finish inside it are acked; others are
	// cancelled and their messages are redelivered later.
	DrainTimeout time.Duration
}

// Consumer runs a durable pull consumer with bounded concurrency.
type Consumer struct {
	cc      jetstream.Consumer
	opts    ConsumerOptions
	handler Handler
	metrics *observability.Metrics
	logger  *slog.Logger
	js      jetstream.JetStream
}

// NewConsumer creates or updates the durable consumer. DeliverAllPolicy plus a
// stable durable name means a restarted worker resumes from its last ack.
func NewConsumer(ctx context.Context, client *Client, opts ConsumerOptions, handler Handler, metrics *observability.Metrics, logger *slog.Logger) (*Consumer, error) {
	if opts.Durable == "" || len(opts.Subjects) == 0 {
		return nil, errors.New("consumer requires durable name and at least one subject")
	}
	if opts.Concurrency < 1 {
		opts.Concurrency = 1
	}
	if opts.AckWait <= 0 {
		opts.AckWait = 60 * time.Second
	}
	if opts.FetchWait <= 0 {
		opts.FetchWait = 500 * time.Millisecond
	}
	if opts.DrainTimeout <= 0 {
		opts.DrainTimeout = 20 * time.Second
	}
	if opts.MaxDeliver < 1 {
		opts.MaxDeliver = 5
	}
	if opts.MaxAckPending < 1 {
		opts.MaxAckPending = opts.Concurrency * 2
	}
	maxAckPending := opts.MaxAckPending
	if maxAckPending < opts.Concurrency {
		maxAckPending = opts.Concurrency * 2
	}
	if maxAckPending > 1000 {
		maxAckPending = 1000
	}
	cfg := jetstream.ConsumerConfig{
		Durable:        opts.Durable,
		FilterSubjects: opts.Subjects,
		AckPolicy:      jetstream.AckExplicitPolicy,
		AckWait:        opts.AckWait,
		MaxDeliver:     opts.MaxDeliver,
		MaxAckPending:  maxAckPending,
		DeliverPolicy:  jetstream.DeliverAllPolicy,
		ReplayPolicy:   jetstream.ReplayInstantPolicy,
	}
	cons, err := client.JS.CreateOrUpdateConsumer(ctx, client.Stream, cfg)
	if err != nil {
		return nil, fmt.Errorf("ensure consumer %s: %w", opts.Durable, err)
	}
	return &Consumer{cc: cons, js: client.JS, opts: opts, handler: handler, metrics: metrics, logger: logger}, nil
}

// Run pulls messages and dispatches them to a bounded worker pool. It blocks
// until ctx is cancelled and all in-flight handlers have finished or the drain
// timeout expires.
func (c *Consumer) Run(ctx context.Context) error {
	logger := c.logger
	if logger == nil {
		logger = slog.Default()
	}
	workCtx, cancelWork := context.WithCancel(context.Background())
	defer cancelWork()

	sem := make(chan struct{}, c.opts.Concurrency)
	var wg sync.WaitGroup

	// On shutdown: stop fetching immediately, then allow in-flight handlers to
	// finish up to DrainTimeout before cancelling their contexts.
	stopFetch := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			close(stopFetch)
		case <-stopFetch:
		}
	}()

	go func() {
		<-stopFetch
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(c.opts.DrainTimeout):
			logger.Warn("consumer drain timeout exceeded; cancelling in-flight handlers", "consumer", c.opts.Durable, "drain_timeout", c.opts.DrainTimeout.String())
			cancelWork()
			<-done
		}
	}()

	fetchWait := c.opts.FetchWait
	for {
		select {
		case <-stopFetch:
			wg.Wait()
			return nil
		default:
		}
		batch, err := c.cc.Fetch(1, jetstream.FetchMaxWait(fetchWait))
		if err != nil {
			if ctx.Err() != nil {
				wg.Wait()
				return nil
			}
			logger.Warn("jetstream fetch failed", "consumer", c.opts.Durable, "error", err)
			select {
			case <-time.After(time.Second):
			case <-stopFetch:
				wg.Wait()
				return nil
			}
			continue
		}
		for jsMsg := range batch.Messages() {
			select {
			case sem <- struct{}{}:
			case <-stopFetch:
				// Not started: return it to the stream for another worker.
				_ = jsMsg.Nak()
				continue
			}
			wg.Add(1)
			go func(m jetstream.Msg) {
				defer wg.Done()
				defer func() { <-sem }()
				c.handleMessage(workCtx, m)
			}(jsMsg)
		}
		if err := batch.Error(); err != nil && ctx.Err() == nil {
			logger.Warn("jetstream fetch batch error", "consumer", c.opts.Durable, "error", err)
		}
	}
}

func (c *Consumer) handleMessage(ctx context.Context, m jetstream.Msg) {
	logger := c.logger
	if logger == nil {
		logger = slog.Default()
	}
	start := time.Now()
	meta, _ := m.Metadata()
	var numDelivered uint64
	var streamSeq uint64
	if meta != nil {
		numDelivered = meta.NumDelivered
		streamSeq = meta.Sequence.Stream
	}
	if numDelivered > 1 {
		if c.metrics != nil {
			c.metrics.NATSRedeliveries.Inc()
		}
		logger.Warn("redelivered message", "consumer", c.opts.Durable, "delivered", numDelivered, "stream_seq", streamSeq)
	}

	var env Envelope
	if err := json.Unmarshal(m.Data(), &env); err != nil || env.Validate() != nil {
		err := fmt.Errorf("invalid event envelope: %v", err)
		logger.Error("poison message: envelope invalid", "consumer", c.opts.Durable, "stream_seq", streamSeq, "error", err)
		c.deadLetter(ctx, m, streamSeq, err)
		c.record("dlq", time.Since(start), "INVALID_EVENT")
		return
	}

	// In-progress heartbeats extend AckWait during long builds so only a crashed
	// worker (not a slow build) causes redelivery.
	hbDone := make(chan struct{})
	hbInterval := c.opts.AckWait / 4
	if hbInterval < time.Second {
		hbInterval = time.Second
	}
	go func() {
		t := time.NewTicker(hbInterval)
		defer t.Stop()
		for {
			select {
			case <-hbDone:
				return
			case <-ctx.Done():
				return
			case <-t.C:
				if err := m.InProgress(); err != nil {
					logger.Debug("in-progress heartbeat failed", "consumer", c.opts.Durable, "error", err)
				}
			}
		}
	}()

	msg := Message{Envelope: env, Subject: m.Subject(), NumDelivered: numDelivered, StreamSeq: streamSeq}
	err := safeHandle(ctx, c.handler, ctx, msg)
	close(hbDone)

	if err == nil {
		if ackErr := m.Ack(); ackErr != nil {
			logger.Warn("ack failed; message may be redelivered", "consumer", c.opts.Durable, "stream_seq", streamSeq, "error", ackErr)
		}
		c.record("ok", time.Since(start), "")
		return
	}

	// Handler returned an error (not a business failure; those are recorded
	// and acked inside the handler). Route to DLQ on exhaustion or permanent error.
	permanent := errors.Is(err, ErrPermanent)
	if permanent || (c.opts.MaxDeliver > 0 && int(numDelivered) >= c.opts.MaxDeliver) {
		logger.Error("delivering message to dead-letter subject", "consumer", c.opts.Durable, "stream_seq", streamSeq, "delivered", numDelivered, "error", err)
		c.deadLetter(ctx, m, streamSeq, err)
		c.record("dlq", time.Since(start), "HANDLER_ERROR")
		return
	}
	shift := min(int(numDelivered)-1, 6)
	if shift < 0 {
		shift = 0
	}
	delay := time.Duration(1<<shift) * time.Second // 1s,2s,4s.. capped 64s
	if nakErr := m.NakWithDelay(delay); nakErr != nil {
		logger.Warn("nak failed", "consumer", c.opts.Durable, "error", nakErr)
	}
	logger.Warn("handler failed; message scheduled for redelivery", "consumer", c.opts.Durable, "delivered", numDelivered, "retry_in", delay.String(), "error", err)
	c.record("error", time.Since(start), "HANDLER_ERROR")
}

// ErrPermanent marks handler errors that must not be retried.
var ErrPermanent = errors.New("permanent handler error")

func (c *Consumer) deadLetter(ctx context.Context, m jetstream.Msg, streamSeq uint64, cause error) {
	logger := c.logger
	if logger == nil {
		logger = slog.Default()
	}
	dlqSubject := c.opts.DLQSubject
	if dlqSubject == "" {
		dlqSubject = "orbit.dlq"
	}
	dlqCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	msg := &natsgo.Msg{Subject: dlqSubject, Data: m.Data(), Header: natsgo.Header{}}
	msg.Header.Set("Orbit-DLQ-Reason", cause.Error())
	msg.Header.Set("Orbit-DLQ-Consumer", c.opts.Durable)
	for k, vs := range m.Headers() {
		if k == "Nats-Msg-Id" {
			continue // never dedupe DLQ copies against the original
		}
		for _, v := range vs {
			msg.Header.Add("Orbit-Original-"+k, v)
		}
	}
	if _, err := c.clientForDLQ().PublishMsg(dlqCtx, msg); err != nil {
		logger.Error("dlq publish failed; message will remain unacknowledged", "consumer", c.opts.Durable, "error", err)
		return
	}
	if err := m.Ack(); err != nil {
		logger.Warn("dlq ack failed", "consumer", c.opts.Durable, "error", err)
	}
}

// clientForDLQ is set by NewConsumer through the closure-free client field.
func (c *Consumer) clientForDLQ() jetstream.JetStream { return c.js }

func (c *Consumer) record(result string, d time.Duration, errCode string) {
	if c.metrics == nil {
		return
	}
	c.metrics.WorkerJobs.WithLabelValues(c.opts.Durable, result).Inc()
	c.metrics.WorkerJobDuration.WithLabelValues(c.opts.Durable).Observe(d.Seconds())
	if errCode != "" {
		c.metrics.WorkerErrors.WithLabelValues(c.opts.Durable, errCode).Inc()
	}
}

func safeHandle(ctx context.Context, h Handler, msgCtx context.Context, msg Message) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("handler panic: %v", r)
		}
	}()
	return h(msgCtx, msg)
}
