package resilience

import (
	"errors"
	"sync"
	"time"
)

// ErrCircuitOpen is returned when a circuit breaker rejects a call.
var ErrCircuitOpen = errors.New("circuit breaker is open")

type BreakerState string

const (
	StateClosed   BreakerState = "closed"
	StateOpen     BreakerState = "open"
	StateHalfOpen BreakerState = "half_open"
)

// Breaker is a three-state circuit breaker (closed → open → half-open).
//
// Concurrency: all state is guarded by mu. In half-open, exactly one probe is
// admitted at a time (probeInFlight) so recovery is tested with one request
// while other callers fail fast. The breaker protects only against a failing
// dependency; it never replaces retry limits or DB-backed idempotency.
type Breaker struct {
	name string

	mu               sync.Mutex
	threshold        int
	openFor          time.Duration
	initialOpenFor   time.Duration
	maxOpenFor       time.Duration
	state            BreakerState
	consecutiveFails int
	openedAt         time.Time
	openUntil        time.Time
	probeInFlight    bool
	now              func() time.Time
	OnStateChange    func(name string, from, to BreakerState)
}

// BreakerOptions configures a Breaker.
type BreakerOptions struct {
	// MinimumFailures consecutive failures needed to open the circuit.
	MinimumFailures int
	// OpenFor is the initial open duration; repeated half-open failures double
	// it up to MaxOpenFor.
	OpenFor    time.Duration
	MaxOpenFor time.Duration
	Now        func() time.Time
}

// NewBreaker creates a closed breaker.
func NewBreaker(name string, opts BreakerOptions) *Breaker {
	if opts.MinimumFailures < 1 {
		opts.MinimumFailures = 5
	}
	if opts.OpenFor <= 0 {
		opts.OpenFor = 5 * time.Second
	}
	if opts.MaxOpenFor < opts.OpenFor {
		opts.MaxOpenFor = opts.OpenFor * 4
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Breaker{
		name: name, threshold: opts.MinimumFailures, openFor: opts.OpenFor, initialOpenFor: opts.OpenFor,
		maxOpenFor: opts.MaxOpenFor, state: StateClosed, now: opts.Now,
	}
}

func (b *Breaker) setStateLocked(to BreakerState) {
	if b.state == to {
		return
	}
	from := b.state
	b.state = to
	if b.OnStateChange != nil {
		b.OnStateChange(b.name, from, to)
	}
}

// Allow reports whether a call may proceed. In half-open it admits a single
// probe; concurrent callers receive ErrCircuitOpen until the probe completes.
func (b *Breaker) Allow() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	switch b.state {
	case StateOpen:
		if now.Before(b.openUntil) {
			return ErrCircuitOpen
		}
		b.setStateLocked(StateHalfOpen)
		b.probeInFlight = true
		return nil
	case StateHalfOpen:
		if b.probeInFlight {
			return ErrCircuitOpen
		}
		b.probeInFlight = true
		return nil
	default:
		return nil
	}
}

// Record reports the outcome of a call for which Allow returned nil.
func (b *Breaker) Record(success bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	if success {
		b.consecutiveFails = 0
		b.openFor = b.initialOpenFor
		b.probeInFlight = false
		if b.state != StateClosed {
			b.setStateLocked(StateClosed)
		}
		return
	}
	switch b.state {
	case StateHalfOpen:
		b.probeInFlight = false
		b.tripLocked(now, true)
	case StateClosed:
		b.consecutiveFails++
		if b.consecutiveFails >= b.threshold {
			b.tripLocked(now, false)
		}
	default: // open: late completion, ignore
	}
}

func (b *Breaker) tripLocked(now time.Time, fromHalfOpen bool) {
	d := b.openFor
	if fromHalfOpen {
		d = b.openUntil.Sub(b.openedAt) * 2
		if d < b.openFor {
			d = b.openFor
		}
		if d > b.maxOpenFor {
			d = b.maxOpenFor
		}
		b.openFor = d
	}
	b.openedAt = now
	b.openUntil = now.Add(d)
	b.setStateLocked(StateOpen)
}

// State returns the current state, advancing an expired open interval to
// half-open for observability.
func (b *Breaker) State() BreakerState {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.state == StateOpen && !b.now().Before(b.openUntil) {
		return StateHalfOpen
	}
	return b.state
}
