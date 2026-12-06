package state

import (
	"context"
	"hash/maphash"
	"sync"
	"time"
)

// Memory is an in process Store. It is used when a proxy runs on its own,
// and in tests. It is split into shards so that busy proxies do not fight
// over a single lock.
type Memory struct {
	seed   maphash.Seed
	shards [64]memoryShard
}

type memoryShard struct {
	mu      sync.Mutex
	clients map[string]*counter
	scores  map[string]score
}

type score struct {
	value   float64
	expires time.Time
}

type counter struct {
	bucket int64
	curr   int64
	prev   int64
}

// NewMemory returns an empty in memory store.
func NewMemory() *Memory {
	m := &Memory{seed: maphash.MakeSeed()}
	for i := range m.shards {
		m.shards[i].clients = make(map[string]*counter)
		m.shards[i].scores = make(map[string]score)
	}
	return m
}

// Hit implements Store.
func (m *Memory) Hit(_ context.Context, clientID string, now time.Time) (Observation, error) {
	s := m.shard(clientID)
	b := bucketOf(now)

	s.mu.Lock()
	c, ok := s.clients[clientID]
	if !ok {
		c = &counter{bucket: b}
		s.clients[clientID] = c
	}
	c.roll(b)
	c.curr++
	prev, curr := c.prev, c.curr
	sc := s.scores[clientID]
	s.mu.Unlock()

	obs := Observation{Rate: slidingRate(prev, curr, now)}
	if now.Before(sc.expires) {
		obs.RiskScore = sc.value
	}
	return obs, nil
}

// SetScores implements Store.
func (m *Memory) SetScores(_ context.Context, scores map[string]float64, ttl time.Duration) error {
	expires := time.Now().Add(ttl)
	for id, v := range scores {
		s := m.shard(id)
		s.mu.Lock()
		s.scores[id] = score{value: v, expires: expires}
		s.mu.Unlock()
	}
	return nil
}

// Ping implements Store. Memory is always reachable.
func (m *Memory) Ping(context.Context) error { return nil }

// Sweep removes clients that have been quiet for two full windows.
// Call it now and then to keep memory flat.
func (m *Memory) Sweep(now time.Time) {
	b := bucketOf(now)
	for i := range m.shards {
		s := &m.shards[i]
		s.mu.Lock()
		for id, c := range s.clients {
			if b-c.bucket >= 2 {
				delete(s.clients, id)
			}
		}
		for id, sc := range s.scores {
			if !now.Before(sc.expires) {
				delete(s.scores, id)
			}
		}
		s.mu.Unlock()
	}
}

// Len reports how many clients are tracked.
func (m *Memory) Len() int {
	n := 0
	for i := range m.shards {
		s := &m.shards[i]
		s.mu.Lock()
		n += len(s.clients)
		s.mu.Unlock()
	}
	return n
}

func (m *Memory) shard(key string) *memoryShard {
	return &m.shards[maphash.String(m.seed, key)%uint64(len(m.shards))]
}

// roll moves the counter forward to bucket b.
func (c *counter) roll(b int64) {
	switch {
	case b == c.bucket:
	case b == c.bucket+1:
		c.prev, c.curr = c.curr, 0
	case b > c.bucket:
		c.prev, c.curr = 0, 0
	default:
		// Clock went backwards. Keep counting in the current bucket.
		return
	}
	c.bucket = b
}
