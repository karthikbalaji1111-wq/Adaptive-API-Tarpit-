package controlplane

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/policy"
)

// Limits for the HTTP API.
const (
	maxPolicyBytes   = 1 << 20
	maxWatchTimeout  = 60 * time.Second
	defaultWatchWait = 30 * time.Second
	maxHistory       = 200
)

// API serves the control plane HTTP endpoints.
type API struct {
	store      Store
	bc         *Broadcaster
	log        *slog.Logger
	adminToken string
	readToken  string
}

// APIConfig holds the settings for NewAPI.
type APIConfig struct {
	Store       Store
	Broadcaster *Broadcaster
	Logger      *slog.Logger

	// AdminToken is needed to change the policy.
	AdminToken string

	// ReadToken is needed to read or watch the policy. Proxies use it.
	// The admin token also works for reading.
	ReadToken string
}

// NewAPI checks the config and builds the API.
func NewAPI(cfg APIConfig) (*API, error) {
	if cfg.Store == nil || cfg.Broadcaster == nil {
		return nil, errors.New("controlplane: store and broadcaster are required")
	}
	if len(cfg.AdminToken) < 16 || len(cfg.ReadToken) < 16 {
		return nil, errors.New("controlplane: admin and read tokens must be at least 16 characters")
	}
	if cfg.AdminToken == cfg.ReadToken {
		return nil, errors.New("controlplane: admin and read tokens must differ")
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	return &API{
		store:      cfg.Store,
		bc:         cfg.Broadcaster,
		log:        cfg.Logger,
		adminToken: cfg.AdminToken,
		readToken:  cfg.ReadToken,
	}, nil
}

// Handler returns the routes.
//
//	GET  /v1/policy                 the active policy
//	GET  /v1/policy/watch?after=N   wait for a policy newer than N
//	GET  /v1/policy/history         recent versions
//	GET  /v1/policy/versions/{v}    one past version
//	PUT  /v1/policy                 publish a new version (admin)
func (a *API) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /v1/policy", a.reader(a.getPolicy))
	mux.Handle("GET /v1/policy/watch", a.reader(a.watchPolicy))
	mux.Handle("GET /v1/policy/history", a.reader(a.history))
	mux.Handle("GET /v1/policy/versions/{version}", a.reader(a.getVersion))
	mux.Handle("PUT /v1/policy", a.admin(a.putPolicy))
	return mux
}

// Refresh reloads the latest policy from the store and wakes any watchers.
// It runs on start up and whenever Postgres says a policy was published.
func (a *API) Refresh(ctx context.Context) error {
	p, err := a.store.Latest(ctx)
	if err != nil {
		return err
	}
	if a.bc.Offer(p) {
		a.log.Info("policy loaded", "version", p.Version)
	}
	return nil
}

func (a *API) getPolicy(w http.ResponseWriter, _ *http.Request) {
	writePolicy(w, http.StatusOK, a.bc.Latest())
}

// watchPolicy is a long poll. It answers as soon as a newer policy exists,
// or with 204 No Content when the wait runs out. Long polling works through
// every load balancer and needs nothing special on the proxy side.
func (a *API) watchPolicy(w http.ResponseWriter, r *http.Request) {
	after, err := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	if err != nil || after < 0 {
		writeError(w, http.StatusBadRequest, "after must be a non-negative version number")
		return
	}
	wait := defaultWatchWait
	if raw := r.URL.Query().Get("timeout"); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d <= 0 || d > maxWatchTimeout {
			writeError(w, http.StatusBadRequest, "timeout must be a duration up to 60s")
			return
		}
		wait = d
	}

	ctx, cancel := context.WithTimeout(r.Context(), wait)
	defer cancel()
	if p := a.bc.WaitNewer(ctx, after); p != nil {
		writePolicy(w, http.StatusOK, p)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) history(w http.ResponseWriter, r *http.Request) {
	limit := 20
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > maxHistory {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("limit must be between 1 and %d", maxHistory))
			return
		}
		limit = n
	}
	revs, err := a.store.History(r.Context(), limit)
	if err != nil {
		a.internalError(w, "history", err)
		return
	}
	if revs == nil {
		revs = []Revision{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"revisions": revs})
}

func (a *API) getVersion(w http.ResponseWriter, r *http.Request) {
	v, err := strconv.ParseInt(r.PathValue("version"), 10, 64)
	if err != nil || v < 1 {
		writeError(w, http.StatusBadRequest, "version must be a positive number")
		return
	}
	p, err := a.store.Get(r.Context(), v)
	if errors.Is(err, ErrNotFound) {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	if err != nil {
		a.internalError(w, "get version", err)
		return
	}
	writePolicy(w, http.StatusOK, p)
}

// putPolicy publishes a new version. Callers should send If-Match with the
// version they edited, so two people editing at once cannot overwrite each
// other by accident. Without If-Match the change is applied regardless.
func (a *API) putPolicy(w http.ResponseWriter, r *http.Request) {
	base := AnyVersion
	if raw := r.Header.Get("If-Match"); raw != "" {
		v, err := strconv.ParseInt(strings.Trim(raw, `"`), 10, 64)
		if err != nil || v < 0 {
			writeError(w, http.StatusBadRequest, "If-Match must be a policy version")
			return
		}
		base = v
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxPolicyBytes))
	if err != nil {
		writeError(w, http.StatusRequestEntityTooLarge, "policy is too large")
		return
	}
	p, err := policy.Parse(body)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}

	author := strings.TrimSpace(r.Header.Get("X-Author"))
	if author == "" {
		author = "admin"
	}
	if len(author) > 128 {
		author = author[:128]
	}

	saved, err := a.store.Publish(r.Context(), p, base, author)
	if errors.Is(err, ErrVersionConflict) {
		writeError(w, http.StatusPreconditionFailed, err.Error())
		return
	}
	if err != nil {
		a.internalError(w, "publish", err)
		return
	}
	a.log.Info("policy published", "version", saved.Version, "author", author, "rules", len(saved.Rules))

	// Our own Postgres listener will also hear about this, but offering it
	// now means watchers on this replica do not have to wait for it.
	a.bc.Offer(saved)
	writePolicy(w, http.StatusCreated, saved)
}

func (a *API) reader(next http.HandlerFunc) http.Handler {
	return a.auth(next, a.readToken, a.adminToken)
}

func (a *API) admin(next http.HandlerFunc) http.Handler {
	return a.auth(next, a.adminToken)
}

func (a *API) auth(next http.HandlerFunc, allowed ...string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || !tokenMatches(token, allowed) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="tarpit-control"`)
			writeError(w, http.StatusUnauthorized, "missing or invalid token")
			return
		}
		next(w, r)
	})
}

// tokenMatches compares in constant time so the check does not leak how
// many characters of a guess were right.
func tokenMatches(got string, allowed []string) bool {
	match := 0
	for _, want := range allowed {
		match |= subtle.ConstantTimeCompare([]byte(got), []byte(want))
	}
	return match == 1
}

func (a *API) internalError(w http.ResponseWriter, op string, err error) {
	a.log.Error("request failed", "op", op, "err", err)
	writeError(w, http.StatusInternalServerError, "internal error")
}

func writePolicy(w http.ResponseWriter, status int, p *policy.Policy) {
	w.Header().Set("ETag", strconv.Quote(strconv.FormatInt(p.Version, 10)))
	writeJSON(w, status, p)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
