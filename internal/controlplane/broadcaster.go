package controlplane

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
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
	latest  *Published
	changed chan struct{}
}

// Published is a bundle with its encoded forms. They are made once, by the
// first proxy to ask, and shared by the rest, so a fleet of proxies waking
// for a large bundle does not encode it once each.
type Published struct {
	Bundle *bundle.Bundle

	once sync.Once
	raw  []byte
	gz   []byte
	err  error
}

// Encoded returns the bundle as JSON, plain and gzipped.
func (p *Published) Encoded() (raw, gz []byte, err error) {
	p.once.Do(func() {
		data, merr := json.Marshal(p.Bundle)
		if merr != nil {
			p.err = merr
			return
		}
		var buf bytes.Buffer
		zw, _ := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
		_, _ = zw.Write(data)
		if cerr := zw.Close(); cerr != nil {
			p.err = cerr
			return
		}
		p.raw, p.gz = data, buf.Bytes()
	})
	return p.raw, p.gz, p.err
}

// NewBroadcaster starts with the given bundle.
func NewBroadcaster(initial *bundle.Bundle) *Broadcaster {
	return &Broadcaster{latest: &Published{Bundle: initial}, changed: make(chan struct{})}
}

// Latest returns the newest bundle.
func (b *Broadcaster) Latest() *Published {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.latest
}

// Offer installs p if it is newer than what we have, and wakes waiters.
func (b *Broadcaster) Offer(p *bundle.Bundle) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if p.Version <= b.latest.Bundle.Version {
		return false
	}
	b.latest = &Published{Bundle: p}
	close(b.changed)
	b.changed = make(chan struct{})
	return true
}

// WaitNewer blocks until there is a bundle newer than after, or ctx ends.
// It returns nil when ctx ends first.
func (b *Broadcaster) WaitNewer(ctx context.Context, after int64) *Published {
	for {
		b.mu.Lock()
		latest, changed := b.latest, b.changed
		b.mu.Unlock()

		if latest.Bundle.Version > after {
			return latest
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return nil
		}
	}
}
