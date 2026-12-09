package policy

import (
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/fingerprint"
)

const samplePolicy = `{
  "version": 3,
  "default_rate_limit_per_minute": 600,
  "rules": [
    {"id": "office", "match": {"cidrs": ["10.0.0.0/8"]}, "action": "allow"},
    {"id": "known-bots", "match": {"user_agent_regex": "(?i)(curl|python-requests|scrapy)"}, "action": "block"},
    {"id": "no-accept", "match": {"missing_headers": ["accept"]}, "action": "block"},
    {"id": "search", "match": {"path_prefix": "/api/search", "methods": ["GET"]}, "action": "throttle", "rate_limit_per_minute": 30},
    {"id": "too-fast", "match": {"min_requests_per_minute": 300}, "action": "block"},
    {"id": "risky", "match": {"min_risk_score": 85}, "action": "deceive"}
  ]
}`

func mustEngine(t *testing.T, raw string) *Engine {
	t.Helper()
	p, err := Parse([]byte(raw))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	e, err := Compile(p)
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	return e
}

func browserRequest() *Request {
	h := http.Header{}
	h.Set("Accept", "application/json")
	return &Request{
		Method:    http.MethodGet,
		Path:      "/api/products",
		UserAgent: "Mozilla/5.0",
		Header:    h,
		ClientIP:  netip.MustParseAddr("203.0.113.7"),
	}
}

func TestEvaluate(t *testing.T) {
	e := mustEngine(t, samplePolicy)

	tests := []struct {
		name     string
		change   func(r *Request)
		wantRule string
		want     Action
		wantRate int
	}{
		{name: "normal browser gets default limit", change: func(*Request) {}, want: ActionThrottle, wantRate: 600},
		{name: "office range wins over everything", change: func(r *Request) {
			r.ClientIP = netip.MustParseAddr("10.1.2.3")
			r.UserAgent = "curl/8.0"
		}, wantRule: "office", want: ActionAllow},
		{name: "ipv4 mapped ipv6 still matches", change: func(r *Request) {
			r.ClientIP = netip.MustParseAddr("::ffff:10.1.2.3")
		}, wantRule: "office", want: ActionAllow},
		{name: "scraper user agent", change: func(r *Request) { r.UserAgent = "Python-Requests/2.31" }, wantRule: "known-bots", want: ActionBlock},
		{name: "missing accept header", change: func(r *Request) { r.Header.Del("Accept") }, wantRule: "no-accept", want: ActionBlock},
		{name: "search is throttled", change: func(r *Request) { r.Path = "/api/search?q=x" }, wantRule: "search", want: ActionThrottle, wantRate: 30},
		{name: "search POST is not", change: func(r *Request) {
			r.Path = "/api/search"
			r.Method = http.MethodPost
		}, want: ActionThrottle, wantRate: 600},
		{name: "fast client is blocked", change: func(r *Request) { r.RequestsPerMinute = 450 }, wantRule: "too-fast", want: ActionBlock},
		{name: "risky client is deceived", change: func(r *Request) { r.RiskScore = 91 }, wantRule: "risky", want: ActionDeceive},
		{name: "slightly odd client is not", change: func(r *Request) { r.RiskScore = 60 }, want: ActionThrottle, wantRate: 600},
		{name: "unknown client ip skips cidr rules", change: func(r *Request) { r.ClientIP = netip.Addr{} }, want: ActionThrottle, wantRate: 600},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := browserRequest()
			tt.change(req)
			got := e.Evaluate(req)
			if got.Action != tt.want || got.RuleID != tt.wantRule || got.RateLimit != tt.wantRate {
				t.Fatalf("got %+v, want action=%s rule=%q rate=%d", got, tt.want, tt.wantRule, tt.wantRate)
			}
		})
	}
}

