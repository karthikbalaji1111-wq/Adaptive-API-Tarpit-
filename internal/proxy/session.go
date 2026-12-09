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
// earn them. New cookies are signed with the current secret; cookies and
// challenges signed with a previous one stay valid, so the secret can be
// rotated without sending every browser back to the start.
type Sessions struct {
	keys []sessionKeys // current first
}

type sessionKeys struct {
	cookie    []byte
	challenge []byte
}

// NewSessions derives the signing keys from secret, and from any previous
// secrets still being phased out. Each must be at least 32 bytes. The keys
// are labelled, so the same secret can safely serve other purposes too.
func NewSessions(secret []byte, previous ...[]byte) (*Sessions, error) {
	s := &Sessions{}
	for _, sec := range append([][]byte{secret}, previous...) {
		if len(sec) < 32 {
			return nil, errors.New("session secret must be at least 32 bytes")
		}
		s.keys = append(s.keys, sessionKeys{
			cookie:    labelKey(sec, "tarpit session cookie v1"),
			challenge: labelKey(sec, "tarpit session challenge v1"),
		})
	}
	return s, nil
}

func labelKey(secret []byte, label string) []byte {
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(label))
	return m.Sum(nil)
}

// b64 encodes cookies and challenges. It is strict, so each value has
// exactly one spelling: a loose decoder would let a client vary the unused
// bits at the end and turn one cookie into many distinct sessions.
var b64 = base64.RawURLEncoding.Strict()

// decodeB64 decodes a cookie or challenge part. The decoder skips line
// breaks even when strict, which would give one value many spellings, so
// any value holding one is refused.
func decodeB64(s string) ([]byte, error) {
	if strings.ContainsAny(s, "\r\n") {
		return nil, base64.CorruptInputError(strings.IndexAny(s, "\r\n"))
	}
	return b64.DecodeString(s)
}

// mint returns a new cookie value for tenant and the session id in it.
func (s *Sessions) mint(tenant string) (value, id string) {
	raw := make([]byte, sessionIDBytes)
	_, _ = rand.Read(raw) // never fails on supported platforms
	return b64.EncodeToString(raw) + "." + b64.EncodeToString(s.mac(s.keys[0].cookie, tenant, raw)), b64.EncodeToString(raw)
}

// verify returns the session id in value when value was signed for tenant.
// A cookie from one tenant is worthless on another.
func (s *Sessions) verify(tenant, value string) (string, bool) {
	idPart, macPart, ok := strings.Cut(value, ".")
	if !ok {
		return "", false
	}
	raw, err := decodeB64(idPart)
	if err != nil || len(raw) != sessionIDBytes {
		return "", false
	}
	mac, err := decodeB64(macPart)
	if err != nil {
		return "", false
	}
	for _, k := range s.keys {
		if hmac.Equal(mac, s.mac(k.cookie, tenant, raw)) {
			return idPart, true
		}
	}
	return "", false
}

func (s *Sessions) mac(key []byte, tenant string, raw []byte) []byte {
	m := hmac.New(sha256.New, key)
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
