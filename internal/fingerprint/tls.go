package fingerprint

import (
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// TLSRecorder remembers a fingerprint of each TLS handshake so the HTTP
// handler can look it up later.
//
// Browsers and scraping libraries send very different TLS hellos, and a
// scraper that copies a browser user agent usually forgets to copy the
// handshake. That makes this one of the most useful signals we have.
//
// The fingerprint is close in spirit to JA4: it uses the TLS versions,
// cipher suites, extensions and ALPN values, with GREASE values removed and
// lists sorted so that random ordering does not change the result.
type TLSRecorder struct {
	mu    sync.RWMutex
	byKey map[string]string
}

// NewTLSRecorder returns an empty recorder.
func NewTLSRecorder() *TLSRecorder {
	return &TLSRecorder{byKey: make(map[string]string)}
}

// Wrap returns a copy of cfg that records every client hello it sees.
// Any GetConfigForClient hook already on cfg still runs afterwards.
func (t *TLSRecorder) Wrap(cfg *tls.Config) *tls.Config {
	out := cfg.Clone()
	next := cfg.GetConfigForClient
	out.GetConfigForClient = func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
		if hello.Conn != nil {
			t.mu.Lock()
			t.byKey[hello.Conn.RemoteAddr().String()] = HashClientHello(hello)
			t.mu.Unlock()
		}
		if next != nil {
			return next(hello)
		}
		return nil, nil
	}
	return out
}

// Lookup returns the fingerprint for the connection a request arrived on,
// or an empty string for plain HTTP.
func (t *TLSRecorder) Lookup(r *http.Request) string {
	if r.TLS == nil {
		return ""
	}
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.byKey[r.RemoteAddr]
}

// Forget drops the entry for a closed connection. Hook it into
// http.Server.ConnState so the map does not grow forever.
func (t *TLSRecorder) Forget(remoteAddr string) {
	t.mu.Lock()
	delete(t.byKey, remoteAddr)
	t.mu.Unlock()
}

// Len reports how many connections are being tracked.
func (t *TLSRecorder) Len() int {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return len(t.byKey)
}

// HashClientHello turns a client hello into a short stable string.
func HashClientHello(h *tls.ClientHelloInfo) string {
	var b strings.Builder
	writeSorted(&b, h.SupportedVersions)
	b.WriteByte('|')
	writeSorted(&b, h.CipherSuites)
	b.WriteByte('|')
	writeSorted(&b, h.Extensions)
	b.WriteByte('|')
	curves := make([]uint16, 0, len(h.SupportedCurves))
	for _, c := range h.SupportedCurves {
		curves = append(curves, uint16(c))
	}
	writeSorted(&b, curves)
	b.WriteByte('|')
	b.WriteString(strings.Join(h.SupportedProtos, ","))

	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:8])
}

func writeSorted(b *strings.Builder, values []uint16) {
	clean := make([]uint16, 0, len(values))
	for _, v := range values {
		if !isGREASE(v) {
			clean = append(clean, v)
		}
	}
	slices.Sort(clean)
	for i, v := range clean {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatUint(uint64(v), 16))
	}
}

// isGREASE spots the random placeholder values that browsers add to their
// hello on purpose (RFC 8701). They change on every connection, so they
// must not be part of the fingerprint.
func isGREASE(v uint16) bool {
	return v&0x0f0f == 0x0a0a && v>>8 == v&0xff
}
