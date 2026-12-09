package fingerprint

import (
	"math/bits"
	"net/http"
	"strconv"
	"strings"
)

// Flags records ways a request contradicts the browser its user agent
// claims to be. Changing the user agent is one line of code; making every
// other header and the TLS handshake agree with it is much harder, and
// this is where disguised scrapers usually slip.
//
// Every check is about something real browsers of that kind always do, so
// a person on a normal browser should never raise a flag. A client that
// does not claim to be a modern browser is not checked at all.
type Flags uint16

// The individual flags.
const (
	// FlagHeadless: the user agent or client hints name HeadlessChrome.
	FlagHeadless Flags = 1 << iota
	// FlagNoClientHints: Chrome, Edge and other Chromium browsers send
	// Sec-CH-UA on every secure request. A script copying the user agent
	// usually forgets it.
	FlagNoClientHints
	// FlagHintsMismatch: the client hints disagree with the user agent on
	// browser, version, platform or mobile, or a browser that has no client
	// hints at all (Firefox, Safari) sends them.
	FlagHintsMismatch
	// FlagNoFetchMetadata: modern browsers send Sec-Fetch-Mode on every
	// secure request.
	FlagNoFetchMetadata
	// FlagNoLanguage: browsers always send a real Accept-Language list.
	// Missing, or a bare "*" as some HTTP libraries send, gives a script away.
	FlagNoLanguage
	// FlagTLSMismatch: the TLS handshake cannot come from the claimed
	// browser, because every modern browser offers TLS 1.3 and h2 first.
	FlagTLSMismatch
	// FlagH2Mismatch: the order of the HTTP/2 pseudo-headers is not the
	// claimed browser's. Each engine has its own fixed order, and HTTP
	// libraries that copy a browser's TLS handshake often keep their own.
	FlagH2Mismatch
	// FlagFollowsCanary: the request asks for a record that exists only in
	// fake data the proxy served. It is not about the browser at all, but
	// it is the clearest sign there is, so it travels with the others. The
	// proxy sets it after checking the request's ids with the state store.
	FlagFollowsCanary
)

var flagNames = []struct {
	f    Flags
	name string
}{
	{FlagHeadless, "headless"},
	{FlagNoClientHints, "no_client_hints"},
	{FlagHintsMismatch, "client_hints_mismatch"},
	{FlagNoFetchMetadata, "no_fetch_metadata"},
	{FlagNoLanguage, "no_accept_language"},
	{FlagTLSMismatch, "tls_mismatch"},
	{FlagH2Mismatch, "h2_mismatch"},
	{FlagFollowsCanary, "follows_canary"},
}

// BrowserFlags is every flag about the claimed browser, which is all of
// them but FlagFollowsCanary.
const BrowserFlags = FlagFollowsCanary - 1

// Count says how many of the browser flags are set.
func (f Flags) Count() int {
	return bits.OnesCount16(uint16(f & BrowserFlags))
}

// Names lists the flags that are set, for logs and the dashboard.
func (f Flags) Names() []string {
	var out []string
	for _, n := range flagNames {
		if f&n.f != 0 {
			out = append(out, n.name)
		}
	}
	return out
}

func (f Flags) String() string { return strings.Join(f.Names(), ",") }

// FlagByName finds a flag by the name Names uses.
func FlagByName(name string) (Flags, bool) {
	for _, n := range flagNames {
		if n.name == name {
			return n.f, true
		}
	}
	return 0, false
}

// browser is what a user agent says about itself.
type browser struct {
	engine string // "chromium", "firefox", "safari", or "" for anything else
	major  int
	minor  int
}

// modern reports whether the browser is new enough that every check
// applies. Older versions are left alone rather than risk a false alarm.
func (b browser) modern() bool {
	switch b.engine {
	case "chromium":
		return b.major >= 90
	case "firefox":
		return b.major >= 90
	case "safari":
		return b.major > 16 || b.major == 16 && b.minor >= 4
	}
	return false
}

func parseBrowser(ua string) browser {
	switch {
	case strings.Contains(ua, "Chrome/"):
		maj, _ := versionAfter(ua, "Chrome/")
		return browser{engine: "chromium", major: maj}
	case strings.Contains(ua, "HeadlessChrome/"):
		maj, _ := versionAfter(ua, "HeadlessChrome/")
		return browser{engine: "chromium", major: maj}
	case strings.Contains(ua, "Firefox/") && !strings.Contains(ua, "Seamonkey/"):
		maj, _ := versionAfter(ua, "Firefox/")
		return browser{engine: "firefox", major: maj}
	case strings.Contains(ua, "Safari/") && strings.Contains(ua, "Version/"):
		maj, min := versionAfter(ua, "Version/")
		return browser{engine: "safari", major: maj, minor: min}
	}
	return browser{}
}

// versionAfter reads "131.0" style numbers that follow marker.
func versionAfter(s, marker string) (major, minor int) {
	i := strings.Index(s, marker)
	if i < 0 {
		return 0, 0
	}
	rest := s[i+len(marker):]
	major, rest = leadingInt(rest)
	if strings.HasPrefix(rest, ".") {
		minor, _ = leadingInt(rest[1:])
	}
	return major, minor
}

func leadingInt(s string) (int, string) {
	n := 0
	for n < len(s) && n < 6 && s[n] >= '0' && s[n] <= '9' {
		n++
	}
	v, _ := strconv.Atoi(s[:n])
	return v, s[n:]
}

