package controlplane

import (
	"context"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/alerts"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/analytics"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/deception"
)

// Limits for the HTTP API.
const (
	maxBodyBytes     = 1 << 20
	maxWatchTimeout  = 60 * time.Second
	defaultWatchWait = 30 * time.Second
	maxListLimit     = 500
)

// openAPI describes every route below. A test keeps the two in step.
//
//go:embed openapi.yaml
var openAPI []byte

// SessionCookie holds the dashboard session token.
const SessionCookie = "tarpit_session"

// csrfHeader must carry the session's CSRF token on any request that
// changes something. Browsers never add it on their own, so a page on
// another site cannot make a signed in user's browser change things.
const csrfHeader = "X-CSRF-Token"

// APIConfig holds the settings for NewAPI.
type APIConfig struct {
	DB          *DB
	Broadcaster *Broadcaster
	Logger      *slog.Logger

	// AdminToken acts as a superadmin. It is meant for automation that
	// sets up the system, such as Terraform or a deploy script.
	AdminToken string

	// ReadToken may only read the configuration bundle. Proxies use it.
	ReadToken string

	// Canaries looks up who received a canary. Optional.
	Canaries deception.Registry

	// Analytics answers traffic questions. Optional.
	Analytics analytics.Source

	// AlertSender sends test deliveries to webhooks. Optional; without it
	// webhooks can still be managed but not tested.
	AlertSender *alerts.Sender

	// WebhookRules says which webhook URLs are accepted.
	WebhookRules WebhookRules

	// OIDC enables single sign-on. Optional.
	OIDC *OIDC

	// SessionTTL is how long a dashboard login lasts. Default 12 hours.
	SessionTTL time.Duration

	// SecureCookies marks cookies as HTTPS only. Turn off only for local
	// development over plain HTTP.
	SecureCookies bool

	// ClientIP finds the caller's address, for login rate limits. The
	// default uses the connection's address.
	ClientIP func(*http.Request) string

	// Dashboard serves the web app on every path the API does not use.
	// Optional.
	Dashboard http.Handler

	// Registry receives the API's request metrics. Optional.
	Registry prometheus.Registerer
}

// API serves the control plane HTTP endpoints.
type API struct {
	cfg     APIConfig
	db      *DB
	log     *slog.Logger
	logins  *loginLimiter
	pings   *windowLimiter
	queries *windowLimiter
	metrics *httpMetrics
}

