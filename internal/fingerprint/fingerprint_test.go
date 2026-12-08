package fingerprint

import (
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func TestClientIP(t *testing.T) {
	r, err := NewIPResolver([]string{"10.0.0.0/8", " ", "192.168.1.1/32"})
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name   string
		remote string
		xff    []string
		want   string
	}{
		{"direct client", "203.0.113.5:4000", nil, "203.0.113.5"},
		{"untrusted peer cannot spoof", "203.0.113.5:4000", []string{"1.2.3.4"}, "203.0.113.5"},
		{"trusted load balancer", "10.0.0.2:80", []string{"198.51.100.9"}, "198.51.100.9"},
		{"spoofed left entry ignored", "10.0.0.2:80", []string{"6.6.6.6, 198.51.100.9"}, "198.51.100.9"},
		{"chain of trusted hops", "10.0.0.2:80", []string{"198.51.100.9, 192.168.1.1", "10.9.9.9"}, "198.51.100.9"},
		{"all trusted falls back to leftmost", "10.0.0.2:80", []string{"10.1.1.1"}, "10.1.1.1"},
		{"garbage stops the walk", "10.0.0.2:80", []string{"198.51.100.9, nonsense"}, "10.0.0.2"},
		{"ipv6 peer", "[2001:db8::1]:443", nil, "2001:db8::1"},
		{"mapped ipv4", "[::ffff:203.0.113.5]:1", nil, "203.0.113.5"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.RemoteAddr = tt.remote
			for _, v := range tt.xff {
				req.Header.Add("X-Forwarded-For", v)
			}
			if got := r.ClientIP(req); got != netip.MustParseAddr(tt.want) {
				t.Fatalf("got %s, want %s", got, tt.want)
			}
		})
	}
}

func TestNewIPResolverRejectsBadCIDR(t *testing.T) {
	if _, err := NewIPResolver([]string{"not-a-cidr"}); err == nil {
		t.Fatal("expected an error")
	}
}

func TestBuildIsStableAndSeparatesClients(t *testing.T) {
	ips, _ := NewIPResolver(nil)
	b := NewBuilder(ips, nil)

	mk := func(ua, cookie string) *http.Request {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = "203.0.113.5:1234"
		req.Header.Set("User-Agent", ua)
		req.Header.Set("Accept", "*/*")
		req.Header.Set("Cookie", cookie)
		return req
	}

	a := b.Build(mk("Mozilla/5.0", "session=1"))
	again := b.Build(mk("Mozilla/5.0", "session=2"))
	other := b.Build(mk("curl/8", "session=1"))

	if a.ClientID != again.ClientID {
		t.Fatal("cookie value should not change the client id")
	}
	if a.ClientID == other.ClientID {
		t.Fatal("different user agents should give different ids")
	}
	if len(a.ClientID) != 24 {
		t.Fatalf("unexpected id length %d", len(a.ClientID))
	}
}

func TestGREASE(t *testing.T) {
	for _, v := range []uint16{0x0a0a, 0x1a1a, 0xfafa} {
		if !isGREASE(v) {
			t.Errorf("%#x should be GREASE", v)
		}
	}
	for _, v := range []uint16{0x0a1a, 0x1301, 0x0000} {
		if isGREASE(v) {
			t.Errorf("%#x should not be GREASE", v)
		}
	}
}

// TestTLSRecorderEndToEnd runs a real TLS server and checks that the handler
// can see the handshake fingerprint, and that closing the connection cleans up.
func TestTLSRecorderEndToEnd(t *testing.T) {
	rec := NewTLSRecorder()
	seen := make(chan string, 1)

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- rec.Lookup(r)
	}))
	srv.Config.ConnState = func(c net.Conn, s http.ConnState) {
		if s == http.StateClosed || s == http.StateHijacked {
			rec.Forget(c.RemoteAddr().String())
		}
	}
	// StartTLS clones this config, and the clone keeps our hook.
	srv.TLS = rec.Wrap(&tls.Config{MinVersion: tls.VersionTLS12})
	srv.StartTLS()
	defer srv.Close()

	client := srv.Client()
	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()

	// Go's client offers TLS 1.3 and, with HTTP/2 off here, no ALPN.
	if fp := <-seen; !validJA4(fp) || !strings.HasPrefix(fp, "t13i") {
		t.Fatalf("expected a JA4 fingerprint, got %q", fp)
	}
	client.CloseIdleConnections()
	deadline := time.Now().Add(2 * time.Second)
	for rec.Len() != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if rec.Len() != 0 {
		t.Fatal("closed connection was not forgotten")
	}
}