// Check is CheckConsistency for a request with the given method. A CORS
// preflight is sent by the browser itself with only a few headers, and no
// Accept-Language or client hints, so only its user agent and handshake
// are checked. The method must be OPTIONS as well, or any client could
// skip the header checks by adding Access-Control-Request-Method.
func Check(method string, h http.Header, ua string, secure bool, ja4 string) Flags {
	if IsPreflight(method, h) {
		return CheckConsistency(nil, ua, false, ja4) &^ FlagNoLanguage
	}
	return CheckConsistency(h, ua, secure, ja4)
}

// IsPreflight reports whether a request is a browser's CORS preflight.
func IsPreflight(method string, h http.Header) bool {
	return method == http.MethodOptions && h.Get("Access-Control-Request-Method") != ""
}

// CheckConsistency compares a request's headers and TLS fingerprint with
// the browser its user agent claims. secure says the client reached us
// over HTTPS, since browsers only send client hints and fetch metadata to
// secure origins. ja4 may be empty when the handshake is not known.
func CheckConsistency(h http.Header, ua string, secure bool, ja4 string) Flags {
	var f Flags
	hints := h.Get("Sec-Ch-Ua")
	if strings.Contains(ua, "HeadlessChrome") || strings.Contains(hints, "HeadlessChrome") {
		f |= FlagHeadless
	}
	b := parseBrowser(ua)
	if !b.modern() {
		return f
	}

	if lang := strings.TrimSpace(h.Get("Accept-Language")); lang == "" || lang == "*" {
		f |= FlagNoLanguage
	}
	if parts, ok := ParseJA4(ja4); ok && (parts.Version != "13" || parts.ALPN != "h2") {
		f |= FlagTLSMismatch
	}
	if !secure {
		return f
	}
	if h.Get("Sec-Fetch-Mode") == "" {
		f |= FlagNoFetchMetadata
	}
	switch {
	case b.engine != "chromium":
		if hints != "" {
			f |= FlagHintsMismatch
		}
	case hints == "":
		f |= FlagNoClientHints
	case !hintsAgree(h, hints, ua, b):
		f |= FlagHintsMismatch
	}
	return f
}

// hintsAgree checks a Chromium browser's client hints against its user
// agent. Hints that are missing are not held against it; only ones that
// say something different are.
func hintsAgree(h http.Header, hints, ua string, b browser) bool {
	if v, ok := brandVersion(hints, "Chromium"); ok && v != b.major {
		return false
	}
	if p := strings.Trim(h.Get("Sec-Ch-Ua-Platform"), `"`); p != "" {
		if want, known := platformMarkers[p]; known && !strings.Contains(ua, want) {
			return false
		}
	}
	switch h.Get("Sec-Ch-Ua-Mobile") {
	case "?1":
		return strings.Contains(ua, "Mobile")
	case "?0":
		return !strings.Contains(ua, "Mobile")
	}
	return true
}

// platformMarkers says what the user agent must contain for each
// Sec-CH-UA-Platform value.
var platformMarkers = map[string]string{
	"Windows":   "Windows",
	"macOS":     "Macintosh",
	"Linux":     "Linux",
	"Android":   "Android",
	"Chrome OS": "CrOS",
}

// brandVersion finds `"name";v="131"` in a Sec-CH-UA list.
func brandVersion(hints, name string) (int, bool) {
	for _, entry := range strings.Split(hints, ",") {
		brand, params, ok := strings.Cut(strings.TrimSpace(entry), ";")
		if !ok || strings.Trim(brand, `"`) != name {
			continue
		}
		v, ok := strings.CutPrefix(strings.TrimSpace(params), "v=")
		if !ok {
			return 0, false
		}
		n, err := strconv.Atoi(strings.Trim(v, `"`))
		return n, err == nil
	}
	return 0, false
}

// h2Orders are the HTTP/2 pseudo-header orders each engine sends, in the
// letters of the Akamai fingerprint: m for :method, a for :authority, s
// for :scheme and p for :path. Safari has changed the place of :authority
// over the years, so only its first two are fixed.
var h2Orders = map[string]string{
	"chromium": "m,a,s,p",
	"firefox":  "m,p,a,s",
	"safari":   "m,s,",
}

// CheckH2 compares the HTTP/2 fingerprint an edge saw, in Akamai's format
// (SETTINGS|WINDOW_UPDATE|PRIORITY|pseudo-header order), with the browser
// the user agent claims. Anything that does not parse is ignored.
func CheckH2(ua, akamai string) Flags {
	b := parseBrowser(ua)
	if !b.modern() {
		return 0
	}
	order, ok := h2Order(akamai)
	if !ok {
		return 0
	}
	want := h2Orders[b.engine]
	if order == want || strings.HasSuffix(want, ",") && strings.HasPrefix(order, want) {
		return 0
	}
	return FlagH2Mismatch
}

// h2Order returns the pseudo-header order of an Akamai HTTP/2
// fingerprint, when it has all four pseudo-headers once each.
func h2Order(akamai string) (string, bool) {
	if len(akamai) > 512 {
		return "", false
	}
	parts := strings.Split(akamai, "|")
	if len(parts) != 4 {
		return "", false
	}
	order := strings.TrimSpace(parts[3])
	letters := strings.Split(order, ",")
	if len(letters) != 4 {
		return "", false
	}
	seen := map[string]bool{}
	for _, l := range letters {
		if valid := l == "m" || l == "a" || l == "s" || l == "p"; !valid || seen[l] {
			return "", false
		}
		seen[l] = true
	}
	return order, true
}
