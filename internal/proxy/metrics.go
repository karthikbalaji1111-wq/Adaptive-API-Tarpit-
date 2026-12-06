package proxy

import "github.com/prometheus/client_golang/prometheus"

// Metrics are the Prometheus series the proxy exports.
type Metrics struct {
	requests       *prometheus.CounterVec
	decisionTime   prometheus.Histogram
	storeErrors    prometheus.Counter
	upstreamErrors prometheus.Counter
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
	reg.MustRegister(m.requests, m.decisionTime, m.storeErrors, m.upstreamErrors)
	return m
}
