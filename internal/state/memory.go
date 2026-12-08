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

	// isCanary says whether a token was handed out as a canary. Set it
	// with CheckCanaries; without it no id is a canary.
	isCanary func(string) bool
}

// CheckCanaries tells the store how to recognise a canary. Call it before
// the store is in use.
func (m *Memory) CheckCanaries(isCanary func(token string) bool) { m.isCanary = isCanary }

type memoryShard struct {
	mu      sync.Mutex
	clients map[string]*counter
	scores  map[string]score
	claims  map[string]time.Time // key -> when the claim runs out
	tripped map[string]trip      // client -> the canary it followed
}

type trip struct {
	canary string
	until  time.Time
}

type score struct {
	value   float64
	expires time.Time
}

type counter struct {
	bucket int64
	curr   int64
	prev   int64
	first  time.Time
}

// NewMemory returns an empty in memory store.
func NewMemory() *Memory {
	m := &Memory{seed: maphash.MakeSeed()}
	for i := range m.shards {
		m.shards[i].clients = make(map[string]*counter)
		m.shards[i].scores = make(map[string]score)
		m.shards[i].claims = make(map[string]time.Time)
		m.shards[i].tripped = make(map[string]trip)
	}
	return m
}

// Hit implements Store.
func (m *Memory) Hit(_ context.Context, clientID, addrKey string, now time.Time, canaries ...string) (Observation, error) {
	b := bucketOf(now)
	prev, curr, first := m.count(clientID, b, now)
	obs := Observation{Rate: slidingRate(prev, curr, now), Age: now.Sub(first)}
	if addrKey != "" {
		// Address counters share the map, under a prefix no client id has.
		prev, curr, _ := m.count(addrPrefix+addrKey, b, now)
		obs.IPRate = slidingRate(prev, curr, now)
	}

	if m.isCanary != nil {
		for _, c := range canaries {
			if m.isCanary(c) {
				obs.Canary = c
				break
			}
		}
	}

	s := m.shard(clientID)
	s.mu.Lock()
	sc := s.scores[clientID]
	if t, ok := s.tripped[clientID]; ok && now.Before(t.until) {
		obs.Tripped = t.canary
	}
	if obs.Canary != "" {
		s.tripped[clientID] = trip{canary: obs.Canary, until: now.Add(TrippedFor)}
	}
	s.mu.Unlock()
	if now.Before(sc.expires) {
		obs.RiskScore = sc.value
	}
	return obs, nil
}

const addrPrefix = "addr\x00"

// count adds one request to key in bucket b and returns both buckets and
// when the key was first counted.
func (m *Memory) count(key string, b int64, now time.Time) (prev, curr int64, first time.Time) {
	s := m.shard(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.clients[key]
	if !ok {
		c = &counter{bucket: b, first: now}
		s.clients[key] = c
	}
	if now.Sub(c.first) > firstSeenTTL {
		c.first = now
	}
	c.roll(b)
	c.curr++
	return c.prev, c.curr, c.first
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

// Claim implements Store.
func (m *Memory) Claim(_ context.Context, key string, ttl time.Duration) (bool, error) {
	now := time.Now()
	s := m.shard(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	if until, ok := s.claims[key]; ok && now.Before(until) {
		return false, nil
	}
	s.claims[key] = now.Add(ttl)
	return true, nil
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
		for key, until := range s.claims {
			if !now.Before(until) {
				delete(s.claims, key)
			}
		}
		for id, t := range s.tripped {
			if !now.Before(t.until) {
				delete(s.tripped, id)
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
