package sim

import (
	"math/rand/v2"
	"net/http"
)

// profile is what one client looks like on the wire: its user agent, the
// headers it sends with every request, and its TLS fingerprint.
type profile struct {
	ua      string
	headers http.Header
	// ja4 is the TLS fingerprint the client's HTTP library would show.
	// The simulator speaks plain HTTP to the proxy, so it passes this in
	// the header a TLS-terminating edge would add (Config.JA4Header).
	ja4 string
}

// JA4 values shaped like the ones each kind of client sends. The proxy
// reads the readable first part (TLS version and first ALPN value), and
// the scorer only asks how common a value is among clients that claim
// the same browser, so these do not have to match a real capture
// byte for byte.
const (
	ja4Chrome  = "t13d1516h2_8daaf6152771_02713d6af862"
	ja4Firefox = "t13d1715h2_5b57614c22b0_5c2c66f702b0"
	ja4Safari  = "t13d2014h2_a09f3c656075_14788d8d241b"
	ja4Python  = "t13d1812h1_85036bcba153_375ca2c5e164"
	ja4Go      = "t13d1312h2_f57a46bbacb6_ab7e3b40a677"
	ja4Node    = "t13d1712h1_5b57614c22b0_eca864cca44a"
)

const (
	uaChromeWin = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	uaChromeMac = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	uaFirefox   = "Mozilla/5.0 (X11; Linux x86_64; rv:133.0) Gecko/20100101 Firefox/133.0"
	uaSafari    = "Mozilla/5.0 (Macintosh; Intel Mac OS X 14_5) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.5 Safari/605.1.15"
)

// chromeHints are the client hint headers Chrome 131 sends on every
// secure request. brand is the first brand listed.
func chromeHints(brand, platform string) http.Header {
	return http.Header{
		"Sec-Ch-Ua":          {`"` + brand + `";v="131", "Chromium";v="131", "Not_A Brand";v="24"`},
		"Sec-Ch-Ua-Mobile":   {"?0"},
		"Sec-Ch-Ua-Platform": {`"` + platform + `"`},
	}
}

// fetchHeaders are what a browser sends when a page script calls the API.
func fetchHeaders() http.Header {
	return http.Header{
		"Accept":          {"application/json, text/plain, */*"},
		"Accept-Language": {"en-US,en;q=0.9"},
		"Sec-Fetch-Site":  {"same-origin"},
		"Sec-Fetch-Mode":  {"cors"},
		"Sec-Fetch-Dest":  {"empty"},
	}
}

func merge(hs ...http.Header) http.Header {
	out := http.Header{}
	for _, h := range hs {
		for k, v := range h {
			out[k] = v
		}
	}
	return out
}

// browserProfile picks one of the browsers real people use.
func browserProfile(rng *rand.Rand) profile {
	switch rng.IntN(5) {
	case 0, 1:
		return profile{uaChromeWin, merge(fetchHeaders(), chromeHints("Google Chrome", "Windows")), ja4Chrome}
	case 2:
		return profile{uaChromeMac, merge(fetchHeaders(), chromeHints("Google Chrome", "macOS")), ja4Chrome}
	case 3:
		return profile{uaFirefox, fetchHeaders(), ja4Firefox}
	default:
		return profile{uaSafari, fetchHeaders(), ja4Safari}
	}
}

// profileFor says how each kind of client presents itself.
func profileFor(kind Kind, rng *rand.Rand) profile {
	switch kind {
	case Scraper:
		// Says what it is.
		return profile{"python-requests/2.32.3", http.Header{"Accept": {"application/json"}}, ja4Python}
	case Stealth:
		// A requests script with a browser user agent and a couple of
		// headers copied from a browser, but not the client hints.
		return profile{uaChromeWin, http.Header{
			"Accept":          {"application/json"},
			"Accept-Language": {"en-US,en;q=0.9"},
			"Sec-Fetch-Mode":  {"cors"},
		}, ja4Python}
	case Botnet:
		// A Go crawler behind a residential proxy network.
		return profile{uaChromeWin, http.Header{
			"Accept":          {"application/json"},
			"Accept-Language": {"en-US,en;q=0.9"},
			"Sec-Fetch-Mode":  {"cors"},
		}, ja4Go}
	case Headless:
		// Headless Chrome with a stealth plugin: the user agent is patched,
		// but the client hints still name HeadlessChrome. The TLS handshake
		// is real Chrome, because it is real Chrome.
		return profile{uaChromeWin, merge(fetchHeaders(), chromeHints("HeadlessChrome", "Windows")), ja4Chrome}
	case Impersonator:
		// A TLS impersonation library such as curl_cffi copying Chrome
		// exactly: handshake, client hints and fetch metadata all match.
		return profile{uaChromeWin, merge(fetchHeaders(), chromeHints("Google Chrome", "Windows")), ja4Chrome}
	case Agent:
		// An AI agent fetching pages with Node's built-in fetch and a
		// browser user agent. Node adds its own fetch defaults.
		return profile{uaChromeMac, http.Header{
			"Accept":          {"*/*"},
			"Accept-Language": {"*"},
			"Sec-Fetch-Mode":  {"cors"},
		}, ja4Node}
	default:
		return browserProfile(rng)
	}
}
