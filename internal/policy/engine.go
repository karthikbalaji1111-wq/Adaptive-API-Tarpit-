package policy

import (
	"cmp"
	"net/http"
	"net/netip"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/fingerprint"
)

// Request is everything the engine needs to know about one request.
// It is filled in by the proxy, so the engine never touches net/http state
// that might change while it is running.
type Request struct {
	Method    string
	Path      string
	UserAgent string
	Header    http.Header
	ClientIP  netip.Addr

	// Contradictions are the ways the request disagrees with the browser
	// it claims to be.
	Contradictions fingerprint.Flags

	// RequestsPerMinute is how fast this client has been sending requests,
	// counted across every proxy in the cluster.
	RequestsPerMinute float64

	// IPRequestsPerMinute is the same, counted for every client sharing
	// this client's address. It is only filled in when NeedsIPRate says so.
	IPRequestsPerMinute float64

	// RiskScore is the scoring service's view of this client, 0 to 100.
	RiskScore float64

	// HasSession says the client sent a valid session cookie back, or that
	// the proxy cannot check, in which case it is given the benefit of the
	// doubt.
	HasSession bool

	// ClientAge is how long ago the client's first request was seen.
	ClientAge time.Duration
}

// Decision is the result of evaluating a request.
type Decision struct {
	Action Action

	// RuleID is the rule that matched, or empty when the default applied.
	RuleID string

	// RateLimit is the per minute limit for the client. Zero means
	// unlimited.
	RateLimit int

	// IPRateLimit is the per minute limit for the client's address. Zero
	// means unlimited.
	IPRateLimit int

	// Tarpit is set when the response should be slowed down.
	Tarpit *Tarpit

	// Monitored is the first monitored rule that matched, if any. It
	// changes nothing about the request; it is only recorded.
	Monitored string
}

// Engine is a compiled policy. It is read only after Compile returns, so
// one Engine can serve any number of goroutines without locks.
type Engine struct {
	version            int64
	defaultRateLimit   int
	defaultIPRateLimit int
	session            *SessionConfig
	observe            bool
	rules              []compiledRule
}

// SessionConfig is a policy's session settings with defaults filled in.
type SessionConfig struct {
	Cookie string
	MaxAge time.Duration
	Grace  time.Duration
	// ProofOfWorkBits is zero when the cookie is handed out freely.
	ProofOfWorkBits int
}

type compiledRule struct {
	id          string
	monitor     bool
	action      Action
	rateLimit   int
	ipRateLimit int
	tarpit      *Tarpit

	pathPrefix     string
	methods        map[string]struct{}
	userAgent      *regexp.Regexp
	prefixes       []netip.Prefix
	missingHeaders []string
	contradictions fingerprint.Flags
	minContradicts int
	minRPM         float64
	minIPRPM       float64
	minRisk        float64
	dropsSession   bool
	noSession      bool
	followsCanary  bool // set when the rule names follows_canary itself
	grace          time.Duration
}

