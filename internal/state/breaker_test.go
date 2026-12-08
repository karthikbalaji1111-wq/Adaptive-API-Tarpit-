package state

import (
	"context"
	"errors"
	"testing"
	"time"
)

// flaky is a store whose Hit fails while down is set.
type flaky struct {
	Store
	down  bool
	calls int
}

func (f *flaky) Hit(ctx context.Context, id, addr string, now time.Time, _ ...string) (Observation, error) {
	f.calls++
	if f.down {
		return Observation{}, context.DeadlineExceeded
	}
	return f.Store.Hit(ctx, id, addr, now)
}

func TestBreakerOpensSkipsAndRecovers(t *testing.T) {
	ctx := context.Background()
	clock := time.Unix(1_700_000_000, 0)
	store := &flaky{Store: NewMemory(), down: true}
	var changes []bool
	b := NewBreaker(store, 3, time.Second, func(open bool) { changes = append(changes, open) })
	b.now = func() time.Time { return clock }

	for range 3 {
		if _, err := b.Hit(ctx, "c", "", clock); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("want the store's error while closed, got %v", err)
		}
	}
	if _, err := b.Hit(ctx, "c", "", clock); !errors.Is(err, ErrSkipped) {
		t.Fatalf("want ErrSkipped once open, got %v", err)
	}
	if store.calls != 3 {
		t.Fatalf("store called %d times, want 3: an open breaker must not call it", store.calls)
	}

	// After the cooldown one probe goes through; it fails, so stay open.
	clock = clock.Add(time.Second)
	if _, err := b.Hit(ctx, "c", "", clock); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("probe should reach the store, got %v", err)
	}
	if _, err := b.Hit(ctx, "c", "", clock); !errors.Is(err, ErrSkipped) {
		t.Fatalf("after a failed probe the breaker should stay open, got %v", err)
	}

	// The store comes back; the next probe closes the breaker.
	store.down = false
	clock = clock.Add(time.Second)
	if _, err := b.Hit(ctx, "c", "", clock); err != nil {
		t.Fatalf("probe against a healthy store failed: %v", err)
	}
	if _, err := b.Hit(ctx, "c", "", clock); err != nil {
		t.Fatalf("closed breaker failed: %v", err)
	}
	if len(changes) != 2 || !changes[0] || changes[1] {
		t.Fatalf("changes = %v, want [open, closed]", changes)
	}
}

func TestBreakerIgnoresCallersHangingUp(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	store := &flaky{Store: NewMemory()}
	b := NewBreaker(cancelling{store}, 1, time.Second, nil)
	for range 5 {
		_, _ = b.Hit(ctx, "c", "", time.Now())
	}
	if _, err := b.Hit(context.Background(), "c", "", time.Now()); err != nil {
		t.Fatalf("callers hanging up must not open the breaker: %v", err)
	}
}

// cancelling returns the context's error, as a real store would when the
// caller has gone.
type cancelling struct{ Store }

func (c cancelling) Hit(ctx context.Context, id, addr string, now time.Time, _ ...string) (Observation, error) {
	if err := ctx.Err(); err != nil {
		return Observation{}, err
	}
	return c.Store.Hit(ctx, id, addr, now)
}
