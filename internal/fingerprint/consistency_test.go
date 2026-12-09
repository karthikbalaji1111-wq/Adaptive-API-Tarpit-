package fingerprint

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

const (
	chromeWin = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	chromeAnd = "Mozilla/5.0 (Linux; Android 10; K) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Mobile Safari/537.36"
	firefox   = "Mozilla/5.0 (X11; Linux x86_64; rv:133.0) Gecko/20100101 Firefox/133.0"
	safari    = "Mozilla/5.0 (Macintosh; Intel Mac OS X 14_5) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.5 Safari/605.1.15"
	iosChrome = "Mozilla/5.0 (iPhone; CPU iPhone OS 17_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) CriOS/131.0.6778.73 Mobile/15E148 Safari/604.1"
	jaChrome  = "t13d1516h2_8daaf6152771_02713d6af862"
	jaPython  = "t13d1812h1_85036bcba153_375ca2c5e164"
)

func browserHeaders(extra ...string) http.Header {
	h := http.Header{
		"Accept":          {"application/json"},
		"Accept-Language": {"en-GB,en;q=0.9"},
		"Sec-Fetch-Mode":  {"cors"},
	}
	for i := 0; i+1 < len(extra); i += 2 {
		h.Set(extra[i], extra[i+1])
	}
	return h
}

func chromeHeaders(extra ...string) http.Header {
	base := []string{
		"Sec-Ch-Ua", `"Google Chrome";v="131", "Chromium";v="131", "Not_A Brand";v="24"`,
		"Sec-Ch-Ua-Mobile", "?0",
		"Sec-Ch-Ua-Platform", `"Windows"`,
	}
	return browserHeaders(append(base, extra...)...)
}

func TestRealBrowsersRaiseNoFlags(t *testing.T) {
	tests := []struct {
		name string
		ua   string
		h    http.Header
	}{
		{"chrome", chromeWin, chromeHeaders()},
		{"chrome android", chromeAnd, chromeHeaders("Sec-Ch-Ua-Mobile", "?1", "Sec-Ch-Ua-Platform", `"Android"`)},
		{"edge", chromeWin + " Edg/131.0.0.0", chromeHeaders("Sec-Ch-Ua", `"Microsoft Edge";v="131", "Chromium";v="131", "Not_A Brand";v="24"`)},
		{"firefox", firefox, browserHeaders()},
		{"safari", safari, browserHeaders()},
		{"chrome on ios is safari underneath", iosChrome, browserHeaders()},
		{"old chrome is not checked", "Mozilla/5.0 Chrome/70.0 Safari/537.36", http.Header{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if f := CheckConsistency(tt.h, tt.ua, true, jaChrome); f != 0 {
				t.Fatalf("flags %v on a real browser", f.Names())
			}
		})
	}
}

func TestDisguisesAreFlagged(t *testing.T) {
	tests := []struct {
		name   string
		ua     string
		h      http.Header
		secure bool
		ja4    string
		want   Flags
	}{
		{"user agent copied into a script", chromeWin, http.Header{"Accept": {"*/*"}}, true, jaPython,
			FlagNoClientHints | FlagNoFetchMetadata | FlagNoLanguage | FlagTLSMismatch},
		{"headless chrome", chromeWin, chromeHeaders("Sec-Ch-Ua", `"HeadlessChrome";v="131", "Chromium";v="131"`), true, jaChrome,
			FlagHeadless},
		{"headless user agent", strings.Replace(chromeWin, "Chrome/", "HeadlessChrome/", 1), chromeHeaders(), true, jaChrome,
			FlagHeadless},
		{"hints from another version", chromeWin, chromeHeaders("Sec-Ch-Ua", `"Chromium";v="120"`), true, jaChrome,
			FlagHintsMismatch},
		{"hints from another platform", chromeWin, chromeHeaders("Sec-Ch-Ua-Platform", `"macOS"`), true, jaChrome,
			FlagHintsMismatch},
		{"mobile hint on desktop", chromeWin, chromeHeaders("Sec-Ch-Ua-Mobile", "?1"), true, jaChrome,
			FlagHintsMismatch},
		{"firefox does not send hints", firefox, chromeHeaders(), true, "", FlagHintsMismatch},
		{"wildcard language", safari, browserHeaders("Accept-Language", "*"), true, "", FlagNoLanguage},
		{"tls 1.2 browser", firefox, browserHeaders(), true, "t12d1516h2_8daaf6152771_02713d6af862", FlagTLSMismatch},
		// Over plain HTTP browsers leave out hints and fetch metadata.
		{"plain http", chromeWin, http.Header{"Accept-Language": {"en"}}, false, "", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := CheckConsistency(tt.h, tt.ua, tt.secure, tt.ja4); got != tt.want {
				t.Fatalf("got %v, want %v", got.Names(), tt.want.Names())
			}
		})
	}
}

