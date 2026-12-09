package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/analytics"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/deception"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/policy"
)

// getBundle returns the whole configuration. Only proxies and superadmins
// may see it, because it holds every tenant. Proxies get the cached copy.
// People get it straight from Postgres, so they see their own change at
// once even when another replica took the write and this one has not
// heard about it yet.
func (a *API) getBundle(w http.ResponseWriter, r *http.Request, p *principal) {
	switch {
	case p.proxy:
		a.writeBundle(w, r, a.cfg.Broadcaster.Latest())
	case p.superadmin:
		b, err := a.db.Bundle(r.Context())
		if err != nil {
			a.internalError(w, "read bundle", err)
			return
		}
		writeJSON(w, http.StatusOK, b)
	default:
		writeError(w, http.StatusForbidden, "only proxies and superadmins can read the bundle")
	}
}

// watchBundle is a long poll. It answers as soon as a bundle newer than
// ?after exists, or with 204 No Content when the wait runs out. Long
// polling works through every load balancer and needs nothing special on
// the proxy side.
func (a *API) watchBundle(w http.ResponseWriter, r *http.Request, p *principal) {
	if !p.proxy && !p.superadmin {
		writeError(w, http.StatusForbidden, "only proxies and superadmins can read the bundle")
		return
	}
	after, err := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	if err != nil || after < 0 {
		writeError(w, http.StatusBadRequest, "after must be a non-negative version number")
		return
	}
	wait, ok := queryDuration(w, r, "timeout", defaultWatchWait, maxWatchTimeout)
	if !ok {
		return
	}
	if latest := a.cfg.Broadcaster.Latest().Bundle.Version; after > latest {
		a.catchUp(r.Context(), after, latest)
	}
	ctx, cancel := context.WithTimeout(r.Context(), wait)
	defer cancel()
	if b := a.cfg.Broadcaster.WaitNewer(ctx, after); b != nil {
		a.writeBundle(w, r, b)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// maxVersionGap bounds how far one proxy can push the version up. Read
// tokens belong to proxies, but a leaked one must not be able to run the
// counter to its end.
const maxVersionGap = 1_000_000

// catchUp handles a proxy that runs a newer version than this replica has.
// Usually the replica has just not heard of a change yet and nothing needs
// doing. If Postgres itself is behind, because it was restored from a
// backup or a proxy started from a policy file with a higher version, the
// version is raised past the proxy's so the fleet takes this
// configuration.
func (a *API) catchUp(ctx context.Context, seen, latest int64) {
	if seen-latest > maxVersionGap {
		a.log.Warn("proxy reports a configuration version far ahead of this control plane", "proxy_version", seen, "version", latest)
		return
	}
	raised, err := a.db.CatchUpVersion(ctx, seen)
	if err != nil {
		a.log.Warn("could not check the configuration version", "err", err)
		return
	}
	if !raised {
		return
	}
	a.log.Warn("configuration version was behind a proxy and was raised past it", "proxy_version", seen, "was", latest,
		"hint", "Postgres restored from a backup, or a proxy started from a policy file with a higher version")
	if err := a.Refresh(ctx); err != nil {
		a.log.Warn("reload after raising the configuration version", "err", err)
	}
}

// writeBundle sends a published bundle, gzipped when the caller takes it.
// Bundle JSON is repetitive, so gzip cuts it to a small fraction, which
// matters when every proxy fetches it at once.
func (a *API) writeBundle(w http.ResponseWriter, r *http.Request, p *Published) {
	raw, gz, err := p.Encoded()
	if err != nil {
		a.internalError(w, "encode bundle", err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Add("Vary", "Accept-Encoding")
	body := raw
	if acceptsGzip(r.Header.Get("Accept-Encoding")) {
		h.Set("Content-Encoding", "gzip")
		body = gz
	}
	h.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

// acceptsGzip reports whether an Accept-Encoding value allows gzip.
func acceptsGzip(accept string) bool {
	for part := range strings.SplitSeq(accept, ",") {
		name, params, _ := strings.Cut(part, ";")
		if !strings.EqualFold(strings.TrimSpace(name), "gzip") {
			continue
		}
		q := strings.ReplaceAll(strings.ToLower(params), " ", "")
		return q != "q=0" && q != "q=0.0" && q != "q=0.00" && q != "q=0.000"
	}
	return false
}

func (a *API) listTenants(w http.ResponseWriter, r *http.Request, p *principal) {
	var ids []string
	switch {
	case p.superadmin:
		ids = nil // all of them
	case p.key != nil:
		ids = []string{p.key.TenantID}
	default:
		ids = make([]string, 0, len(p.roles))
		for id := range p.roles {
			ids = append(ids, id)
		}
	}
	ts, err := a.db.ListTenants(r.Context(), ids)
	if err != nil {
		a.internalError(w, "list tenants", err)
		return
	}
	type withRole struct {
		TenantInfo
		Role Role `json:"role"`
	}
	out := make([]withRole, len(ts))
	for i, t := range ts {
		out[i] = withRole{t, p.role(t.ID)}
	}
	writeJSON(w, http.StatusOK, out)
}

// createTenant is for superadmins. The new tenant starts with an empty
// policy, so it forwards everything until someone writes rules.
func (a *API) createTenant(w http.ResponseWriter, r *http.Request, p *principal) {
	if !p.superadmin {
		writeError(w, http.StatusForbidden, "only superadmins can create tenants")
		return
	}
	var in struct {
		TenantInput
		OwnerEmail string `json:"owner_email"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	in.Hosts = normalizeHosts(in.Hosts)
	if in.OwnerEmail != "" {
		// Check the email first, so a typo does not leave an ownerless tenant.
		if _, err := NormalizeEmail(in.OwnerEmail); err != nil {
			writeError(w, http.StatusUnprocessableEntity, "owner_email: "+err.Error())
			return
		}
	}
	ownerID := ""
	if p.user != nil {
		ownerID = p.user.ID
	}
	t, err := a.db.CreateTenant(r.Context(), in.TenantInput, ownerID, p.actor)
	if err != nil {
		a.storeError(w, "create tenant", err)
		return
	}
	if in.OwnerEmail != "" {
		if _, err := a.db.SetMember(r.Context(), t.ID, in.OwnerEmail, "", RoleOwner, "", p.actor); err != nil {
			a.storeError(w, "add owner", err)
			return
		}
	}
	writeJSON(w, http.StatusCreated, t)
}

func (a *API) getTenant(w http.ResponseWriter, r *http.Request, _ *principal, id string) {
	t, err := a.db.GetTenant(r.Context(), id)
	if err != nil {
		a.storeError(w, "get tenant", err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

// patchTenant changes only the fields that are sent.
func (a *API) patchTenant(w http.ResponseWriter, r *http.Request, p *principal, id string) {
	var in struct {
		Name     *string   `json:"name"`
		Hosts    *[]string `json:"hosts"`
		Upstream *string   `json:"upstream"`
		Disabled *bool     `json:"disabled"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	cur, err := a.db.GetTenant(r.Context(), id)
	if err != nil {
		a.storeError(w, "patch tenant", err)
		return
	}
	next := TenantInput{ID: id, Name: cur.Name, Hosts: cur.Hosts, Upstream: cur.Upstream, Disabled: cur.Disabled}
	if in.Name != nil {
		next.Name = *in.Name
	}
	if in.Hosts != nil {
		next.Hosts = normalizeHosts(*in.Hosts)
	}
	if in.Upstream != nil {
		next.Upstream = *in.Upstream
	}
	if in.Disabled != nil {
		next.Disabled = *in.Disabled
	}
	// Hosts and upstream decide where the proxies send traffic. A tenant
	// admin who could point the upstream at an internal address, such as
	// a cloud metadata service, would turn the proxy into a way into the
	// private network, and one who could claim any host, or the * catch
	// all, could take traffic meant for others. So only superadmins may
	// change them. Sending the current values back is fine.
	if !p.superadmin && (!slices.Equal(next.Hosts, cur.Hosts) || next.Upstream != cur.Upstream) {
		writeError(w, http.StatusForbidden, "only superadmins can change a tenant's hosts or upstream")
		return
	}
	t, err := a.db.UpdateTenant(r.Context(), next, p.actor)
	if err != nil {
		a.storeError(w, "patch tenant", err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

func normalizeHosts(hosts []string) []string {
	out := make([]string, 0, len(hosts))
	for _, h := range hosts {
		out = append(out, strings.TrimSuffix(strings.ToLower(strings.TrimSpace(h)), "."))
	}
	return out
}

func etag(version int64) string { return `"` + strconv.FormatInt(version, 10) + `"` }

func writePolicy(w http.ResponseWriter, p *policy.Policy) {
	w.Header().Set("ETag", etag(p.Version))
	writeJSON(w, http.StatusOK, p)
}

func (a *API) getPolicy(w http.ResponseWriter, r *http.Request, _ *principal, id string) {
	p, err := a.db.Policy(r.Context(), id)
	if err != nil {
		a.storeError(w, "get policy", err)
		return
	}
	writePolicy(w, p)
}

// putPolicy publishes a new policy version. Send If-Match with the ETag of
// the version you edited; if someone published in between, the request
// fails with 412 instead of silently undoing their change.
func (a *API) putPolicy(w http.ResponseWriter, r *http.Request, pr *principal, id string) {
	base := int64(-1)
	if m := r.Header.Get("If-Match"); m != "" {
		v, err := strconv.ParseInt(strings.Trim(m, `"`), 10, 64)
		if err != nil || v < 0 {
			writeError(w, http.StatusBadRequest, "If-Match must be a policy ETag")
			return
		}
		base = v
	}
	body, ok := readBody(w, r)
	if !ok {
		return
	}
	p, err := policy.Parse(body)
	if err != nil {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	saved, err := a.db.PublishPolicy(r.Context(), id, p, base, pr.actor)
	if err != nil {
		a.storeError(w, "publish policy", err)
		return
	}
	a.log.Info("policy published", "tenant", id, "version", saved.Version, "actor", pr.actor)
	writePolicy(w, saved)
}

// validatePolicy checks a policy without saving it, so editors can show
// problems as the user types.
func (a *API) validatePolicy(w http.ResponseWriter, r *http.Request, _ *principal, _ string) {
	body, ok := readBody(w, r)
	if !ok {
		return
	}
	if _, err := policy.Parse(body); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"valid": false, "errors": strings.Split(err.Error(), "\n")})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"valid": true, "errors": []string{}})
}

func (a *API) policyHistory(w http.ResponseWriter, r *http.Request, _ *principal, id string) {
	limit, ok := queryLimit(w, r, 50)
	if !ok {
		return
	}
	revs, err := a.db.PolicyHistory(r.Context(), id, limit)
	if err != nil {
		a.internalError(w, "policy history", err)
		return
	}
	if revs == nil {
		revs = []Revision{}
	}
	writeJSON(w, http.StatusOK, revs)
}

func (a *API) policyVersion(w http.ResponseWriter, r *http.Request, _ *principal, id string) {
	v, err := strconv.ParseInt(r.PathValue("version"), 10, 64)
	if err != nil || v < 1 {
		writeError(w, http.StatusBadRequest, "version must be a positive number")
		return
	}
	p, err := a.db.PolicyVersion(r.Context(), id, v)
	if err != nil {
		a.storeError(w, "policy version", err)
		return
	}
	writePolicy(w, p)
}

// rollbackPolicy publishes an old version again as the newest one.
// History only moves forward, so the rollback itself is on record too.
func (a *API) rollbackPolicy(w http.ResponseWriter, r *http.Request, pr *principal, id string) {
	var in struct {
		Version int64 `json:"version"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	old, err := a.db.PolicyVersion(r.Context(), id, in.Version)
	if err != nil {
		a.storeError(w, "rollback", err)
		return
	}
	saved, err := a.db.PublishPolicy(r.Context(), id, old, -1, pr.actor)
	if err != nil {
		a.storeError(w, "rollback", err)
		return
	}
	a.log.Info("policy rolled back", "tenant", id, "to", in.Version, "as", saved.Version, "actor", pr.actor)
	writePolicy(w, saved)
}

func (a *API) listMembers(w http.ResponseWriter, r *http.Request, _ *principal, id string) {
	ms, err := a.db.Members(r.Context(), id)
	if err != nil {
		a.internalError(w, "members", err)
		return
	}
	if ms == nil {
		ms = []Member{}
	}
	writeJSON(w, http.StatusOK, ms)
}

func (a *API) setMember(w http.ResponseWriter, r *http.Request, p *principal, id string) {
	var in struct {
		Email    string `json:"email"`
		Name     string `json:"name"`
		Role     Role   `json:"role"`
		Password string `json:"password"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	// Whoever sets a first password knows it. A tenant owner who did that
	// for someone new would keep a way into that account, and into every
	// tenant the person is added to later. So only superadmins may.
	if in.Password != "" && !p.superadmin {
		writeError(w, http.StatusForbidden, "only superadmins can set a password; new people sign in with SSO or get one from a superadmin")
		return
	}
	m, err := a.db.SetMember(r.Context(), id, in.Email, in.Name, in.Role, in.Password, p.actor)
	if err != nil {
		a.storeError(w, "set member", err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func (a *API) removeMember(w http.ResponseWriter, r *http.Request, p *principal, id string) {
	if err := a.db.RemoveMember(r.Context(), id, r.PathValue("user"), p.actor); err != nil {
		a.storeError(w, "remove member", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) listKeys(w http.ResponseWriter, r *http.Request, _ *principal, id string) {
	ks, err := a.db.APIKeys(r.Context(), id)
	if err != nil {
		a.internalError(w, "keys", err)
		return
	}
	if ks == nil {
		ks = []APIKey{}
	}
	writeJSON(w, http.StatusOK, ks)
}

// createKey returns the secret once. A key can never have more power than
// the person who made it.
func (a *API) createKey(w http.ResponseWriter, r *http.Request, p *principal, id string) {
	var in struct {
		Name      string `json:"name"`
		Role      Role   `json:"role"`
		ExpiresIn string `json:"expires_in"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if !p.role(id).AtLeast(in.Role) {
		writeError(w, http.StatusForbidden, "a key cannot have a stronger role than yours")
		return
	}
	var ttl time.Duration
	if in.ExpiresIn != "" {
		d, err := time.ParseDuration(in.ExpiresIn)
		if err != nil || d < time.Minute {
			writeError(w, http.StatusBadRequest, "expires_in must be a duration of at least 1m, such as 720h")
			return
		}
		ttl = d
	}
	secret, k, err := a.db.CreateAPIKey(r.Context(), id, in.Name, in.Role, ttl, p.actor)
	if err != nil {
		a.storeError(w, "create key", err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"key": k, "secret": secret})
}

func (a *API) revokeKey(w http.ResponseWriter, r *http.Request, p *principal, id string) {
	if err := a.db.RevokeAPIKey(r.Context(), id, r.PathValue("key"), p.actor); err != nil {
		a.storeError(w, "revoke key", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) auditLog(w http.ResponseWriter, r *http.Request, _ *principal, id string) {
	limit, ok := queryLimit(w, r, 100)
	if !ok {
		return
	}
	var before int64
	if raw := r.URL.Query().Get("before"); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 1 {
			writeError(w, http.StatusBadRequest, "before must be an entry id")
			return
		}
		before = v
	}
	es, err := a.db.AuditLog(r.Context(), id, before, limit)
	if err != nil {
		a.internalError(w, "audit log", err)
		return
	}
	if es == nil {
		es = []AuditEntry{}
	}
	writeJSON(w, http.StatusOK, es)
}

const (
	// exportBatch is how many audit entries are written between extensions
	// of the write deadline, and exportStall how long a batch may take.
	exportBatch = 500
	exportStall = time.Minute
)

// exportAudit streams a tenant's audit log as JSON Lines, oldest first,
// for archiving before entries age out. ?since= limits it to entries at
// or after an RFC 3339 time. The export is itself recorded first.
func (a *API) exportAudit(w http.ResponseWriter, r *http.Request, p *principal, id string) {
	var since time.Time
	if raw := r.URL.Query().Get("since"); raw != "" {
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "since must be an RFC 3339 time, such as 2026-01-31T00:00:00Z")
			return
		}
		since = t
	}
	if err := a.db.Audit(r.Context(), id, p.actor, "audit.export", "", map[string]any{"since": since}); err != nil {
		a.internalError(w, "audit export", err)
		return
	}
	name := fmt.Sprintf("audit-%s-%s.jsonl", id, time.Now().UTC().Format("20060102"))
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	enc := json.NewEncoder(w)
	// A long log can take longer than the server's write timeout. Each
	// batch of entries buys more time, so a download that keeps moving
	// finishes, and one that stalls is still cut off.
	rc := http.NewResponseController(w)
	n := 0
	err := a.db.EachAudit(r.Context(), id, since, func(e AuditEntry) error {
		if n%exportBatch == 0 {
			if err := rc.SetWriteDeadline(time.Now().Add(exportStall)); err != nil && !errors.Is(err, http.ErrNotSupported) {
				return err
			}
		}
		n++
		return enc.Encode(e)
	})
	// Headers are gone by now, so a failure can only cut the stream short.
	// A reader sees a last line that does not parse.
	if err != nil && r.Context().Err() == nil {
		a.log.Error("audit export", "tenant", id, "err", err)
	}
}

// lookupCanary says which client received a canary value that turned up
// somewhere. Lookups are audited, since they point at a specific scraper.
func (a *API) lookupCanary(w http.ResponseWriter, r *http.Request, p *principal, id string) {
	if a.cfg.Canaries == nil {
		writeError(w, http.StatusServiceUnavailable, "canary lookups are not configured")
		return
	}
	token := r.PathValue("token")
	s, err := a.cfg.Canaries.Lookup(r.Context(), token)
	// A canary from another tenant looks the same as an unknown one.
	if errors.Is(err, deception.ErrUnknownCanary) || (err == nil && s.TenantID != id) {
		writeError(w, http.StatusNotFound, "unknown canary")
		return
	}
	if err != nil {
		a.internalError(w, "canary lookup", err)
		return
	}
	if err := a.db.Audit(r.Context(), id, p.actor, "canary.lookup", token, map[string]any{"client_id": s.ClientID}); err != nil {
		a.internalError(w, "canary lookup", err)
		return
	}
	writeJSON(w, http.StatusOK, s)
}

func (a *API) analyticsReady(w http.ResponseWriter) bool {
	if a.cfg.Analytics == nil {
		writeError(w, http.StatusServiceUnavailable, "analytics are not configured")
		return false
	}
	return true
}

// analyticsError answers a failed analytics query. While ClickHouse is
// unreachable the answer is 503, which says to try again later, rather
// than a 500 that looks like a bug.
func (a *API) analyticsError(w http.ResponseWriter, op string, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if a.cfg.Analytics.Ping(ctx) != nil {
		a.log.Warn("analytics unavailable", "op", op, "err", err)
		writeError(w, http.StatusServiceUnavailable, "analytics are unavailable right now; try again shortly")
		return
	}
	a.internalError(w, op, err)
}

func (a *API) analyticsOverview(w http.ResponseWriter, r *http.Request, _ *principal, id string) {
	if !a.analyticsReady(w) {
		return
	}
	window, ok := queryDuration(w, r, "window", time.Hour, analytics.MaxWindow)
	if !ok {
		return
	}
	o, err := a.cfg.Analytics.Overview(r.Context(), id, window)
	if err != nil {
		a.analyticsError(w, "analytics overview", err)
		return
	}
	writeJSON(w, http.StatusOK, o)
}

func (a *API) analyticsClients(w http.ResponseWriter, r *http.Request, _ *principal, id string) {
	if !a.analyticsReady(w) {
		return
	}
	window, ok := queryDuration(w, r, "window", time.Hour, analytics.MaxWindow)
	if !ok {
		return
	}
	limit, ok := queryLimit(w, r, 50)
	if !ok {
		return
	}
	cs, err := a.cfg.Analytics.Clients(r.Context(), id, window, limit)
	if err != nil {
		a.analyticsError(w, "analytics clients", err)
		return
	}
	writeJSON(w, http.StatusOK, cs)
}

// analyticsChains lists groups of addresses that handed one crawl on
// between them, largest first.
func (a *API) analyticsChains(w http.ResponseWriter, r *http.Request, _ *principal, id string) {
	if !a.analyticsReady(w) {
		return
	}
	window, ok := queryDuration(w, r, "window", time.Hour, analytics.MaxWindow)
	if !ok {
		return
	}
	limit, ok := queryLimit(w, r, 20)
	if !ok {
		return
	}
	cs, err := a.cfg.Analytics.Chains(r.Context(), id, window, limit)
	if err != nil {
		a.analyticsError(w, "analytics chains", err)
		return
	}
	writeJSON(w, http.StatusOK, cs)
}

func (a *API) analyticsCohorts(w http.ResponseWriter, r *http.Request, _ *principal, id string) {
	if !a.analyticsReady(w) {
		return
	}
	window, ok := queryDuration(w, r, "window", time.Hour, analytics.MaxWindow)
	if !ok {
		return
	}
	limit, ok := queryLimit(w, r, 20)
	if !ok {
		return
	}
	cs, err := a.cfg.Analytics.Cohorts(r.Context(), id, window, limit)
	if err != nil {
		a.analyticsError(w, "analytics cohorts", err)
		return
	}
	writeJSON(w, http.StatusOK, cs)
}

// analyticsCanaries lists requests for canary records, newest first.
func (a *API) analyticsCanaries(w http.ResponseWriter, r *http.Request, _ *principal, id string) {
	if !a.analyticsReady(w) {
		return
	}
	window, ok := queryDuration(w, r, "window", time.Hour, analytics.MaxWindow)
	if !ok {
		return
	}
	limit, ok := queryLimit(w, r, 50)
	if !ok {
		return
	}
	hits, err := a.cfg.Analytics.CanaryHits(r.Context(), id, window, limit)
	if err != nil {
		a.analyticsError(w, "analytics canaries", err)
		return
	}
	writeJSON(w, http.StatusOK, hits)
}

func (a *API) analyticsClient(w http.ResponseWriter, r *http.Request, _ *principal, id string) {
	if !a.analyticsReady(w) {
		return
	}
	limit, ok := queryLimit(w, r, 100)
	if !ok {
		return
	}
	d, err := a.cfg.Analytics.Client(r.Context(), id, r.PathValue("client"), limit)
	if errors.Is(err, analytics.ErrNoData) {
		writeError(w, http.StatusNotFound, "no recent traffic from this client")
		return
	}
	if err != nil {
		a.analyticsError(w, "analytics client", err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}
