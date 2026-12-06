package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/fingerprint"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/policy"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/policysync"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/state"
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

func (brokenStore) Hit(context.Context, string, time.Time) (float64, error) {
	return 0, errors.New("connection refused")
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
