package controlplane

import (
	"context"
	"sync"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/policy"
)

// Broadcaster hands the newest policy to every proxy that is waiting for it.
//
// Each waiting proxy holds a long poll open. When a new policy arrives, the
// broadcaster closes a channel, which wakes all of them at once without
// keeping a list of who is waiting.
type Broadcaster struct {
	mu      sync.Mutex
	latest  *policy.Policy
	changed chan struct{}
}

// NewBroadcaster starts with the given policy.
func NewBroadcaster(initial *policy.Policy) *Broadcaster {
	return &Broadcaster{latest: initial, changed: make(chan struct{})}
}

// Latest returns the newest policy.
func (b *Broadcaster) Latest() *policy.Policy {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.latest
}

// Offer installs p if it is newer than what we have, and wakes waiters.
func (b *Broadcaster) Offer(p *policy.Policy) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if p.Version <= b.latest.Version {
		return false
	}
	b.latest = p
	close(b.changed)
	b.changed = make(chan struct{})
	return true
}

// WaitNewer blocks until there is a policy newer than after, or ctx ends.
// It returns nil when ctx ends first.
func (b *Broadcaster) WaitNewer(ctx context.Context, after int64) *policy.Policy {
	for {
		b.mu.Lock()
		latest, changed := b.latest, b.changed
		b.mu.Unlock()

		if latest.Version > after {
			return latest
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return nil
		}
	}
}