// Compile checks the policy and turns it into an Engine.
func Compile(p *Policy) (*Engine, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}

	e := &Engine{
		version:            p.Version,
		defaultRateLimit:   p.DefaultRateLimit,
		observe:            p.Observe,
		defaultIPRateLimit: p.DefaultIPRateLimit,
		rules:              make([]compiledRule, 0, len(p.Rules)),
	}
	if p.Session != nil {
		sc := &SessionConfig{
			Cookie: cmp.Or(p.Session.Cookie, DefaultSessionCookie),
			MaxAge: time.Duration(cmp.Or(p.Session.MaxAgeHours, defaultSessionHours)) * time.Hour,
			Grace:  time.Duration(cmp.Or(p.Session.GraceSeconds, defaultSessionGrace)) * time.Second,

			ProofOfWorkBits: p.Session.ProofOfWorkBits,
		}
		e.session = sc
	}
	for _, r := range p.Rules {
		// The prefix is cleaned like request paths, or one such as
		// /api//v1 could never match.
		cr := compiledRule{
			id:          r.ID,
			monitor:     r.Monitor,
			action:      r.Action,
			rateLimit:   r.RateLimit,
			ipRateLimit: r.IPRateLimit,
			tarpit:      copyTarpit(r.Tarpit),
			pathPrefix:  cleanPath(r.Match.PathPrefix),
			minRPM:      float64(r.Match.MinRequestsPerMinute),
			minIPRPM:    float64(r.Match.MinIPRequestsPerMinute),
			minRisk:     r.Match.MinRiskScore,

			dropsSession: r.Match.DropsSession,
			noSession:    r.Match.NoSession,
		}
		if e.session != nil {
			cr.grace = e.session.Grace
		}
		if len(r.Match.Methods) > 0 {
			cr.methods = make(map[string]struct{}, len(r.Match.Methods))
			for _, m := range r.Match.Methods {
				cr.methods[m] = struct{}{}
			}
		}
		if r.Match.UserAgentRegex != "" {
			// Validate already proved this compiles.
			cr.userAgent = regexp.MustCompile(r.Match.UserAgentRegex)
		}
		for _, c := range r.Match.CIDRs {
			cr.prefixes = append(cr.prefixes, netip.MustParsePrefix(c).Masked())
		}
		for _, h := range r.Match.MissingHeaders {
			cr.missingHeaders = append(cr.missingHeaders, http.CanonicalHeaderKey(strings.TrimSpace(h)))
		}
		for _, c := range r.Match.Contradictions {
			bits, _ := contradictionBits(c) // Validate already checked the names.
			cr.contradictions |= bits
			if c == "follows_canary" {
				cr.followsCanary = true
			}
		}
		cr.minContradicts = r.Match.MinContradictions
		if r.Match.FollowsCanary {
			cr.contradictions |= fingerprint.FlagFollowsCanary
			cr.followsCanary = true
		}
		e.rules = append(e.rules, cr)
	}
	return e, nil
}

// preflight reports whether the request is a browser's CORS preflight.
func (r *Request) preflight() bool { return fingerprint.IsPreflight(r.Method, r.Header) }

// Version reports which policy version this engine was built from.
func (e *Engine) Version() int64 { return e.version }

// Observe reports whether the policy only watches. The proxy then never
// refuses a request, even when the state store is down.
func (e *Engine) Observe() bool { return e.observe }

// Session returns the session settings, or nil when the check is off.
func (e *Engine) Session() *SessionConfig { return e.session }

// NeedsState reports whether any rule depends on the client's request
// rate or risk score. When none does, the proxy can skip the shared state
// lookup and keep a network round trip off the request path.
func (e *Engine) NeedsState() bool {
	if e.defaultRateLimit > 0 || e.NeedsIPRate() {
		return true
	}
	for i := range e.rules {
		r := &e.rules[i]
		if r.minRPM > 0 || r.minRisk > 0 || r.dropsSession || r.followsCanary || r.action == ActionThrottle {
			return true
		}
	}
	return false
}

// NeedsCanaries reports whether any rule names follows_canary. Rules that
// match "any" contradiction still see the flag when the proxy checks ids
// anyway, but do not make it check on their own.
func (e *Engine) NeedsCanaries() bool {
	for i := range e.rules {
		if e.rules[i].followsCanary {
			return true
		}
	}
	return false
}

// NeedsIPRate reports whether any rule uses the per address rate. When
// none does, the proxy does not count addresses at all.
func (e *Engine) NeedsIPRate() bool {
	if e.defaultIPRateLimit > 0 {
		return true
	}
	for i := range e.rules {
		if r := &e.rules[i]; r.minIPRPM > 0 || r.ipRateLimit > 0 {
			return true
		}
	}
	return false
}

// Evaluate returns the decision for a request. The first matching rule wins.
// If nothing matches, the request is allowed under the default rate limit.
func (e *Engine) Evaluate(req *Request) Decision {
	if e.observe {
		return e.watch(req)
	}
	return e.decide(req)
}

// decide runs the rules as written.
func (e *Engine) decide(req *Request) Decision {
	monitored := ""
	reqPath := cleanPath(req.Path)
	for i := range e.rules {
		r := &e.rules[i]
		if !r.matches(req, reqPath) {
			continue
		}
		if r.monitor {
			if monitored == "" {
				monitored = r.id
			}
			continue
		}
		return Decision{Action: r.action, RuleID: r.id, RateLimit: r.rateLimit, IPRateLimit: r.ipRateLimit, Tarpit: r.tarpit, Monitored: monitored}
	}
	if e.defaultRateLimit > 0 || e.defaultIPRateLimit > 0 {
		return Decision{Action: ActionThrottle, RateLimit: e.defaultRateLimit, IPRateLimit: e.defaultIPRateLimit, Monitored: monitored}
	}
	return Decision{Action: ActionAllow, Monitored: monitored}
}

