package controlplane

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/fingerprint"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/policy"
)

// policyTest asks what a policy would do with one request. The policy is
// the tenant's live one unless the body brings a draft.
type policyTest struct {
	Policy  json.RawMessage `json:"policy,omitempty"`
	Request testRequest     `json:"request"`
}

// testRequest describes the request, and what the proxy would know about
// its client, since rates and scores come from live traffic.
type testRequest struct {
	Method  string            `json:"method"`
	Path    string            `json:"path"`
	Headers map[string]string `json:"headers"`
	IP      string            `json:"ip"`
	// HTTPS, JA4 and H2 (Akamai's HTTP/2 format) feed the browser
	// consistency checks.
	HTTPS bool   `json:"https"`
	JA4   string `json:"ja4"`
	H2    string `json:"h2"`

	RequestsPerMinute   float64 `json:"requests_per_minute"`
	IPRequestsPerMinute float64 `json:"ip_requests_per_minute"`
	RiskScore           float64 `json:"risk_score"`
	HasSession          bool    `json:"has_session"`
	ClientAgeSeconds    float64 `json:"client_age_seconds"`
	// FollowsCanary says the client asked for a canary record, which the
	// proxy learns from its state store.
	FollowsCanary bool `json:"follows_canary"`
}

type policyTestResult struct {
	Action         policy.Action  `json:"action"`
	Rule           string         `json:"rule"`
	MonitoredRule  string         `json:"monitored_rule"`
	OverLimit      bool           `json:"over_limit"`
	RateLimit      int            `json:"rate_limit_per_minute,omitempty"`
	IPRateLimit    int            `json:"ip_rate_limit_per_minute,omitempty"`
	Tarpit         *policy.Tarpit `json:"tarpit,omitempty"`
	Contradictions []string       `json:"contradictions"`
	PolicyVersion  int64          `json:"policy_version"`
}

func (a *API) testPolicy(w http.ResponseWriter, r *http.Request, _ *principal, id string) {
	body, ok := readBody(w, r)
	if !ok {
		return
	}
	var t policyTest
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&t); err != nil {
		writeError(w, http.StatusBadRequest, "invalid body: "+err.Error())
		return
	}

	var p *policy.Policy
	if len(t.Policy) > 0 {
		draft, err := policy.Parse(t.Policy)
		if err != nil {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": "invalid policy", "errors": strings.Split(err.Error(), "\n")})
			return
		}
		p = draft
	} else {
		live, err := a.db.Policy(r.Context(), id)
		if err != nil {
			a.storeError(w, "get policy", err)
			return
		}
		p = live
	}
	engine, err := policy.Compile(p)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}

	req, err := t.Request.toPolicyRequest()
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	d := engine.Evaluate(req)
	writeJSON(w, http.StatusOK, policyTestResult{
		Action:         d.Action,
		Rule:           d.RuleID,
		MonitoredRule:  d.Monitored,
		OverLimit:      d.OverLimit(req),
		RateLimit:      d.RateLimit,
		IPRateLimit:    d.IPRateLimit,
		Tarpit:         d.Tarpit,
		Contradictions: nonNil(req.Contradictions.Names()),
		PolicyVersion:  p.Version,
	})
}

func (t *testRequest) toPolicyRequest() (*policy.Request, error) {
	method := strings.ToUpper(cmp.Or(t.Method, http.MethodGet))
	path := cmp.Or(t.Path, "/")
	if !strings.HasPrefix(path, "/") {
		return nil, errors.New("request.path must start with '/'")
	}
	h := make(http.Header, len(t.Headers))
	for k, v := range t.Headers {
		h.Set(k, v)
	}
	req := &policy.Request{
		Method:              method,
		Path:                path,
		UserAgent:           h.Get("User-Agent"),
		Header:              h,
		RequestsPerMinute:   t.RequestsPerMinute,
		IPRequestsPerMinute: t.IPRequestsPerMinute,
		RiskScore:           t.RiskScore,
		HasSession:          t.HasSession,
		ClientAge:           time.Duration(t.ClientAgeSeconds * float64(time.Second)),
	}
	if t.IP != "" {
		ip, err := netip.ParseAddr(t.IP)
		if err != nil {
			return nil, errors.New("request.ip is not an IP address")
		}
		req.ClientIP = ip.Unmap()
	}
	req.Contradictions = fingerprint.CheckConsistency(h, req.UserAgent, t.HTTPS, t.JA4) | fingerprint.CheckH2(req.UserAgent, t.H2)
	if t.FollowsCanary {
		req.Contradictions |= fingerprint.FlagFollowsCanary
	}
	return req, nil
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
