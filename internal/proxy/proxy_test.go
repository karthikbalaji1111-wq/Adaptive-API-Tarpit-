package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/deception"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/events"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/fingerprint"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/policy"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/policysync"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/state"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/tarpit"
)

const testPolicy = `{
  "version": 1,
  "rules": [
    {"id": "bots", "match": {"user_agent_regex": "(?i)scrapy"}, "action": "block"},
    {"id": "search", "match": {"path_prefix": "/search"}, "action": "throttle", "rate_limit_per_minute": 3}
  ]
}`

type harness struct {
	proxy    *Proxy
	metrics  *Metrics
	upstream *httptest.Server
	seen     chan http.Header
}

type brokenStore struct{}

func (brokenStore) Hit(context.Context, string, time.Time) (state.Observation, error) {
	return state.Observation{}, errors.New("connection refused")
}
func (brokenStore) SetScores(context.Context, map[string]float64, time.Duration) error {
	return errors.New("connection refused")
}
func (brokenStore) Ping(context.Context) error { return errors.New("down") }

func newHarness(t *testing.T, store state.Store, failOpen bool) *harness {
	t.Helper()
	h := &harness{seen: make(chan http.Header, 16)}
	h.upstream = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.seen <- r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(h.upstream.Close)

	p, err := policy.Parse([]byte(testPolicy))
	if err != nil {
		t.Fatal(err)
	}
	eng, err := policy.Compile(p)
	if err != nil {
		t.Fatal(err)
	}
	ips, _ := fingerprint.NewIPResolver(nil)
	u, _ := url.Parse(h.upstream.URL)
	h.metrics = NewMetrics(prometheus.NewRegistry())

	fixed := time.Date(2026, 1, 1, 12, 0, 10, 0, time.UTC)
	h.proxy, err = New(Config{
		Upstream:     u,
		Policies:     policysync.NewHolder(eng),
		Store:        store,
		Fingerprints: fingerprint.NewBuilder(ips, nil),
		FailOpen:     failOpen,
		Metrics:      h.metrics,
		Now:          func() time.Time { return fixed },
	})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func (h *harness) do(path, ua string, extra http.Header) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.RemoteAddr = "203.0.113.9:5555"
	req.Header.Set("User-Agent", ua)
	for k, v := range extra {
		req.Header[k] = v
	}
	rec := httptest.NewRecorder()
	h.proxy.ServeHTTP(rec, req)
	return rec
}

func TestAllowedRequestIsForwardedWithDecisionHeaders(t *testing.T) {
	h := newHarness(t, state.NewMemory(), true)
	spoofed := http.Header{"X-Tarpit-Decision": {"allow"}, "X-Tarpit-Admin": {"yes"}}

	rec := h.do("/products", "Mozilla/5.0", spoofed)
	if rec.Code != http.StatusOK || rec.Body.String() != `{"ok":true}` {
		t.Fatalf("got %d %q", rec.Code, rec.Body.String())
	}
	got := <-h.seen
	if got.Get(HeaderClientID) == "" || got.Get(HeaderDecision) != "allow" {
		t.Fatalf("missing decision headers: %v", got)
	}
	if got.Get("X-Tarpit-Admin") != "" {
		t.Fatal("client supplied internal header was forwarded")
	}
	if got.Get("X-Forwarded-For") != "203.0.113.9" {
		t.Fatalf("X-Forwarded-For = %q", got.Get("X-Forwarded-For"))
	}
}

func TestBlockedRequestNeverReachesUpstream(t *testing.T) {
	h := newHarness(t, state.NewMemory(), true)
	rec := h.do("/products", "Scrapy/2.11", nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("got %d", rec.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["error"] != "forbidden" {
		t.Fatalf("bad body %q", rec.Body.String())
	}
	select {
	case <-h.seen:
		t.Fatal("blocked request reached the upstream")
	default:
	}
	if n := testutil.ToFloat64(h.metrics.requests.WithLabelValues("block", "bots")); n != 1 {
		t.Fatalf("block counter = %v", n)
	}
}

func TestThrottleKicksInAboveLimit(t *testing.T) {
	h := newHarness(t, state.NewMemory(), true)
	for i := 1; i <= 3; i++ {
		if rec := h.do("/search", "Mozilla/5.0", nil); rec.Code != http.StatusOK {
			t.Fatalf("request %d got %d", i, rec.Code)
		}
	}
	rec := h.do("/search", "Mozilla/5.0", nil)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("got %d, want 429", rec.Code)
	}
	// The fixed clock is 10 seconds into the minute, so 50 seconds remain.
	if ra := rec.Header().Get("Retry-After"); ra != "50" {
		t.Fatalf("Retry-After = %q", ra)
	}
	// Other paths are not affected.
	if rec := h.do("/products", "Mozilla/5.0", nil); rec.Code != http.StatusOK {
		t.Fatalf("got %d", rec.Code)
	}
}

func TestStoreDownFailOpen(t *testing.T) {
	h := newHarness(t, brokenStore{}, true)
	for i := 0; i < 5; i++ {
		if rec := h.do("/search", "Mozilla/5.0", nil); rec.Code != http.StatusOK {
			t.Fatalf("got %d", rec.Code)
		}
	}
	// Rules that do not need rates still apply.
	if rec := h.do("/search", "scrapy", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("got %d", rec.Code)
	}
	if n := testutil.ToFloat64(h.metrics.storeErrors); n != 6 {
		t.Fatalf("store errors = %v", n)
	}
}

func TestStoreDownFailClosed(t *testing.T) {
	h := newHarness(t, brokenStore{}, false)
	if rec := h.do("/products", "Mozilla/5.0", nil); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("got %d", rec.Code)
	}
}

