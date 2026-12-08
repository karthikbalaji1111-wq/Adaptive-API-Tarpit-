package controlplane

import (
	"sync"
	"time"
)

// windowLimiter counts attempts per key in fixed windows. Sign in uses it
// for failed passwords and webhooks for test pings. It lives in memory, so
// each replica counts on its own; with N replicas a caller gets at most N
// times the limit, which is still tiny.
type windowLimiter struct {
	mu     sync.Mutex
	limit  int
	window time.Duration
	seen   map[string]*attempts
	now    func() time.Time
}

type attempts struct {
	count int
	until time.Time
}

func newWindowLimiter(limit int, window time.Duration) *windowLimiter {
	return &windowLimiter{limit: limit, window: window, seen: map[string]*attempts{}, now: time.Now}
}

// take counts one attempt against every key and returns zero, or, when
// any key has used up its attempts, counts nothing and returns how long
// to wait. Checking and counting happen under one lock, so attempts sent
// at the same moment cannot slip past the limit together.
func (l *windowLimiter) take(keys ...string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	var wait time.Duration
	for _, k := range keys {
		if a, ok := l.seen[k]; ok && !now.After(a.until) && a.count >= l.limit {
			wait = max(wait, a.until.Sub(now))
		}
	}
	if wait > 0 {
		return wait
	}
	// Keep memory bounded under a flood of distinct keys by dropping
	// entries that have run out.
	if len(l.seen) > 100_000 {
		for k, a := range l.seen {
			if now.After(a.until) {
				delete(l.seen, k)
			}
		}
	}
	for _, k := range keys {
		a, ok := l.seen[k]
		if !ok || now.After(a.until) {
			a = &attempts{until: now.Add(l.window)}
			l.seen[k] = a
		}
		a.count++
	}
	return 0
}

// refund gives back one attempt, for one that turned out to succeed.
func (l *windowLimiter) refund(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if a, ok := l.seen[key]; ok && a.count > 0 {
		a.count--
	}
}

func (l *windowLimiter) reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.seen, key)
}
