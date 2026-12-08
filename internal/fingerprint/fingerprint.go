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

	// TLS is the JA4 fingerprint of the handshake. It is empty when the
	// handshake is not known: plain HTTP, or TLS ended at an edge that does
	// not pass the fingerprint on.
	TLS string

	// Headers is a hash of which headers were sent. Real browsers send a
	// fairly fixed set, while scripts often send only a few.
	Headers string

	// Flags lists ways the request contradicts the browser it claims to be.
	Flags Flags

	// Secure says the client reached us over HTTPS, directly or through a
	// trusted edge that said so.
	Secure bool
}

// Builder makes fingerprints from requests.
type Builder struct {
	ips     *IPResolver
	tls     *TLSRecorder
	edgeJA4 string
	edgeH2  string
}

// Option changes how a Builder works.
type Option func(*Builder)

// WithEdgeJA4 reads the JA4 fingerprint from the named header when TLS
// ends at an edge in front of the proxy, such as a CDN or load balancer
// set up to pass it on. The header is only believed when the request came
// from a trusted proxy, the same ones trusted for X-Forwarded-For, so a
// client cannot claim a browser's fingerprint by sending it itself.
func WithEdgeJA4(header string) Option {
	return func(b *Builder) { b.edgeJA4 = http.CanonicalHeaderKey(header) }
}

// WithEdgeH2 reads the client's HTTP/2 fingerprint, in Akamai's format,
// from the named header, for an edge that passes it on. Like the JA4
// header, it is only believed from trusted proxies.
func WithEdgeH2(header string) Option {
	return func(b *Builder) { b.edgeH2 = http.CanonicalHeaderKey(header) }
}

// NewBuilder returns a Builder. The TLS recorder may be nil when the proxy
// does not terminate TLS itself.
func NewBuilder(ips *IPResolver, tls *TLSRecorder, opts ...Option) *Builder {
	b := &Builder{ips: ips, tls: tls}
	for _, o := range opts {
		o(b)
	}
	return b
}

// Build fingerprints a request.
func (b *Builder) Build(r *http.Request) Fingerprint {
	fp := Fingerprint{
		IP:        b.ips.ClientIP(r),
		UserAgent: r.UserAgent(),
		Headers:   headerShape(r.Header, b.edgeJA4, b.edgeH2),
	}
	fromTrusted := b.ips.isTrusted(peerAddr(r.RemoteAddr))
	switch {
	case r.TLS != nil && b.tls != nil:
		fp.TLS = b.tls.Lookup(r)
	case b.edgeJA4 != "" && fromTrusted:
		if v := strings.TrimSpace(r.Header.Get(b.edgeJA4)); validJA4(v) {
			fp.TLS = v
		}
	}
	fp.Secure = r.TLS != nil || fromTrusted && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
	fp.Flags = CheckConsistency(r.Header, fp.UserAgent, fp.Secure, fp.TLS)
	if b.edgeH2 != "" && fromTrusted {
		fp.Flags |= CheckH2(fp.UserAgent, r.Header.Get(b.edgeH2))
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

// validJA4 accepts only values shaped exactly like a JA4, so a broken or
// hostile edge cannot fill the warehouse with junk.
func validJA4(s string) bool {
	if len(s) != 36 || s[10] != '_' || s[23] != '_' {
		return false
	}
	if _, ok := ParseJA4(s); !ok {
		return false
	}
	for _, c := range s[11:23] + s[24:] {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// headerShape hashes the names of the headers that were sent, ignoring
// their values and ones that change per request or are added by proxies.
func headerShape(h http.Header, edgeHeaders ...string) string {
	names := make([]string, 0, len(h))
	for name := range h {
		if _, skip := volatileHeaders[name]; skip || slices.Contains(edgeHeaders, name) {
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
