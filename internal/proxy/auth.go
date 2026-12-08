package proxy

import (
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/events"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/fingerprint"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/policy"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/tarpit"
)

// AuthHandler lets an existing gateway ask the tarpit what to do, instead
// of sending traffic through the proxy. Envoy's HTTP ext_authz filter,
// ingress-nginx's auth-url and Traefik's ForwardAuth all work the same
// way: before forwarding a request, the gateway sends its method, path and
// headers here and goes ahead only on a 2xx answer. Anything else is sent
// back to the client as it is.
//
// Rates, scores, rules and events work exactly as in the proxy. What a
// gateway cannot do is let the tarpit touch the response, so:
//
//	allow      200, with the decision in X-Tarpit-* headers to pass on
//	throttle   429 with Retry-After
//	block      403
//	tarpit     the answer is held for the rule's delay, then 200; the
//	           body itself cannot be slowed
//	deceive    403, since fake data cannot be swapped in
//
// This listener trusts the gateway to say which request it is asking
// about, so it must only be reachable by the gateway.
func (p *Proxy) AuthHandler() http.Handler {
	return http.HandlerFunc(p.authorize)
}

func (p *Proxy) authorize(w http.ResponseWriter, r *http.Request) {
	start := p.cfg.Now()
	orig, ok := originalRequest(r)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "cannot tell which request this is about")
		return
	}
	fp := p.cfg.Fingerprints.Build(orig)

	route, ok := p.cfg.Routes.Current().Lookup(orig.Host)
	if !ok {
		// A gateway asking about a host no tenant claims is a setup
		// mistake. Refusing makes it visible at once.
		p.finish(start, "", "unknown_host", "")
		writeJSONError(w, http.StatusForbidden, "unknown host")
		return
	}
	keptSession := p.authSession(orig, route.TenantID, route.Engine.Session(), &fp)
	stateKey := route.TenantID + ":" + fp.ClientID

	rec := &statusRecorder{ResponseWriter: w}
	ev := events.Event{
		Time:          start,
		ProxyID:       p.cfg.ProxyID,
		TenantID:      route.TenantID,
		ClientID:      fp.ClientID,
		IP:            fp.IP.String(),
		Method:        orig.Method,
		Path:          orig.URL.Path,
		UserAgent:     fp.UserAgent,
		TLSHash:       fp.TLS,
		HeaderShape:   fp.Headers,
		ClientFlags:   uint16(fp.Flags),
		Referer:       orig.Header.Get("Referer") != "",
		PolicyVersion: route.Engine.Version(),
	}
	defer func() {
		ev.Status = rec.status()
		ev.DurationMS = float64(p.cfg.Now().Sub(start).Microseconds()) / 1000
		p.cfg.Events.Emit(ev)
		annotateSpan(r.Context(), &ev)
	}()

	j, ok := p.judge(orig, route, fp, stateKey, keptSession, start, &ev)
	if !ok {
		writeJSONError(rec, http.StatusServiceUnavailable, "service temporarily unavailable")
		return
	}
	d := j.d

	refuse := func(action string, status int, msg string) {
		ev.Action = action
		p.finish(start, route.TenantID, action, d.RuleID)
		j.logger.Info("request refused for gateway", "action", d.Action)
		writeJSONError(rec, status, msg)
	}
	switch {
	case d.Action == policy.ActionBlock, d.Action == policy.ActionDeceive:
		refuse("block", http.StatusForbidden, "forbidden")
		return
	case j.rateKnown && d.OverLimit(&j.req):
		ev.Action = "throttle"
		p.finish(start, route.TenantID, ev.Action, d.RuleID)
		p.tooManyRequests(rec, start)
		return
	}

	if d.Tarpit != nil {
		release, ok := p.cfg.Tarpits.TryAcquire()
		if !ok {
			p.cfg.Metrics.tarpitOverflow.Inc()
			ev.Action = "throttle"
			p.finish(start, route.TenantID, ev.Action, d.RuleID)
			p.tooManyRequests(rec, start)
			return
		}
		defer release()
		hold := min(time.Duration(d.Tarpit.DelayMS)*time.Millisecond, time.Duration(d.Tarpit.MaxSeconds)*time.Second)
		if err := tarpit.Sleep(r.Context(), hold); err != nil {
			return
		}
	}

	ev.Action = string(d.Action)
	p.finish(start, route.TenantID, ev.Action, d.RuleID)
	h := rec.Header()
	h.Set(HeaderClientID, fp.ClientID)
	h.Set(HeaderDecision, string(d.Action))
	if d.RuleID != "" {
		h.Set(HeaderRule, d.RuleID)
	}
	rec.WriteHeader(http.StatusOK)
}

// authSession runs the session check for a gateway. The gateway sends
// the client's cookies along, so a valid session cookie names the client
// here just as it does in the proxy. A gateway cannot set a cookie on the
// answer, though, so a client can only earn one at the challenge paths,
// which the gateway routes to the proxy itself. Without proof of work
// there is nowhere to get a cookie, and every client passes the check.
func (p *Proxy) authSession(orig *http.Request, tenant string, sc *policy.SessionConfig, fp *fingerprint.Fingerprint) bool {
	if sc == nil || p.cfg.Sessions == nil {
		return true
	}
	if id, ok := p.sessionFrom(orig, tenant, sc); ok {
		fp.ClientID = sessionClientID(id)
		return true
	}
	return sc.ProofOfWorkBits == 0
}

// Headers gateways use to describe the request they are asking about.
// They are removed before the request is fingerprinted, so a client looks
// the same whether it came through a gateway or straight to the proxy.
// X-Forwarded-Proto stays: it says whether the client used HTTPS, which
// the browser consistency checks need, and it never counts towards the
// header shape.
var authProtocolHeaders = []string{
	"X-Original-Url", "X-Original-Uri", "X-Original-Method", "X-Sent-From", "X-Auth-Request-Redirect",
	"X-Forwarded-Method", "X-Forwarded-Uri", "X-Forwarded-Host", "X-Forwarded-Port",
}

// originalRequest rebuilds the request a gateway is asking about.
//
// ingress-nginx sends the full URL in X-Original-URL and the method in
// X-Original-Method. Traefik sends X-Forwarded-Method, X-Forwarded-Host
// and X-Forwarded-Uri. Envoy sends the request itself, with its own method,
// path and Host.
func originalRequest(r *http.Request) (*http.Request, bool) {
	orig := r.Clone(r.Context())
	h := r.Header
	switch {
	case h.Get("X-Original-Url") != "":
		u, err := url.Parse(h.Get("X-Original-Url"))
		if err != nil || u.Host == "" {
			return nil, false
		}
		orig.Host, orig.URL = u.Host, &url.URL{Path: u.Path, RawQuery: u.RawQuery}
		orig.Method = methodOr(h.Get("X-Original-Method"), r.Method)
	case h.Get("X-Forwarded-Uri") != "":
		u, err := url.ParseRequestURI(h.Get("X-Forwarded-Uri"))
		if err != nil {
			return nil, false
		}
		orig.URL = &url.URL{Path: u.Path, RawQuery: u.RawQuery}
		if host := h.Get("X-Forwarded-Host"); host != "" {
			orig.Host = host
		}
		orig.Method = methodOr(h.Get("X-Forwarded-Method"), r.Method)
	}
	orig.RequestURI = ""
	for _, name := range authProtocolHeaders {
		orig.Header.Del(name)
	}
	return orig, true
}

func methodOr(m, fallback string) string {
	m = strings.ToUpper(strings.TrimSpace(m))
	if m == "" {
		return fallback
	}
	return m
}
