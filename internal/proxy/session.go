package proxy

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/policy"
)

// A session cookie tells browsers from crawlers that rotate addresses.
// The proxy hands every new client a signed cookie. A real browser sends
// it back on every later request. A crawler that hops between addresses
// either drops it, which a drops_session rule can act on, or keeps it,
// which ties all of its addresses together into one client.

const (
	sessionIDBytes  = 16
	sessionMACBytes = 16
)

// Sessions signs and checks session cookies and the challenges that
// earn them.
type Sessions struct {
	key          []byte
	challengeKey []byte
}

// NewSessions derives the signing key from secret, which must be at least
// 32 bytes. The key is labelled, so the same secret can safely serve other
// purposes too.
func NewSessions(secret []byte) (*Sessions, error) {
	if len(secret) < 32 {
		return nil, errors.New("session secret must be at least 32 bytes")
	}
	return &Sessions{
		key:          labelKey(secret, "tarpit session cookie v1"),
		challengeKey: labelKey(secret, "tarpit session challenge v1"),
	}, nil
}

func labelKey(secret []byte, label string) []byte {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(label))
	return m.Sum(nil)
}

// mint returns a new cookie value for tenant and the session id in it.
func (s *Sessions) mint(tenant string) (value, id string) {
	raw := make([]byte, sessionIDBytes)
	_, _ = rand.Read(raw) // never fails on supported platforms
	enc := base64.RawURLEncoding
	return enc.EncodeToString(raw) + "." + enc.EncodeToString(s.mac(tenant, raw)), enc.EncodeToString(raw)
}

// verify returns the session id in value when value was signed for tenant.
// A cookie from one tenant is worthless on another.
func (s *Sessions) verify(tenant, value string) (string, bool) {
	idPart, macPart, ok := strings.Cut(value, ".")
	if !ok {
		return "", false
	}
	enc := base64.RawURLEncoding
	raw, err := enc.DecodeString(idPart)
	if err != nil || len(raw) != sessionIDBytes {
		return "", false
	}
	mac, err := enc.DecodeString(macPart)
	if err != nil || !hmac.Equal(mac, s.mac(tenant, raw)) {
		return "", false
	}
	return idPart, true
}

func (s *Sessions) mac(tenant string, raw []byte) []byte {
	m := hmac.New(sha256.New, s.key)
	m.Write([]byte(tenant))
	m.Write([]byte{0})
	m.Write(raw)
	return m.Sum(nil)[:sessionMACBytes]
}

// sessionClientID is the client id for a session, so a client keeps one
// identity across addresses for as long as it keeps the cookie.
func sessionClientID(id string) string {
	sum := sha256.Sum256([]byte("session\x00" + id))
	return hex.EncodeToString(sum[:12])
}

// checkSession reads the session cookie. When the client has none, or a
// forged or stale one, it sets a fresh cookie on the response. It returns
// the session id, if any, and whether the client counts as keeping its
// session. With the check off, every client counts as keeping it.
func (p *Proxy) checkSession(w http.ResponseWriter, r *http.Request, tenant string, sc *policy.SessionConfig, secure bool) (id string, kept bool) {
	if sc == nil || p.cfg.Sessions == nil {
		return "", true
	}
	if id, ok := p.sessionFrom(r, tenant, sc); ok {
		return id, true
	}
	// With proof of work on, the cookie has to be earned at the
	// challenge endpoints instead.
	if sc.ProofOfWorkBits == 0 {
		p.setSessionCookie(w, tenant, sc, secure)
	}
	return "", false
}

// sessionFrom returns the session id in the request's cookie, if it is
// valid for tenant.
func (p *Proxy) sessionFrom(r *http.Request, tenant string, sc *policy.SessionConfig) (string, bool) {
	c, err := r.Cookie(sc.Cookie)
	if err != nil {
		return "", false
	}
	return p.cfg.Sessions.verify(tenant, c.Value)
}

func (p *Proxy) setSessionCookie(w http.ResponseWriter, tenant string, sc *policy.SessionConfig, secure bool) {
	value, _ := p.cfg.Sessions.mint(tenant)
	// Secure follows the scheme the client used, so plain HTTP dev setups still work.
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // Secure is set whenever the client came over HTTPS
		Name:     sc.Cookie,
		Value:    value,
		Path:     "/",
		MaxAge:   int(sc.MaxAge.Seconds()),
		Secure:   secure,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

// dropCookie removes one cookie from a request's Cookie headers, so the
// upstream never sees the proxy's own session cookie.
func dropCookie(h http.Header, name string) {
	lines := h.Values("Cookie")
	if len(lines) == 0 {
		return
	}
	var kept []string
	for _, line := range lines {
		for _, part := range strings.Split(line, ";") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			if n, _, _ := strings.Cut(part, "="); strings.TrimSpace(n) == name {
				continue
			}
			kept = append(kept, part)
		}
	}
	if len(kept) == 0 {
		h.Del("Cookie")
		return
	}
	h.Set("Cookie", strings.Join(kept, "; "))
}