func TestFlagNames(t *testing.T) {
	f := FlagHeadless | FlagTLSMismatch
	if got := f.Names(); !slices.Equal(got, []string{"headless", "tls_mismatch"}) {
		t.Fatalf("names = %v", got)
	}
	for _, name := range (^Flags(0)).Names() {
		if g, ok := FlagByName(name); !ok || g.Names()[0] != name {
			t.Fatalf("FlagByName(%q) = %v, %v", name, g, ok)
		}
	}
}

// preflightHeaders are what Chromium sent on a real CORS preflight: no
// Accept-Language and no client hints.
func preflightHeaders() http.Header {
	h := http.Header{}
	h.Set("Accept", "*/*")
	h.Set("Access-Control-Request-Method", "PUT")
	h.Set("Access-Control-Request-Headers", "x-test")
	h.Set("Origin", "https://shop.example")
	h.Set("Sec-Fetch-Mode", "cors")
	h.Set("Sec-Fetch-Site", "cross-site")
	h.Set("Sec-Fetch-Dest", "empty")
	return h
}

func TestPreflightsAreCheckedOnHandshakeOnly(t *testing.T) {
	h := preflightHeaders()
	if f := Check(http.MethodOptions, h, chromeWin, true, jaChrome); f != 0 {
		t.Errorf("a real preflight was flagged %v", f.Names())
	}
	// The same headers on a GET are a script that forgot a browser's
	// headers, and adding Access-Control-Request-Method must not hide that.
	if f := Check(http.MethodGet, h, chromeWin, true, jaChrome); f&FlagNoLanguage == 0 || f&FlagNoClientHints == 0 {
		t.Errorf("a GET with preflight headers was flagged only %v", f.Names())
	}
	if f := Check(http.MethodOptions, h, chromeWin, true, "t12d1516h1_8daaf6152771_02713d6af862"); f&FlagTLSMismatch == 0 {
		t.Errorf("a preflight over a script's handshake was flagged %v", f.Names())
	}
	headless := strings.Replace(chromeWin, "Chrome/", "HeadlessChrome/", 1)
	if f := Check(http.MethodOptions, h, headless, true, jaChrome); f&FlagHeadless == 0 {
		t.Errorf("a headless preflight was flagged %v", f.Names())
	}
}

func TestCountLeavesOutCanaries(t *testing.T) {
	if n := (FlagTLSMismatch | FlagNoLanguage | FlagFollowsCanary).Count(); n != 2 {
		t.Fatalf("count = %d, want 2", n)
	}
	if n := BrowserFlags.Count(); n != len(flagNames)-1 {
		t.Fatalf("browser flags = %d, want every flag but follows_canary", n)
	}
}

func BenchmarkCheckConsistency(b *testing.B) {
	h := chromeHeaders()
	for b.Loop() {
		CheckConsistency(h, chromeWin, true, jaChrome)
	}
}