// NewAPI checks the config and builds the API.
func NewAPI(cfg APIConfig) (*API, error) {
	if cfg.DB == nil || cfg.Broadcaster == nil {
		return nil, errors.New("controlplane: db and broadcaster are required")
	}
	if len(cfg.AdminToken) < 32 || len(cfg.ReadToken) < 32 {
		return nil, errors.New("controlplane: admin and read tokens must be at least 32 characters")
	}
	if cfg.AdminToken == cfg.ReadToken {
		return nil, errors.New("controlplane: admin and read tokens must differ")
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	if cfg.SessionTTL <= 0 {
		cfg.SessionTTL = 12 * time.Hour
	}
	if cfg.ClientIP == nil {
		cfg.ClientIP = func(r *http.Request) string {
			host, _, err := net.SplitHostPort(r.RemoteAddr)
			if err != nil {
				return r.RemoteAddr
			}
			return host
		}
	}
	return &API{cfg: cfg, db: cfg.DB, log: cfg.Logger, logins: &loginLimiter{db: cfg.DB, limit: 10, window: 15 * time.Minute},
		pings: newWindowLimiter(pingsPerMinute, time.Minute), queries: newWindowLimiter(analyticsPerMinute, time.Minute),
		metrics: newHTTPMetrics(cfg.Registry)}, nil
}

// Refresh reloads the bundle from Postgres and wakes any watching proxies.
// It runs on start up and whenever Postgres says something changed.
func (a *API) Refresh(ctx context.Context) error {
	b, err := a.db.Bundle(ctx)
	if err != nil {
		return err
	}
	if a.cfg.Broadcaster.Offer(b) {
		a.log.Info("configuration loaded", "version", b.Version, "tenants", len(b.Tenants))
	}
	return nil
}

// Handler returns every route. Routes are grouped by who may call them;
// see the handler files for what each one does.
func (a *API) Handler() http.Handler {
	mux := http.NewServeMux()

	// Proxies.
	mux.Handle("GET /v1/bundle", a.authed(a.getBundle))
	mux.Handle("GET /v1/bundle/watch", a.authed(a.watchBundle))

	// The API's own description, open to anyone.
	mux.HandleFunc("GET /v1/openapi.yaml", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/yaml")
		_, _ = w.Write(openAPI)
	})

	// Signing in and out.
	mux.HandleFunc("GET /v1/auth/config", a.authConfig)
	mux.HandleFunc("POST /v1/auth/login", a.login)
	mux.Handle("POST /v1/auth/logout", a.authed(a.logout))
	mux.Handle("GET /v1/auth/me", a.authed(a.me))
	mux.Handle("POST /v1/auth/password", a.authed(a.changePassword))
	mux.HandleFunc("GET /v1/auth/oidc/login", a.oidcLogin)
	mux.HandleFunc("GET /v1/auth/oidc/callback", a.oidcCallback)

	// People, for superadmins.
	mux.Handle("GET /v1/users", a.authed(a.listUsers))
	mux.Handle("PATCH /v1/users/{user}", a.authed(a.patchUser))

	// Tenants and everything inside them.
	mux.Handle("GET /v1/tenants", a.authed(a.listTenants))
	mux.Handle("POST /v1/tenants", a.authed(a.createTenant))
	mux.Handle("GET /v1/tenants/{tenant}", a.tenant(RoleViewer, a.getTenant))
	mux.Handle("PATCH /v1/tenants/{tenant}", a.tenant(RoleAdmin, a.patchTenant))

	mux.Handle("GET /v1/tenants/{tenant}/policy", a.tenant(RoleViewer, a.getPolicy))
	mux.Handle("PUT /v1/tenants/{tenant}/policy", a.tenant(RoleAdmin, a.putPolicy))
	mux.Handle("POST /v1/tenants/{tenant}/policy/validate", a.tenant(RoleViewer, a.validatePolicy))
	mux.Handle("POST /v1/tenants/{tenant}/policy/test", a.tenant(RoleViewer, a.testPolicy))
	mux.Handle("GET /v1/tenants/{tenant}/policy/history", a.tenant(RoleViewer, a.policyHistory))
	mux.Handle("GET /v1/tenants/{tenant}/policy/versions/{version}", a.tenant(RoleViewer, a.policyVersion))
	mux.Handle("POST /v1/tenants/{tenant}/policy/rollback", a.tenant(RoleAdmin, a.rollbackPolicy))

	mux.Handle("GET /v1/tenants/{tenant}/members", a.tenant(RoleAdmin, a.listMembers))
	mux.Handle("PUT /v1/tenants/{tenant}/members", a.tenant(RoleOwner, a.setMember))
	mux.Handle("DELETE /v1/tenants/{tenant}/members/{user}", a.tenant(RoleOwner, a.removeMember))

	mux.Handle("GET /v1/tenants/{tenant}/keys", a.tenant(RoleAdmin, a.listKeys))
	mux.Handle("POST /v1/tenants/{tenant}/keys", a.tenant(RoleAdmin, a.createKey))
	mux.Handle("DELETE /v1/tenants/{tenant}/keys/{key}", a.tenant(RoleAdmin, a.revokeKey))

	mux.Handle("GET /v1/tenants/{tenant}/webhooks", a.tenant(RoleAdmin, a.listWebhooks))
	mux.Handle("POST /v1/tenants/{tenant}/webhooks", a.tenant(RoleAdmin, a.createWebhook))
	mux.Handle("PATCH /v1/tenants/{tenant}/webhooks/{webhook}", a.tenant(RoleAdmin, a.patchWebhook))
	mux.Handle("DELETE /v1/tenants/{tenant}/webhooks/{webhook}", a.tenant(RoleAdmin, a.deleteWebhook))
	mux.Handle("POST /v1/tenants/{tenant}/webhooks/{webhook}/rotate", a.tenant(RoleAdmin, a.rotateWebhook))
	mux.Handle("POST /v1/tenants/{tenant}/webhooks/{webhook}/test", a.tenant(RoleAdmin, a.pingWebhook))
	mux.Handle("GET /v1/tenants/{tenant}/webhooks/{webhook}/deliveries", a.tenant(RoleAdmin, a.webhookDeliveries))

	mux.Handle("GET /v1/tenants/{tenant}/audit", a.tenant(RoleAnalyst, a.auditLog))
	mux.Handle("GET /v1/tenants/{tenant}/audit/export", a.tenant(RoleAdmin, a.exportAudit))
	mux.Handle("GET /v1/tenants/{tenant}/canaries/{token}", a.tenant(RoleAnalyst, a.lookupCanary))

	mux.Handle("GET /v1/tenants/{tenant}/analytics/overview", a.tenant(RoleViewer, a.metered(a.analyticsOverview)))
	mux.Handle("GET /v1/tenants/{tenant}/analytics/clients", a.tenant(RoleViewer, a.metered(a.analyticsClients)))
	mux.Handle("GET /v1/tenants/{tenant}/analytics/clients/{client}", a.tenant(RoleViewer, a.metered(a.analyticsClient)))
	mux.Handle("GET /v1/tenants/{tenant}/analytics/chains", a.tenant(RoleViewer, a.metered(a.analyticsChains)))
	mux.Handle("GET /v1/tenants/{tenant}/analytics/cohorts", a.tenant(RoleViewer, a.metered(a.analyticsCohorts)))
	mux.Handle("GET /v1/tenants/{tenant}/analytics/canaries", a.tenant(RoleViewer, a.metered(a.analyticsCanaries)))

	mux.Handle("/v1/", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusNotFound, "no such endpoint")
	}))
	if a.cfg.Dashboard != nil {
		mux.Handle("/", a.cfg.Dashboard)
	}
	return a.metrics.wrap(securityHeaders(mux))
}

