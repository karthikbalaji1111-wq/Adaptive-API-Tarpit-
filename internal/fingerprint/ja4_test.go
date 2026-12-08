package fingerprint

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"testing"
)

// chromeHello is the Chrome client hello used as the worked example in the
// JA4 specification, with GREASE values and the order Chrome sends.
func chromeHello() *tls.ClientHelloInfo {
	return &tls.ClientHelloInfo{
		CipherSuites: []uint16{
			0x3a3a, 0x1301, 0x1302, 0x1303, 0xc02b, 0xc02f, 0xc02c, 0xc030,
			0xcca9, 0xcca8, 0xc013, 0xc014, 0x009c, 0x009d, 0x002f, 0x0035,
		},
		Extensions: []uint16{
			0x8a8a, 0x0000, 0x0017, 0xff01, 0x000a, 0x000b, 0x0023, 0x0010, 0x0005,
			0x000d, 0x0012, 0x0033, 0x002d, 0x002b, 0x001b, 0x0015, 0x4469, 0x1a1a,
		},
		SupportedVersions: []uint16{0x7a7a, tls.VersionTLS13, tls.VersionTLS12},
		SupportedProtos:   []string{"h2", "http/1.1"},
		SignatureSchemes: []tls.SignatureScheme{
			0x0403, 0x0804, 0x0401, 0x0503, 0x0805, 0x0501, 0x0806, 0x0601,
		},
		ServerName: "example.com",
	}
}

func TestJA4MatchesSpecExample(t *testing.T) {
	const want = "t13d1516h2_8daaf6152771_e5627efa2ab1"
	if got := JA4(chromeHello()); got != want {
		t.Fatalf("JA4 = %s, want %s", got, want)
	}
}

func TestJA4IgnoresOrderButNotContent(t *testing.T) {
	a := chromeHello()
	b := chromeHello()
	b.CipherSuites[1], b.CipherSuites[5] = b.CipherSuites[5], b.CipherSuites[1]
	b.Extensions[2], b.Extensions[7] = b.Extensions[7], b.Extensions[2]
	if JA4(a) != JA4(b) {
		t.Fatal("cipher and extension order should not change JA4")
	}
	// Signature algorithm order is part of the fingerprint.
	b.SignatureSchemes[0], b.SignatureSchemes[1] = b.SignatureSchemes[1], b.SignatureSchemes[0]
	if JA4(a) == JA4(b) {
		t.Fatal("signature algorithm order should change JA4")
	}
}

func TestJA4FirstPart(t *testing.T) {
	tests := []struct {
		name  string
		edit  func(*tls.ClientHelloInfo)
		wantA string
	}{
		{"no sni", func(h *tls.ClientHelloInfo) { h.ServerName = ""; h.Extensions = h.Extensions[2:] }, "t13i1515h2"},
		{"tls 1.2 only", func(h *tls.ClientHelloInfo) { h.SupportedVersions = []uint16{tls.VersionTLS12} }, "t12d1516h2"},
		{"http/1.1 first", func(h *tls.ClientHelloInfo) { h.SupportedProtos = []string{"http/1.1"} }, "t13d1516h1"},
		{"no alpn", func(h *tls.ClientHelloInfo) { h.SupportedProtos = nil }, "t13d151600"},
		{"binary alpn", func(h *tls.ClientHelloInfo) { h.SupportedProtos = []string{"\xab\xcd"} }, "t13d1516ad"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := chromeHello()
			tt.edit(h)
			if got := JA4(h)[:10]; got != tt.wantA {
				t.Fatalf("got %s, want %s", got, tt.wantA)
			}
		})
	}
}

func TestJA4EmptyLists(t *testing.T) {
	got := JA4(&tls.ClientHelloInfo{SupportedVersions: []uint16{tls.VersionTLS12}})
	if got != "t12i000000_000000000000_000000000000" {
		t.Fatalf("got %s", got)
	}
}

func TestParseJA4(t *testing.T) {
	p, ok := ParseJA4("t13d1516h2_8daaf6152771_e5627efa2ab1")
	if !ok || p.Version != "13" || p.ALPN != "h2" {
		t.Fatalf("got %+v, %v", p, ok)
	}
	for _, bad := range []string{"", "chrome", "x13d1516h2_a_b", "t13d15x6h2_a_b", "t13z1516h2_a_b"} {
		if _, ok := ParseJA4(bad); ok {
			t.Errorf("%q should not parse", bad)
		}
	}
}

func TestEdgeJA4OnlyFromTrustedPeers(t *testing.T) {
	ips, _ := NewIPResolver([]string{"10.0.0.0/8"})
	b := NewBuilder(ips, nil, WithEdgeJA4("x-ja4"))
	const ja4 = "t13d1516h2_8daaf6152771_e5627efa2ab1"

	mk := func(remote, value string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = remote
		r.Header.Set("X-Ja4", value)
		return r
	}
	if got := b.Build(mk("10.1.2.3:443", ja4)).TLS; got != ja4 {
		t.Fatalf("trusted edge: got %q", got)
	}
	if got := b.Build(mk("203.0.113.5:443", ja4)).TLS; got != "" {
		t.Fatalf("a client must not set its own fingerprint, got %q", got)
	}
	if got := b.Build(mk("10.1.2.3:443", "t13d1516h2_not-hex-at-all_e5627efa2ab1")).TLS; got != "" {
		t.Fatalf("malformed value accepted: %q", got)
	}

	// The header itself must not change the client's header shape.
	plain := httptest.NewRequest(http.MethodGet, "/", nil)
	plain.RemoteAddr = "10.1.2.3:443"
	if b.Build(plain).Headers != b.Build(mk("10.1.2.3:443", ja4)).Headers {
		t.Fatal("edge header changed the header shape")
	}
}