// watch is Evaluate in observe mode: the request is allowed, and what
// would have changed it is recorded as monitored. That is the deciding
// rule unless it only allows, or throttles a client still under its
// limit; DefaultLimitRule when the default limit would have refused it;
// and otherwise any monitored rule that matched, as usual.
func (e *Engine) watch(req *Request) Decision {
	d := e.decide(req)
	acted := d.Action != ActionAllow && (d.Action != ActionThrottle || d.OverLimit(req))
	switch {
	case acted && d.RuleID != "":
		return Decision{Action: ActionAllow, Monitored: d.RuleID}
	case acted:
		return Decision{Action: ActionAllow, Monitored: DefaultLimitRule}
	}
	return Decision{Action: ActionAllow, Monitored: d.Monitored}
}

// DefaultLimitRule names the default rate limit where a rule id is
// expected, such as when observe mode records that it would have acted.
const DefaultLimitRule = "default-limit"

// OverLimit reports whether a throttle decision should refuse req: the
// client or its address is past the limit that applies to it.
func (d Decision) OverLimit(req *Request) bool {
	if d.Action != ActionThrottle {
		return false
	}
	return (d.RateLimit > 0 && req.RequestsPerMinute > float64(d.RateLimit)) ||
		(d.IPRateLimit > 0 && req.IPRequestsPerMinute > float64(d.IPRateLimit))
}

// cleanPath removes doubled slashes, dot segments and segment parameters,
// keeping a trailing slash. Many servers serve //api/x or /x/../api/x as
// /api/x, and Java servers serve /api;a=b/x as /api/x too, so a rule on
// /api/ has to see them that way or a client could walk around it.
func cleanPath(p string) string {
	if !strings.Contains(p, "//") && !strings.Contains(p, "/.") && !strings.Contains(p, ";") {
		return p
	}
	if strings.Contains(p, ";") {
		segs := strings.Split(p, "/")
		for i, s := range segs {
			segs[i], _, _ = strings.Cut(s, ";")
		}
		p = strings.Join(segs, "/")
	}
	c := path.Clean("/" + p)
	if strings.HasSuffix(p, "/") && c != "/" {
		c += "/"
	}
	return c
}

// matches checks the cheap conditions first so most rules fail fast.
// reqPath is the request's path after cleanPath.
func (r *compiledRule) matches(req *Request, reqPath string) bool {
	if r.pathPrefix != "" && !strings.HasPrefix(reqPath, r.pathPrefix) {
		return false
	}
	if r.methods != nil {
		if _, ok := r.methods[req.Method]; !ok {
			return false
		}
	}
	if r.minRPM > 0 && req.RequestsPerMinute < r.minRPM {
		return false
	}
	if r.minIPRPM > 0 && req.IPRequestsPerMinute < r.minIPRPM {
		return false
	}
	if r.minRisk > 0 && req.RiskScore < r.minRisk {
		return false
	}
	// Browsers never send cookies with a CORS preflight, so a missing
	// session says nothing about one.
	if r.dropsSession && (req.HasSession || req.ClientAge < r.grace || req.preflight()) {
		return false
	}
	if r.noSession && (req.HasSession || req.preflight()) {
		return false
	}
	if r.contradictions != 0 && req.Contradictions&r.contradictions == 0 {
		return false
	}
	if req.Contradictions.Count() < r.minContradicts {
		return false
	}
	for _, h := range r.missingHeaders {
		if req.Header.Get(h) != "" {
			return false
		}
	}
	if len(r.prefixes) > 0 && !containsAddr(r.prefixes, req.ClientIP) {
		return false
	}
	if r.userAgent != nil && !r.userAgent.MatchString(req.UserAgent) {
		return false
	}
	return true
}

// copyTarpit makes sure the engine does not share memory with the policy
// it was built from, so later edits to the policy cannot change it.
func copyTarpit(t *Tarpit) *Tarpit {
	if t == nil {
		return nil
	}
	c := *t
	return &c
}

func containsAddr(prefixes []netip.Prefix, addr netip.Addr) bool {
	if !addr.IsValid() {
		return false
	}
	addr = addr.Unmap()
	for _, p := range prefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}
