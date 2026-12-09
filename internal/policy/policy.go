// Package policy holds the rules that decide what happens to each request.
//
// A Policy is plain data that the control plane stores and ships to every
// proxy. Before a proxy uses it, the policy is compiled into an Engine, which
// is fast to evaluate and safe to share between goroutines.
package policy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strings"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/fingerprint"
)

// Action is what the proxy does with a request.
type Action string

const (
	// ActionAllow forwards the request to the upstream API.
	ActionAllow Action = "allow"
	// ActionThrottle forwards the request only while the client stays under
	// the rule's rate limit, and answers 429 once it goes over.
	ActionThrottle Action = "throttle"
	// ActionBlock refuses the request outright.
	ActionBlock Action = "block"
	// ActionTarpit forwards the request but holds it first and then sends
	// the response back very slowly. The client gets real data, just at a
	// pace that makes scraping painfully slow, and nothing tells it that
	// it has been caught.
	ActionTarpit Action = "tarpit"
	// ActionDeceive answers with data that looks real but has been quietly
	// changed, and that carries a canary value unique to this client. If
	// the data shows up somewhere else later, the canary says who took it.
	ActionDeceive Action = "deceive"
)

func (a Action) valid() bool {
	switch a {
	case ActionAllow, ActionThrottle, ActionBlock, ActionTarpit, ActionDeceive:
		return true
	}
	return false
}

// Policy is the full set of rules a proxy runs with.
type Policy struct {
	// Version goes up by one every time the policy changes. Proxies use it
	// to tell whether they already have the latest copy.
	Version int64 `json:"version"`

	// DefaultRateLimit applies to every client that no rule matched.
	// Zero means no default limit.
	DefaultRateLimit int `json:"default_rate_limit_per_minute"`

	// DefaultIPRateLimit caps how fast one address may send requests when
	// no rule matched, however many clients it claims to be. Zero means
	// no limit.
	DefaultIPRateLimit int `json:"default_ip_rate_limit_per_minute,omitempty"`

	// Session turns on the session check: the proxy hands every client a
	// signed cookie and notes whether it comes back. Real browsers send it
	// back; crawlers that rotate addresses usually drop it. Leave it off
	// for APIs that browsers do not call with cookies, such as a separate
	// API domain called without credentials.
	Session *Session `json:"session,omitempty"`

	// Observe runs the whole policy without acting on anything, for a
	// first rollout in front of real traffic. Every request is forwarded
	// as it is; the rule that would have acted is recorded with it, as if
	// every rule were monitored. Default limits are not applied.
	Observe bool `json:"observe,omitempty"`

	// Rules are checked in order and the first match wins.
	Rules []Rule `json:"rules"`
}

// Session configures the session cookie.
type Session struct {
	// Cookie is the cookie's name. Defaults to "__tarpit_session".
	Cookie string `json:"cookie,omitempty"`

	// MaxAgeHours is how long a browser keeps the cookie. Defaults to 24.
	MaxAgeHours int `json:"max_age_hours,omitempty"`

	// GraceSeconds is how long a new client may go without sending the
	// cookie back before drops_session matches. A page often fires several
	// requests at once before the first answer, and so before it has the
	// cookie. Defaults to 3.
	GraceSeconds int `json:"grace_seconds,omitempty"`

	// ProofOfWorkBits, when set, stops handing the cookie out on ordinary
	// responses. A client must instead fetch a challenge and find a hash
	// with this many leading zero bits, which the proxy's session.js does
	// in the browser. Each extra bit doubles the work; 16 takes a browser
	// a fraction of a second. Zero turns it off.
	ProofOfWorkBits int `json:"proof_of_work_bits,omitempty"`
}

// Session defaults and limits.
const (
	DefaultSessionCookie = "__tarpit_session"
	defaultSessionHours  = 24
	defaultSessionGrace  = 3
	maxSessionHours      = 24 * 30
	maxSessionGrace      = 600
	minProofOfWorkBits   = 8
	maxProofOfWorkBits   = 24
)

var cookieNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func (s *Session) validate() []error {
	var errs []error
	if s.Cookie != "" && !cookieNamePattern.MatchString(s.Cookie) {
		errs = append(errs, errors.New("session.cookie must be 1 to 64 letters, digits, '-' or '_'"))
	}
	if s.MaxAgeHours < 0 || s.MaxAgeHours > maxSessionHours {
		errs = append(errs, fmt.Errorf("session.max_age_hours must be between 0 and %d", maxSessionHours))
	}
	if s.GraceSeconds < 0 || s.GraceSeconds > maxSessionGrace {
		errs = append(errs, fmt.Errorf("session.grace_seconds must be between 0 and %d", maxSessionGrace))
	}
	if b := s.ProofOfWorkBits; b != 0 && (b < minProofOfWorkBits || b > maxProofOfWorkBits) {
		errs = append(errs, fmt.Errorf("session.proof_of_work_bits must be 0, or between %d and %d", minProofOfWorkBits, maxProofOfWorkBits))
	}
	return errs
}

// Rule pairs a set of conditions with the action to take when they all hold.
type Rule struct {
	ID          string `json:"id"`
	Description string `json:"description,omitempty"`
	Match       Match  `json:"match"`
	Action      Action `json:"action"`

	// RateLimit is the number of requests per minute a client may make
	// before a throttle rule starts answering 429. Only used by throttle.
	RateLimit int `json:"rate_limit_per_minute,omitempty"`

	// IPRateLimit is the same limit counted per address instead of per
	// client. A scraper that changes its user agent or headers on every
	// request looks like a new client each time, but not a new address.
	// Only used by throttle.
	IPRateLimit int `json:"ip_rate_limit_per_minute,omitempty"`

	// Tarpit sets how slow the response is. Required for tarpit, and
	// optional for deceive, where it slows the fake answer down too.
	Tarpit *Tarpit `json:"tarpit,omitempty"`

	// Monitor tries a rule out on live traffic. A monitored rule that
	// matches is only recorded with the request, and the rules after it
	// decide what happens. Turn it off once the matches look right.
	Monitor bool `json:"monitor,omitempty"`
}

// Tarpit controls how a slowed down response behaves.
type Tarpit struct {
	// DelayMS is how long to wait before sending anything back.
	DelayMS int `json:"delay_ms"`

	// BytesPerSecond is how fast the body is sent once it starts.
	// Zero means the body is sent at full speed after the delay.
	BytesPerSecond int `json:"bytes_per_second,omitempty"`

	// MaxSeconds caps the whole response, so a large body cannot tie up
	// the proxy forever. When it runs out the connection is closed.
	MaxSeconds int `json:"max_seconds"`
}

// Limits for tarpit settings.
const (
	maxTarpitSeconds = 300
	minTarpitRate    = 16
)

func (t *Tarpit) validate() []error {
	var errs []error
	if t.DelayMS < 0 {
		errs = append(errs, errors.New("tarpit.delay_ms must not be negative"))
	}
	if t.BytesPerSecond != 0 && t.BytesPerSecond < minTarpitRate {
		errs = append(errs, fmt.Errorf("tarpit.bytes_per_second must be 0 or at least %d", minTarpitRate))
	}
	if t.MaxSeconds < 1 || t.MaxSeconds > maxTarpitSeconds {
		errs = append(errs, fmt.Errorf("tarpit.max_seconds must be between 1 and %d", maxTarpitSeconds))
	}
	if t.DelayMS > t.MaxSeconds*1000 {
		errs = append(errs, errors.New("tarpit.delay_ms is longer than tarpit.max_seconds"))
	}
	return errs
}

