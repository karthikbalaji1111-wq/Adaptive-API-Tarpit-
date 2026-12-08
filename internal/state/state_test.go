package state

import (
	"context"
	"fmt"
	"math"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/deception"
)

func TestSlidingRate(t *testing.T) {
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name       string
		prev, curr int64
		at         time.Duration
		want       float64
	}{
		{"start of window counts all of last minute", 60, 0, 0, 60},
		{"half way counts half", 60, 10, 30 * time.Second, 40},
		{"end of window counts none", 60, 10, 59999 * time.Millisecond, 10},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := slidingRate(tt.prev, tt.curr, start.Add(tt.at))
			if math.Abs(got-tt.want) > 0.01 {
				t.Fatalf("got %.3f, want %.3f", got, tt.want)
			}
		})
	}
}

// storeContract runs the same checks against every Store so they behave alike.
func storeContract(t *testing.T, newStore func(t *testing.T) Store) {
	ctx := context.Background()
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	t.Run("counts within a window", func(t *testing.T) {
		s := newStore(t)
		var obs Observation
		for i := 0; i < 5; i++ {
			var err error
			obs, err = s.Hit(ctx, "a", "", start.Add(time.Duration(i)*time.Second))
			if err != nil {
				t.Fatal(err)
			}
		}
		if obs.Rate != 5 || obs.RiskScore != 0 {
			t.Fatalf("got %+v, want rate 5 and no score", obs)
		}
	})

	t.Run("remembers when a client was first seen", func(t *testing.T) {
		s := newStore(t)
		obs, err := s.Hit(ctx, "a", "", start)
		if err != nil || obs.Age != 0 {
			t.Fatalf("first hit = %+v, %v", obs, err)
		}
		obs, _ = s.Hit(ctx, "a", "", start.Add(7*time.Second))
		if obs.Age != 7*time.Second {
			t.Fatalf("age = %v, want 7s", obs.Age)
		}
		if obs, _ = s.Hit(ctx, "b", "", start.Add(7*time.Second)); obs.Age != 0 {
			t.Fatalf("another client's age = %v, want 0", obs.Age)
		}
	})

	t.Run("clients are separate", func(t *testing.T) {
		s := newStore(t)
		_, _ = s.Hit(ctx, "a", "", start)
		_, _ = s.Hit(ctx, "a", "", start)
		obs, err := s.Hit(ctx, "b", "", start)
		if err != nil || obs.Rate != 1 {
			t.Fatalf("got %v, %v", obs, err)
		}
	})

	t.Run("last minute is weighted", func(t *testing.T) {
		s := newStore(t)
		for i := 0; i < 10; i++ {
			_, _ = s.Hit(ctx, "a", "", start.Add(10*time.Second))
		}
		// Half way through the next minute, 10 old requests count as 5.
		obs, err := s.Hit(ctx, "a", "", start.Add(90*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		if math.Abs(obs.Rate-6) > 0.01 {
			t.Fatalf("got %v, want 6", obs.Rate)
		}
	})

	t.Run("old traffic is forgotten", func(t *testing.T) {
		s := newStore(t)
		for i := 0; i < 10; i++ {
			_, _ = s.Hit(ctx, "a", "", start)
		}
		obs, err := s.Hit(ctx, "a", "", start.Add(3*time.Minute))
		if err != nil || obs.Rate != 1 {
			t.Fatalf("got %v, %v", obs, err)
		}
	})

	t.Run("safe under concurrent use", func(t *testing.T) {
		s := newStore(t)
		var wg sync.WaitGroup
		for g := 0; g < 8; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < 50; i++ {
					if _, err := s.Hit(ctx, "shared", "", start); err != nil {
						t.Error(err)
						return
					}
				}
			}()
		}
		wg.Wait()
		obs, _ := s.Hit(ctx, "shared", "", start)
		if obs.Rate != 401 {
			t.Fatalf("got %v, want 401", obs.Rate)
		}
	})

	t.Run("scores come back with hits", func(t *testing.T) {
		s := newStore(t)
		if err := s.SetScores(ctx, map[string]float64{"bot": 87.5, "human": 3}, time.Hour); err != nil {
			t.Fatal(err)
		}
		if err := s.SetScores(ctx, nil, time.Hour); err != nil {
			t.Fatal(err)
		}
		obs, err := s.Hit(ctx, "bot", "", time.Now())
		if err != nil || obs.RiskScore != 87.5 {
			t.Fatalf("got %+v, %v", obs, err)
		}
		obs, _ = s.Hit(ctx, "nobody", "", time.Now())
		if obs.RiskScore != 0 {
			t.Fatalf("unknown client should score 0, got %v", obs.RiskScore)
		}
	})

	t.Run("a key can be claimed once", func(t *testing.T) {
		s := newStore(t)
		for i, want := range []bool{true, false, false} {
			got, err := s.Claim(ctx, "challenge-1", time.Minute)
			if err != nil || got != want {
				t.Fatalf("claim %d = %v, %v; want %v", i, got, err, want)
			}
		}
		if got, _ := s.Claim(ctx, "challenge-2", time.Minute); !got {
			t.Fatal("another key should be free")
		}
	})

	t.Run("ping", func(t *testing.T) {
		if err := newStore(t).Ping(ctx); err != nil {
			t.Fatal(err)
		}
	})
}

