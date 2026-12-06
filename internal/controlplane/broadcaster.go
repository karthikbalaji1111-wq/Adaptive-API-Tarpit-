package controlplane

import (
	"context"
	"sync"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/bundle"
)

// Broadcaster hands the newest bundle to every proxy that is waiting for it.
//
// Each waiting proxy holds a long poll open. When a new bundle arrives, the
// broadcaster closes a channel, which wakes all of them at once without
// keeping a list of who is waiting.
type Broadcaster struct {
	mu      sync.Mutex
	latest  *bundle.Bundle
	changed chan struct{}
}

// NewBroadcaster starts with the given bundle.
func NewBroadcaster(initial *bundle.Bundle) *Broadcaster {
	return &Broadcaster{latest: initial, changed: make(chan struct{})}
}

// Latest returns the newest bundle.
func (b *Broadcaster) Latest() *bundle.Bundle {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.latest
}

// Offer installs p if it is newer than what we have, and wakes waiters.
func (b *Broadcaster) Offer(p *bundle.Bundle) bool {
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

// WaitNewer blocks until there is a bundle newer than after, or ctx ends.
// It returns nil when ctx ends first.
func (b *Broadcaster) WaitNewer(ctx context.Context, after int64) *bundle.Bundle {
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