// Match lists the conditions of a rule. Empty fields are ignored, and a
// rule with no conditions at all matches every request.
type Match struct {
	PathPrefix     string   `json:"path_prefix,omitempty"`
	Methods        []string `json:"methods,omitempty"`
	UserAgentRegex string   `json:"user_agent_regex,omitempty"`
	CIDRs          []string `json:"cidrs,omitempty"`
	MissingHeaders []string `json:"missing_headers,omitempty"`

	// Contradictions matches requests that contradict the browser their
	// user agent claims in any of the listed ways, such as "headless" or
	// "tls_mismatch". "any" stands for every kind. The proxy sees these on
	// the first request, so they catch a client before it has a score.
	Contradictions []string `json:"contradictions,omitempty"`

	// MinContradictions matches requests that contradict their claimed
	// browser in at least this many ways. With contradictions it asks for
	// one of those and enough in all. A company proxy that redoes TLS
	// gives a person's request one contradiction, a wrong handshake, while
	// a script posing as a browser nearly always gets some headers wrong
	// as well.
	MinContradictions int `json:"min_contradictions,omitempty"`

	// MinRequestsPerMinute matches clients that are already sending at
	// least this many requests per minute.
	MinRequestsPerMinute int `json:"min_requests_per_minute,omitempty"`

	// MinIPRequestsPerMinute matches requests from addresses that are
	// already sending at least this many requests per minute, counting
	// every client behind the address.
	MinIPRequestsPerMinute int `json:"min_ip_requests_per_minute,omitempty"`

	// MinRiskScore matches clients the scoring service rates at least
	// this high, on a scale from 0 to 100.
	MinRiskScore float64 `json:"min_risk_score,omitempty"`

	// DropsSession matches clients that have been around for longer than
	// the session grace period without ever sending the session cookie
	// back. Needs the policy's session block.
	DropsSession bool `json:"drops_session,omitempty"`

	// NoSession matches every request without a valid session cookie,
	// from the first one, with no grace period. Use it only on paths a
	// page calls after the session script has finished, which pages can
	// wait for with window.tarpitSession. Needs the policy's session block.
	NoSession bool `json:"no_session,omitempty"`

	// FollowsCanary matches requests whose path holds the id of a canary
	// record, which only exists in fake data the proxy served. Only a
	// client working through deceived data asks for one.
	FollowsCanary bool `json:"follows_canary,omitempty"`
}

// Limits that keep a bad policy from hurting the proxy.
const (
	maxRules      = 1000
	maxIDLength   = 64
	maxRegexBytes = 512
)

var idPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

// contradictionBits turns a contradiction name into its flag bits.
func contradictionBits(name string) (fingerprint.Flags, bool) {
	if name == "any" {
		return ^fingerprint.Flags(0), true
	}
	return fingerprint.FlagByName(name)
}

// Parse decodes a policy from JSON and checks it. Unknown fields are
// rejected so that typos in a policy file do not pass silently.
func Parse(data []byte) (*Policy, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var p Policy
	if err := dec.Decode(&p); err != nil {
		return nil, fmt.Errorf("decode policy: %w", err)
	}
	if dec.More() {
		return nil, errors.New("decode policy: unexpected data after the policy object")
	}
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return &p, nil
}

// Validate checks the policy and returns every problem it finds at once,
// so the person editing it can fix them all in one go.
func (p *Policy) Validate() error {
	var errs []error
	if p.Version < 0 {
		errs = append(errs, errors.New("version must not be negative"))
	}
	if p.DefaultRateLimit < 0 {
		errs = append(errs, errors.New("default_rate_limit_per_minute must not be negative"))
	}
	if p.DefaultIPRateLimit < 0 {
		errs = append(errs, errors.New("default_ip_rate_limit_per_minute must not be negative"))
	}
	if len(p.Rules) > maxRules {
		errs = append(errs, fmt.Errorf("too many rules: %d (max %d)", len(p.Rules), maxRules))
	}
	if p.Session != nil {
		errs = append(errs, p.Session.validate()...)
	}

	seen := make(map[string]bool, len(p.Rules))
	for i, r := range p.Rules {
		where := fmt.Sprintf("rules[%d]", i)
		if r.ID != "" {
			where = fmt.Sprintf("rule %q", r.ID)
		}
		for _, err := range r.validate() {
			errs = append(errs, fmt.Errorf("%s: %w", where, err))
		}
		if r.Match.DropsSession && p.Session == nil {
			errs = append(errs, fmt.Errorf("%s: drops_session needs the policy's session block", where))
		}
		if r.Match.NoSession && p.Session == nil {
			errs = append(errs, fmt.Errorf("%s: no_session needs the policy's session block", where))
		}
		if seen[r.ID] {
			errs = append(errs, fmt.Errorf("%s: duplicate id", where))
		}
		seen[r.ID] = true
	}
	return errors.Join(errs...)
}