// addrContract checks that requests are counted per address as well as
// per client, so a client that changes its fingerprint every time is
// still seen.
func addrContract(t *testing.T, s Store) {
	ctx := context.Background()
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	var obs Observation
	var err error
	for i := range 4 {
		obs, err = s.Hit(ctx, fmt.Sprintf("acme:client%d", i), "acme:192.0.2.7", start)
		if err != nil {
			t.Fatal(err)
		}
	}
	if obs.Rate != 1 || obs.IPRate != 4 {
		t.Fatalf("got %+v, want rate 1 and address rate 4", obs)
	}
	// Another address, and a hit without one, are counted apart.
	if obs, _ = s.Hit(ctx, "acme:other", "acme:192.0.2.8", start); obs.IPRate != 1 {
		t.Fatalf("other address = %+v", obs)
	}
	if obs, _ = s.Hit(ctx, "acme:client0", "", start); obs.IPRate != 0 || obs.Rate != 2 {
		t.Fatalf("no address = %+v", obs)
	}
	// Half way through the next minute, half of the last one still counts.
	if obs, _ = s.Hit(ctx, "acme:new", "acme:192.0.2.7", start.Add(90*time.Second)); obs.IPRate != 3 {
		t.Fatalf("next minute = %+v, want address rate 3", obs)
	}
}

func TestMemoryStore(t *testing.T) {
	storeContract(t, func(*testing.T) Store { return NewMemory() })
	addrContract(t, NewMemory())
}

func TestRedisStore(t *testing.T) {
	storeContract(t, func(t *testing.T) Store {
		mr := miniredis.RunT(t)
		client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
		t.Cleanup(func() { _ = client.Close() })
		return NewRedis(client, "test:")
	})
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	addrContract(t, NewRedis(client, "test:"))
}

// canaryContract checks that Hit reports a known canary and nothing else.
// mark makes a token known.
func canaryContract(t *testing.T, s Store, mark func(token string)) {
	t.Helper()
	ctx := context.Background()
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	mark("123456789")

	obs, err := s.Hit(ctx, "c", "", now, "987654321", "123456789")
	if err != nil || obs.Canary != "123456789" || obs.Tripped != "" || obs.Rate != 1 {
		t.Fatalf("canary request: %+v, %v", obs, err)
	}
	// The client stays marked on its later requests, canary or not.
	obs, err = s.Hit(ctx, "c", "acme:192.0.2.1", now, "555555555")
	if err != nil || obs.Canary != "" || obs.Tripped != "123456789" || obs.Rate != 2 || obs.IPRate != 1 {
		t.Fatalf("plain request: %+v, %v", obs, err)
	}
	if obs, _ := s.Hit(ctx, "c", "", now); obs.Canary != "" || obs.Tripped != "123456789" {
		t.Fatalf("no ids given: %+v", obs)
	}
	if obs, _ := s.Hit(ctx, "other", "", now); obs.Tripped != "" {
		t.Fatalf("another client was marked: %+v", obs)
	}
}

func TestMemoryCanaries(t *testing.T) {
	known := map[string]bool{}
	m := NewMemory()
	m.CheckCanaries(func(tok string) bool { return known[tok] })
	canaryContract(t, m, func(tok string) { known[tok] = true })
	// The mark runs out, and Sweep forgets it.
	later := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC).Add(TrippedFor + time.Second)
	if obs, _ := m.Hit(context.Background(), "c", "", later); obs.Tripped != "" {
		t.Fatalf("mark outlived TrippedFor: %+v", obs)
	}
	m.Sweep(later)
	if n := len(m.shard("c").tripped); n != 0 {
		t.Fatalf("Sweep kept %d marks", n)
	}
	if obs, _ := NewMemory().Hit(context.Background(), "c", "", time.Now(), "123456789"); obs.Canary != "" {
		t.Fatal("a store without a canary check reported one")
	}
}

