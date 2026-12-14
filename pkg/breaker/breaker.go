// Package breaker is a small circuit breaker for an optional dependency (Redis).
//
//	closed    — calls pass; N consecutive failures → open
//	open      — calls are skipped (bypass) until Cooldown passes → half-open
//	half-open — exactly ONE probe call is allowed; success → closed,
//	            failure → open again for another Cooldown
package breaker

import (
	"sync"
	"time"
)

type State int

const (
	Closed State = iota
	Open
	HalfOpen
)

func (s State) String() string {
	switch s {
	case Closed:
		return "closed"
	case Open:
		return "open"
	default:
		return "half-open"
	}
}

// Breaker is safe for concurrent use.
type Breaker struct {
	mu        sync.Mutex
	threshold int
	cooldown  time.Duration
	now       func() time.Time
	onChange  func(from, to State)

	state         State
	failures      int
	openedAt      time.Time
	probeInFlight bool
}

// New creates a breaker that opens after threshold consecutive failures.
func New(threshold int, cooldown time.Duration) *Breaker {
	if threshold < 1 {
		threshold = 1
	}
	return &Breaker{threshold: threshold, cooldown: cooldown, now: time.Now}
}

// OnStateChange registers a callback (called with the lock released).
func (b *Breaker) OnStateChange(f func(from, to State)) *Breaker { b.onChange = f; return b }

// WithClock replaces the time source (tests).
func (b *Breaker) WithClock(now func() time.Time) *Breaker { b.now = now; return b }

// Allow reports whether a call may go to the dependency. When it returns true
// the caller MUST report the outcome with Success or Failure.
func (b *Breaker) Allow() bool {
	b.mu.Lock()
	var from, to State
	allowed, changed := false, false
	switch b.state {
	case Closed:
		allowed = true
	case Open:
		if b.now().Sub(b.openedAt) >= b.cooldown {
			from, to, changed = Open, HalfOpen, true
			b.state = HalfOpen
			b.probeInFlight = true
			allowed = true
		}
	case HalfOpen:
		if !b.probeInFlight {
			b.probeInFlight = true
			allowed = true
		}
	}
	b.mu.Unlock()
	if changed {
		b.notify(from, to)
	}
	return allowed
}

// Success records a successful call.
func (b *Breaker) Success() {
	b.mu.Lock()
	from := b.state
	b.failures = 0
	b.probeInFlight = false
	b.state = Closed
	b.mu.Unlock()
	if from != Closed {
		b.notify(from, Closed)
	}
}

// Failure records a failed call.
func (b *Breaker) Failure() {
	b.mu.Lock()
	from := b.state
	b.probeInFlight = false
	b.failures++
	open := from == HalfOpen || (from == Closed && b.failures >= b.threshold)
	if open {
		b.state = Open
		b.openedAt = b.now()
	}
	b.mu.Unlock()
	if open && from != Open {
		b.notify(from, Open)
	}
}

// State returns the current state.
func (b *Breaker) State() State {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.state
}

func (b *Breaker) notify(from, to State) {
	if b.onChange != nil {
		b.onChange(from, to)
	}
}

// Ignore releases a call allowed by Allow without a verdict, e.g. when the
// caller's own context was cancelled: that says nothing about the dependency.
func (b *Breaker) Ignore() {
	b.mu.Lock()
	b.probeInFlight = false
	b.mu.Unlock()
}
