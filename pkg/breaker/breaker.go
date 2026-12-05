// Package breaker is a minimal consecutive-failure circuit breaker.
//
// Closed: calls pass; Threshold consecutive failures open the circuit.
// Open: calls fail fast with ErrOpen for Cooldown.
// Half-open: one probe call passes; success closes, failure re-opens.
package breaker

import (
	"errors"
	"sync"
	"time"
)

var ErrOpen = errors.New("circuit breaker is open")

type State int

const (
	Closed State = iota
	Open
	HalfOpen
)

func (s State) String() string {
	return [...]string{"closed", "open", "half-open"}[s]
}

type Breaker struct {
	Threshold int
	Cooldown  time.Duration
	// OnChange is called (outside the lock) on every state transition.
	OnChange func(from, to State)
	now      func() time.Time

	mu       sync.Mutex
	state    State
	failures int
	openedAt time.Time
	probing  bool
}

func New(threshold int, cooldown time.Duration) *Breaker {
	return &Breaker{Threshold: threshold, Cooldown: cooldown}
}

func (b *Breaker) clock() time.Time {
	if b.now != nil {
		return b.now()
	}
	return time.Now()
}

// Do runs fn unless the circuit is open.
func (b *Breaker) Do(fn func() error) error {
	if err := b.allow(); err != nil {
		return err
	}
	err := fn()
	b.record(err == nil)
	return err
}

func (b *Breaker) State() State {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.state
}

func (b *Breaker) allow() error {
	b.mu.Lock()
	var from, to State
	changed := false
	defer func() {
		b.mu.Unlock()
		if changed && b.OnChange != nil {
			b.OnChange(from, to)
		}
	}()
	switch b.state {
	case Closed:
		return nil
	case Open:
		if b.clock().Sub(b.openedAt) < b.Cooldown {
			return ErrOpen
		}
		from, to, changed = Open, HalfOpen, true
		b.state, b.probing = HalfOpen, true
		return nil
	default: // HalfOpen: exactly one probe in flight.
		if b.probing {
			return ErrOpen
		}
		b.probing = true
		return nil
	}
}

func (b *Breaker) record(ok bool) {
	b.mu.Lock()
	from := b.state
	switch {
	case ok:
		b.failures, b.state, b.probing = 0, Closed, false
	case b.state == HalfOpen:
		b.state, b.openedAt, b.probing = Open, b.clock(), false
	default:
		b.failures++
		if b.failures >= b.Threshold {
			b.state, b.openedAt = Open, b.clock()
		}
	}
	to := b.state
	b.mu.Unlock()
	if from != to && b.OnChange != nil {
		b.OnChange(from, to)
	}
}