func TestRedisCanaries(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	// Mark tokens through the real registry, so a change to where it
	// keeps them breaks this test.
	reg := deception.NewRedisRegistry(client, "test:")
	canaryContract(t, NewRedis(client, "test:"), func(tok string) {
		if err := reg.Record(context.Background(), deception.Sighting{Token: tok, TenantID: "acme", ClientID: "someone"}); err != nil {
			t.Fatal(err)
		}
	})
	// The mark sits beside the client's counters, so in Redis Cluster the
	// hit script can read it, and it runs out on its own.
	ttl := mr.TTL("test:rate:{c}:tripped")
	if ttl <= 0 || ttl > TrippedFor {
		t.Fatalf("mark TTL = %v", ttl)
	}
}

func TestRedisAddressHitLoadsScript(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer client.Close()
	s := NewRedis(client, "t:")
	ctx := context.Background()
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	// A fresh server has no cached script; the pipeline must recover.
	if err := client.ScriptFlush(ctx).Err(); err != nil {
		t.Fatal(err)
	}
	obs, err := s.Hit(ctx, "x", "acme:192.0.2.1", now)
	if err != nil || obs.Rate != 1 || obs.IPRate != 1 {
		t.Fatalf("got %+v, %v", obs, err)
	}
	key := fmt.Sprintf("t:addr:{acme:192.0.2.1}:%d", bucketOf(now))
	if ttl := mr.TTL(key); ttl != 2*time.Minute {
		t.Fatalf("address key ttl = %v, want 2m", ttl)
	}
}

func TestRedisKeysExpire(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer client.Close()
	s := NewRedis(client, "t:")

	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	if _, err := s.Hit(context.Background(), "x", "", now); err != nil {
		t.Fatal(err)
	}
	key := fmt.Sprintf("t:rate:{x}:%d", bucketOf(now))
	if ttl := mr.TTL(key); ttl != 2*time.Minute {
		t.Fatalf("ttl = %v, want 2m", ttl)
	}
	if ttl := mr.TTL("t:rate:{x}:first"); ttl != firstSeenTTL {
		t.Fatalf("first seen ttl = %v, want %v", ttl, firstSeenTTL)
	}
}

func TestRedisErrorIsReturned(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr(), MaxRetries: -1})
	defer client.Close()
	mr.Close()

	if _, err := NewRedis(client, "").Hit(context.Background(), "x", "", time.Now()); err == nil {
		t.Fatal("expected an error when redis is down")
	}
}

func TestMemorySweep(t *testing.T) {
	m := NewMemory()
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	_, _ = m.Hit(context.Background(), "old", "", start)
	_, _ = m.Hit(context.Background(), "new", "", start.Add(2*time.Minute))
	m.Sweep(start.Add(2 * time.Minute))
	if m.Len() != 1 {
		t.Fatalf("got %d clients, want 1", m.Len())
	}
}

func BenchmarkMemoryHit(b *testing.B) {
	m := NewMemory()
	ctx := context.Background()
	now := time.Now()
	b.ReportAllocs()
	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			_, _ = m.Hit(ctx, fmt.Sprintf("c%d", i%1024), "", now)
			i++
		}
	})
}

// BenchmarkRedisHit measures one Hit against a real Redis, with and
// without the address count and a canary lookup. It needs a server, so it
// runs only when TARPIT_BENCH_REDIS names one, for example localhost:6379.
func BenchmarkRedisHit(b *testing.B) {
	addr := os.Getenv("TARPIT_BENCH_REDIS")
	if addr == "" {
		b.Skip("set TARPIT_BENCH_REDIS to run against a real Redis")
	}
	client := redis.NewClient(&redis.Options{Addr: addr})
	b.Cleanup(func() { _ = client.Close() })
	s := NewRedis(client, "bench:")
	ctx := context.Background()
	cases := []struct {
		name     string
		addr     string
		canaries []string
	}{
		{"client", "", nil},
		{"client+address", "acme:192.0.2.1", nil},
		{"client+address+canary", "acme:192.0.2.1", []string{"123456789"}},
	}
	for _, c := range cases {
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; b.Loop(); i++ {
				if _, err := s.Hit(ctx, "c"+strconv.Itoa(i%1024), c.addr, time.Now(), c.canaries...); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
