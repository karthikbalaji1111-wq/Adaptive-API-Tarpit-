package proxy

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/policy"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/pow"
)

// With proof of work on, a session cookie is not handed out for free. The
// page loads session.js, which fetches a challenge, finds a nonce whose
// hash starts with enough zero bits, and trades it for the cookie. A
// browser does this once per session in a fraction of a second. A crawler
// that keeps one cookie jar per address must do it for every address, and
// an HTTP library that copies a browser's handshake does not run the
// script at all, so it never gets a cookie and drops_session catches it.

// ChallengePrefix is where the proxy answers challenge requests itself
// instead of passing them upstream.
const ChallengePrefix = "/.well-known/tarpit/"

const (
	challengeIDBytes = 16
	challengeTTL     = 2 * time.Minute
	maxNonceLen      = 32
	maxRedeemBody    = 1 << 10
)

//go:embed session.js
var sessionScript []byte

// Challenge is what the challenge endpoint returns.
type Challenge struct {
	Challenge string `json:"challenge,omitempty"`
	Bits      int    `json:"bits,omitempty"`
	// Session is true when the request already carries a valid cookie.
	Session bool `json:"session,omitempty"`
}

// Solution is what a client posts to earn its cookie.
type Solution struct {
	Challenge string `json:"challenge"`
	Nonce     string `json:"nonce"`
}

// newChallenge returns a signed challenge for tenant. It holds a random
// id, when it runs out and how hard it is, so the proxy keeps no state
// until it is redeemed.
func (s *Sessions) newChallenge(tenant string, bits int, now time.Time) string {
	payload := make([]byte, challengeIDBytes+9)
	_, _ = rand.Read(payload[:challengeIDBytes])                                                 // never fails on supported platforms
	binary.BigEndian.PutUint64(payload[challengeIDBytes:], uint64(now.Add(challengeTTL).Unix())) //nolint:gosec // a current time is positive
	payload[len(payload)-1] = byte(min(max(bits, 0), 255))
	enc := base64.RawURLEncoding
	return enc.EncodeToString(payload) + "." + enc.EncodeToString(s.challengeMAC(s.keys[0].challenge, tenant, payload))
}

// checkChallenge returns the id and difficulty of a challenge signed for
// tenant that has not run out.
func (s *Sessions) checkChallenge(tenant, value string, now time.Time) (id string, bits int, ok bool) {
	payloadPart, macPart, found := strings.Cut(value, ".")
	if !found {
		return "", 0, false
	}
	enc := base64.RawURLEncoding
	payload, err := enc.DecodeString(payloadPart)
	if err != nil || len(payload) != challengeIDBytes+9 {
		return "", 0, false
	}
	mac, err := enc.DecodeString(macPart)
	if err != nil || !s.anyChallengeKey(mac, tenant, payload) {
		return "", 0, false
	}
	expires := int64(binary.BigEndian.Uint64(payload[challengeIDBytes:])) //nolint:gosec // signed by us
	if now.Unix() > expires {
		return "", 0, false
	}
	return enc.EncodeToString(payload[:challengeIDBytes]), int(payload[len(payload)-1]), true
}

func (s *Sessions) anyChallengeKey(mac []byte, tenant string, payload []byte) bool {
	for _, k := range s.keys {
		if hmac.Equal(mac, s.challengeMAC(k.challenge, tenant, payload)) {
			return true
		}
	}
	return false
}

func (s *Sessions) challengeMAC(key []byte, tenant string, payload []byte) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(tenant))
	m.Write([]byte{0})
	m.Write(payload)
	return m.Sum(nil)[:sessionMACBytes]
}

// serveChallenge answers the requests under ChallengePrefix.
func (p *Proxy) serveChallenge(w http.ResponseWriter, r *http.Request, tenant string, sc *policy.SessionConfig, secure bool) {
	switch strings.TrimPrefix(r.URL.Path, ChallengePrefix) {
	case "session.js":
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "public, max-age=3600")
		_, _ = w.Write(sessionScript)
	case "challenge":
		if r.Method != http.MethodGet {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		out := Challenge{Session: true}
		if _, ok := p.sessionFrom(r, tenant, sc); !ok {
			out = Challenge{Challenge: p.cfg.Sessions.newChallenge(tenant, sc.ProofOfWorkBits, p.cfg.Now()), Bits: sc.ProofOfWorkBits}
			p.cfg.Metrics.challenges.WithLabelValues(tenant, "issued").Inc()
		}
		body, _ := json.Marshal(out)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(body)
	case "session":
		if r.Method != http.MethodPost {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		p.redeem(w, r, tenant, sc, secure)
	default:
		writeJSONError(w, http.StatusNotFound, "not found")
	}
}

// redeem checks a solution and, if it holds, sets the session cookie.
// Each challenge can be redeemed once, on any proxy.
func (p *Proxy) redeem(w http.ResponseWriter, r *http.Request, tenant string, sc *policy.SessionConfig, secure bool) {
	var sol Solution
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxRedeemBody)).Decode(&sol); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid body")
		return
	}
	id, bits, ok := p.cfg.Sessions.checkChallenge(tenant, sol.Challenge, p.cfg.Now())
	if !ok || sol.Nonce == "" || len(sol.Nonce) > maxNonceLen || pow.LeadingZeroBits(sol.Challenge, sol.Nonce) < bits {
		p.cfg.Metrics.challenges.WithLabelValues(tenant, "wrong").Inc()
		writeJSONError(w, http.StatusForbidden, "challenge not solved")
		return
	}
	first, err := p.cfg.Store.Claim(r.Context(), "challenge:"+tenant+":"+id, challengeTTL)
	if err != nil {
		// Let the client in rather than lock people out while the store
		// is down. The worst case is a challenge used more than once.
		p.cfg.Logger.Warn("could not record challenge, accepting it", "error", err)
		first = true
	}
	if !first {
		p.cfg.Metrics.challenges.WithLabelValues(tenant, "reused").Inc()
		writeJSONError(w, http.StatusForbidden, "challenge already used")
		return
	}
	p.cfg.Metrics.challenges.WithLabelValues(tenant, "solved").Inc()
	p.setSessionCookie(w, tenant, sc, secure)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}
