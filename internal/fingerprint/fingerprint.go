package fingerprint

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/netip"
	"slices"
	"strings"
)

// Fingerprint is what we know about the sender of one request.
type Fingerprint struct {
	// ClientID is a stable key for this client. Requests with the same IP,
	// TLS handshake and header shape share a ClientID.
	ClientID string

	IP        netip.Addr
	UserAgent string

	// TLS is the handshake fingerprint, empty for plain HTTP.
	TLS string

	// Headers is a hash of which headers were sent. Real browsers send a
	// fairly fixed set, while scripts often send only a few.
	Headers string
}

// Builder makes fingerprints from requests.
type Builder struct {
	ips *IPResolver
	tls *TLSRecorder
}

// NewBuilder returns a Builder. The TLS recorder may be nil when the proxy
// does not terminate TLS itself.
func NewBuilder(ips *IPResolver, tls *TLSRecorder) *Builder {
	return &Builder{ips: ips, tls: tls}
}

// Build fingerprints a request.
func (b *Builder) Build(r *http.Request) Fingerprint {
	fp := Fingerprint{
		IP:        b.ips.ClientIP(r),
		UserAgent: r.UserAgent(),
		Headers:   headerShape(r.Header),
	}
	if b.tls != nil {
		fp.TLS = b.tls.Lookup(r)
	}

	sum := sha256.New()
	sum.Write([]byte(fp.IP.String()))
	sum.Write([]byte{0})
	sum.Write([]byte(fp.TLS))
	sum.Write([]byte{0})
	sum.Write([]byte(fp.UserAgent))
	sum.Write([]byte{0})
	sum.Write([]byte(fp.Headers))
	fp.ClientID = hex.EncodeToString(sum.Sum(nil)[:12])
	return fp
}

// headerShape hashes the names of the headers that were sent, ignoring
// their values and ones that change per request or are added by proxies.
func headerShape(h http.Header) string {
	names := make([]string, 0, len(h))
	for name := range h {
		if _, skip := volatileHeaders[name]; skip {
			continue
		}
		names = append(names, strings.ToLower(name))
	}
	slices.Sort(names)
	sum := sha256.Sum256([]byte(strings.Join(names, ",")))
	return hex.EncodeToString(sum[:6])
}

var volatileHeaders = map[string]struct{}{
	"Cookie":            {},
	"Authorization":     {},
	"Content-Length":    {},
	"If-None-Match":     {},
	"If-Modified-Since": {},
	"X-Forwarded-For":   {},
	"X-Forwarded-Proto": {},
	"X-Forwarded-Host":  {},
	"X-Real-Ip":         {},
	"X-Request-Id":      {},
	"Traceparent":       {},
	"Tracestate":        {},
}
