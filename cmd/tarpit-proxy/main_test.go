package main

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/bundle"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/config"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/deception"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/policysync"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/state"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/telemetry"
)

func TestLoadSettings(t *testing.T) {
	s, err := loadSettings(config.FromMap(map[string]string{
		"TARPIT_UPSTREAM_URL":    "http://api:8000",
		"TARPIT_REDIS_ADDRS":     "r1:6379,r2:6379",
		"TARPIT_TRUSTED_PROXIES": "10.0.0.0/8",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if s.upstream != "http://api:8000" || len(s.redisAddrs) != 2 || !s.failOpen || s.listenAddr != ":8080" {
		t.Fatalf("unexpected settings %+v", s)
	}
	if s.readTimeout != time.Minute {
		t.Fatalf("read timeout = %v, want a minute by default", s.readTimeout)
	}
}

func TestLoadSettingsReportsEveryProblem(t *testing.T) {
	_, err := loadSettings(config.FromMap(map[string]string{
		"TARPIT_UPSTREAM_URL":     "ftp://nope",
		"TARPIT_TLS_CERT_FILE":    "cert.pem",
		"TARPIT_CONTROL_URL":      "http://control:8081",
		"TARPIT_FAIL_OPEN":        "sometimes",
		"TARPIT_READ_TIMEOUT":     "-1s",
		"TARPIT_STATE_TIMEOUT":    "0s",
		"TARPIT_UPSTREAM_TIMEOUT": "-5s",
	}))
	if err == nil {
		t.Fatal("expected errors")
	}
	for _, want := range []string{"http or https", "set together", "TARPIT_CONTROL_TOKEN", "TARPIT_FAIL_OPEN", "TARPIT_READ_TIMEOUT", "TARPIT_STATE_TIMEOUT", "TARPIT_UPSTREAM_TIMEOUT"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error is missing %q:\n%v", want, err)
		}
	}
}

func TestCanaryLookupRoute(t *testing.T) {
	reg := deception.NewMemoryRegistry()
	_ = reg.Record(context.Background(), deception.Sighting{Token: "123456789", ClientID: "abc", IP: "203.0.113.1"})
	h := adminRoutes(telemetry.NewRegistry(), nil, reg, "admin-api-token-123")

	get := func(path, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	if rec := get("/canaries/123456789", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token: %d", rec.Code)
	}
	rec := get("/canaries/123456789", "admin-api-token-123")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"client_id":"abc"`) {
		t.Fatalf("lookup: %d %s", rec.Code, rec.Body.String())
	}
	if rec := get("/canaries/999", "admin-api-token-123"); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown: %d", rec.Code)
	}
	if rec := get("/healthz", ""); rec.Code != http.StatusOK {
		t.Fatalf("health still works: %d", rec.Code)
	}
	if rec := get("/debug/pprof/goroutine", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("profiles need the token: %d", rec.Code)
	}
	if rec := get("/debug/pprof/goroutine?debug=1", "admin-api-token-123"); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "goroutine profile") {
		t.Fatalf("profile: %d", rec.Code)
	}

	// Without a token the route does not exist at all.
	bare := adminRoutes(telemetry.NewRegistry(), nil, reg, "")
	rec = httptest.NewRecorder()
	bare.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/canaries/123456789", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("route should be absent: %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	bare.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/debug/pprof/heap", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("profiler should be absent: %d", rec.Code)
	}
}

func TestRedisOnlyGatesReadinessWhenFailingClosed(t *testing.T) {
	store := state.NewMemory()
	if checks := readiness(&settings{failOpen: true}, store, nil); len(checks) != 0 {
		t.Fatalf("failing open, readiness should not depend on Redis, got %d checks", len(checks))
	}
	if checks := readiness(&settings{failOpen: false}, store, nil); len(checks) != 1 {
		t.Fatalf("failing closed, readiness should check Redis, got %d checks", len(checks))
	}
}

func TestReadinessWaitsForTheFirstConfiguration(t *testing.T) {
	store := state.NewMemory()
	syncer, err := policysync.NewClient("http://control.invalid", "t", policysync.NewHolder(bundle.Empty()), nil)
	if err != nil {
		t.Fatal(err)
	}
	checks := readiness(&settings{failOpen: true}, store, syncer)
	if len(checks) != 1 || checks[0].Name != "configuration" {
		t.Fatalf("checks = %+v, want one configuration check", checks)
	}
	if err := checks[0].Fn(context.Background()); err == nil {
		t.Fatal("ready before the control plane answered")
	}
	// With a policy file to fall back on, the proxy can serve at once.
	if checks := readiness(&settings{failOpen: true, policyFile: "policy.json"}, store, syncer); len(checks) != 0 {
		t.Fatalf("with a policy file, got %d checks", len(checks))
	}
}

func TestInitialRoutes(t *testing.T) {
	tests := []struct {
		name    string
		cfg     settings
		tenants int
	}{
		{"nothing to serve yet", settings{}, 0},
		{"pass everything to the upstream", settings{upstream: "http://api:8000"}, 1},
		{"the shipped policy file", settings{upstream: "http://api:8000", policyFile: "../../deploy/policies/default.json"}, 1},
	}
	for _, tt := range tests {
		rt, err := initialRoutes(&tt.cfg)
		if err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		if got := rt.Tenants(); got != tt.tenants {
			t.Errorf("%s: %d tenants, want %d", tt.name, got, tt.tenants)
		}
	}
	if _, err := initialRoutes(&settings{policyFile: "missing.json"}); err == nil {
		t.Fatal("a missing policy file should fail")
	}
}

func TestNewStoresFallsBackToMemory(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store, canaries, closer, err := newStores(ctx, &settings{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer closer()
	if _, ok := store.(*state.Memory); !ok {
		t.Fatalf("store is %T, want the memory store", store)
	}
	if err := store.Ping(ctx); err != nil {
		t.Fatalf("memory store ping: %v", err)
	}
	if canaries == nil {
		t.Fatal("no canary registry")
	}
}
