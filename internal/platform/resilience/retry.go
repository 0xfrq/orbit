// Package resilience contains bounded retry and circuit-breaker helpers used
// for external dependencies (NATS publish, agent gRPC, registry/Kubernetes).
package resilience

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"time"
)

// Permanent wraps an error that must never be retried (validation, auth).
type Permanent struct{ Err error }

func (p *Permanent) Error() string { return p.Err.Error() }
func (p *Permanent) Unwrap() error { return p.Err }

// Permanentf marks an error as non-retryable.
func Permanentf(format string, args ...any) error {
	return &Permanent{Err: fmt.Errorf(format, args...)}
}

// IsPermanent reports whether err was explicitly classified permanent.
func IsPermanent(err error) bool {
	var p *Permanent
	return errors.As(err, &p)
}

// RetryConfig controls bounded exponential backoff with full jitter.
type RetryConfig struct {
	MaxAttempts int
	BaseDelay   time.Duration
	MaxDelay    time.Duration
	// Retryable classifies errors; nil retries everything except context
	// cancellation and Permanent errors.
	Retryable func(error) bool
	// OnRetry is called before each wait (attempt is 1-based).
	OnRetry func(attempt int, err error, wait time.Duration)
}

// Retry calls fn up to MaxAttempts times until it returns nil, a permanent
// error, context cancellation or an error classified non-retryable. Delay
// doubles each attempt capped at MaxDelay, with jitter in [0.5,1) of the delay.
func Retry(ctx context.Context, cfg RetryConfig, fn func(context.Context, int) error) error {
	attempts := cfg.MaxAttempts
	if attempts < 1 {
		attempts = 1
	}
	base := cfg.BaseDelay
	if base <= 0 {
		base = 100 * time.Millisecond
	}
	maxDelay := cfg.MaxDelay
	if maxDelay < base {
		maxDelay = base
	}
	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := fn(ctx, attempt)
		if err == nil {
			return nil
		}
		lastErr = err
		if IsPermanent(err) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		if cfg.Retryable != nil && !cfg.Retryable(err) {
			return err
		}
		if attempt == attempts {
			break
		}
		delay := time.Duration(float64(base) * math.Pow(2, float64(attempt-1)))
		if delay > maxDelay || delay <= 0 {
			delay = maxDelay
		}
		// Full jitter in [half, full) preserves the cap while avoiding sync herds.
		wait := time.Duration(float64(delay) * (0.5 + 0.5*rand.Float64()))
		if cfg.OnRetry != nil {
			cfg.OnRetry(attempt, err, wait)
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return fmt.Errorf("after %d attempts: %w", attempts, lastErr)
}
