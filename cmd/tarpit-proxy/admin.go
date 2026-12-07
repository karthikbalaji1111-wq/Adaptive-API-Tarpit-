package main

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/pprof"
	"strings"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/deception"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/telemetry"
)

// adminRoutes adds the canary lookup and the Go profiler to the usual
// health and metrics routes. The lookup reveals client IPs and profiles
// reveal internals, so both only exist when a token is configured, and
// both need that token.
func adminRoutes(reg *prometheus.Registry, checks []telemetry.Check, canaries deception.Registry, token string) http.Handler {
	base := telemetry.AdminHandler(reg, checks...)
	if token == "" {
		return base
	}
	guard := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			if !ok || subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "missing or invalid token"})
				return
			}
			next(w, r)
		}
	}

	mux := http.NewServeMux()
	mux.Handle("/", base)
	mux.HandleFunc("GET /debug/pprof/", guard(pprof.Index))
	mux.HandleFunc("GET /debug/pprof/profile", guard(pprof.Profile))
	mux.HandleFunc("GET /debug/pprof/trace", guard(pprof.Trace))
	mux.HandleFunc("GET /canaries/{token}", guard(func(w http.ResponseWriter, r *http.Request) {
		s, err := canaries.Lookup(r.Context(), r.PathValue("token"))
		switch {
		case errors.Is(err, deception.ErrUnknownCanary):
			writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		case err != nil:
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "lookup failed"})
		default:
			writeJSON(w, http.StatusOK, s)
		}
	}))
	return mux
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
