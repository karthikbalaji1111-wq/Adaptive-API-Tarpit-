// Package telemetry sets up logging, metrics and the small admin server
// that every service exposes for health checks and Prometheus scraping.
package telemetry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"runtime"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// NewLogger returns a JSON logger at the given level ("debug", "info",
// "warn" or "error"). JSON is easy for log pipelines to parse.
func NewLogger(w io.Writer, level, service string) (*slog.Logger, error) {
	var l slog.Level
	if err := l.UnmarshalText([]byte(strings.ToUpper(level))); err != nil {
		return nil, fmt.Errorf("log level %q: %w", level, err)
	}
	h := slog.NewJSONHandler(w, &slog.HandlerOptions{Level: l})
	return slog.New(h).With("service", service), nil
}

// NewRegistry returns a Prometheus registry with the standard Go runtime
// and process metrics already added, plus tarpit_build_info so dashboards
// can show which release each pod runs. We use our own registry instead of
// the global one so tests can create as many as they like.
func NewRegistry() *prometheus.Registry {
	reg := prometheus.NewRegistry()
	reg.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Namespace:   "tarpit",
			Name:        "build_info",
			Help:        "Always 1. The labels say which build is running.",
			ConstLabels: prometheus.Labels{"version": Version(), "go_version": runtime.Version()},
		}, func() float64 { return 1 }),
	)
	return reg
}

// Check is a named readiness check.
//
// An optional check names something the service can run without, such
// as an analytics store. It is reported but never fails readiness, so
// its outage degrades the service instead of taking every pod out of
// the load balancer at once.
type Check struct {
	Name     string
	Fn       func(ctx context.Context) error
	Optional bool
}

// AdminHandler serves /healthz, /readyz and /metrics.
//
// /healthz only says the process is alive. /readyz runs every check, and a
// load balancer should stop sending traffic while a required one fails.
func AdminHandler(reg *prometheus.Registry, checks ...Check) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.HandlerFor(reg, promhttp.HandlerOpts{Registry: reg}))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, "ok\n")
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()

		var failed, degraded []string
		for _, c := range checks {
			err := c.Fn(ctx)
			switch {
			case err == nil:
			case c.Optional:
				degraded = append(degraded, c.Name+": degraded: "+err.Error())
			default:
				failed = append(failed, c.Name+": "+err.Error())
			}
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if len(failed) > 0 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, strings.Join(append(failed, degraded...), "\n")+"\n")
			return
		}
		_, _ = io.WriteString(w, strings.Join(append(degraded, "ready"), "\n")+"\n")
	})
	return mux
}

// WatchDependencies adds tarpit_dependency_up, one series per check,
// which is 1 while the check passes. It is checked on each scrape, so
// an outage of an optional dependency still shows up and can alert.
func WatchDependencies(reg prometheus.Registerer, checks ...Check) {
	for _, c := range checks {
		reg.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Namespace:   "tarpit",
			Name:        "dependency_up",
			Help:        "1 while the service can reach this dependency.",
			ConstLabels: prometheus.Labels{"dependency": c.Name},
		}, func() float64 {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			if c.Fn(ctx) != nil {
				return 0
			}
			return 1
		}))
	}
}

// AdminServer builds the server for a service's admin port, which serves
// health checks, metrics and profiles. Every read is bounded so a stuck or
// hostile client cannot pin connections. Writes are not, because a CPU
// profile streams for as long as it was asked to run.
func AdminServer(addr string, h http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
}

// Serve runs an HTTP server until ctx is cancelled, then gives in-flight
// requests up to grace to finish.
func Serve(ctx context.Context, srv *http.Server, grace time.Duration, listen func() error) error {
	errc := make(chan error, 1)
	go func() { errc <- listen() }()

	select {
	case err := <-errc:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), grace)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shutdown %s: %w", srv.Addr, err)
	}
	if err := <-errc; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
