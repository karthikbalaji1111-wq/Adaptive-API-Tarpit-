// Package proxy is the data plane: the part that sits in front of the real
// API, looks at every request, and decides whether to let it through.
package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/http/httputil"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/bundle"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/deception"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/events"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/fingerprint"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/policy"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/state"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/tarpit"
)

// Headers the proxy adds to requests it forwards, so the upstream API can
// see what the proxy decided. Any copies sent by the client are removed
// first, so they cannot be faked.
const (
	HeaderClientID = "X-Tarpit-Client-Id"
	HeaderDecision = "X-Tarpit-Decision"
	HeaderRule     = "X-Tarpit-Rule"
)

// RouteSource returns the compiled configuration to use right now.
type RouteSource interface {
	Current() *bundle.Runtime
}

type forwardKey struct{}

// forwardInfo is what the reverse proxy needs to build the upstream
// request. It travels in the request context.
type forwardInfo struct {
	route    *bundle.Route
	clientID string
	decision policy.Action
	ruleID   string
}

// Config holds everything the proxy needs.
type Config struct {
	// PreserveHost sends the client's Host header upstream instead of the
	// upstream's own host name.
	PreserveHost bool

	Routes       RouteSource
	Store        state.Store
	Fingerprints *fingerprint.Builder

	// StoreTimeout caps how long one request may wait on the state store.
	StoreTimeout time.Duration

	// FailOpen decides what happens when the state store is down. When
	// true, requests are judged without rate data and usually let through.
	// When false, they are refused with 503. Most APIs prefer staying up,
	// so true is the usual choice.
	FailOpen bool

	// Tarpits limits how many slowed down responses can be open at once.
	// When it is full, tarpitted clients get a quick 429 instead.
	Tarpits *tarpit.Pool

	// Deceiver makes the fake responses for the deceive action, and
	// Canaries remembers which client got which canary. When Deceiver is
	// nil, deceive falls back to block.
	Deceiver *deception.Mutator
	Canaries deception.Registry

	// MaxDeceiveBytes is the largest upstream body that will be rewritten.
	// Bigger bodies are dropped rather than passed through for real.
	MaxDeceiveBytes int64

	// Events receives a record of every request. Defaults to discarding.
	Events events.Sink

	// ProxyID names this proxy in events, usually the pod or host name.
	ProxyID string

	Transport http.RoundTripper
	Logger    *slog.Logger
	Metrics   *Metrics

	// Now is the clock. Tests replace it.
	Now func() time.Time
}

// Proxy is an http.Handler that guards an upstream API.
type Proxy struct {
	cfg     Config
	forward *httputil.ReverseProxy
}

// New builds a Proxy and checks its config.
func New(cfg Config) (*Proxy, error) {
	switch {
	case cfg.Routes == nil:
		return nil, errors.New("proxy: route source is required")
	case cfg.Store == nil:
		return nil, errors.New("proxy: state store is required")
	case cfg.Fingerprints == nil:
		return nil, errors.New("proxy: fingerprint builder is required")
	case cfg.Metrics == nil:
		return nil, errors.New("proxy: metrics are required")
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.StoreTimeout <= 0 {
		cfg.StoreTimeout = 50 * time.Millisecond
	}
	if cfg.Transport == nil {
		cfg.Transport = NewTransport(30 * time.Second)
	}
	if cfg.Events == nil {
		cfg.Events = events.Discard{}
	}
	if cfg.Tarpits == nil {
		cfg.Tarpits = tarpit.NewPool(10_000)
	}
	if cfg.Deceiver != nil && cfg.Canaries == nil {
		return nil, errors.New("proxy: a canary registry is required with a deceiver")
	}
	if cfg.MaxDeceiveBytes <= 0 {
		cfg.MaxDeceiveBytes = 4 << 20
	}
	cfg.Metrics.watchTarpits(cfg.Tarpits)

	p := &Proxy{cfg: cfg}
	p.forward = &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			info := pr.In.Context().Value(forwardKey{}).(forwardInfo)
			pr.SetURL(info.route.Upstream)
			pr.SetXForwarded()
			if cfg.PreserveHost {
				pr.Out.Host = pr.In.Host
			}
			// Headers are set here, after the reverse proxy has dropped the
			// ones the client named in Connection. Set earlier, a client
			// could make the proxy remove them with "Connection: X-Tarpit-Decision".
			setForwardHeaders(pr.Out.Header, info)
		},
		Transport:      cfg.Transport,
		ErrorHandler:   p.upstreamError,
		ModifyResponse: p.modifyResponse,
		// Flush streamed responses straight away instead of buffering.
		FlushInterval: -1,
		BufferPool:    copyBuffers{},
	}
	return p, nil
}

