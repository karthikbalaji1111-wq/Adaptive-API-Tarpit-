package alerts

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/analytics"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/deception"
)

type memStore struct {
	mu         sync.Mutex
	hooks      []Webhook
	claims     map[string]time.Time
	deliveries []Delivery
}

func (s *memStore) ActiveWebhooks(context.Context) ([]Webhook, error) { return s.hooks, nil }

func (s *memStore) ClaimAlert(_ context.Context, id, key string, cooldown time.Duration) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := id + "|" + key
	if at, ok := s.claims[k]; ok && time.Since(at) < cooldown {
		return false, nil
	}
	s.claims[k] = time.Now()
	return true, nil
}

func (s *memStore) ReleaseAlert(_ context.Context, id, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.claims, id+"|"+key)
	return nil
}

func (s *memStore) RecordDelivery(_ context.Context, d Delivery) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.deliveries = append(s.deliveries, d)
	return nil
}

type fakeSource struct {
	clients map[string][]analytics.ClientSummary
	chains  map[string][]analytics.ChainSummary
	hits    map[string][]analytics.CanaryHit
	err     error
}

func (f fakeSource) CanaryHits(_ context.Context, t string, _ time.Duration, _ int) ([]analytics.CanaryHit, error) {
	return f.hits[t], f.err
}

func (f fakeSource) Clients(_ context.Context, t string, _ time.Duration, _ int) ([]analytics.ClientSummary, error) {
	return f.clients[t], f.err
}

func (f fakeSource) Chains(_ context.Context, t string, _ time.Duration, _ int) ([]analytics.ChainSummary, error) {
	return f.chains[t], f.err
}

// receiver records the messages a test webhook gets.
type receiver struct {
	mu     sync.Mutex
	got    []Message
	status atomic.Int32
	srv    *httptest.Server
}

func newReceiver(t *testing.T) *receiver {
	r := &receiver{}
	r.status.Store(http.StatusOK)
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		var m Message
		_ = json.Unmarshal(body, &m)
		r.mu.Lock()
		r.got = append(r.got, m)
		r.mu.Unlock()
		w.WriteHeader(int(r.status.Load()))
	}))
	t.Cleanup(r.srv.Close)
	return r
}

func (r *receiver) types() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, m := range r.got {
		out = append(out, m.Type+":"+m.Tenant)
	}
	return out
}

