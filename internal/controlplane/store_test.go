package controlplane

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/policy"
)

func storeContract(t *testing.T, newStore func(t *testing.T) Store) {
	ctx := context.Background()
	sample := &policy.Policy{Rules: []policy.Rule{{ID: "a", Action: policy.ActionBlock}}}

	t.Run("empty store returns version 0", func(t *testing.T) {
		p, err := newStore(t).Latest(ctx)
		if err != nil || p.Version != 0 || p.Rules == nil {
			t.Fatalf("got %+v, %v", p, err)
		}
	})

	t.Run("versions go up by one", func(t *testing.T) {
		s := newStore(t)
		for want := int64(1); want <= 3; want++ {
			p, err := s.Publish(ctx, sample, AnyVersion, "test")
			if err != nil || p.Version != want {
				t.Fatalf("publish %d: got %+v, %v", want, p, err)
			}
		}
		latest, _ := s.Latest(ctx)
		if latest.Version != 3 || latest.Rules[0].ID != "a" {
			t.Fatalf("latest = %+v", latest)
		}
		old, err := s.Get(ctx, 2)
		if err != nil || old.Version != 2 {
			t.Fatalf("get 2: %+v, %v", old, err)
		}
		if _, err := s.Get(ctx, 99); !errors.Is(err, ErrNotFound) {
			t.Fatalf("get 99: %v", err)
		}
		hist, _ := s.History(ctx, 2)
		if len(hist) != 2 || hist[0].Version != 3 || hist[0].Author != "test" {
			t.Fatalf("history = %+v", hist)
		}
	})

	t.Run("stale base version conflicts", func(t *testing.T) {
		s := newStore(t)
		if _, err := s.Publish(ctx, sample, 0, "a"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Publish(ctx, sample, 0, "b"); !errors.Is(err, ErrVersionConflict) {
			t.Fatalf("got %v", err)
		}
	})

	t.Run("concurrent publishes get unique versions", func(t *testing.T) {
		s := newStore(t)
		var wg sync.WaitGroup
		var mu sync.Mutex
		seen := map[int64]bool{}
		for i := 0; i < 10; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				p, err := s.Publish(ctx, sample, AnyVersion, "c")
				if err != nil {
					t.Error(err)
					return
				}
				mu.Lock()
				seen[p.Version] = true
				mu.Unlock()
			}()
		}
		wg.Wait()
		if len(seen) != 10 {
			t.Fatalf("got %d unique versions", len(seen))
		}
	})
}

func TestMemoryStore(t *testing.T) {
	storeContract(t, func(*testing.T) Store { return NewMemoryStore() })
}

// The Postgres tests run when TARPIT_TEST_POSTGRES_DSN points at a database
// they are allowed to wipe. CI provides one.
func testPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("TARPIT_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("TARPIT_TEST_POSTGRES_DSN is not set")
	}
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func freshPostgres(t *testing.T) *Postgres {
	t.Helper()
	pool := testPool(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `DROP TABLE IF EXISTS policy_revisions, schema_migrations`); err != nil {
		t.Fatal(err)
	}
	s := NewPostgres(pool)
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	// Running migrations twice must be harmless.
	if err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestPostgresStore(t *testing.T) {
	storeContract(t, func(t *testing.T) Store { return freshPostgres(t) })
}

func TestPostgresListen(t *testing.T) {
	s := freshPostgres(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	woke := make(chan struct{}, 8)
	go s.Listen(ctx, slog.New(slog.DiscardHandler), func() { woke <- struct{}{} })

	// The listener calls back once as soon as it is connected.
	select {
	case <-woke:
	case <-time.After(5 * time.Second):
		t.Fatal("listener never connected")
	}

	if _, err := s.Publish(ctx, &policy.Policy{Rules: []policy.Rule{}}, AnyVersion, "t"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-woke:
	case <-time.After(5 * time.Second):
		t.Fatal("no notification after publish")
	}
}