func TestTarpitAndDeceiveDecisions(t *testing.T) {
	e := mustEngine(t, `{"rules":[
		{"id":"slow","match":{"path_prefix":"/slow"},"action":"tarpit","tarpit":{"delay_ms":500,"bytes_per_second":64,"max_seconds":30}},
		{"id":"fake","match":{"path_prefix":"/fake"},"action":"deceive"}
	]}`)
	req := browserRequest()
	req.Path = "/slow/x"
	d := e.Evaluate(req)
	if d.Action != ActionTarpit || d.Tarpit == nil || d.Tarpit.BytesPerSecond != 64 {
		t.Fatalf("got %+v", d)
	}
	req.Path = "/fake"
	if d := e.Evaluate(req); d.Action != ActionDeceive || d.Tarpit != nil {
		t.Fatalf("got %+v", d)
	}
}

func TestEmptyPolicyAllowsEverything(t *testing.T) {
	e := mustEngine(t, `{"version": 1, "rules": []}`)
	if got := e.Evaluate(browserRequest()); got.Action != ActionAllow {
		t.Fatalf("got %+v", got)
	}
	if e.NeedsState() {
		t.Fatal("empty policy should not need state lookups")
	}
}

func TestNeedsRate(t *testing.T) {
	if !mustEngine(t, samplePolicy).NeedsState() {
		t.Fatal("sample policy uses rates")
	}
	e := mustEngine(t, `{"rules":[{"id":"a","match":{"path_prefix":"/x"},"action":"block"}]}`)
	if e.NeedsState() {
		t.Fatal("block-only policy should not need state")
	}
	e = mustEngine(t, `{"rules":[{"id":"a","match":{"min_risk_score":80},"action":"block"}]}`)
	if !e.NeedsState() {
		t.Fatal("score rules need state")
	}
}

func TestParseRejectsBadPolicies(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		wantErr string
	}{
		{"unknown field", `{"rulez": []}`, "unknown field"},
		{"trailing data", `{} {}`, "unexpected data"},
		{"missing id", `{"rules":[{"action":"allow"}]}`, "id is required"},
		{"bad id", `{"rules":[{"id":"Bad ID","action":"allow"}]}`, "id must be"},
		{"duplicate id", `{"rules":[{"id":"a","action":"allow"},{"id":"a","action":"block"}]}`, "duplicate id"},
		{"bad action", `{"rules":[{"id":"a","action":"explode"}]}`, "unknown action"},
		{"throttle without limit", `{"rules":[{"id":"a","action":"throttle"}]}`, "positive rate_limit"},
		{"limit on block", `{"rules":[{"id":"a","action":"block","rate_limit_per_minute":5}]}`, "only apply to throttle"},
		{"ip limit on block", `{"rules":[{"id":"a","action":"block","ip_rate_limit_per_minute":5}]}`, "only apply to throttle"},
		{"negative ip match", `{"rules":[{"id":"a","action":"block","match":{"min_ip_requests_per_minute":-1}}]}`, "min_ip_requests_per_minute"},
		{"negative default ip limit", `{"default_ip_rate_limit_per_minute":-1,"rules":[]}`, "default_ip_rate_limit"},
		{"bad regex", `{"rules":[{"id":"a","action":"block","match":{"user_agent_regex":"("}}]}`, "user_agent_regex"},
		{"bad cidr", `{"rules":[{"id":"a","action":"block","match":{"cidrs":["10.0.0.0/99"]}}]}`, "cidr"},
		{"relative path", `{"rules":[{"id":"a","action":"block","match":{"path_prefix":"api"}}]}`, "path_prefix"},
		{"lowercase method", `{"rules":[{"id":"a","action":"block","match":{"methods":["get"]}}]}`, "uppercase"},
		{"tarpit without settings", `{"rules":[{"id":"a","action":"tarpit"}]}`, "needs tarpit settings"},
		{"tarpit settings on block", `{"rules":[{"id":"a","action":"block","tarpit":{"delay_ms":1,"max_seconds":5}}]}`, "only apply to tarpit"},
		{"tarpit too long", `{"rules":[{"id":"a","action":"tarpit","tarpit":{"delay_ms":1,"max_seconds":9999}}]}`, "max_seconds"},
		{"tarpit rate too low", `{"rules":[{"id":"a","action":"tarpit","tarpit":{"bytes_per_second":1,"max_seconds":5}}]}`, "bytes_per_second"},
		{"tarpit delay past cap", `{"rules":[{"id":"a","action":"tarpit","tarpit":{"delay_ms":6000,"max_seconds":5}}]}`, "longer than"},
		{"risk out of range", `{"rules":[{"id":"a","action":"block","match":{"min_risk_score":101}}]}`, "min_risk_score"},
		{"negative default", `{"default_rate_limit_per_minute": -1}`, "must not be negative"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse([]byte(tt.raw))
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("got error %v, want one containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestValidateReportsAllProblems(t *testing.T) {
	_, err := Parse([]byte(`{"rules":[{"id":"a","action":"nope"},{"action":"block"}]}`))
	if err == nil {
		t.Fatal("expected an error")
	}
	msg := err.Error()
	for _, want := range []string{"unknown action", "id is required"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q is missing %q", msg, want)
		}
	}
}

func BenchmarkEvaluate(b *testing.B) {
	p, err := Parse([]byte(samplePolicy))
	if err != nil {
		b.Fatal(err)
	}
	e, err := Compile(p)
	if err != nil {
		b.Fatal(err)
	}
	req := browserRequest()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = e.Evaluate(req)
	}
}

