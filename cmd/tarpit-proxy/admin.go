package main

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/deception"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/state"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/telemetry"
)

// adminRoutes adds the canary lookup to the usual health and metrics
// routes. The lookup reveals client IPs, so it only exists when a token
// is configured, and it needs that token.
func adminRoutes(reg *prometheus.Registry, store state.Store, canaries deception.Registry, token string) http.Handler {
	base := telemetry.AdminHandler(reg, telemetry.Check{Name: "state-store", Fn: store.Ping})
	if token == "" {
		return base
	}

	mux := http.NewServeMux()
	mux.Handle("/", base)
	mux.HandleFunc("GET /canaries/{token}", func(w http.ResponseWriter, r *http.Request) {
		got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "missing or invalid token"})
			return
		}
		s, err := canaries.Lookup(r.Context(), r.PathValue("token"))
		switch {
		case errors.Is(err, deception.ErrUnknownCanary):
			writeJSON(w, http.StatusNotFound, map[string]string{"error": err.Error()})
		case err != nil:
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "lookup failed"})
		default:
			writeJSON(w, http.StatusOK, s)
		}
	})
	return mux
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
