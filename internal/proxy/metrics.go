package proxy

import (
	"github.com/prometheus/client_golang/prometheus"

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
	reg            prometheus.Registerer
}

// NewMetrics creates the proxy metrics and registers them.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "tarpit",
			Name:      "requests_total",
			Help:      "Requests handled, by the action taken and the rule that matched.",
		}, []string{"action", "rule"}),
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
	m.reg = reg
	reg.MustRegister(m.requests, m.decisionTime, m.storeErrors, m.upstreamErrors, m.tarpitOverflow, m.deceived)
	return m
}

// watchTarpits exports how many tarpit slots are in use.
func (m *Metrics) watchTarpits(pool *tarpit.Pool) {
	m.reg.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Namespace: "tarpit",
		Name:      "tarpit_active",
		Help:      "Responses being slowed down right now.",
	}, func() float64 { return float64(pool.InUse()) }))
}