func TestIPRate(t *testing.T) {
	p, err := Parse([]byte(`{"version":1,"default_ip_rate_limit_per_minute":600,"rules":[
		{"id":"busy-address","match":{"min_ip_requests_per_minute":300,"path_prefix":"/search"},"action":"block"},
		{"id":"api","match":{"path_prefix":"/api"},"action":"throttle","ip_rate_limit_per_minute":100}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	e, err := Compile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !e.NeedsIPRate() || !e.NeedsState() {
		t.Fatal("engine should ask for the address rate")
	}

	// A client that looks new on every request is still caught by its address.
	req := &Request{Path: "/search", RequestsPerMinute: 1, IPRequestsPerMinute: 350}
	if d := e.Evaluate(req); d.RuleID != "busy-address" || d.Action != ActionBlock {
		t.Fatalf("got %+v", d)
	}
	req = &Request{Path: "/api/items", RequestsPerMinute: 1, IPRequestsPerMinute: 150}
	if d := e.Evaluate(req); d.RuleID != "api" || !d.OverLimit(req) {
		t.Fatalf("got %+v, over=%v", d, d.OverLimit(req))
	}
	req.IPRequestsPerMinute = 50
	if d := e.Evaluate(req); d.OverLimit(req) {
		t.Fatal("under both limits should pass")
	}
	// No rule matched: only the default address limit applies.
	req = &Request{Path: "/home", RequestsPerMinute: 5000, IPRequestsPerMinute: 700}
	d := e.Evaluate(req)
	if d.RateLimit != 0 || d.IPRateLimit != 600 || !d.OverLimit(req) {
		t.Fatalf("got %+v", d)
	}
	req.IPRequestsPerMinute = 10
	if d.OverLimit(req) {
		t.Fatal("a zero client limit must not throttle")
	}

	plain, _ := Compile(&Policy{Rules: []Rule{{ID: "t", Action: ActionThrottle, RateLimit: 5}}})
	if plain.NeedsIPRate() {
		t.Fatal("a policy without address rules should not count addresses")
	}
}

func TestContradictionsMatch(t *testing.T) {
	e := mustEngine(t, `{"rules": [
		{"id": "fakes", "match": {"contradictions": ["headless", "tls_mismatch"]}, "action": "deceive"},
		{"id": "odd", "match": {"contradictions": ["any"]}, "action": "tarpit", "tarpit": {"delay_ms": 100, "max_seconds": 5}}
	]}`)
	tests := []struct {
		flags fingerprint.Flags
		want  string
	}{
		{0, ""},
		{fingerprint.FlagTLSMismatch, "fakes"},
		{fingerprint.FlagHeadless | fingerprint.FlagNoLanguage, "fakes"},
		{fingerprint.FlagNoClientHints, "odd"},
	}
	for _, tt := range tests {
		r := browserRequest()
		r.Contradictions = tt.flags
		if got := e.Evaluate(r).RuleID; got != tt.want {
			t.Errorf("flags %v matched %q, want %q", tt.flags.Names(), got, tt.want)
		}
	}
}

// A wrong handshake alone may be a company proxy redoing TLS for a real
// person. Together with any other contradiction it is a script.
func TestMinContradictions(t *testing.T) {
	e := mustEngine(t, `{"rules": [
		{"id": "fake-handshake", "match": {"contradictions": ["tls_mismatch"], "min_contradictions": 2}, "action": "deceive"},
		{"id": "odd", "match": {"contradictions": ["any"]}, "action": "tarpit", "tarpit": {"delay_ms": 100, "max_seconds": 5}}
	]}`)
	tests := []struct {
		flags fingerprint.Flags
		want  string
	}{
		{fingerprint.FlagTLSMismatch, "odd"},
		{fingerprint.FlagTLSMismatch | fingerprint.FlagFollowsCanary, "odd"},
		{fingerprint.FlagTLSMismatch | fingerprint.FlagNoClientHints, "fake-handshake"},
		{fingerprint.FlagNoClientHints | fingerprint.FlagNoLanguage, "odd"},
	}
	for _, tt := range tests {
		r := browserRequest()
		r.Contradictions = tt.flags
		if got := e.Evaluate(r).RuleID; got != tt.want {
			t.Errorf("flags %v matched %q, want %q", tt.flags.Names(), got, tt.want)
		}
	}
	for _, bad := range []string{"-1", "8"} {
		_, err := Parse([]byte(`{"rules": [{"id": "x", "match": {"min_contradictions": ` + bad + `}, "action": "block"}]}`))
		if err == nil || !strings.Contains(err.Error(), "min_contradictions") {
			t.Errorf("min_contradictions %s: err = %v", bad, err)
		}
	}
}

func TestUnknownContradictionIsRejected(t *testing.T) {
	_, err := Parse([]byte(`{"rules": [{"id": "x", "match": {"contradictions": ["nonsense"]}, "action": "block"}]}`))
	if err == nil || !strings.Contains(err.Error(), "nonsense") {
		t.Fatalf("err = %v", err)
	}
}

func TestDropsSession(t *testing.T) {
	e := mustEngine(t, `{"session": {"grace_seconds": 5}, "rules": [
		{"id": "no-session", "match": {"drops_session": true}, "action": "deceive"}
	]}`)
	if !e.NeedsState() {
		t.Fatal("drops_session needs the client's age from the state store")
	}
	sc := e.Session()
	if sc == nil || sc.Cookie != DefaultSessionCookie || sc.MaxAge != 24*time.Hour || sc.Grace != 5*time.Second {
		t.Fatalf("session = %+v", sc)
	}
	tests := []struct {
		name       string
		hasSession bool
		age        time.Duration
		want       string
	}{
		{"brand new client", false, 0, ""},
		{"still inside the grace period", false, 4 * time.Second, ""},
		{"kept the cookie", true, time.Hour, ""},
		{"dropped the cookie", false, 6 * time.Second, "no-session"},
	}
	for _, tt := range tests {
		r := browserRequest()
		r.HasSession, r.ClientAge = tt.hasSession, tt.age
		if got := e.Evaluate(r).RuleID; got != tt.want {
			t.Errorf("%s: matched %q, want %q", tt.name, got, tt.want)
		}
	}

	if mustEngine(t, `{"rules": []}`).Session() != nil {
		t.Fatal("no session block should mean no session check")
	}
}

func TestNoSession(t *testing.T) {
	e := mustEngine(t, `{"session": {}, "rules": [
		{"id": "api-needs-session", "match": {"no_session": true, "path_prefix": "/api/"}, "action": "deceive"}
	]}`)
	tests := []struct {
		name       string
		path       string
		hasSession bool
		want       string
	}{
		{"first request without a cookie", "/api/products/1", false, "api-needs-session"},
		{"with the cookie", "/api/products/1", true, ""},
		{"a page outside the API", "/products/1", false, ""},
	}
	for _, tt := range tests {
		r := browserRequest()
		r.Path, r.HasSession = tt.path, tt.hasSession
		if got := e.Evaluate(r).RuleID; got != tt.want {
			t.Errorf("%s: matched %q, want %q", tt.name, got, tt.want)
		}
	}
}

// Browsers never send cookies with a CORS preflight, so session rules
// must leave preflights alone, or a page calling its API from another
// origin would have its preflights fooled and its real calls broken.
func TestSessionRulesLeavePreflightsAlone(t *testing.T) {
	e := mustEngine(t, `{"session": {"grace_seconds": 3}, "rules": [
		{"id": "no-session", "match": {"no_session": true, "path_prefix": "/api/"}, "action": "deceive"},
		{"id": "drops-session", "match": {"drops_session": true}, "action": "deceive"}
	]}`)
	preflight := browserRequest()
	preflight.Method = http.MethodOptions
	preflight.Header.Set("Access-Control-Request-Method", "POST")
	preflight.ClientAge = time.Minute
	if got := e.Evaluate(preflight).RuleID; got != "" {
		t.Errorf("a preflight matched %q", got)
	}
	// An OPTIONS request that is not a preflight is judged as usual.
	plain := browserRequest()
	plain.Method = http.MethodOptions
	if got := e.Evaluate(plain).RuleID; got != "no-session" {
		t.Errorf("a plain OPTIONS request matched %q, want no-session", got)
	}
	plain.Path = "/other"
	plain.ClientAge = time.Minute
	if got := e.Evaluate(plain).RuleID; got != "drops-session" {
		t.Errorf("a plain OPTIONS request past the grace matched %q, want drops-session", got)
	}
}

func TestPathRulesSeeThroughSpellings(t *testing.T) {
	e := mustEngine(t, `{"rules": [
		{"id": "api", "match": {"path_prefix": "/api/"}, "action": "block"}
	]}`)
	for path, want := range map[string]string{
		"/api/items":          "api",
		"//api/items":         "api",
		"/./api/items":        "api",
		"/x/../api/items":     "api",
		"/api//items":         "api",
		"/api;a=b/items":      "api",
		"/x;/../api/items":    "api",
		"/api;/":              "api",
		"/api/":               "api",
		"/x/../api/":          "api",
		"/api":                "",
		"/api/..":             "",
		"/x/../api":           "",
		"/apiary/./x":         "",
		"/.well-known/tarpit": "",
	} {
		r := browserRequest()
		r.Path = path
		if got := e.Evaluate(r).RuleID; got != want {
			t.Errorf("%s matched %q, want %q", path, got, want)
		}
	}
}

// A prefix written with a doubled slash still matches, since request
// paths are compared once cleaned.
func TestPathPrefixIsCleanedToo(t *testing.T) {
	e := mustEngine(t, `{"rules": [
		{"id": "v1", "match": {"path_prefix": "/api//v1/"}, "action": "block"}
	]}`)
	r := browserRequest()
	r.Path = "/api/v1/items"
	if got := e.Evaluate(r).RuleID; got != "v1" {
		t.Fatalf("matched %q, want v1", got)
	}
}

func TestCleanPathLeavesPlainPathsAlone(t *testing.T) {
	for _, p := range []string{"/", "/api/items", "/api/items/", "/a.b/c.d", "/.well-known/x"} {
		if got := cleanPath(p); got != p {
			t.Errorf("cleanPath(%q) = %q", p, got)
		}
	}
	if n := testing.AllocsPerRun(100, func() { cleanPath("/api/items/42") }); n != 0 {
		t.Errorf("a plain path cost %v allocations", n)
	}
}

func TestFollowsCanary(t *testing.T) {
	e := mustEngine(t, `{"rules": [
		{"id": "canary", "match": {"follows_canary": true}, "action": "block"}
	]}`)
	if !e.NeedsState() || !e.NeedsCanaries() {
		t.Fatal("follows_canary needs the canary check, which rides on the state lookup")
	}
	r := browserRequest()
	if got := e.Evaluate(r).RuleID; got != "" {
		t.Fatalf("plain request matched %q", got)
	}
	r.Contradictions |= fingerprint.FlagFollowsCanary
	if got := e.Evaluate(r).RuleID; got != "canary" {
		t.Fatalf("canary request matched %q", got)
	}

	// Naming it among contradictions works the same way.
	named := mustEngine(t, `{"rules": [{"id": "c", "match": {"contradictions": ["follows_canary"]}, "action": "block"}]}`)
	if !named.NeedsCanaries() || named.Evaluate(r).RuleID != "c" {
		t.Fatal("contradictions: [follows_canary] should check and match")
	}
	// "any" matches the flag when it is there, but does not turn the
	// check on by itself, so existing policies cost nothing more.
	anyRule := mustEngine(t, `{"rules": [{"id": "a", "match": {"contradictions": ["any"]}, "action": "deceive"}]}`)
	if anyRule.NeedsCanaries() || anyRule.NeedsState() {
		t.Fatal(`"any" should not make the proxy check canaries`)
	}
	if anyRule.Evaluate(r).RuleID != "a" {
		t.Fatal(`"any" should match a canary request`)
	}
}

func TestSessionValidation(t *testing.T) {
	for raw, want := range map[string]string{
		`{"rules": [{"id": "x", "match": {"drops_session": true}, "action": "block"}]}`: "needs the policy's session block",
		`{"rules": [{"id": "x", "match": {"no_session": true}, "action": "block"}]}`:    "no_session needs the policy's session block",
		`{"session": {"cookie": "bad name"}, "rules": []}`:                              "session.cookie",
		`{"session": {"max_age_hours": 100000}, "rules": []}`:                           "session.max_age_hours",
		`{"session": {"grace_seconds": -1}, "rules": []}`:                               "session.grace_seconds",
		`{"session": {"proof_of_work_bits": 4}, "rules": []}`:                           "session.proof_of_work_bits",
		`{"session": {"proof_of_work_bits": 30}, "rules": []}`:                          "session.proof_of_work_bits",
	} {
		if _, err := Parse([]byte(raw)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", raw, err, want)
		}
	}
}

func TestMonitoredRulesOnlyRecord(t *testing.T) {
	e := mustEngine(t, `{"rules": [
		{"id": "try-block-curl", "monitor": true, "match": {"user_agent_regex": "curl"}, "action": "block"},
		{"id": "try-any", "monitor": true, "match": {"path_prefix": "/api"}, "action": "deceive"},
		{"id": "search", "match": {"path_prefix": "/api/search"}, "action": "throttle", "rate_limit_per_minute": 5}
	]}`)
	tests := []struct {
		ua, path      string
		want          Action
		rule, monitor string
	}{
		// The first monitored match is recorded and the next real rule decides.
		{"curl/8.0", "/api/search", ActionThrottle, "search", "try-block-curl"},
		{"Mozilla/5.0", "/api/search", ActionThrottle, "search", "try-any"},
		// With no real rule left, the default applies.
		{"curl/8.0", "/other", ActionAllow, "", "try-block-curl"},
		{"Mozilla/5.0", "/other", ActionAllow, "", ""},
	}
	for _, tc := range tests {
		d := e.Evaluate(&Request{UserAgent: tc.ua, Path: tc.path, Method: http.MethodGet, Header: http.Header{}})
		if d.Action != tc.want || d.RuleID != tc.rule || d.Monitored != tc.monitor {
			t.Errorf("%s %s: got %s/%q/%q, want %s/%q/%q", tc.ua, tc.path, d.Action, d.RuleID, d.Monitored, tc.want, tc.rule, tc.monitor)
		}
	}
}

func TestObserveModeNeverActs(t *testing.T) {
	e := mustEngine(t, `{"observe": true, "default_rate_limit_per_minute": 10, "rules": [
		{"id": "health", "match": {"path_prefix": "/health"}, "action": "allow"},
		{"id": "try-curl", "monitor": true, "match": {"user_agent_regex": "curl"}, "action": "tarpit", "tarpit": {"delay_ms": 10, "max_seconds": 1}},
		{"id": "block-curl", "match": {"user_agent_regex": "curl"}, "action": "block"},
		{"id": "fast", "match": {"min_requests_per_minute": 100}, "action": "deceive"}
	]}`)
	if !e.Observe() {
		t.Fatal("Observe() is false")
	}
	tests := []struct {
		ua, path string
		rpm      float64
		monitor  string
	}{
		// The rule that would have decided is recorded, not acted on.
		{"curl/8.0", "/api", 0, "block-curl"},
		{"Mozilla/5.0", "/api", 500, "fast"},
		// An allow rule decides first, so nothing would have changed.
		{"curl/8.0", "/health", 500, ""},
		// The default limit is recorded only once a client is over it.
		{"Mozilla/5.0", "/api", 5, ""},
		{"Mozilla/5.0", "/api", 50, DefaultLimitRule},
	}
	for _, tc := range tests {
		req := &Request{UserAgent: tc.ua, Path: tc.path, Method: http.MethodGet, Header: http.Header{}, RequestsPerMinute: tc.rpm}
		d := e.Evaluate(req)
		if d.Action != ActionAllow || d.RuleID != "" || d.Monitored != tc.monitor || d.OverLimit(req) {
			t.Errorf("%s %s at %v/min: got %s/%q/%q, want allow with %q recorded", tc.ua, tc.path, tc.rpm, d.Action, d.RuleID, d.Monitored, tc.monitor)
		}
	}
	// Without observe, the same policy acts.
	live := mustEngine(t, `{"rules": [{"id": "block-curl", "match": {"user_agent_regex": "curl"}, "action": "block"}]}`)
	if live.Observe() || live.Evaluate(&Request{UserAgent: "curl/8.0", Method: http.MethodGet, Header: http.Header{}}).Action != ActionBlock {
		t.Fatal("a live policy did not act")
	}
}

// FuzzParse checks that no input makes Parse panic, and that a policy
// Parse accepts also compiles and can judge a request. Policies come from
// people over the API, so a crash here would take a control plane down.
func FuzzParse(f *testing.F) {
	f.Add([]byte(samplePolicy))
	f.Add([]byte(`{"rules": [{"id": "x", "match": {"follows_canary": true, "contradictions": ["any"]}, "action": "tarpit", "tarpit": {"delay_ms": 10, "max_seconds": 1}}]}`))
	f.Add([]byte(`{"session": {"cookie": "s", "max_age_seconds": 60, "proof_of_work_bits": 8}, "rules": []}`))
	f.Add([]byte(`{"rules": [{"id": "r", "match": {"user_agent_regex": "(", "cidrs": ["::/0"]}, "action": "block"}]}`))
	req := &Request{Method: http.MethodGet, Path: "/api/x", UserAgent: "Mozilla/5.0", Header: http.Header{},
		ClientIP: netip.MustParseAddr("192.0.2.1"), RequestsPerMinute: 50, RiskScore: 90}
	f.Fuzz(func(t *testing.T, data []byte) {
		p, err := Parse(data)
		if err != nil {
			return
		}
		e, err := Compile(p)
		if err != nil {
			t.Fatalf("Parse accepted a policy Compile refused: %v", err)
		}
		_ = e.Evaluate(req)
	})
}

// FuzzCleanPath checks that a cleaned path has nothing left to clean, so
// no spelling of a path can step around a rule.
func FuzzCleanPath(f *testing.F) {
	for _, p := range []string{"/api/items", "//api", "/x/../api/", "/api;a=b/x", "/./.;/..//", "*", ""} {
		f.Add(p)
	}
	f.Fuzz(func(t *testing.T, p string) {
		c := cleanPath(p)
		if cleanPath(c) != c {
			t.Fatalf("cleanPath(%q) = %q, which cleans again to %q", p, c, cleanPath(c))
		}
		if c == p {
			return
		}
		if !strings.HasPrefix(c, "/") || strings.Contains(c, "//") || strings.Contains(c, ";") {
			t.Fatalf("cleanPath(%q) = %q", p, c)
		}
		for seg := range strings.SplitSeq(c, "/") {
			if seg == "." || seg == ".." {
				t.Fatalf("cleanPath(%q) = %q keeps a dot segment", p, c)
			}
		}
	})
}
