package scoring

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/chconn/chtest"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/state"
)

type fakeSource struct {
	mu      sync.Mutex
	clients []Client
	saved   []Result
}

func (f *fakeSource) RecentClients(context.Context, time.Duration, int, int) ([]Client, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.clients, nil
}

func (f *fakeSource) SaveScores(_ context.Context, _ time.Time, rs []Result) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saved = append(f.saved, rs...)
	return nil
}

func newService(t *testing.T, client redis.UniversalClient, src Source, instance string) *Service {
	t.Helper()
	s, err := NewService(context.Background(), ServiceConfig{
		Source:   src,
		Store:    state.NewRedis(client, "t:"),
		Redis:    client,
		Prefix:   "t:",
		Interval: time.Second,
		Instance: instance,
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestServiceRoundWritesScores(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer client.Close()

	src := &fakeSource{clients: population(7, 200, 30, 0.9)}
	svc := newService(t, client, src, "a")
	if err := svc.Round(context.Background()); err != nil {
		t.Fatal(err)
	}

	store := state.NewRedis(client, "t:")
	obs, err := store.Hit(context.Background(), "acme:b0", "", time.Now())
	if err != nil || obs.RiskScore < 90 {
		t.Fatalf("bot score = %v, %v", obs.RiskScore, err)
	}
	obs, _ = store.Hit(context.Background(), "acme:h0", "", time.Now())
	if obs.RiskScore > 50 {
		t.Fatalf("human score = %v", obs.RiskScore)
	}
	if len(src.saved) != 230 {
		t.Fatalf("saved %d results", len(src.saved))
	}
	if !mr.Exists("t:scorer:model") {
		t.Fatal("model was not saved")
	}

	// A new replica picks up where the old one stopped.
	again := newService(t, client, src, "b")
	if again.scorer.Model().Trained != svc.scorer.Model().Trained || svc.scorer.Model().Trained == 0 {
		t.Fatalf("model not restored: %d vs %d", again.scorer.Model().Trained, svc.scorer.Model().Trained)
	}
}

func TestOnlyOneReplicaLeads(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer client.Close()

	srcA, srcB := &fakeSource{clients: population(1, 10, 0, 0)}, &fakeSource{clients: population(1, 10, 0, 0)}
	a := newService(t, client, srcA, "a")
	b := newService(t, client, srcB, "b")

	for i := 0; i < 3; i++ {
		_ = a.Round(context.Background())
		_ = b.Round(context.Background())
	}
	if len(srcA.saved) == 0 || len(srcB.saved) != 0 {
		t.Fatalf("a saved %d, b saved %d; only a should lead", len(srcA.saved), len(srcB.saved))
	}

	// When a's lock runs out, b takes over.
	mr.FastForward(5 * time.Second)
	_ = b.Round(context.Background())
	if len(srcB.saved) == 0 {
		t.Fatal("b should lead after a's lock expired")
	}
}

// blockingSource never answers until the round gives up, as a ClickHouse
// query stuck on a slow node would.
type blockingSource struct{ fakeSource }

func (*blockingSource) RecentClients(ctx context.Context, _ time.Duration, _, _ int) ([]Client, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestSlowRoundGivesUpBeforeTheLockRunsOut(t *testing.T) {
	mr := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	defer client.Close()
	svc := newService(t, client, &blockingSource{}, "a")

	start := time.Now()
	err := svc.Round(context.Background())
	took := time.Since(start)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want a deadline", err)
	}
	if took >= lockIntervals*time.Second {
		t.Fatalf("round took %v, as long as the lock lasts", took)
	}
	if roundLimit >= lockIntervals {
		t.Fatal("a round may outlast the leader lock")
	}
}

func TestNewServiceValidates(t *testing.T) {
	if _, err := NewService(context.Background(), ServiceConfig{}); err == nil {
		t.Fatal("expected an error")
	}
}

// Changing the retention after install changes the table, rather than
// being ignored because the table already exists.
func TestMigrateFollowsRetention(t *testing.T) {
	dsn := chtest.DSN(t, "retention")
	ctx := context.Background()
	w, err := OpenWarehouse(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	ttl := func() string {
		t.Helper()
		var engine string
		if err := w.conn.QueryRow(ctx, `SELECT engine_full FROM system.tables WHERE database = currentDatabase() AND name = 'requests'`).Scan(&engine); err != nil {
			t.Fatal(err)
		}
		m := retentionTTL.FindStringSubmatch(engine)
		if m == nil {
			t.Fatalf("no TTL in %q", engine)
		}
		return m[1]
	}
	for _, days := range []int{30, 7, 7, 90} {
		if err := w.Migrate(ctx, SchemaConfig{RetentionDays: days}); err != nil {
			t.Fatal(err)
		}
		if got := ttl(); got != strconv.Itoa(days) {
			t.Fatalf("retention %d: table keeps %s days", days, got)
		}
	}
}

// Scorer replicas starting together all migrate at once; that must not
// fail any of them, Kafka queue included.
func TestScorersMigrateTogether(t *testing.T) {
	dsn := chtest.DSN(t, "together")
	ctx := context.Background()
	cfg := SchemaConfig{RetentionDays: 9, KafkaBrokers: []string{"127.0.0.1:1"}, KafkaTopic: "tarpit.test"}
	var wg sync.WaitGroup
	errs := make(chan error, 6)
	for range 6 {
		wg.Go(func() {
			w, err := OpenWarehouse(ctx, dsn)
			if err != nil {
				errs <- err
				return
			}
			defer w.Close()
			errs <- w.Migrate(ctx, cfg)
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}

	// The queue points at nowhere; drop it so the server stops trying.
	w, err := OpenWarehouse(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	_ = w.conn.Exec(ctx, `DROP VIEW IF EXISTS requests_ingest`)
	_ = w.conn.Exec(ctx, `DROP TABLE IF EXISTS requests_queue`)
}

// The ClickHouse test runs when TARPIT_TEST_CLICKHOUSE_DSN points at a
// database it may write to. CI provides one.
func TestWarehouseFeatures(t *testing.T) {
	dsn := chtest.DSN(t, "scoring")
	ctx := context.Background()
	w, err := OpenWarehouse(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if err := w.Migrate(ctx, SchemaConfig{}); err != nil {
		t.Fatal(err)
	}
	if err := w.Migrate(ctx, SchemaConfig{}); err != nil {
		t.Fatal("migrate must be repeatable:", err)
	}

	batch, err := w.conn.PrepareBatch(ctx, "INSERT INTO requests (ts, tenant_id, client_id, path, user_agent, tls_hash, header_shape, has_referer, action, rule, risk_score, status)")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Add(-time.Minute)
	chrome := "Mozilla/5.0 Chrome/120.0"
	// A crawler walking ids one by one every 100ms, with a rare handshake.
	for i := 0; i < 50; i++ {
		_ = batch.Append(now.Add(time.Duration(i)*100*time.Millisecond), "shop", "crawler", fmt.Sprintf("/api/products/%d", i+1),
			chrome, "rare", "shapeA", false, "deceive", "scraping-tools", float32(0), uint16(200))
	}
	// Ten people browsing at random times with a common handshake.
	for p := 0; p < 10; p++ {
		for i := 0; i < 5; i++ {
			_ = batch.Append(now.Add(time.Duration(p*1000+i*i*700)*time.Millisecond), "shop", fmt.Sprintf("person%d", p),
				fmt.Sprintf("/api/products/%d", (p*7+i*13)%40+1), chrome, "common", "shapeB", true, "allow", "", float32(0), uint16(200))
		}
	}
	// A botnet: three addresses, each asking for four ids in order and
	// handing the crawl to the next.
	for b := 0; b < 3; b++ {
		for i := 0; i < 4; i++ {
			_ = batch.Append(now.Add(time.Duration(b*2000+i*400)*time.Millisecond), "shop", fmt.Sprintf("bot%d", b),
				fmt.Sprintf("/api/products/%d", 100+b*4+i), chrome, "common", "shapeB", false, "allow", "", float32(0), uint16(200))
		}
	}
	if err := batch.Send(); err != nil {
		t.Fatal(err)
	}

	clients, err := w.RecentClients(ctx, 10*time.Minute, 3, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if len(clients) != 14 {
		t.Fatalf("got %d clients", len(clients))
	}
	var crawler, person, bot1 Client
	for _, c := range clients {
		switch c.ID {
		case "crawler":
			crawler = c
		case "person0":
			person = c
		case "bot1":
			bot1 = c
		}
	}
	if len(bot1.Runs) != 1 || bot1.Runs[0].StartID != 104 || bot1.Runs[0].EndID != 107 ||
		bot1.Runs[0].EndMS-bot1.Runs[0].StartMS != 1200 {
		t.Fatalf("bot1 runs wrong: %+v", bot1.Runs)
	}
	// The crawler walks ids 1 to 50 in one run; people open ids at random
	// and so have none.
	if len(crawler.Runs) != 1 || crawler.Runs[0].StartID != 1 || crawler.Runs[0].EndID != 50 {
		t.Fatalf("crawler runs wrong: %+v", crawler.Runs)
	}
	if len(person.Runs) != 0 {
		t.Fatalf("person runs = %+v, want none", person.Runs)
	}
	if crawler.TenantID != "shop" {
		t.Fatalf("crawler tenant = %q", crawler.TenantID)
	}
	if crawler.Requests != 50 || crawler.SequentialRatio < 0.99 || crawler.GapCV > 0.01 || crawler.RuleHits != 50 || crawler.QuietAllows {
		t.Fatalf("crawler features wrong: %+v", crawler)
	}
	if crawler.RefererRatio != 0 || crawler.TLSShare > 0.1 || crawler.HeaderShare > 0.1 {
		t.Fatalf("crawler fingerprint features wrong: %+v", crawler)
	}
	if person.Requests != 5 || !person.QuietAllows || person.RefererRatio != 1 || person.TLSShare < 0.9 || person.HeaderShare < 0.9 {
		t.Fatalf("person features wrong: %+v", person)
	}

	results := NewScorer(nil).Score(clients)
	if err := w.SaveScores(ctx, time.Now(), results); err != nil {
		t.Fatal(err)
	}
	var n uint64
	if err := w.conn.QueryRow(ctx, "SELECT count() FROM client_scores").Scan(&n); err != nil || n != 14 {
		t.Fatalf("saved %d scores, %v", n, err)
	}
	// The three bots handed the crawl on, so they are saved as one chain.
	if err := w.conn.QueryRow(ctx, "SELECT count() FROM client_scores WHERE chain_id = 'bot0' AND chain_size = 3").Scan(&n); err != nil || n != 3 {
		t.Fatalf("saved %d chain members, %v", n, err)
	}
}
