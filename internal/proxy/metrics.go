package proxy

import (
	"context"

	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/events"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/tarpit"
)

// Metrics are the Prometheus series the proxy exports.
type Metrics struct {
	requests       *prometheus.CounterVec
	decisionTime   prometheus.Histogram
	storeErrors    prometheus.Counter
	upstreamErrors prometheus.Counter
	tarpitOverflow prometheus.Counter
	deceived       *prometheus.CounterVec
	challenges     *prometheus.CounterVec
	monitored      *prometheus.CounterVec
	canaryHits     *prometheus.CounterVec
	canaryMarked   *prometheus.CounterVec
	reg            prometheus.Registerer
}

// NewMetrics creates the proxy metrics and registers them.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "tarpit",
			Name:      "requests_total",
			Help:      "Requests handled, by tenant, the action taken and the rule that matched.",
		}, []string{"tenant", "action", "rule"}),
		decisionTime: prometheus.NewHistogram(prometheus.HistogramOpts{
			Namespace: "tarpit",
			Name:      "decision_duration_seconds",
			Help:      "Time spent deciding what to do with a request, before it is forwarded.",
			Buckets:   []float64{.00005, .0001, .00025, .0005, .001, .0025, .005, .01, .025, .05},
		}),
		storeErrors: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: "tarpit",
			Name:      "state_store_errors_total",
			Help:      "Failed calls to the shared state store.",
		}),
		upstreamErrors: prometheus.NewCounter(prometheus.CounterOpts{
			Namespace: "tarpit",
			Name:      "upstream_errors_total",
			Help:      "Requests that could not be forwarded to the upstream API.",
		}),
	}
	m.tarpitOverflow = prometheus.NewCounter(prometheus.CounterOpts{
		Namespace: "tarpit",
		Name:      "tarpit_overflow_total",
		Help:      "Tarpit decisions answered with 429 because the tarpit pool was full.",
	})
	m.deceived = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: "tarpit",
		Name:      "deceive_responses_total",
		Help:      "Responses handled by the deceive action, by outcome.",
	}, []string{"outcome"})
	m.challenges = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: "tarpit",
		Name:      "session_challenges_total",
		Help:      "Session challenges, by tenant and outcome: issued, solved, wrong or reused.",
	}, []string{"tenant", "outcome"})
	m.monitored = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: "tarpit",
		Name:      "monitored_matches_total",
		Help:      "Requests a monitor-mode rule matched without acting, by tenant and rule.",
	}, []string{"tenant", "rule"})
	m.canaryHits = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: "tarpit",
		Name:      "canary_hits_total",
		Help:      "Requests for a record that exists only in fake data the proxy served, by tenant.",
	}, []string{"tenant"})
	m.canaryMarked = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: "tarpit",
		Name:      "canary_marked_requests_total",
		Help:      "Later requests from clients that followed a canary in the last hour, by tenant.",
	}, []string{"tenant"})
	m.reg = reg
	reg.MustRegister(m.requests, m.decisionTime, m.storeErrors, m.upstreamErrors, m.tarpitOverflow, m.deceived, m.challenges, m.monitored,
		m.canaryHits, m.canaryMarked)
	return m
}

// annotateSpan adds the decision to the request's trace span, when the
// request is being traced, so a trace shows why a request was slow.
func annotateSpan(ctx context.Context, ev *events.Event) {
	span := trace.SpanFromContext(ctx)
	if !span.IsRecording() {
		return
	}
	span.SetAttributes(
		attribute.String("tarpit.tenant", ev.TenantID),
		attribute.String("tarpit.client_id", ev.ClientID),
		attribute.String("tarpit.action", ev.Action),
		attribute.String("tarpit.rule", ev.Rule),
		attribute.Float64("tarpit.risk_score", ev.RiskScore),
		attribute.Float64("tarpit.rate_per_minute", ev.RatePerMinute),
		attribute.Int64("tarpit.policy_version", ev.PolicyVersion),
	)
}

// watchTarpits exports how many tarpit slots are in use.
func (m *Metrics) watchTarpits(pool *tarpit.Pool) {
	m.reg.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Namespace: "tarpit",
		Name:      "tarpit_active",
		Help:      "Responses being slowed down right now.",
	}, func() float64 { return float64(pool.InUse()) }))
	m.reg.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Namespace: "tarpit",
		Name:      "tarpit_capacity",
		Help:      "Responses that can be slowed down at once.",
	}, func() float64 { return float64(pool.Cap()) }))
}
