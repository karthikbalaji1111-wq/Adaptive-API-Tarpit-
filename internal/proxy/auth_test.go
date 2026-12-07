package proxy

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/state"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/tarpit"
)

func (h *harness) ask(ua string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "http://tarpit-auth/", nil)
	req.RemoteAddr = "203.0.113.9:5555"
	req.Header.Set("User-Agent", ua)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.proxy.AuthHandler().ServeHTTP(rec, req)
	return rec
}

func TestAuthAnswersForEachGateway(t *testing.T) {
	h := newHarness(t, state.NewMemory(), true)
	gateways := map[string]map[string]string{
		"nginx":   {"X-Original-URL": "https://shop.example/search?q=a", "X-Original-Method": "GET"},
		"traefik": {"X-Forwarded-Uri": "/search?q=a", "X-Forwarded-Host": "shop.example", "X-Forwarded-Method": "GET"},
	}
	for name, headers := range gateways {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, state.NewMemory(), true)
			// The search rule allows three a minute, then throttles.
			for i := range 3 {
				if rec := h.ask("Mozilla/5.0", headers); rec.Code != http.StatusOK {
					t.Fatalf("request %d: got %d", i+1, rec.Code)
				}
			}
			rec := h.ask("Mozilla/5.0", headers)
			if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
				t.Fatalf("fourth search: got %d, want 429 with Retry-After", rec.Code)
			}
		})
	}

	// Envoy sends the request itself.
	rec := h.ask("Mozilla/5.0", nil)
	if rec.Code != http.StatusOK || rec.Header().Get(HeaderDecision) != "allow" || rec.Header().Get(HeaderClientID) == "" {
		t.Fatalf("allowed request: got %d %v", rec.Code, rec.Header())
	}
	if rec := h.ask("Scrapy/2.11", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("blocked user agent: got %d", rec.Code)
	}
	select {
	case <-h.seen:
		t.Fatal("auth mode must never contact the upstream")
	default:
	}
}

func TestAuthRejectsGarbage(t *testing.T) {
	h := newHarness(t, state.NewMemory(), true)
	if rec := h.ask("Mozilla/5.0", map[string]string{"X-Original-URL": "::not a url"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad X-Original-URL: got %d", rec.Code)
	}
}

func TestAuthStoreDownFailClosed(t *testing.T) {
	h := newHarness(t, brokenStore{}, false)
	if rec := h.ask("Mozilla/5.0", nil); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("got %d, want 503 when failing closed", rec.Code)
	}
}

func TestAuthHoldsTarpittedRequests(t *testing.T) {
	px, _, _, _ := newDeceptionHarness(t, catalogUpstream, tarpit.NewPool(4))
	// The deception harness's policy tarpits /slow and deceives scrapers.
	req := httptest.NewRequest(http.MethodGet, "http://tarpit-auth/", nil)
	req.Header.Set("X-Original-URL", "http://shop.example/slow/1")
	req.Header.Set("User-Agent", "Mozilla/5.0")
	req.Header.Set("Accept", "application/json")
	start := time.Now()
	rec := httptest.NewRecorder()
	px.AuthHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get(HeaderDecision) != "tarpit" {
		t.Fatalf("got %d %q", rec.Code, rec.Header().Get(HeaderDecision))
	}
	if time.Since(start) < 50*time.Millisecond {
		t.Fatal("tarpitted request was answered at once")
	}

	// A gateway cannot swap in fake data, so deceive becomes a refusal.
	req.Header.Set("X-Original-URL", "http://shop.example/fake/1")
	rec = httptest.NewRecorder()
	px.AuthHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("deceive through a gateway: got %d, want 403", rec.Code)
	}
}