func (r *Rule) validate() []error {
	var errs []error
	if r.ID == "" {
		errs = append(errs, errors.New("id is required"))
	} else if len(r.ID) > maxIDLength || !idPattern.MatchString(r.ID) {
		errs = append(errs, errors.New("id must be lowercase letters, digits, '-' or '_', up to 64 characters"))
	}
	if !r.Action.valid() {
		errs = append(errs, fmt.Errorf("unknown action %q", r.Action))
	}
	if r.RateLimit < 0 || r.IPRateLimit < 0 {
		errs = append(errs, errors.New("rate limits must not be negative"))
	}
	if r.Action == ActionThrottle && r.RateLimit <= 0 && r.IPRateLimit <= 0 {
		errs = append(errs, errors.New("throttle needs a positive rate_limit_per_minute or ip_rate_limit_per_minute"))
	}
	if r.Action != ActionThrottle && (r.RateLimit != 0 || r.IPRateLimit != 0) {
		errs = append(errs, errors.New("rate_limit_per_minute and ip_rate_limit_per_minute only apply to throttle"))
	}
	switch {
	case r.Action == ActionTarpit && r.Tarpit == nil:
		errs = append(errs, errors.New("tarpit needs tarpit settings"))
	case r.Tarpit != nil && r.Action != ActionTarpit && r.Action != ActionDeceive:
		errs = append(errs, errors.New("tarpit settings only apply to tarpit and deceive"))
	case r.Tarpit != nil:
		errs = append(errs, r.Tarpit.validate()...)
	}

	m := r.Match
	if m.PathPrefix != "" && !strings.HasPrefix(m.PathPrefix, "/") {
		errs = append(errs, errors.New("path_prefix must start with '/'"))
	}
	for _, method := range m.Methods {
		if method == "" || strings.ToUpper(method) != method {
			errs = append(errs, fmt.Errorf("method %q must be uppercase", method))
		}
	}
	if m.UserAgentRegex != "" {
		if len(m.UserAgentRegex) > maxRegexBytes {
			errs = append(errs, fmt.Errorf("user_agent_regex is longer than %d bytes", maxRegexBytes))
		} else if _, err := regexp.Compile(m.UserAgentRegex); err != nil {
			errs = append(errs, fmt.Errorf("user_agent_regex: %w", err))
		}
	}
	for _, c := range m.CIDRs {
		if _, err := netip.ParsePrefix(c); err != nil {
			errs = append(errs, fmt.Errorf("cidr %q: %w", c, err))
		}
	}
	for _, h := range m.MissingHeaders {
		if strings.TrimSpace(h) == "" {
			errs = append(errs, errors.New("missing_headers must not contain empty names"))
		}
	}
	for _, c := range m.Contradictions {
		if _, ok := contradictionBits(c); !ok {
			errs = append(errs, fmt.Errorf("unknown contradiction %q", c))
		}
	}
	if n := fingerprint.BrowserFlags.Count(); m.MinContradictions < 0 || m.MinContradictions > n {
		errs = append(errs, fmt.Errorf("min_contradictions must be from 0 to %d", n))
	}
	if m.MinRequestsPerMinute < 0 {
		errs = append(errs, errors.New("min_requests_per_minute must not be negative"))
	}
	if m.MinIPRequestsPerMinute < 0 {
		errs = append(errs, errors.New("min_ip_requests_per_minute must not be negative"))
	}
	if m.MinRiskScore < 0 || m.MinRiskScore > 100 {
		errs = append(errs, errors.New("min_risk_score must be between 0 and 100"))
	}
	return errs
}
