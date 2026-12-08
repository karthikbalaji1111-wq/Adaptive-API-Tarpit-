package state

import (
	"context"
	"errors"
	"sync"
	"time"
)

// ErrSkipped is returned while the breaker is open and calls are not
// being sent to the store at all.
var ErrSkipped = errors.New("state: store skipped after repeated failures")

// Breaker wraps a Store and stops calling it for a while once it keeps
// failing.
//
// Without it, every request during a Redis outage waits out the full
// store timeout before failing open, so the whole site slows down by that
// much. With it, a few requests pay the timeout, then the rest skip the
// store at once until a single probe finds it working again.
type Breaker struct {
	Store

	threshold int
	cooldown  time.Duration
	now       func() time.Time
	onChange  func(open bool)

	mu        sync.Mutex
	failures  int
	open      bool
	openUntil time.Time
	probing   bool
}

// NewBreaker opens after threshold failures in a row and tries the store
// again after cooldown. onChange, if set, is called when it opens or
// closes, outside the lock.
func NewBreaker(s Store, threshold int, cooldown time.Duration, onChange func(open bool)) *Breaker {
	return &Breaker{
		Store:     s,
		threshold: max(threshold, 1),
		cooldown:  cooldown,
		now:       time.Now,
		onChange:  onChange,
	}
}

// Hit records a request unless the breaker is open.
func (b *Breaker) Hit(ctx context.Context, clientID, addrKey string, now time.Time, canaries ...string) (Observation, error) {
	probe, ok := b.allow()
	if !ok {
		return Observation{}, ErrSkipped
	}
	obs, err := b.Store.Hit(ctx, clientID, addrKey, now, canaries...)
	b.done(ctx, err, probe)
	return obs, err
}

// allow says whether a call may go through, and whether it is the probe
// that decides if the breaker closes.
func (b *Breaker) allow() (probe, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.open {
		return false, true
	}
	if b.probing || b.now().Before(b.openUntil) {
		return false, false
	}
	b.probing = true
	return true, true
}

func (b *Breaker) done(ctx context.Context, err error, probe bool) {
	// The caller hanging up says nothing about the store.
	if err != nil && errors.Is(err, context.Canceled) && ctx.Err() != nil {
		if probe {
			b.mu.Lock()
			b.probing = false
			b.mu.Unlock()
		}
		return
	}

	b.mu.Lock()
	changed := false
	switch {
	case err == nil:
		b.failures = 0
		if b.open {
			b.open, changed = false, true
		}
	case probe || b.open:
		// The probe failed: wait another cooldown.
		b.openUntil = b.now().Add(b.cooldown)
	default:
		b.failures++
		if b.failures >= b.threshold {
			b.open, changed = true, true
			b.openUntil = b.now().Add(b.cooldown)
		}
	}
	if probe {
		b.probing = false
	}
	open := b.open
	b.mu.Unlock()

	if changed && b.onChange != nil {
		b.onChange(open)
	}
}
