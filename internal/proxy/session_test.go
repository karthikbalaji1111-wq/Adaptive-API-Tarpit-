package proxy

import (
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/fingerprint"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/policy"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/state"
)

func testSessions(t *testing.T) *Sessions {
	t.Helper()
	s, err := NewSessions([]byte(strings.Repeat("s", 32)))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestSessionCookiesAreSignedPerTenant(t *testing.T) {
	if _, err := NewSessions([]byte("short")); err == nil {
		t.Fatal("a short secret should be refused")
	}
	s := testSessions(t)
	value, id := s.mint("shop")
	if got, ok := s.verify("shop", value); !ok || got != id {
		t.Fatalf("verify = %q, %v", got, ok)
	}
	if _, ok := s.verify("blog", value); ok {
		t.Fatal("a cookie from one tenant must not work on another")
	}
	// The id's last character has spare bits. Changing them must not give
	// a second valid spelling, or one cookie would make many sessions.
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	for i := range len(alphabet) {
		v := value[:len(id)-1] + alphabet[i:i+1] + value[len(id):]
		if got, ok := s.verify("shop", v); ok && v != value {
			t.Fatalf("a respelled cookie %q verified as %q", v, got)
		}
	}
	// The decoder skips line breaks, so a cookie with one inside would be
	// another spelling too.
	for _, br := range []string{"\n", "\r"} {
		for _, at := range []int{1, len(id) - 1, len(id) + 2} {
			if v := value[:at] + br + value[at:]; func() bool { _, ok := s.verify("shop", v); return ok }() {
				t.Fatalf("a cookie with a line break %q verified", v)
			}
		}
	}
	other, _ := testSessions(t).mint("shop")
	idPart, _, _ := strings.Cut(other, ".")
	_, mac, _ := strings.Cut(value, ".")
	for _, bad := range []string{"", "nodot", idPart + "." + mac, value + "x", "!!!." + mac} {
		if _, ok := s.verify("shop", bad); ok {
			t.Fatalf("accepted forged cookie %q", bad)
		}
	}
}

func TestDropCookie(t *testing.T) {
	h := http.Header{"Cookie": {"a=1; __tarpit_session=x", "b=2"}}
	dropCookie(h, "__tarpit_session")
	if got := h.Get("Cookie"); got != "a=1; b=2" {
		t.Fatalf("cookie = %q", got)
	}
	h = http.Header{"Cookie": {"__tarpit_session=x"}}
	dropCookie(h, "__tarpit_session")
	if _, ok := h["Cookie"]; ok {
		t.Fatal("an empty Cookie header should be removed")
	}
}

// sessionProxy runs the session check with a rule that blocks clients
// that drop the cookie, and a clock the test moves.
type sessionProxy struct {
	proxy *Proxy
	now   time.Time
	mu    sync.Mutex
	seen  chan http.Header
}

const blockDroppedSessions = `{"session": {"grace_seconds": 3}, "rules": [
	{"id": "drops-session", "match": {"drops_session": true}, "action": "block"}
]}`

func newSessionProxy(t *testing.T, policyJSON string) *sessionProxy {
	t.Helper()
	sp := &sessionProxy{now: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC), seen: make(chan http.Header, 32)}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sp.seen <- r.Header.Clone()
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(upstream.Close)
	p, err := policy.Parse([]byte(policyJSON))
	if err != nil {
		t.Fatal(err)
	}
	ips, _ := fingerprint.NewIPResolver(nil)
	sp.proxy, err = New(Config{
		Routes:       routesFor(t, p, upstream.URL),
		Store:        state.NewMemory(),
		Fingerprints: fingerprint.NewBuilder(ips, nil),
		FailOpen:     true,
		Metrics:      NewMetrics(prometheus.NewRegistry()),
		Sessions:     testSessions(t),
		Now: func() time.Time {
			sp.mu.Lock()
			defer sp.mu.Unlock()
			return sp.now
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return sp
}

func (sp *sessionProxy) at(d time.Duration, addr string, cookie *http.Cookie) *httptest.ResponseRecorder {
	sp.mu.Lock()
	sp.now = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC).Add(d)
	sp.mu.Unlock()
	req := httptest.NewRequest(http.MethodGet, "/api/products/1", nil)
	req.RemoteAddr = addr + ":5555"
	req.Header.Set("User-Agent", "Mozilla/5.0")
	req.Header.Set("Cookie", "theme=dark")
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	sp.proxy.ServeHTTP(rec, req)
	return rec
}

func sessionCookie(t *testing.T, rec *httptest.ResponseRecorder) *http.Cookie {
	t.Helper()
	for _, c := range rec.Result().Cookies() {
		if c.Name == policy.DefaultSessionCookie {
			return c
		}
	}
	t.Fatal("no session cookie was set")
	return nil
}

func TestBrowsersKeepTheirSessionAndCrawlersThatDropItAreCaught(t *testing.T) {
	sp := newSessionProxy(t, blockDroppedSessions)

	// A browser gets a cookie on its first request and sends it back.
	first := sp.at(0, "198.51.100.1", nil)
	c := sessionCookie(t, first)
	if !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.MaxAge != 24*3600 || c.Secure {
		t.Fatalf("cookie attributes = %+v", c)
	}
	firstSeen := <-sp.seen
	if rec := sp.at(10*time.Second, "198.51.100.1", c); rec.Code != http.StatusOK {
		t.Fatalf("a browser that kept its cookie got %d", rec.Code)
	}
	if rec := sp.at(10*time.Second, "198.51.100.1", c); len(rec.Result().Cookies()) != 0 {
		t.Fatal("a valid cookie should not be replaced")
	}
	kept := <-sp.seen
	<-sp.seen
	// The upstream never sees the proxy's cookie, only the site's own.
	if got := kept.Get("Cookie"); got != "theme=dark" {
		t.Fatalf("upstream saw Cookie %q", got)
	}
	if kept.Get(HeaderClientID) == firstSeen.Get(HeaderClientID) {
		t.Fatal("once the cookie is back, the client should be known by its session")
	}

	// The same cookie from another address is the same client.
	if rec := sp.at(11*time.Second, "192.0.2.77", c); rec.Code != http.StatusOK {
		t.Fatalf("got %d", rec.Code)
	}
	if moved := <-sp.seen; moved.Get(HeaderClientID) != kept.Get(HeaderClientID) {
		t.Fatal("a session should keep one client id across addresses")
	}

	// A crawler that never sends the cookie back passes within the grace
	// period, which covers a page's first burst of requests, then not.
	if rec := sp.at(20*time.Second, "203.0.113.5", nil); rec.Code != http.StatusOK {
		t.Fatalf("first request got %d", rec.Code)
	}
	if rec := sp.at(22*time.Second, "203.0.113.5", nil); rec.Code != http.StatusOK {
		t.Fatalf("request inside the grace period got %d", rec.Code)
	}
	if rec := sp.at(24*time.Second, "203.0.113.5", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("a client that dropped its cookie got %d, want 403", rec.Code)
	}

	// A forged cookie counts as none.
	forged := &http.Cookie{Name: policy.DefaultSessionCookie, Value: "AAAAAAAAAAAAAAAAAAAAAA.AAAAAAAAAAAAAAAAAAAAAA"}
	sp.at(30*time.Second, "203.0.113.6", forged)
	if rec := sp.at(40*time.Second, "203.0.113.6", forged); rec.Code != http.StatusForbidden {
		t.Fatalf("a forged cookie got %d, want 403", rec.Code)
	}
}

func TestSessionCookieIsSecureOverHTTPS(t *testing.T) {
	sp := newSessionProxy(t, blockDroppedSessions)
	req := httptest.NewRequest(http.MethodGet, "https://shop.example/api/products/1", nil)
	req.TLS = &tls.ConnectionState{}
	req.Header.Set("User-Agent", "Mozilla/5.0")
	rec := httptest.NewRecorder()
	sp.proxy.ServeHTTP(rec, req)
	if c := sessionCookie(t, rec); !c.Secure {
		t.Fatal("the cookie must be Secure when the client used HTTPS")
	}
}

func TestSessionSecretsCanBeRotated(t *testing.T) {
	oldSecret, newSecret := []byte(strings.Repeat("o", 32)), []byte(strings.Repeat("n", 32))
	before, _ := NewSessions(oldSecret)
	cookie, id := before.mint("shop")
	challenge := before.newChallenge("shop", 16, time.Now())

	during, err := NewSessions(newSecret, oldSecret)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := during.verify("shop", cookie); !ok || got != id {
		t.Fatal("a cookie signed with the previous secret should still work while it is phased out")
	}
	if _, _, ok := during.checkChallenge("shop", challenge, time.Now()); !ok {
		t.Fatal("a challenge signed with the previous secret should still work")
	}
	fresh, _ := during.mint("shop")
	if _, ok := before.verify("shop", fresh); ok {
		t.Fatal("new cookies must be signed with the new secret")
	}

	after, _ := NewSessions(newSecret)
	if _, ok := after.verify("shop", cookie); ok {
		t.Fatal("once the old secret is dropped, its cookies must stop working")
	}
	if _, err := NewSessions(newSecret, []byte("short")); err == nil {
		t.Fatal("a short previous secret should be refused")
	}
}

// FuzzSessionCookie checks that no cookie value makes verify panic, and
// that an accepted value has only one spelling, so it is one session.
func FuzzSessionCookie(f *testing.F) {
	s, err := NewSessions([]byte(strings.Repeat("s", 32)))
	if err != nil {
		f.Fatal(err)
	}
	minted, _ := s.mint("shop")
	f.Add(minted)
	f.Add("")
	f.Add(".")
	f.Add("AAAAAAAAAAAAAAAAAAAAAA.AAAAAAAAAAAAAAAAAAAAAA")
	idPart, macPart, _ := strings.Cut(minted, ".")
	f.Add(idPart[:5] + "\n" + idPart[5:] + "." + macPart)
	f.Fuzz(func(t *testing.T, value string) {
		id, ok := s.verify("shop", value)
		if !ok {
			return
		}
		idPart, macPart, _ := strings.Cut(value, ".")
		raw, _ := b64.DecodeString(idPart)
		mac, _ := b64.DecodeString(macPart)
		if id != idPart || value != b64.EncodeToString(raw)+"."+b64.EncodeToString(mac) {
			t.Fatalf("verify accepted %q as %q, which is not its only spelling", value, id)
		}
	})
}