// copyBuffers reuses the buffers that response bodies are copied through,
// so busy proxies do not allocate a fresh 32 KiB for every request.
type copyBuffers struct{}

var copyBufferPool = sync.Pool{New: func() any { b := make([]byte, 32<<10); return &b }}

func (copyBuffers) Get() []byte  { return *copyBufferPool.Get().(*[]byte) }
func (copyBuffers) Put(b []byte) { copyBufferPool.Put(&b) }

// NewTransport returns an HTTP transport tuned for talking to one busy
// upstream: many idle connections kept warm, and firm timeouts everywhere.
func NewTransport(responseHeaderTimeout time.Duration) *http.Transport {
	dialer := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
	return &http.Transport{
		Proxy:                 nil,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          1024,
		MaxIdleConnsPerHost:   512,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   5 * time.Second,
		ExpectContinueTimeout: time.Second,
		ResponseHeaderTimeout: responseHeaderTimeout,
	}
}

// ServeHTTP decides what to do with the request, then does it.
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := p.cfg.Now()
	fp := p.cfg.Fingerprints.Build(r)

	route, ok := p.cfg.Routes.Current().Lookup(r.Host)
	if !ok {
		p.finish(start, "", "unknown_host", "")
		writeJSONError(w, http.StatusMisdirectedRequest, "unknown host")
		return
	}
	engine := route.Engine
	// Rates, scores and fake data are all kept per tenant, so the same
	// client seen on two different APIs is tracked separately on each.
	stateKey := route.TenantID + ":" + fp.ClientID

	// Record what happened once the response is finished, whatever path
	// the request took. The recorder also catches the status code.
	rec := &statusRecorder{ResponseWriter: w}
	ev := events.Event{
		Time:          start,
		ProxyID:       p.cfg.ProxyID,
		TenantID:      route.TenantID,
		ClientID:      fp.ClientID,
		IP:            fp.IP.String(),
		Method:        r.Method,
		Path:          r.URL.Path,
		UserAgent:     fp.UserAgent,
		TLSHash:       fp.TLS,
		HeaderShape:   fp.Headers,
		Referer:       r.Header.Get("Referer") != "",
		PolicyVersion: engine.Version(),
	}
	defer func() {
		ev.Status = rec.status()
		ev.BytesOut = rec.bytes
		ev.DurationMS = float64(p.cfg.Now().Sub(start).Microseconds()) / 1000
		p.cfg.Events.Emit(ev)
		annotateSpan(r.Context(), &ev)
	}()

	j, ok := p.judge(r, route, fp, stateKey, start, &ev)
	if !ok {
		writeJSONError(rec, http.StatusServiceUnavailable, "service temporarily unavailable")
		return
	}
	d, req, rateKnown, logger := j.d, j.req, j.rateKnown, j.logger

	if d.Action == policy.ActionDeceive && p.cfg.Deceiver == nil {
		logger.Warn("deceive rule matched but deception is not configured, blocking instead")
		d.Action = policy.ActionBlock
	}

	switch {
	case d.Action == policy.ActionBlock:
		ev.Action = "block"
		p.finish(start, route.TenantID, ev.Action, d.RuleID)
		logger.Info("request blocked")
		writeJSONError(rec, http.StatusForbidden, "forbidden")
		return

	case rateKnown && d.OverLimit(&req):
		ev.Action = "throttle"
		p.finish(start, route.TenantID, ev.Action, d.RuleID)
		logger.Info("request throttled", "rate", req.RequestsPerMinute, "limit", d.RateLimit,
			"ip_rate", req.IPRequestsPerMinute, "ip_limit", d.IPRateLimit)
		p.tooManyRequests(rec, start)
		return
	}

	// Tarpit and deceive both forward the request, so the work below is
	// shared. What differs is how the response comes back.
	if d.Tarpit != nil {
		release, ok := p.cfg.Tarpits.TryAcquire()
		if !ok {
			ev.Action = "throttle"
			p.cfg.Metrics.tarpitOverflow.Inc()
			p.finish(start, route.TenantID, ev.Action, d.RuleID)
			logger.Warn("tarpit pool full, answering 429 instead")
			p.tooManyRequests(rec, start)
			return
		}
		defer release()
	}

	ev.Action = string(d.Action)
	p.finish(start, route.TenantID, ev.Action, d.RuleID)
	logger.Debug("request forwarded", "action", d.Action, "rate", req.RequestsPerMinute, "risk", req.RiskScore)

	if d.Action == policy.ActionDeceive {
		r = r.WithContext(withDeceive(r.Context(), deceiveInfo{
			tenantID: route.TenantID,
			clientID: fp.ClientID,
			seedKey:  stateKey,
			ip:       ev.IP,
			route:    r.URL.Path,
		}))
	}

	var out http.ResponseWriter = rec
	if d.Tarpit != nil {
		deadline := p.cfg.Now().Add(time.Duration(d.Tarpit.MaxSeconds) * time.Second)
		if err := tarpit.Sleep(r.Context(), time.Duration(d.Tarpit.DelayMS)*time.Millisecond); err != nil {
			return
		}
		out = tarpit.NewWriter(r.Context(), rec, d.Tarpit.BytesPerSecond, deadline)
	}

	r = r.WithContext(context.WithValue(r.Context(), forwardKey{}, forwardInfo{
		route:    route,
		clientID: fp.ClientID,
		decision: d.Action,
		ruleID:   d.RuleID,
	}))
	p.forward.ServeHTTP(out, r)
}