func TestUpstreamDownReturns502(t *testing.T) {
	h := newHarness(t, state.NewMemory(), true)
	h.upstream.Close()
	rec := h.do("/products", "Mozilla/5.0", nil)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("got %d", rec.Code)
	}
	if n := testutil.ToFloat64(h.metrics.upstreamErrors); n != 1 {
		t.Fatalf("upstream errors = %v", n)
	}
}

func TestNewValidatesConfig(t *testing.T) {
	if _, err := New(Config{}); err == nil {
		t.Fatal("expected an error for empty config")
	}
}

func TestRetryAfter(t *testing.T) {
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	if got := retryAfter(base); got != 60 {
		t.Fatalf("got %d", got)
	}
	if got := retryAfter(base.Add(59*time.Second + 900*time.Millisecond)); got != 1 {
		t.Fatalf("got %d", got)
	}
}

// newDeceptionHarness builds a proxy whose policy tarpits /slow and
// deceives /fake, in front of an upstream that serves a small catalog.
func newDeceptionHarness(t *testing.T, upstream http.HandlerFunc, pool *tarpit.Pool) (*Proxy, *deception.MemoryRegistry, *deception.Mutator, *Metrics) {
	t.Helper()
	up := httptest.NewServer(upstream)
	t.Cleanup(up.Close)

	p, err := policy.Parse([]byte(`{"version":1,"rules":[
		{"id":"slow","match":{"path_prefix":"/slow"},"action":"tarpit","tarpit":{"delay_ms":50,"bytes_per_second":2000,"max_seconds":5}},
		{"id":"fake","match":{"path_prefix":"/fake"},"action":"deceive"}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	eng, _ := policy.Compile(p)
	ips, _ := fingerprint.NewIPResolver(nil)
	u, _ := url.Parse(up.URL)
	mut, _ := deception.NewMutator([]byte("0123456789abcdef0123456789abcdef"))
	reg := deception.NewMemoryRegistry()
	metrics := NewMetrics(prometheus.NewRegistry())

	px, err := New(Config{
		Upstream:     u,
		Policies:     policysync.NewHolder(eng),
		Store:        state.NewMemory(),
		Fingerprints: fingerprint.NewBuilder(ips, nil),
		Tarpits:      pool,
		Deceiver:     mut,
		Canaries:     reg,
		Metrics:      metrics,
	})
	if err != nil {
		t.Fatal(err)
	}
	return px, reg, mut, metrics
}

const catalogJSON = `{"items":[{"id":1,"price":10.50},{"id":2,"price":20.25},{"id":3,"price":99.99}]}`

func catalogUpstream(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Accept-Encoding") != "identity" {
		http.Error(w, "proxy should strip Accept-Encoding for deceived clients", http.StatusTeapot)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("ETag", `"abc"`)
	if r.URL.Path == "/fake/html" {
		w.Header().Set("Content-Type", "text/html")
	}
	_, _ = io.WriteString(w, catalogJSON)
}

func serve(px http.Handler, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.RemoteAddr = "198.51.100.4:999"
	req.Header.Set("User-Agent", "Mozilla/5.0")
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	px.ServeHTTP(rec, req)
	return rec
}

func TestTarpitSlowsResponse(t *testing.T) {
	px, _, _, _ := newDeceptionHarness(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, strings.Repeat("x", 600))
	}, tarpit.NewPool(4))

	start := time.Now()
	rec := serve(px, "/slow/page")
	took := time.Since(start)
	if rec.Code != http.StatusOK || rec.Body.Len() != 600 {
		t.Fatalf("got %d with %d bytes", rec.Code, rec.Body.Len())
	}
	// 50ms delay, then 600 bytes at 200 bytes per tick: about 250ms.
	if took < 200*time.Millisecond {
		t.Fatalf("response was not slowed down, took %v", took)
	}
}

func TestTarpitPoolFullAnswers429(t *testing.T) {
	pool := tarpit.NewPool(1)
	release, _ := pool.TryAcquire()
	defer release()

	px, _, _, metrics := newDeceptionHarness(t, catalogUpstream, pool)
	if rec := serve(px, "/slow"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("got %d", rec.Code)
	}
	if n := testutil.ToFloat64(metrics.tarpitOverflow); n != 1 {
		t.Fatalf("overflow = %v", n)
	}
}

func TestDeceiveRewritesAndRecordsCanary(t *testing.T) {
	px, reg, mut, metrics := newDeceptionHarness(t, catalogUpstream, nil)
	rec := serve(px, "/fake/products")
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if body == catalogJSON {
		t.Fatal("body was not changed")
	}
	if rec.Header().Get("ETag") != "" || rec.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("bad headers %v", rec.Header())
	}
	if cl := rec.Header().Get("Content-Length"); cl != strconv.Itoa(len(body)) {
		t.Fatalf("content-length %s for %d bytes", cl, len(body))
	}

	var page struct {
		Items []struct {
			ID int64 `json:"id"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || len(page.Items) != 4 {
		t.Fatalf("expected 4 items, got %s", body)
	}
	found := false
	for _, it := range page.Items {
		if it.ID > 1000 {
			found = true
			s, err := reg.Lookup(context.Background(), strconv.FormatInt(it.ID, 10))
			if err != nil || s.IP != "198.51.100.4" || s.Route != "/fake/products" {
				t.Fatalf("canary not recorded: %+v %v", s, err)
			}
			if it.ID != mut.Canary(s.ClientID) {
				t.Fatal("canary does not match the client")
			}
		}
	}
	if !found {
		t.Fatal("no canary record in the response")
	}
	if n := testutil.ToFloat64(metrics.deceived.WithLabelValues("rewritten")); n != 1 {
		t.Fatalf("rewritten = %v", n)
	}
}

func TestDeceiveNeverLeaksUnsupportedBodies(t *testing.T) {
	px, _, _, _ := newDeceptionHarness(t, catalogUpstream, nil)
	rec := serve(px, "/fake/html")
	if rec.Code != http.StatusBadGateway || strings.Contains(rec.Body.String(), "price") {
		t.Fatalf("real data leaked: %d %s", rec.Code, rec.Body.String())
	}
}

func TestDeceiveWithoutDeceiverBlocks(t *testing.T) {
	h := newHarness(t, state.NewMemory(), true)
	p, _ := policy.Parse([]byte(`{"version":2,"rules":[{"id":"fake","action":"deceive"}]}`))
	eng, _ := policy.Compile(p)
	h.proxy.cfg.Policies = policysync.NewHolder(eng)
	if rec := h.do("/x", "Mozilla/5.0", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("got %d", rec.Code)
	}
}

// eventCollector keeps every event in memory.
type eventCollector struct {
	mu  sync.Mutex
	got []events.Event
}

func (c *eventCollector) Emit(e events.Event) {
	c.mu.Lock()
	c.got = append(c.got, e)
	c.mu.Unlock()
}

func TestEventsDescribeEachRequest(t *testing.T) {
	h := newHarness(t, state.NewMemory(), true)
	col := &eventCollector{}
	h.proxy.cfg.Events = col
	h.proxy.cfg.ProxyID = "proxy-1"

	h.do("/products", "Mozilla/5.0", http.Header{"Referer": {"https://shop.example"}})
	<-h.seen
	h.do("/products", "Scrapy/2.11", nil)

	if len(col.got) != 2 {
		t.Fatalf("got %d events", len(col.got))
	}
	ok, blocked := col.got[0], col.got[1]
	if ok.Action != "allow" || ok.Status != http.StatusOK || ok.BytesOut != int64(len(`{"ok":true}`)) || !ok.Referer || ok.ProxyID != "proxy-1" {
		t.Fatalf("allowed event: %+v", ok)
	}
	if blocked.Action != "block" || blocked.Rule != "bots" || blocked.Status != http.StatusForbidden || blocked.ClientID == ok.ClientID {
		t.Fatalf("blocked event: %+v", blocked)
	}
	if ok.PolicyVersion != 1 || ok.IP != "203.0.113.9" || ok.Time.IsZero() {
		t.Fatalf("missing fields: %+v", ok)
	}
}

func TestRiskScoreDrivesDecision(t *testing.T) {
	store := state.NewMemory()
	h := newHarness(t, store, true)
	p, _ := policy.Parse([]byte(`{"version":5,"rules":[{"id":"risky","match":{"min_risk_score":80},"action":"block"}]}`))
	eng, _ := policy.Compile(p)
	h.proxy.cfg.Policies = policysync.NewHolder(eng)
	col := &eventCollector{}
	h.proxy.cfg.Events = col

	if rec := h.do("/x", "Mozilla/5.0", nil); rec.Code != http.StatusOK {
		t.Fatalf("before score: %d", rec.Code)
	}
	<-h.seen
	clientID := col.got[0].ClientID
	_ = store.SetScores(context.Background(), map[string]float64{clientID: 92}, time.Hour)

	if rec := h.do("/x", "Mozilla/5.0", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("after score: %d", rec.Code)
	}
	if col.got[1].RiskScore != 92 {
		t.Fatalf("event risk = %v", col.got[1].RiskScore)
	}
}
