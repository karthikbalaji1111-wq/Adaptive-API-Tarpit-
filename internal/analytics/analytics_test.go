package analytics

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/chconn"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/chconn/chtest"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/fingerprint"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/scoring"
)

func TestStepFor(t *testing.T) {
	cases := map[time.Duration]time.Duration{
		15 * time.Minute:   10 * time.Second,
		time.Hour:          time.Minute,
		6 * time.Hour:      5 * time.Minute,
		24 * time.Hour:     15 * time.Minute,
		7 * 24 * time.Hour: 3 * time.Hour,
	}
	for window, want := range cases {
		if got := stepFor(window); got != want {
			t.Errorf("stepFor(%v) = %v, want %v", window, got, want)
		}
	}
}

func TestArrayParam(t *testing.T) {
	if got := arrayParam([]string{"a", "b'c"}); got != `['a','b\'c']` {
		t.Fatalf("got %s", got)
	}
}

// This test needs a ClickHouse it may write to. CI provides one.
func TestQueries(t *testing.T) {
	dsn := chtest.DSN(t, "analytics")
	ctx := context.Background()
	conn, err := chconn.Open(ctx, dsn, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	w, err := scoring.OpenWarehouse(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if err := w.Migrate(ctx, scoring.SchemaConfig{}); err != nil {
		t.Fatal(err)
	}

	batch, err := conn.PrepareBatch(ctx, "INSERT INTO requests (ts, tenant_id, client_id, ip, method, path, user_agent, action, rule, monitored_rule, status, risk_score, duration_ms)")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Add(-time.Minute)
	for i := range 20 {
		_ = batch.Append(now.Add(time.Duration(i)*time.Second), "shop", "bot1", "203.0.113.9", "GET", "/api/products/1",
			"curl/8", "deceive", "scraping-tools", "", uint16(200), float32(10+i), float32(1))
	}
	for i := range 5 {
		_ = batch.Append(now.Add(time.Duration(i)*time.Second), "shop", "person", "198.51.100.1", "GET", "/",
			"Mozilla/5.0", "allow", "", "try-session", uint16(200), float32(0), float32(2))
	}
	// Another tenant's traffic must never show up.
	_ = batch.Append(now, "other", "bot1", "192.0.2.1", "GET", "/", "x", "block", "r", "try-session", uint16(403), float32(99), float32(1))
	if err := batch.Send(); err != nil {
		t.Fatal(err)
	}
	chain := scoring.Chain{ID: "bot1", Size: 2}
	if err := w.SaveScores(ctx, time.Now(), []scoring.Result{
		{TenantID: "shop", ClientID: "bot1", Score: 88, Reasons: []string{"walks through ids in order"}, Chain: chain},
		{TenantID: "shop", ClientID: "bot9", Score: 61, Chain: chain},
		{TenantID: "other", ClientID: "bot1", Score: 99, Chain: chain},
	}); err != nil {
		t.Fatal(err)
	}

	a := New(conn)
	o, err := a.Overview(ctx, "shop", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if o.Requests != 25 || o.Clients != 2 || o.CanaryHits != 0 || o.ByAction["deceive"] != 20 || o.ByAction["allow"] != 5 || o.ByAction["block"] != 0 {
		t.Fatalf("overview = %+v", o)
	}
	if len(o.TopRules) != 1 || o.TopRules[0].Rule != "scraping-tools" || o.TopRules[0].Count != 20 {
		t.Fatalf("top rules = %+v", o.TopRules)
	}
	if len(o.Monitored) != 1 || o.Monitored[0] != (MonitoredRule{Rule: "try-session", Requests: 5, Clients: 1}) {
		t.Fatalf("monitored rules = %+v", o.Monitored)
	}
	if o.LatencyP50 < 1.9 || o.LatencyP50 > 2.1 {
		t.Fatalf("p50 = %v", o.LatencyP50)
	}

	// bot1 and person each send one fingerprint from one address, so
	// neither spreads far enough to be a cohort.
	cohorts, err := a.Cohorts(ctx, "shop", time.Hour, 10)
	if err != nil || len(cohorts) != 0 {
		t.Fatalf("cohorts = %+v, %v", cohorts, err)
	}
	swarm, err := conn.PrepareBatch(ctx, "INSERT INTO requests (ts, tenant_id, client_id, ip, path, user_agent, tls_hash, action)")
	if err != nil {
		t.Fatal(err)
	}
	for i := range 4 {
		_ = swarm.Append(now, "swarm", fmt.Sprintf("c%d", i), fmt.Sprintf("192.0.2.%d", i), fmt.Sprintf("/p/%d", i), "Chrome", "t13x", "allow")
	}
	_ = swarm.Append(now, "swarm", "c0", "192.0.2.0", "/p/9", "Chrome", "t13x", "deceive")
	if err := swarm.Send(); err != nil {
		t.Fatal(err)
	}
	cohorts, err = a.Cohorts(ctx, "swarm", time.Hour, 10)
	if err != nil || len(cohorts) != 1 {
		t.Fatalf("cohorts = %+v, %v", cohorts, err)
	}
	if co := cohorts[0]; co.Addresses != 4 || co.Clients != 4 || co.Requests != 5 || co.Paths != 5 || co.ActedShare != 0.2 || co.TLSHash != "t13x" {
		t.Fatalf("cohort = %+v", co)
	}

	// One request asked for a canary record; only it is listed.
	tripped, err := conn.PrepareBatch(ctx, "INSERT INTO requests (ts, tenant_id, client_id, ip, path, user_agent, client_flags, action)")
	if err != nil {
		t.Fatal(err)
	}
	_ = tripped.Append(now, "trip", "crawler", "192.0.2.50", "/api/products/123456789", "Chrome", uint16(fingerprint.FlagFollowsCanary|fingerprint.FlagHeadless), "tarpit")
	_ = tripped.Append(now, "trip", "crawler", "192.0.2.50", "/api/products/1", "Chrome", uint16(fingerprint.FlagHeadless), "deceive")
	if err := tripped.Send(); err != nil {
		t.Fatal(err)
	}
	hits, err := a.CanaryHits(ctx, "trip", time.Hour, 10)
	if err != nil || len(hits) != 1 || hits[0].Path != "/api/products/123456789" || hits[0].ClientID != "crawler" || hits[0].Action != "tarpit" {
		t.Fatalf("canary hits = %+v, %v", hits, err)
	}
	if o, err := a.Overview(ctx, "trip", time.Hour); err != nil || o.CanaryHits != 1 || o.Requests != 2 {
		t.Fatalf("trip overview = %+v, %v", o, err)
	}

	clients, err := a.Clients(ctx, "shop", time.Hour, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(clients) != 2 || clients[0].ClientID != "bot1" || clients[0].Requests != 20 {
		t.Fatalf("clients = %+v", clients)
	}
	if clients[0].RiskScore != 88 || len(clients[0].Reasons) != 1 || clients[0].PeakRisk != 29 {
		t.Fatalf("bot1 = %+v", clients[0])
	}

	d, err := a.Client(ctx, "shop", "bot1", 5)
	if err != nil {
		t.Fatal(err)
	}
	if d.Requests != 20 || len(d.Events) != 5 || len(d.Scores) != 1 || d.IP != "203.0.113.9" || d.ByAction["deceive"] != 20 {
		t.Fatalf("detail = %+v", d)
	}
	if _, err := a.Client(ctx, "shop", "nobody", 5); !errors.Is(err, ErrNoData) {
		t.Fatalf("unknown client: %v", err)
	}

	chains, err := a.Chains(ctx, "shop", time.Hour, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(chains) != 1 || chains[0].ChainID != "bot1" || chains[0].Clients != 2 || chains[0].PeakRisk != 88 {
		t.Fatalf("chains = %+v", chains)
	}
	// Members come riskiest first, with the address each was last seen on.
	m := chains[0].Members
	if len(m) != 2 || m[0].ClientID != "bot1" || m[0].IP != "203.0.113.9" || m[1].ClientID != "bot9" || m[1].IP != "" {
		t.Fatalf("members = %+v", m)
	}
}
