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
)

func (a Action) valid() bool {
	switch a {
	case ActionAllow, ActionThrottle, ActionBlock:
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

	// Rules are checked in order and the first match wins.
	Rules []Rule `json:"rules"`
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
}

// Match lists the conditions of a rule. Empty fields are ignored, and a
// rule with no conditions at all matches every request.
type Match struct {
	PathPrefix     string   `json:"path_prefix,omitempty"`
	Methods        []string `json:"methods,omitempty"`
	UserAgentRegex string   `json:"user_agent_regex,omitempty"`
	CIDRs          []string `json:"cidrs,omitempty"`
	MissingHeaders []string `json:"missing_headers,omitempty"`

	// MinRequestsPerMinute matches clients that are already sending at
	// least this many requests per minute.
	MinRequestsPerMinute int `json:"min_requests_per_minute,omitempty"`
}

// Limits that keep a bad policy from hurting the proxy.
const (
	maxRules      = 1000
	maxIDLength   = 64
	maxRegexBytes = 512
)

var idPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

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
	if len(p.Rules) > maxRules {
		errs = append(errs, fmt.Errorf("too many rules: %d (max %d)", len(p.Rules), maxRules))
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
	if r.Action == ActionThrottle && r.RateLimit <= 0 {
		errs = append(errs, errors.New("throttle needs a positive rate_limit_per_minute"))
	}
	if r.Action != ActionThrottle && r.RateLimit != 0 {
		errs = append(errs, errors.New("rate_limit_per_minute only applies to throttle"))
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
	if m.MinRequestsPerMinute < 0 {
		errs = append(errs, errors.New("min_requests_per_minute must not be negative"))
	}
	return errs
}
