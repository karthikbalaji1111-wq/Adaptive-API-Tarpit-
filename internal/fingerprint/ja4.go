package fingerprint

import (
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
)

// JA4 computes the JA4 fingerprint of a TLS client hello, as defined by
// FoxIO (github.com/FoxIO-LLC/ja4). Using the standard format means the
// values line up with threat intelligence feeds, CDN logs and other tools.
//
// A JA4 has three parts joined by underscores:
//
//	t13d1516h2  protocol, TLS version, SNI present, cipher and extension counts, first ALPN
//	8daaf6152771  hash of the sorted cipher suites
//	e5627efa2ab1  hash of the sorted extensions and the signature algorithms
//
// GREASE values are left out everywhere, so a browser's random padding
// does not change the result.
func JA4(h *tls.ClientHelloInfo) string {
	ciphers := withoutGREASE(h.CipherSuites)
	exts := withoutGREASE(h.Extensions)

	sni := "i"
	if slices.Contains(exts, extServerName) || h.ServerName != "" {
		sni = "d"
	}
	a := fmt.Sprintf("t%s%s%02d%02d%s",
		ja4Version(h.SupportedVersions), sni, min(len(ciphers), 99), min(len(exts), 99), ja4ALPN(h.SupportedProtos))

	// The server name and ALPN are already in the first part, and they
	// vary by site, so the extension hash leaves them out.
	sorted := make([]uint16, 0, len(exts))
	for _, e := range exts {
		if e != extServerName && e != extALPN {
			sorted = append(sorted, e)
		}
	}
	extPart := hexList(sorted, true)
	// Signature algorithms keep the order the client sent them in.
	sigs := make([]uint16, 0, len(h.SignatureSchemes))
	for _, s := range h.SignatureSchemes {
		if !isGREASE(uint16(s)) {
			sigs = append(sigs, uint16(s))
		}
	}
	if len(sigs) > 0 {
		extPart += "_" + hexList(sigs, false)
	}
	return a + "_" + ja4Hash(hexList(ciphers, true)) + "_" + ja4Hash(extPart)
}

const (
	extServerName uint16 = 0x0000
	extALPN       uint16 = 0x0010
)

// ja4Version names the highest TLS version the client offers.
func ja4Version(versions []uint16) string {
	var best uint16
	for _, v := range withoutGREASE(versions) {
		best = max(best, v)
	}
	switch best {
	case tls.VersionTLS13:
		return "13"
	case tls.VersionTLS12:
		return "12"
	case tls.VersionTLS11:
		return "11"
	case tls.VersionTLS10:
		return "10"
	case 0x0300:
		return "s3"
	default:
		return "00"
	}
}

// ja4ALPN is the first and last character of the first ALPN value, such
// as "h2" for h2 and "h1" for http/1.1, or "00" when there is none.
func ja4ALPN(protos []string) string {
	if len(protos) == 0 || protos[0] == "" {
		return "00"
	}
	p := protos[0]
	first, last := p[0], p[len(p)-1]
	if isAlnum(first) && isAlnum(last) {
		return string([]byte{first, last})
	}
	// Binary values are written as the first and last hex digit instead.
	x := hex.EncodeToString([]byte(p))
	return string([]byte{x[0], x[len(x)-1]})
}

func isAlnum(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// ja4Hash is the first 12 hex digits of the SHA-256 of s, or twelve
// zeros for an empty list.
func ja4Hash(s string) string {
	if s == "" {
		return "000000000000"
	}
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:6])
}

func hexList(values []uint16, sort bool) string {
	if sort {
		values = slices.Clone(values)
		slices.Sort(values)
	}
	parts := make([]string, len(values))
	for i, v := range values {
		parts[i] = fmt.Sprintf("%04x", v)
	}
	return strings.Join(parts, ",")
}

func withoutGREASE(values []uint16) []uint16 {
	out := make([]uint16, 0, len(values))
	for _, v := range values {
		if !isGREASE(v) {
			out = append(out, v)
		}
	}
	return out
}

// JA4Parts is the readable first part of a JA4 fingerprint.
type JA4Parts struct {
	Version string // "13" for TLS 1.3, "12" for TLS 1.2, and so on
	ALPN    string // "h2", "h1", or "00" for none
}

// ParseJA4 reads the first part of a JA4 string. It reports false for
// anything that is not shaped like one, such as a value from a header
// that was set by someone other than a trusted edge.
func ParseJA4(s string) (JA4Parts, bool) {
	a, _, ok := strings.Cut(s, "_")
	if !ok || len(a) != 10 || !strings.ContainsRune("tqd", rune(a[0])) || (a[3] != 'd' && a[3] != 'i') {
		return JA4Parts{}, false
	}
	for _, c := range a[4:8] {
		if c < '0' || c > '9' {
			return JA4Parts{}, false
		}
	}
	return JA4Parts{Version: a[1:3], ALPN: a[8:10]}, true
}
