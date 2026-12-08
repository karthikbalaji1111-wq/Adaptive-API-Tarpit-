package proxy

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/pow"
)

const proofOfWorkPolicy = `{"session": {"grace_seconds": 3, "proof_of_work_bits": 12}, "rules": [
	{"id": "drops-session", "match": {"drops_session": true}, "action": "block"}
]}`

func (sp *sessionProxy) call(method, path, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = "198.51.100.9:5555"
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	sp.proxy.ServeHTTP(rec, req)
	return rec
}

func (sp *sessionProxy) challenge(t *testing.T, cookie *http.Cookie) Challenge {
	t.Helper()
	rec := sp.call(http.MethodGet, ChallengePrefix+"challenge", "", cookie)
	var c Challenge
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &c) != nil {
		t.Fatalf("challenge: %d %s", rec.Code, rec.Body)
	}
	return c
}

func solution(challenge, nonce string) string {
	b, _ := json.Marshal(Solution{Challenge: challenge, Nonce: nonce})
	return string(b)
}

func TestSessionsMustBeEarnedWithProofOfWork(t *testing.T) {
	sp := newSessionProxy(t, proofOfWorkPolicy)

	// No cookie is handed out on ordinary responses.
	if rec := sp.at(0, "198.51.100.9", nil); len(rec.Result().Cookies()) != 0 {
		t.Fatal("with proof of work on, a cookie must be earned")
	}
	<-sp.seen

	c := sp.challenge(t, nil)
	if c.Bits != 12 || c.Challenge == "" || c.Session {
		t.Fatalf("challenge = %+v", c)
	}

	// Wrong answers, forged challenges and junk are refused.
	wrong := "wrong"
	for pow.LeadingZeroBits(c.Challenge, wrong) >= c.Bits {
		wrong += "!"
	}
	for name, body := range map[string]string{
		"wrong nonce":     solution(c.Challenge, wrong),
		"long nonce":      solution(c.Challenge, strings.Repeat("1", 40)),
		"forged":          solution(strings.Replace(c.Challenge, ".", "x.", 1), pow.Solve(c.Challenge, 12)),
		"not json":        "{",
		"empty challenge": solution("", "1"),
	} {
		if rec := sp.call(http.MethodPost, ChallengePrefix+"session", body, nil); rec.Code == http.StatusNoContent {
			t.Fatalf("%s was accepted", name)
		}
	}

	nonce := pow.Solve(c.Challenge, c.Bits)
	rec := sp.call(http.MethodPost, ChallengePrefix+"session", solution(c.Challenge, nonce), nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("redeem: %d %s", rec.Code, rec.Body)
	}
	cookie := sessionCookie(t, rec)

	// A challenge pays for one cookie only.
	if rec := sp.call(http.MethodPost, ChallengePrefix+"session", solution(c.Challenge, nonce), nil); rec.Code != http.StatusForbidden {
		t.Fatalf("a reused challenge got %d", rec.Code)
	}

	m := sp.proxy.cfg.Metrics.challenges
	for outcome, want := range map[string]float64{"issued": 1, "solved": 1, "reused": 1, "wrong": 4} {
		if got := testutil.ToFloat64(m.WithLabelValues("default", outcome)); got != want {
			t.Errorf("%s challenges = %v, want %v", outcome, got, want)
		}
	}

	// With the cookie, the client passes after the grace period, and the
	// challenge endpoint says there is nothing to do.
	if rec := sp.at(10*time.Second, "198.51.100.9", cookie); rec.Code != http.StatusOK {
		t.Fatalf("a client with an earned cookie got %d", rec.Code)
	}
	<-sp.seen
	if got := sp.challenge(t, cookie); !got.Session || got.Challenge != "" {
		t.Fatalf("challenge with a cookie = %+v", got)
	}

	// The challenge endpoints never reach the upstream.
	select {
	case h := <-sp.seen:
		t.Fatalf("upstream saw a challenge request: %v", h)
	default:
	}
}

func TestChallengesRunOutAndStayWithTheirTenant(t *testing.T) {
	s := testSessions(t)
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	c := s.newChallenge("shop", 16, now)
	if _, bits, ok := s.checkChallenge("shop", c, now.Add(time.Minute)); !ok || bits != 16 {
		t.Fatalf("check = %d, %v", bits, ok)
	}
	if _, _, ok := s.checkChallenge("blog", c, now); ok {
		t.Fatal("a challenge from one tenant must not work on another")
	}
	if _, _, ok := s.checkChallenge("shop", c, now.Add(challengeTTL+time.Second)); ok {
		t.Fatal("an old challenge must run out")
	}
}

func TestSessionScriptIsServed(t *testing.T) {
	sp := newSessionProxy(t, proofOfWorkPolicy)
	rec := sp.call(http.MethodGet, ChallengePrefix+"session.js", "", nil)
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/javascript") ||
		!strings.Contains(rec.Body.String(), "tarpit:session") {
		t.Fatalf("session.js: %d %s", rec.Code, rec.Header())
	}
	if rec := sp.call(http.MethodPost, ChallengePrefix+"challenge", "", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST challenge got %d", rec.Code)
	}
	if rec := sp.call(http.MethodGet, ChallengePrefix+"other", "", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown path got %d", rec.Code)
	}

	// Without proof of work the paths belong to the upstream.
	plain := newSessionProxy(t, blockDroppedSessions)
	plain.call(http.MethodGet, ChallengePrefix+"challenge", "", nil)
	<-plain.seen
}

func TestGatewaysSeeSessionsEarnedAtTheProxy(t *testing.T) {
	sp := newSessionProxy(t, proofOfWorkPolicy)
	ask := func(d time.Duration, addr string, cookie *http.Cookie) *httptest.ResponseRecorder {
		sp.mu.Lock()
		sp.now = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC).Add(d)
		sp.mu.Unlock()
		req := httptest.NewRequest(http.MethodGet, "/api/products/1", nil)
		req.RemoteAddr = addr + ":5555"
		req.Header.Set("User-Agent", "Mozilla/5.0")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		sp.proxy.AuthHandler().ServeHTTP(rec, req)
		return rec
	}

	// The gateway routes the challenge paths to the proxy, where the
	// browser earns its cookie.
	c := sp.challenge(t, nil)
	cookie := sessionCookie(t, sp.call(http.MethodPost, ChallengePrefix+"session", solution(c.Challenge, pow.Solve(c.Challenge, c.Bits)), nil))

	first := ask(0, "198.51.100.20", cookie)
	if first.Code != http.StatusOK {
		t.Fatalf("browser with a cookie got %d", first.Code)
	}
	moved := ask(10*time.Second, "192.0.2.20", cookie)
	if moved.Code != http.StatusOK || moved.Header().Get(HeaderClientID) != first.Header().Get(HeaderClientID) {
		t.Fatal("a session should keep one client id across addresses behind a gateway too")
	}

	// A client with no cookie passes the grace period, then not.
	if rec := ask(20*time.Second, "203.0.113.20", nil); rec.Code != http.StatusOK {
		t.Fatalf("first request got %d", rec.Code)
	}
	if rec := ask(30*time.Second, "203.0.113.20", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("a client that never earned a cookie got %d, want 403", rec.Code)
	}
}
