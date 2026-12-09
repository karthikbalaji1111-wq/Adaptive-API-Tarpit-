package proxy

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/bundle"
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

// routesFor serves one policy on every host, like a standalone proxy.
func routesFor(t testing.TB, p *policy.Policy, upstream string) *policysync.Holder {
	t.Helper()
	rt, err := bundle.Compile(bundle.Single(p, upstream))
	if err != nil {
		t.Fatal(err)
	}
	return policysync.NewHolder(rt)
}

type harness struct {
	proxy    *Proxy
	metrics  *Metrics
	upstream *httptest.Server
	seen     chan http.Header
}

type brokenStore struct{}

func (brokenStore) Hit(context.Context, string, string, time.Time, ...string) (state.Observation, error) {
	return state.Observation{}, errors.New("connection refused")
}
func (brokenStore) SetScores(context.Context, map[string]float64, time.Duration) error {
	return errors.New("connection refused")
}
func (brokenStore) Claim(context.Context, string, time.Duration) (bool, error) {
	return false, errors.New("connection refused")
}
func (brokenStore) Ping(context.Context) error { return errors.New("down") }

func newHarness(t *testing.T, store state.Store, failOpen bool) *harness {
	t.Helper()
	return newHarnessWith(t, store, failOpen, testPolicy)
}

