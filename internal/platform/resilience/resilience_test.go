package resilience

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestBreakerOpensHalfOpensAndCloses(t *testing.T) {
	now := time.Unix(1000, 0)
	b := NewBreaker("test", BreakerOptions{MinimumFailures: 2, OpenFor: time.Second, MaxOpenFor: 8 * time.Second, Now: func() time.Time { return now }})
	var transitions []string
	b.OnStateChange = func(name string, from, to BreakerState) {
		transitions = append(transitions, string(from)+"->"+string(to))
	}
	if err := b.Allow(); err != nil {
		t.Fatalf("closed breaker rejected: %v", err)
	}
	b.Record(false)
	if err := b.Allow(); err != nil {
		t.Fatalf("below threshold must stay closed: %v", err)
	}
	b.Record(false)
	if b.State() != StateOpen {
		t.Fatalf("state = %s want open", b.State())
	}
	if err := b.Allow(); !errors.Is(err, ErrCircuitOpen) {
		t.Fatalf("open breaker must reject, got %v", err)
	}
	if len(transitions) != 1 || transitions[0] != "closed->open" {
		t.Fatalf("transitions = %v", transitions)
	}
	now = now.Add(time.Second)
	if err := b.Allow(); err != nil {
		t.Fatalf("half-open should admit one probe: %v", err)
	}
	if err := b.Allow(); !errors.Is(err, ErrCircuitOpen) {
		t.Fatalf("second concurrent probe must be rejected, got %v", err)
	}
	b.Record(true)
	if b.State() != StateClosed {
		t.Fatalf("state after successful probe = %s", b.State())
	}
	if err := b.Allow(); err != nil {
		t.Fatalf("closed breaker rejected after recovery: %v", err)
	}
}

func TestBreakerDoublesOpenOnFailedProbe(t *testing.T) {
	now := time.Unix(2000, 0)
	b := NewBreaker("test2", BreakerOptions{MinimumFailures: 1, OpenFor: time.Second, MaxOpenFor: 10 * time.Second, Now: func() time.Time { return now }})
	b.Record(false)
	if b.State() != StateOpen {
		t.Fatal("expected open")
	}
	now = now.Add(time.Second)
	if err := b.Allow(); err != nil {
		t.Fatalf("probe: %v", err)
	}
	b.Record(false)
	if b.State() != StateOpen {
		t.Fatalf("failed probe should reopen, state=%s", b.State())
	}
	now = now.Add(1500 * time.Millisecond)
	if err := b.Allow(); !errors.Is(err, ErrCircuitOpen) {
		t.Fatalf("open duration should have doubled, got %v", err)
	}
	now = now.Add(time.Second)
	if err := b.Allow(); err != nil {
		t.Fatalf("probe after doubled interval: %v", err)
	}
}

func TestRetryBoundedAndPermanent(t *testing.T) {
	attempts := 0
	err := Retry(context.Background(), RetryConfig{MaxAttempts: 4, BaseDelay: time.Millisecond, MaxDelay: 2 * time.Millisecond}, func(context.Context, int) error {
		attempts++
		if attempts < 3 {
			return errors.New("transient")
		}
		return nil
	})
	if err != nil || attempts != 3 {
		t.Fatalf("retry result err=%v attempts=%d", err, attempts)
	}

	attempts = 0
	permanent := Permanentf("bad input")
	err = Retry(context.Background(), RetryConfig{MaxAttempts: 5, BaseDelay: time.Millisecond}, func(context.Context, int) error {
		attempts++
		return permanent
	})
	if !IsPermanent(err) || attempts != 1 {
		t.Fatalf("permanent error retried: err=%v attempts=%d", err, attempts)
	}

	attempts = 0
	err = Retry(context.Background(), RetryConfig{MaxAttempts: 3, BaseDelay: time.Millisecond}, func(context.Context, int) error {
		attempts++
		return errors.New("still failing")
	})
	if err == nil || attempts != 3 {
		t.Fatalf("retry must stop at bound: err=%v attempts=%d", err, attempts)
	}

	ctx, cancel := context.WithCancel(context.Background())
	attempts = 0
	err = Retry(ctx, RetryConfig{MaxAttempts: 100, BaseDelay: time.Second}, func(context.Context, int) error {
		attempts++
		cancel()
		return errors.New("transient")
	})
	if !errors.Is(err, context.Canceled) || attempts != 1 {
		t.Fatalf("cancelled retry: err=%v attempts=%d", err, attempts)
	}
}