// securityHeaders adds headers that make the API and dashboard harder to
// misuse from other sites.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		// base-uri and form-action do not fall back to default-src, so they
		// are named on their own.
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		if strings.HasPrefix(r.URL.Path, "/v1/") {
			h.Set("Cache-Control", "no-store")
		}
		next.ServeHTTP(w, r)
	})
}

// principal is whoever is making a request.
type principal struct {
	// actor names them in the audit log.
	actor string

	superadmin bool
	proxy      bool // the read token: may only read the bundle

	user    *User
	session *Session
	roles   map[string]Role // a user's memberships

	key *APIKey // set for API key callers
}

// role returns what p may do in a tenant.
func (p *principal) role(tenantID string) Role {
	switch {
	case p.superadmin:
		return RoleOwner
	case p.key != nil:
		if p.key.TenantID == tenantID {
			return p.key.Role
		}
		return RoleNone
	default:
		return p.roles[tenantID]
	}
}

// authenticate works out who is calling. It returns nil when the request
// carries no valid credentials.
func (a *API) authenticate(r *http.Request) (*principal, error) {
	if auth := r.Header.Get("Authorization"); auth != "" {
		token, ok := strings.CutPrefix(auth, "Bearer ")
		if !ok {
			return nil, nil
		}
		switch {
		case subtle.ConstantTimeCompare([]byte(token), []byte(a.cfg.AdminToken)) == 1:
			return &principal{actor: "admin-token", superadmin: true}, nil
		case subtle.ConstantTimeCompare([]byte(token), []byte(a.cfg.ReadToken)) == 1:
			return &principal{actor: "proxy", proxy: true}, nil
		case strings.HasPrefix(token, APIKeyPrefix):
			k, err := a.db.AuthenticateAPIKey(r.Context(), token)
			if errors.Is(err, ErrNotFound) || errors.Is(err, errBadToken) {
				return nil, nil
			}
			if err != nil {
				return nil, err
			}
			return &principal{actor: "key:" + k.Prefix, key: &k}, nil
		}
		return nil, nil
	}

	c, err := r.Cookie(SessionCookie)
	if err != nil {
		return nil, nil
	}
	s, err := a.db.SessionByToken(r.Context(), c.Value)
	if errors.Is(err, ErrNotFound) || errors.Is(err, errBadToken) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if s.User.Disabled {
		return nil, nil
	}
	roles, err := a.db.Memberships(r.Context(), s.User.ID)
	if err != nil {
		return nil, err
	}
	return &principal{actor: s.User.Email, superadmin: s.User.Superadmin, user: &s.User, session: &s, roles: roles}, nil
}

// authed lets through any valid caller. Cookie sessions must also send
// the CSRF header on anything that is not a read.
func (a *API) authed(h func(http.ResponseWriter, *http.Request, *principal)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, err := a.authenticate(r)
		if err != nil {
			a.internalError(w, "authenticate", err)
			return
		}
		if p == nil {
			writeError(w, http.StatusUnauthorized, "sign in or send a valid bearer token")
			return
		}
		if p.session != nil && !safeMethod(r.Method) &&
			subtle.ConstantTimeCompare([]byte(r.Header.Get(csrfHeader)), []byte(p.session.CSRFToken)) != 1 {
			writeError(w, http.StatusForbidden, "missing or wrong "+csrfHeader+" header")
			return
		}
		// The read token is only for proxies fetching the bundle.
		if p.proxy && !strings.HasPrefix(r.URL.Path, "/v1/bundle") {
			writeError(w, http.StatusForbidden, "the read token can only fetch the configuration bundle")
			return
		}
		h(w, r, p)
	})
}