func TestCheckH2(t *testing.T) {
	const (
		chromeH2  = "1:65536;2:0;4:6291456;6:262144|15663105|0|m,a,s,p"
		firefoxH2 = "1:65536;2:0;4:131072;5:16384|12517377|0|m,p,a,s"
		safariH2  = "2:0;3:100;4:2097152;9:1|10420225|0|m,s,a,p"
		libraryH2 = "3:100;4:65535|65535|0|m,s,a,p"
	)
	for _, tt := range []struct {
		name, ua, h2 string
		want         Flags
	}{
		{"chrome", chromeWin, chromeH2, 0},
		{"firefox", firefox, firefoxH2, 0},
		{"safari, either place for authority", safari, safariH2, 0},
		{"safari, older order", safari, "2:0;4:4194304|10485760|0|m,s,p,a", 0},
		{"chrome on ios is not checked", iosChrome, libraryH2, 0},
		{"chrome claim with a library's order", chromeWin, libraryH2, FlagH2Mismatch},
		{"firefox claim with chrome's order", firefox, chromeH2, FlagH2Mismatch},
		{"safari claim with chrome's order", safari, chromeH2, FlagH2Mismatch},
		{"not a browser", "python-requests/2.32", libraryH2, 0},
		{"junk is ignored", chromeWin, "m,s,a,p", 0},
		{"a repeated letter is ignored", chromeWin, "1:1|1|0|m,m,s,p", 0},
		{"empty", chromeWin, "", 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := CheckH2(tt.ua, tt.h2); got != tt.want {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestEdgeH2IsOnlyBelievedFromTrustedProxies(t *testing.T) {
	ips, err := NewIPResolver([]string{"10.0.0.0/8"})
	if err != nil {
		t.Fatal(err)
	}
	b := NewBuilder(ips, nil, WithEdgeH2("X-H2-Fingerprint"))
	build := func(peer string) Fingerprint {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.RemoteAddr = peer + ":443"
		r.Header.Set("User-Agent", chromeWin)
		r.Header.Set("Accept-Language", "en")
		r.Header.Set("X-H2-Fingerprint", "3:100;4:65535|65535|0|m,s,a,p")
		return b.Build(r)
	}
	if fp := build("10.1.2.3"); fp.Flags&FlagH2Mismatch == 0 {
		t.Fatal("the edge's HTTP/2 fingerprint should be checked")
	}
	if fp := build("203.0.113.9"); fp.Flags&FlagH2Mismatch != 0 {
		t.Fatal("a client must not be able to send the header itself")
	}
	plain := httptest.NewRequest(http.MethodGet, "/", nil)
	plain.RemoteAddr = "10.1.2.3:443"
	plain.Header.Set("User-Agent", chromeWin)
	plain.Header.Set("Accept-Language", "en")
	if build("10.1.2.3").Headers != b.Build(plain).Headers {
		t.Fatal("the edge header must not change the header shape")
	}
}

// FuzzChecks checks that no user agent, header, JA4 or HTTP/2 string
// makes the browser checks panic. All of them come from the client.
func FuzzChecks(f *testing.F) {
	f.Add(chromeWin, "en-GB,en;q=0.9", "cors", jaChrome, "1:65536;2:0;4:6291456;6:262144|15663105|0|m,a,s,p", true)
	f.Add(safari, "", "", jaPython, "|||", false)
	f.Add("", ";;", "\x00", "t", "1:x;;|a|b|", true)
	f.Fuzz(func(t *testing.T, ua, lang, mode, ja4, h2 string, secure bool) {
		h := http.Header{"Accept-Language": {lang}, "Sec-Fetch-Mode": {mode}, "Sec-Ch-Ua": {ua}}
		flags := CheckConsistency(h, ua, secure, ja4) | CheckH2(ua, h2)
		for _, n := range flags.Names() {
			if _, ok := FlagByName(n); !ok {
				t.Fatalf("flag %q has no name", n)
			}
		}
	})
}