// partialHeaders ask the upstream for part of a response, or for nothing
// if it has not changed. A deceived client must always get a full body we
// can rewrite, so these are removed from its requests.
var partialHeaders = []string{"Range", "If-Range", "If-None-Match", "If-Modified-Since", "If-Match", "If-Unmodified-Since"}

// setForwardHeaders tells the upstream what the proxy decided. Copies a
// client sent are removed first, so the upstream can trust them.
func setForwardHeaders(h http.Header, info forwardInfo) {
	stripInternalHeaders(h)
	h.Set(HeaderClientID, info.clientID)
	h.Set(HeaderDecision, string(info.decision))
	if info.ruleID != "" {
		h.Set(HeaderRule, info.ruleID)
	}
	if info.decision == policy.ActionDeceive {
		// Ask for a plain, whole body so it can be rewritten.
		h.Set("Accept-Encoding", "identity")
		for _, name := range partialHeaders {
			h.Del(name)
		}
	}
}

// judgement is what the policy decided about one request, with what it
// knew when it decided.
type judgement struct {
	d         policy.Decision
	req       policy.Request
	rateKnown bool
	logger    *slog.Logger
}

// judge reads the client's rate and score if the policy needs them, then
// runs the policy. It fills in the event as it goes. It returns false
// when the state store is down and the proxy fails closed; the caller
// must then refuse the request.
func (p *Proxy) judge(r *http.Request, route *bundle.Route, fp fingerprint.Fingerprint, stateKey string, start time.Time, ev *events.Event) (judgement, bool) {
	engine := route.Engine
	req := policy.Request{
		Method:    r.Method,
		Path:      r.URL.Path,
		UserAgent: fp.UserAgent,
		Header:    r.Header,
		ClientIP:  fp.IP,
	}

	// Only touch the shared store when the policy uses rates or scores.
	// This keeps a network round trip off the hot path when it is not needed.
	rateKnown := true
	if engine.NeedsState() {
		// Count the address too when a rule asks for it. A client can look
		// new on every request by changing its user agent or headers, but
		// it cannot change its address as easily.
		addrKey := ""
		if engine.NeedsIPRate() && fp.IP.IsValid() {
			addrKey = route.TenantID + ":" + fp.IP.String()
		}
		obs, err := p.hit(r.Context(), stateKey, addrKey, start)
		if err != nil {
			p.cfg.Metrics.storeErrors.Inc()
			if !errors.Is(err, state.ErrSkipped) {
				// Skipped calls were already reported when the store
				// was set aside, so they are not logged one by one.
				p.cfg.Logger.Warn("state store unavailable", "err", err, "fail_open", p.cfg.FailOpen)
			}
			if !p.cfg.FailOpen {
				ev.Action = "unavailable"
				p.finish(start, route.TenantID, ev.Action, "")
				return judgement{}, false
			}
			rateKnown = false
		}
		req.RequestsPerMinute = obs.Rate
		req.IPRequestsPerMinute = obs.IPRate
		req.RiskScore = obs.RiskScore
	}
	ev.RatePerMinute = req.RequestsPerMinute
	ev.RiskScore = req.RiskScore

	d := engine.Evaluate(&req)
	ev.Rule = d.RuleID
	logger := p.cfg.Logger.With(
		"tenant", route.TenantID,
		"client_id", fp.ClientID,
		"ip", ev.IP,
		"method", r.Method,
		"path", r.URL.Path,
		"rule", d.RuleID,
		"policy_version", engine.Version(),
	)
	return judgement{d: d, req: req, rateKnown: rateKnown, logger: logger}, true
}