// analyticsPerMinute caps analytics calls per caller on each replica.
// Each one is a ClickHouse query, so a runaway script should not be able
// to load the cluster. The busiest dashboard page makes about 12 a minute.
const analyticsPerMinute = 240

// metered applies the analytics limit, counted per caller.
func (a *API) metered(h func(http.ResponseWriter, *http.Request, *principal, string)) func(http.ResponseWriter, *http.Request, *principal, string) {
	return func(w http.ResponseWriter, r *http.Request, p *principal, id string) {
		if wait := a.queries.take("actor:" + p.actor); wait > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
			writeError(w, http.StatusTooManyRequests, "too many analytics requests, slow down")
			return
		}
		h(w, r, p, id)
	}
}

// tenant lets through callers with at least min in the tenant named in
// the path. Callers with no access at all get 404, so they cannot probe
// which tenants exist.
func (a *API) tenant(min Role, h func(http.ResponseWriter, *http.Request, *principal, string)) http.Handler {
	return a.authed(func(w http.ResponseWriter, r *http.Request, p *principal) {
		id := r.PathValue("tenant")
		role := p.role(id)
		if role == RoleNone {
			writeError(w, http.StatusNotFound, "tenant not found")
			return
		}
		if !role.AtLeast(min) {
			writeError(w, http.StatusForbidden, fmt.Sprintf("this needs the %s role or higher", min))
			return
		}
		h(w, r, p, id)
	})
}

func safeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

// readJSON decodes a small JSON body and rejects unknown fields, so typos
// in requests fail loudly instead of being ignored.
func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		if tooLarge(w, err) {
			return false
		}
		writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
		return false
	}
	if dec.More() {
		writeError(w, http.StatusBadRequest, "unexpected data after the JSON body")
		return false
	}
	return true
}

func readBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err != nil {
		if !tooLarge(w, err) {
			writeError(w, http.StatusBadRequest, "could not read the request body")
		}
		return nil, false
	}
	return body, true
}

// tooLarge answers 413 when err came from the body size limit.
func tooLarge(w http.ResponseWriter, err error) bool {
	var big *http.MaxBytesError
	if !errors.As(err, &big) {
		return false
	}
	writeError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("body must be under %d bytes", maxBodyBytes))
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func (a *API) internalError(w http.ResponseWriter, op string, err error) {
	a.log.Error("request failed", "op", op, "err", err)
	writeError(w, http.StatusInternalServerError, "internal error")
}

// storeError maps the store's known errors to HTTP answers.
func (a *API) storeError(w http.ResponseWriter, op string, err error) {
	var taken *HostTakenError
	var bad *InvalidError
	switch {
	case errors.As(err, &bad):
		writeError(w, http.StatusUnprocessableEntity, bad.Error())
	case errors.Is(err, ErrNotFound):
		writeError(w, http.StatusNotFound, "not found")
	case errors.Is(err, ErrExists):
		writeError(w, http.StatusConflict, "already exists")
	case errors.Is(err, ErrVersionConflict):
		writeError(w, http.StatusPreconditionFailed, err.Error())
	case errors.Is(err, ErrLastOwner):
		writeError(w, http.StatusConflict, err.Error())
	case errors.As(err, &taken):
		writeError(w, http.StatusConflict, err.Error())
	default:
		a.internalError(w, op, err)
	}
}

// queryLimit reads the optional ?limit parameter.
func queryLimit(w http.ResponseWriter, r *http.Request, def int) (int, bool) {
	raw := r.URL.Query().Get("limit")
	if raw == "" {
		return def, true
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > maxListLimit {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("limit must be a number from 1 to %d", maxListLimit))
		return 0, false
	}
	return n, true
}

// setCookie sets an HTTP only cookie. A negative maxAge deletes it.
func (a *API) setCookie(w http.ResponseWriter, name, value, path string, maxAge time.Duration) {
	c := &http.Cookie{ //nolint:gosec // Secure is only turned off by TARPIT_INSECURE_COOKIES
		Name:     name,
		Value:    value,
		Path:     path,
		MaxAge:   int(maxAge.Seconds()),
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	}
	if maxAge < 0 {
		c.MaxAge = -1
	}
	// Only turned off for local development over plain HTTP.
	if !a.cfg.SecureCookies {
		c.Secure = false
	}
	http.SetCookie(w, c)
}

// queryDuration reads an optional duration query parameter.
func queryDuration(w http.ResponseWriter, r *http.Request, name string, def, hi time.Duration) (time.Duration, bool) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return def, true
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 || d > hi {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("%s must be a duration up to %s", name, hi))
		return 0, false
	}
	return d, true
}