func newHarnessWith(t *testing.T, store state.Store, failOpen bool, policyJSON string) *harness {
	t.Helper()
	h := &harness{seen: make(chan http.Header, 16)}
	h.upstream = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.seen <- r.Header.Clone()
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(h.upstream.Close)

	p, err := policy.Parse([]byte(policyJSON))
	if err != nil {
		t.Fatal(err)
	}
	ips, _ := fingerprint.NewIPResolver(nil)
	h.metrics = NewMetrics(prometheus.NewRegistry())

	fixed := time.Date(2026, 1, 1, 12, 0, 10, 0, time.UTC)
	h.proxy, err = New(Config{
		Routes:       routesFor(t, p, h.upstream.URL),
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
	if n := testutil.ToFloat64(h.metrics.requests.WithLabelValues("default", "block", "bots")); n != 1 {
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

// A policy in observe mode forwards everything, even with the store down
// and the proxy set to fail closed, and records what it would have done.
func TestObservePolicyForwardsEverything(t *testing.T) {
	observing := strings.Replace(testPolicy, `"version": 1,`, `"version": 1, "observe": true,`, 1)
	for _, store := range []state.Store{state.NewMemory(), brokenStore{}} {
		h := newHarnessWith(t, store, false, observing)
		for range 5 {
			if rec := h.do("/search", "Mozilla/5.0", nil); rec.Code != http.StatusOK {
				t.Fatalf("%T: search got %d", store, rec.Code)
			}
		}
		if rec := h.do("/products", "scrapy", nil); rec.Code != http.StatusOK {
			t.Fatalf("%T: scrapy got %d", store, rec.Code)
		}
		if n := testutil.ToFloat64(h.metrics.monitored.WithLabelValues("default", "bots")); n != 1 {
			t.Fatalf("%T: bots recorded %v times", store, n)
		}
		// Searches past the limit of 3 would have been refused; with the
		// store down the rate is unknown, so none are counted.
		want := 2.0
		if _, down := store.(brokenStore); down {
			want = 0
		}
		if n := testutil.ToFloat64(h.metrics.monitored.WithLabelValues("default", "search")); n != want {
			t.Fatalf("%T: search recorded %v times, want %v", store, n, want)
		}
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

func TestSlowBodyIsCutOffWith408(t *testing.T) {
	h := newHarness(t, state.NewMemory(), true)
	front := httptest.NewUnstartedServer(h.proxy)
	front.Config.ReadTimeout = 300 * time.Millisecond
	front.Start()
	t.Cleanup(front.Close)

	conn, err := net.Dial("tcp", front.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, _ = io.WriteString(conn, "POST /products HTTP/1.1\r\nHost: x\r\nUser-Agent: Mozilla/5.0\r\nContent-Length: 100\r\n\r\nab")
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusRequestTimeout {
		t.Fatalf("got %d, want 408", resp.StatusCode)
	}
	if n := testutil.ToFloat64(h.metrics.upstreamErrors); n != 0 {
		t.Fatalf("a slow client counted as %v upstream errors", n)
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
	ips, _ := fingerprint.NewIPResolver(nil)
	mut, _ := deception.NewMutator([]byte("0123456789abcdef0123456789abcdef"))
	reg := deception.NewMemoryRegistry()
	metrics := NewMetrics(prometheus.NewRegistry())

	px, err := New(Config{
		Routes:       routesFor(t, p, up.URL),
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
	w.Header().Set("Content-Digest", "sha-256=:YWJj:")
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
	if rec.Header().Get("ETag") != "" || rec.Header().Get("Content-Digest") != "" || rec.Header().Get("Cache-Control") != "private, no-store" {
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
			if it.ID != mut.Canary(s.TenantID+":"+s.ClientID) {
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
	h.proxy.cfg.Routes = routesFor(t, p, h.upstream.URL)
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

func TestEventsCarryBrowserContradictions(t *testing.T) {
	h := newHarness(t, state.NewMemory(), true)
	col := &eventCollector{}
	h.proxy.cfg.Events = col

	// A Chrome user agent with none of the other headers Chrome sends.
	h.do("/products", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36", nil)
	<-h.seen
	if len(col.got) != 1 {
		t.Fatalf("got %d events", len(col.got))
	}
	if f := fingerprint.Flags(col.got[0].ClientFlags); f&fingerprint.FlagNoLanguage == 0 {
		t.Fatalf("flags = %v, want no_accept_language", f.Names())
	}
}

func TestRiskScoreDrivesDecision(t *testing.T) {
	store := state.NewMemory()
	h := newHarness(t, store, true)
	p, _ := policy.Parse([]byte(`{"version":5,"rules":[{"id":"risky","match":{"min_risk_score":80},"action":"block"}]}`))
	h.proxy.cfg.Routes = routesFor(t, p, h.upstream.URL)
	col := &eventCollector{}
	h.proxy.cfg.Events = col

	if rec := h.do("/x", "Mozilla/5.0", nil); rec.Code != http.StatusOK {
		t.Fatalf("before score: %d", rec.Code)
	}
	<-h.seen
	clientID := col.got[0].ClientID
	_ = store.SetScores(context.Background(), map[string]float64{"default:" + clientID: 92}, time.Hour)

	if rec := h.do("/x", "Mozilla/5.0", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("after score: %d", rec.Code)
	}
	if col.got[1].RiskScore != 92 {
		t.Fatalf("event risk = %v", col.got[1].RiskScore)
	}
}

func TestTenantsAreRoutedAndIsolated(t *testing.T) {
	shopHits, newsHits := make(chan string, 8), make(chan string, 8)
	shop := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { shopHits <- r.URL.Path }))
	news := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { newsHits <- r.URL.Path }))
	defer shop.Close()
	defer news.Close()

	limited := policy.Policy{Rules: []policy.Rule{{ID: "tight", Action: policy.ActionThrottle, RateLimit: 1}}}
	rt, err := bundle.Compile(&bundle.Bundle{Version: 1, Tenants: []bundle.Tenant{
		{ID: "shop", Name: "Shop", Hosts: []string{"api.shop.example"}, Upstream: shop.URL, Policy: limited},
		{ID: "news", Name: "News", Hosts: []string{"news.example"}, Upstream: news.URL, Policy: limited},
	}})
	if err != nil {
		t.Fatal(err)
	}
	ips, _ := fingerprint.NewIPResolver(nil)
	col := &eventCollector{}
	px, err := New(Config{
		Routes:       policysync.NewHolder(rt),
		Store:        state.NewMemory(),
		Fingerprints: fingerprint.NewBuilder(ips, nil),
		Metrics:      NewMetrics(prometheus.NewRegistry()),
		Events:       col,
	})
	if err != nil {
		t.Fatal(err)
	}
	send := func(host string) int {
		req := httptest.NewRequest(http.MethodGet, "/x", nil)
		req.Host = host
		req.RemoteAddr = "203.0.113.1:1"
		rec := httptest.NewRecorder()
		px.ServeHTTP(rec, req)
		return rec.Code
	}

	if send("api.shop.example") != http.StatusOK || <-shopHits != "/x" {
		t.Fatal("shop request should reach the shop upstream")
	}
	// The same client on another tenant has its own, fresh rate.
	if send("news.example") != http.StatusOK || <-newsHits != "/x" {
		t.Fatal("news request should reach the news upstream")
	}
	if send("api.shop.example") != http.StatusTooManyRequests {
		t.Fatal("second shop request should be throttled")
	}
	if code := send("unknown.example"); code != http.StatusMisdirectedRequest {
		t.Fatalf("unknown host got %d", code)
	}
	if col.got[0].TenantID != "shop" || col.got[1].TenantID != "news" {
		t.Fatalf("events carry the wrong tenant: %+v", col.got[:2])
	}
}

func TestConnectionHeaderCannotDropDecisionHeaders(t *testing.T) {
	h := newHarness(t, state.NewMemory(), true)
	// Headers named in Connection are removed by the reverse proxy. A
	// client must not be able to use that to hide the decision.
	rec := h.do("/products", "Mozilla/5.0", http.Header{"Connection": {"X-Tarpit-Decision, X-Tarpit-Client-Id"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d", rec.Code)
	}
	got := <-h.seen
	if got.Get(HeaderDecision) != "allow" || got.Get(HeaderClientID) == "" {
		t.Fatalf("decision headers were dropped: %v", got)
	}
}

func TestDeceiveNeverServesPartialContent(t *testing.T) {
	// This upstream honours Range, so a 206 would carry real data.
	px, _, _, _ := newDeceptionHarness(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Range") != "" || r.Header.Get("If-None-Match") != "" {
			w.WriteHeader(http.StatusPartialContent)
		}
		_, _ = io.WriteString(w, catalogJSON)
	}, nil)

	for _, hdr := range []http.Header{
		{"Range": {"bytes=0-50"}},
		{"Connection": {"Accept-Encoding"}, "If-None-Match": {`"abc"`}},
	} {
		req := httptest.NewRequest(http.MethodGet, "/fake/products", nil)
		req.RemoteAddr = "198.51.100.4:999"
		req.Header.Set("User-Agent", "Mozilla/5.0")
		for k, v := range hdr {
			req.Header[k] = v
		}
		rec := httptest.NewRecorder()
		px.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "10.50") {
			t.Fatalf("%v: got %d %s", hdr, rec.Code, rec.Body.String())
		}
	}
}

// A HEAD request has no body to fake. It must still look like the GET a
// deceived client gets, not fail, and must not give away the real
// length or version of the record.
func TestDeceiveAnswersHead(t *testing.T) {
	px, _, _, metrics := newDeceptionHarness(t, catalogUpstream, nil)
	req := httptest.NewRequest(http.MethodHead, "/fake/products", nil)
	req.RemoteAddr = "198.51.100.4:999"
	req.Header.Set("User-Agent", "Mozilla/5.0")
	rec := httptest.NewRecorder()
	px.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d", rec.Code)
	}
	h := rec.Header()
	if h.Get("Content-Length") != "" || h.Get("ETag") != "" || h.Get("Content-Digest") != "" || h.Get("Cache-Control") != "private, no-store" {
		t.Fatalf("headers = %v", h)
	}
	if !strings.HasPrefix(h.Get("Content-Type"), "application/json") {
		t.Fatalf("content type = %q", h.Get("Content-Type"))
	}
	if n := testutil.ToFloat64(metrics.deceived.WithLabelValues("head")); n != 1 {
		t.Errorf("head = %v", n)
	}
}

// A protocol switch, such as a WebSocket, would stream real data that
// cannot be rewritten, so a deceived client never gets one.
func TestDeceiveRefusesProtocolSwitches(t *testing.T) {
	px, _, _, metrics := newDeceptionHarness(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") != "websocket" {
			_, _ = io.WriteString(w, "not an upgrade")
			return
		}
		conn, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\nprice 10.50")
		_ = rw.Flush()
	}, nil)
	srv := httptest.NewServer(px)
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/fake/live", nil)
	req.Header.Set("User-Agent", "Mozilla/5.0")
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode == http.StatusSwitchingProtocols || strings.Contains(string(body), "10.50") {
		t.Fatalf("real stream reached a deceived client: %d %q", resp.StatusCode, body)
	}
	if n := testutil.ToFloat64(metrics.deceived.WithLabelValues("dropped_unsupported")); n != 1 {
		t.Errorf("dropped_unsupported = %v", n)
	}
}

func TestDeceiveWithholdsOtherSuccessStatuses(t *testing.T) {
	px, _, _, _ := newDeceptionHarness(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = io.WriteString(w, catalogJSON)
	}, nil)
	rec := serve(px, "/fake/products")
	if rec.Code != http.StatusBadGateway || strings.Contains(rec.Body.String(), "price") {
		t.Fatalf("real data leaked: %d %s", rec.Code, rec.Body.String())
	}
}

func TestAddressLimitCatchesRotatingFingerprints(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	defer up.Close()
	p, err := policy.Parse([]byte(`{"version":1,"rules":[
		{"id":"per-client","action":"throttle","rate_limit_per_minute":5,"ip_rate_limit_per_minute":10}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	ips, _ := fingerprint.NewIPResolver(nil)
	px, err := New(Config{
		Routes:       routesFor(t, p, up.URL),
		Store:        state.NewMemory(),
		Fingerprints: fingerprint.NewBuilder(ips, nil),
		Metrics:      NewMetrics(prometheus.NewRegistry()),
		Now:          func() time.Time { return time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatal(err)
	}

	// A new user agent on every request makes a new client each time, so
	// only the address limit can stop it.
	codes := map[int]int{}
	for i := range 15 {
		req := httptest.NewRequest(http.MethodGet, "/items", nil)
		req.RemoteAddr = "203.0.113.50:4000"
		req.Header.Set("User-Agent", "bot/"+strconv.Itoa(i))
		rec := httptest.NewRecorder()
		px.ServeHTTP(rec, req)
		codes[rec.Code]++
	}
	if codes[http.StatusOK] != 10 || codes[http.StatusTooManyRequests] != 5 {
		t.Fatalf("answers = %v", codes)
	}

	// Another address is not affected.
	req := httptest.NewRequest(http.MethodGet, "/items", nil)
	req.RemoteAddr = "203.0.113.51:4000"
	rec := httptest.NewRecorder()
	px.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("other address got %d", rec.Code)
	}
}

func TestMonitoredRulesAreRecordedNotActedOn(t *testing.T) {
	p, err := policy.Parse([]byte(`{"rules": [
		{"id": "try-block-curl", "monitor": true, "match": {"user_agent_regex": "^curl/"}, "action": "block"}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer upstream.Close()
	sink := &eventCollector{}
	metrics := NewMetrics(prometheus.NewRegistry())
	ips, _ := fingerprint.NewIPResolver(nil)
	px, err := New(Config{
		Routes:       routesFor(t, p, upstream.URL),
		Store:        state.NewMemory(),
		Fingerprints: fingerprint.NewBuilder(ips, nil),
		Metrics:      metrics,
		Events:       sink,
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set("User-Agent", "curl/8.0")
	rec := httptest.NewRecorder()
	px.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("a monitored block rule refused the request: %d", rec.Code)
	}
	sink.mu.Lock()
	evs := sink.got
	sink.mu.Unlock()
	if len(evs) != 1 || evs[0].MonitoredRule != "try-block-curl" || evs[0].Rule != "" || evs[0].Action != "allow" {
		t.Fatalf("events = %+v", evs)
	}
	if got := testutil.ToFloat64(metrics.monitored.WithLabelValues("default", "try-block-curl")); got != 1 {
		t.Fatalf("monitored matches = %v", got)
	}
}