func (p *Proxy) tooManyRequests(w http.ResponseWriter, now time.Time) {
	w.Header().Set("Retry-After", strconv.Itoa(retryAfter(now)))
	writeJSONError(w, http.StatusTooManyRequests, "too many requests")
}

func (p *Proxy) hit(ctx context.Context, clientID, addrKey string, now time.Time) (state.Observation, error) {
	ctx, cancel := context.WithTimeout(ctx, p.cfg.StoreTimeout)
	defer cancel()
	return p.cfg.Store.Hit(ctx, clientID, addrKey, now)
}

func (p *Proxy) finish(start time.Time, tenant, action, rule string) {
	p.cfg.Metrics.decisionTime.Observe(p.cfg.Now().Sub(start).Seconds())
	p.cfg.Metrics.requests.WithLabelValues(tenant, action, rule).Inc()
}

func (p *Proxy) upstreamError(w http.ResponseWriter, r *http.Request, err error) {
	// A client hanging up is normal and not worth an error log.
	if errors.Is(err, context.Canceled) {
		return
	}
	// A withheld response should look like an ordinary server hiccup.
	if errors.Is(err, errDropped) {
		writeJSONError(w, http.StatusBadGateway, http.StatusText(http.StatusBadGateway))
		return
	}
	p.cfg.Metrics.upstreamErrors.Inc()
	p.cfg.Logger.Error("upstream request failed", "err", err, "path", r.URL.Path)

	status := http.StatusBadGateway
	if errors.Is(err, context.DeadlineExceeded) {
		status = http.StatusGatewayTimeout
	}
	writeJSONError(w, status, http.StatusText(status))
}

// retryAfter tells a throttled client to come back when the current
// counting window ends, which is when its rate starts to fall.
func retryAfter(now time.Time) int {
	next := now.Truncate(time.Minute).Add(time.Minute)
	return int(math.Max(1, math.Ceil(next.Sub(now).Seconds())))
}

func stripInternalHeaders(h http.Header) {
	for name := range h {
		if strings.HasPrefix(name, "X-Tarpit-") {
			delete(h, name)
		}
	}
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
