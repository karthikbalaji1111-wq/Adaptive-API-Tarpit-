// Package fingerprint works out who is sending a request.
//
// A scraper can change its IP address or its user agent easily, but it is
// much harder to change everything at once. So we look at several signals
// together: the real client IP, the TLS handshake, and the shape of the
// HTTP headers.
package fingerprint

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// IPResolver finds the real client IP of a request.
//
// When the proxy sits behind a load balancer, the TCP peer is the load
// balancer, and the real client is listed in X-Forwarded-For. That header
// is easy to fake, so we only trust entries that were added by proxies we
// know about.
type IPResolver struct {
	trusted []netip.Prefix
}

// NewIPResolver builds a resolver that trusts X-Forwarded-For entries added
// by the given networks, for example "10.0.0.0/8". With no networks, the
// header is ignored and the TCP peer address is used.
func NewIPResolver(trustedCIDRs []string) (*IPResolver, error) {
	r := &IPResolver{}
	for _, c := range trustedCIDRs {
		c = strings.TrimSpace(c)
		if c == "" {
			continue
		}
		p, err := netip.ParsePrefix(c)
		if err != nil {
			return nil, fmt.Errorf("trusted proxy %q: %w", c, err)
		}
		r.trusted = append(r.trusted, p.Masked())
	}
	return r, nil
}

// ClientIP returns the best guess at the real client address. It returns
// an invalid Addr only if even the TCP peer address cannot be parsed.
func (r *IPResolver) ClientIP(req *http.Request) netip.Addr {
	peer := peerAddr(req.RemoteAddr)
	if !r.isTrusted(peer) {
		return peer
	}

	// Walk X-Forwarded-For from right to left. Each hop we trust tells us
	// who it talked to. The first address we do not trust is the client.
	values := req.Header.Values("X-Forwarded-For")
	for i := len(values) - 1; i >= 0; i-- {
		parts := strings.Split(values[i], ",")
		for j := len(parts) - 1; j >= 0; j-- {
			addr, err := netip.ParseAddr(strings.TrimSpace(parts[j]))
			if err != nil {
				// A garbled entry means we cannot trust anything further left.
				return peer
			}
			addr = addr.Unmap()
			if !r.isTrusted(addr) {
				return addr
			}
			peer = addr
		}
	}
	return peer
}

func (r *IPResolver) isTrusted(addr netip.Addr) bool {
	if !addr.IsValid() {
		return false
	}
	for _, p := range r.trusted {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

func peerAddr(remote string) netip.Addr {
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		host = remote
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}
	}
	return addr.Unmap()
}