func newTestWatcher(t *testing.T, store *memStore, src Source, reg prometheus.Registerer) *Watcher {
	t.Helper()
	w, err := NewWatcher(WatcherConfig{
		Store: store, Source: src, Registry: reg,
		Sender: NewSender(SenderConfig{Attempts: 1, Backoff: time.Millisecond, AllowPrivate: true}),
	})
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func TestWatcherSendsEachAlertOnce(t *testing.T) {
	rcv := newReceiver(t)
	store := &memStore{claims: map[string]time.Time{}, hooks: []Webhook{
		{ID: "h1", TenantID: "shop", URL: rcv.srv.URL, Events: EventTypes, MinScore: 80, Secret: []byte("s")},
	}}
	src := fakeSource{
		clients: map[string][]analytics.ClientSummary{"shop": {
			{ClientID: "bot", RiskScore: 95},
			{ClientID: "person", RiskScore: 12},
		}},
		chains: map[string][]analytics.ChainSummary{"shop": {{ChainID: "c1", Clients: 4}}},
	}
	reg := prometheus.NewRegistry()
	w := newTestWatcher(t, store, src, reg)

	for range 3 {
		if err := w.Round(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	got := rcv.types()
	if len(got) != 2 {
		t.Fatalf("want one alert for the bot and one for the chain, got %v", got)
	}
	if len(store.deliveries) != 2 || !store.deliveries[0].OK() {
		t.Errorf("deliveries: %+v", store.deliveries)
	}
	if n := testutil.ToFloat64(w.sent.WithLabelValues(EventClientFlagged, "ok")); n != 1 {
		t.Errorf("metric: %v", n)
	}
	if n := testutil.ToFloat64(w.rounds.WithLabelValues("ok")); n != 3 {
		t.Errorf("ok rounds = %v", n)
	}
}

func TestWatcherHonoursEventsAndThreshold(t *testing.T) {
	rcv := newReceiver(t)
	store := &memStore{claims: map[string]time.Time{}, hooks: []Webhook{
		{ID: "chains-only", TenantID: "shop", URL: rcv.srv.URL, Events: []string{EventChainDetected}, Secret: []byte("s")},
		{ID: "strict", TenantID: "shop", URL: rcv.srv.URL, Events: []string{EventClientFlagged}, MinScore: 99, Secret: []byte("s")},
	}}
	src := fakeSource{
		clients: map[string][]analytics.ClientSummary{"shop": {{ClientID: "bot", RiskScore: 95}}},
		chains:  map[string][]analytics.ChainSummary{"shop": {{ChainID: "c1", Clients: 3}}},
	}
	w := newTestWatcher(t, store, src, nil)
	if err := w.Round(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := rcv.types(); len(got) != 1 || got[0] != EventChainDetected+":shop" {
		t.Fatalf("got %v", got)
	}
}

func TestWatcherRetriesAfterAFailedDelivery(t *testing.T) {
	rcv := newReceiver(t)
	rcv.status.Store(http.StatusServiceUnavailable)
	store := &memStore{claims: map[string]time.Time{}, hooks: []Webhook{
		{ID: "h1", TenantID: "shop", URL: rcv.srv.URL, Events: EventTypes, MinScore: 50, Secret: []byte("s")},
	}}
	src := fakeSource{clients: map[string][]analytics.ClientSummary{"shop": {
		{ClientID: "a", RiskScore: 90}, {ClientID: "b", RiskScore: 90},
	}}}
	w := newTestWatcher(t, store, src, nil)

	_ = w.Round(context.Background())
	if n := len(rcv.types()); n != 1 {
		t.Fatalf("a receiver that is down should get one try per round, got %d", n)
	}
	rcv.status.Store(http.StatusOK)
	_ = w.Round(context.Background())
	if n := len(rcv.types()); n != 3 {
		t.Fatalf("both alerts should go out once the receiver is back, got %d calls", n)
	}
}

func TestWatcherCapsEachRound(t *testing.T) {
	rcv := newReceiver(t)
	store := &memStore{claims: map[string]time.Time{}, hooks: []Webhook{
		{ID: "h1", TenantID: "shop", URL: rcv.srv.URL, Events: EventTypes, Secret: []byte("s")},
	}}
	var clients []analytics.ClientSummary
	for i := range 30 {
		clients = append(clients, analytics.ClientSummary{ClientID: string(rune('a' + i)), RiskScore: 99})
	}
	w := newTestWatcher(t, store, fakeSource{clients: map[string][]analytics.ClientSummary{"shop": clients}}, nil)
	w.cfg.MaxPerRound = 5
	_ = w.Round(context.Background())
	if n := len(rcv.types()); n != 5 {
		t.Fatalf("got %d", n)
	}
}

func TestWatcherFollowsTheLeader(t *testing.T) {
	rcv := newReceiver(t)
	store := &memStore{claims: map[string]time.Time{}, hooks: []Webhook{
		{ID: "h1", TenantID: "shop", URL: rcv.srv.URL, Events: EventTypes, Secret: []byte("s")},
	}}
	src := fakeSource{clients: map[string][]analytics.ClientSummary{"shop": {{ClientID: "bot", RiskScore: 99}}}}
	w := newTestWatcher(t, store, src, nil)
	w.cfg.Lead = func(context.Context) (bool, error) { return false, nil }
	if err := w.Round(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := len(rcv.types()); n != 0 {
		t.Fatalf("a standby replica sent %d alerts", n)
	}
	if n := testutil.ToFloat64(w.rounds.WithLabelValues("standby")); n != 1 {
		t.Fatalf("standby rounds = %v", n)
	}
	w.cfg.Lead = func(context.Context) (bool, error) { return false, errors.New("postgres down") }
	if err := w.Round(context.Background()); err == nil {
		t.Fatal("a failed leader check was ignored")
	}
	if n := testutil.ToFloat64(w.rounds.WithLabelValues("failed")); n != 1 {
		t.Fatalf("failed rounds = %v", n)
	}
}

func TestWatcherReportsSourceErrors(t *testing.T) {
	store := &memStore{claims: map[string]time.Time{}, hooks: []Webhook{
		{ID: "h1", TenantID: "shop", URL: "https://example.com", Events: EventTypes, Secret: []byte("s")},
	}}
	w := newTestWatcher(t, store, fakeSource{err: errors.New("clickhouse down")}, nil)
	if err := w.Round(context.Background()); err == nil {
		t.Fatal("want an error")
	}
	if ok, failed := testutil.ToFloat64(w.rounds.WithLabelValues("ok")), testutil.ToFloat64(w.rounds.WithLabelValues("failed")); ok != 0 || failed != 1 {
		t.Fatalf("rounds ok %v, failed %v", ok, failed)
	}
}

func TestWatcherTracesCanaryFollowers(t *testing.T) {
	rcv := newReceiver(t)
	store := &memStore{claims: map[string]time.Time{}, hooks: []Webhook{
		{ID: "h1", TenantID: "shop", URL: rcv.srv.URL, Events: []string{EventCanaryFollow}, Secret: []byte("s"), Format: FormatSlack},
	}}
	served := time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)
	reg := deception.NewMemoryRegistry()
	_ = reg.Record(context.Background(), deception.Sighting{Token: "123456789", TenantID: "shop", ClientID: "first", IP: "203.0.113.1", FirstSeen: served})
	src := fakeSource{hits: map[string][]analytics.CanaryHit{"shop": {
		{ClientID: "later", IP: "198.51.100.2", Path: "/api/products/123456789"},
		{ClientID: "later", IP: "198.51.100.2", Path: "/api/products/123456789"},
	}}}
	w := newTestWatcher(t, store, src, nil)
	w.cfg.Canaries = reg
	if err := w.Round(context.Background()); err != nil {
		t.Fatal(err)
	}
	rcv.mu.Lock()
	defer rcv.mu.Unlock()
	if len(rcv.got) != 1 {
		t.Fatalf("want one alert per client, got %d", len(rcv.got))
	}
	follow := w.traceCanary(context.Background(), src.hits["shop"][0])
	if follow.Canary != "123456789" || follow.ReceivedBy == nil || follow.ReceivedBy.ClientID != "first" {
		t.Fatalf("trace = %+v", follow)
	}
	want := "Tarpit [shop]: client later at 198.51.100.2 asked for /api/products/123456789, a record that exists only in fake data. It was served to client first at 203.0.113.1 on 1 Dec 09:30 UTC."
	if got := Summary(Message{Tenant: "shop", Type: EventCanaryFollow, Data: follow}); got != want {
		t.Errorf("summary:\n got %s\nwant %s", got, want)
	}
}
