package proxy

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/fingerprint"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/policy"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/pow"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/state"
)

// sessionBenchProxy runs a policy with sessions and proof of work and a
// drops_session rule, and nothing else, so the session work stands out.
// Rate rules are left out: one client sending a million requests would
// trip them and be held.
func sessionBenchProxy(b *testing.B, raw string) *Proxy {
	b.Helper()
	pol, err := policy.Parse([]byte(raw))
	if err != nil {
		b.Fatal(err)
	}
	ips, _ := fingerprint.NewIPResolver(nil)
	sessions, err := NewSessions([]byte(strings.Repeat("s", 32)))
	if err != nil {
		b.Fatal(err)
	}
	px, err := New(Config{
		Routes:       routesFor(b, pol, "http://upstream.internal"),
		Store:        state.NewMemory(),
		Fingerprints: fingerprint.NewBuilder(ips, nil),
		FailOpen:     true,
		Metrics:      NewMetrics(prometheus.NewRegistry()),
		Sessions:     sessions,
		Transport:    staticTransport{body: productJSON},
	})
	if err != nil {
		b.Fatal(err)
	}
	return px
}

const (
	withSessions = `{"session": {"proof_of_work_bits": 16}, "rules": [
		{"id": "drops-session", "match": {"drops_session": true}, "action": "block"}
	]}`
	withoutSessions = `{"rules": []}`
)

// BenchmarkSessions measures the session work: a request that carries a
// valid cookie, next to the same request with sessions off, handing out
// a challenge, and redeeming a solved one.
func BenchmarkSessions(b *testing.B) {
	px := sessionBenchProxy(b, withSessions)
	plain := sessionBenchProxy(b, withoutSessions)
	c := px.cfg.Sessions.newChallenge("default", 16, px.cfg.Now())
	body, _ := json.Marshal(Solution{Challenge: c, Nonce: pow.Solve(c, 16)})
	cookie := &http.Cookie{Name: policy.DefaultSessionCookie}
	cookie.Value, _ = px.cfg.Sessions.mint("default")

	request := func(b *testing.B, p *Proxy) {
		b.ReportAllocs()
		for b.Loop() {
			req := httptest.NewRequest(http.MethodGet, "/api/products/7", nil)
			req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64; rv:133.0) Gecko/20100101 Firefox/133.0")
			req.Header.Set("Accept", "application/json")
			req.Header.Set("Accept-Language", "en-US")
			req.AddCookie(cookie)
			w := httptest.NewRecorder()
			p.ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				b.Fatalf("status %d", w.Code)
			}
		}
	}
	b.Run("request without sessions", func(b *testing.B) { request(b, plain) })
	b.Run("request with cookie", func(b *testing.B) { request(b, px) })
	b.Run("challenge", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			w := httptest.NewRecorder()
			px.ServeHTTP(w, httptest.NewRequest(http.MethodGet, ChallengePrefix+"challenge", nil))
			if w.Code != http.StatusOK {
				b.Fatalf("status %d", w.Code)
			}
		}
	})
	b.Run("redeem", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			// The same answer each time: the check is the cost being
			// measured, and a replay is refused only after it.
			w := httptest.NewRecorder()
			px.ServeHTTP(w, httptest.NewRequest(http.MethodPost, ChallengePrefix+"session", strings.NewReader(string(body))))
			if w.Code != http.StatusNoContent && w.Code != http.StatusForbidden {
				b.Fatalf("status %d", w.Code)
			}
		}
	})
}
