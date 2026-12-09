package controlplane

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/analytics"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/bundle"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/deception"
)

const (
	adminToken = "admin-token-0123456789abcdef0123456789"
	readToken  = "read-token-0123456789abcdef01234567890"
	rootEmail  = "root@example.com"
	rootPass   = "root password for tests"
)

func testLogger() *slog.Logger { return slog.New(slog.DiscardHandler) }

type fakeAnalytics struct{}

func (fakeAnalytics) Overview(_ context.Context, tenant string, w time.Duration) (*analytics.Overview, error) {
	return &analytics.Overview{Window: w.String(), Requests: uint64(len(tenant))}, nil
}

func (fakeAnalytics) Clients(context.Context, string, time.Duration, int) ([]analytics.ClientSummary, error) {
	return []analytics.ClientSummary{{ClientID: "c1"}}, nil
}

func (fakeAnalytics) Client(_ context.Context, _, client string, _ int) (*analytics.ClientDetail, error) {
	if client != "c1" {
		return nil, analytics.ErrNoData
	}
	return &analytics.ClientDetail{ClientSummary: analytics.ClientSummary{ClientID: "c1"}}, nil
}

func (fakeAnalytics) Chains(_ context.Context, tenant string, _ time.Duration, limit int) ([]analytics.ChainSummary, error) {
	return []analytics.ChainSummary{{ChainID: "c1", Clients: uint64(limit), Members: []analytics.ChainMember{{ClientID: tenant}}}}, nil
}

func (fakeAnalytics) Cohorts(_ context.Context, tenant string, _ time.Duration, limit int) ([]analytics.Cohort, error) {
	return []analytics.Cohort{{UserAgent: tenant, Addresses: uint64(limit)}}, nil
}

func (fakeAnalytics) CanaryHits(_ context.Context, tenant string, _ time.Duration, limit int) ([]analytics.CanaryHit, error) {
	return []analytics.CanaryHit{{ClientID: tenant, Path: "/p/" + strconv.Itoa(limit)}}, nil
}

func (fakeAnalytics) Ping(context.Context) error { return nil }

type env struct {
	t        *testing.T
	db       *DB
	api      *API
	srv      *httptest.Server
	canaries *deception.MemoryRegistry
}

func newEnv(t *testing.T, oidc *OIDC) *env {
	t.Helper()
	db := testDB(t)
	ctx := context.Background()
	if _, err := db.EnsureSuperadmin(ctx, rootEmail, rootPass); err != nil {
		t.Fatal(err)
	}
	b, err := db.Bundle(ctx)
	if err != nil {
		t.Fatal(err)
	}
	reg := deception.NewMemoryRegistry()
	api, err := NewAPI(APIConfig{
		DB:          db,
		Broadcaster: NewBroadcaster(b),
		Logger:      testLogger(),
		AdminToken:  adminToken,
		ReadToken:   readToken,
		Canaries:    reg,
		Analytics:   fakeAnalytics{},
		OIDC:        oidc,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(api.Handler())
	t.Cleanup(srv.Close)

	// Keep the broadcaster in step with the database, as main does.
	lctx, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	go db.Listen(lctx, testLogger(), func() { _ = api.Refresh(lctx) })
	return &env{t: t, db: db, api: api, srv: srv, canaries: reg}
}

// client is a caller with either a bearer token or a cookie session.
type client struct {
	e      *env
	http   *http.Client
	bearer string
	csrf   string
}

func (e *env) bearer(token string) *client {
	return &client{e: e, http: e.srv.Client(), bearer: token}
}

func (e *env) login(email, password string) *client {
	e.t.Helper()
	jar, _ := cookiejar.New(nil)
	c := &client{e: e, http: &http.Client{Jar: jar}}
	var me struct {
		CSRF string `json:"csrf_token"`
	}
	c.do("POST", "/v1/auth/login", map[string]string{"email": email, "password": password}, http.StatusOK, &me)
	if me.CSRF == "" {
		e.t.Fatal("no csrf token after login")
	}
	c.csrf = me.CSRF
	return c
}

type reply struct {
	status int
	header http.Header
	body   []byte
}

func (c *client) call(method, path string, body any, extra ...string) reply {
	c.e.t.Helper()
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		rd = strings.NewReader(b)
	default:
		raw, _ := json.Marshal(b)
		rd = bytes.NewReader(raw)
	}
	req, _ := http.NewRequest(method, c.e.srv.URL+path, rd)
	if c.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+c.bearer)
	}
	if c.csrf != "" {
		req.Header.Set(csrfHeader, c.csrf)
	}
	for i := 0; i+1 < len(extra); i += 2 {
		req.Header.Set(extra[i], extra[i+1])
	}
	resp, err := c.http.Do(req)
	if err != nil {
		c.e.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return reply{status: resp.StatusCode, header: resp.Header, body: raw}
}

func (c *client) do(method, path string, body any, want int, out any, extra ...string) reply {
	c.e.t.Helper()
	r := c.call(method, path, body, extra...)
	if r.status != want {
		c.e.t.Fatalf("%s %s = %d %s, want %d", method, path, r.status, r.body, want)
	}
	if out != nil {
		if err := json.Unmarshal(r.body, out); err != nil {
			c.e.t.Fatalf("%s %s: %v in %s", method, path, err, r.body)
		}
	}
	return r
}

func shopInput() map[string]any {
	return map[string]any{"id": "shop", "name": "Shop", "hosts": []string{"API.Shop.Example."}, "upstream": "http://shop:8000"}
}

func TestSessionsAndCSRF(t *testing.T) {
	e := newEnv(t, nil)
	root := e.login(rootEmail, rootPass)

	// Without the CSRF header a cookie session cannot change anything.
	noCSRF := &client{e: e, http: root.http}
	noCSRF.do("POST", "/v1/tenants", shopInput(), http.StatusForbidden, nil)

	var ti TenantInfo
	root.do("POST", "/v1/tenants", shopInput(), http.StatusCreated, &ti)
	if ti.Hosts[0] != "api.shop.example" {
		t.Fatalf("hosts were not normalised: %v", ti.Hosts)
	}
	// The creator became the owner.
	var me struct {
		Roles map[string]Role `json:"roles"`
	}
	root.do("GET", "/v1/auth/me", nil, http.StatusOK, &me)
	if me.Roles["shop"] != RoleOwner {
		t.Fatalf("roles = %v", me.Roles)
	}

	root.do("POST", "/v1/auth/logout", nil, http.StatusNoContent, nil)
	root.do("GET", "/v1/auth/me", nil, http.StatusUnauthorized, nil)
}

func TestLoginFailuresAreLimited(t *testing.T) {
	e := newEnv(t, nil)
	anon := e.bearer("")
	for range 10 {
		anon.do("POST", "/v1/auth/login", map[string]string{"email": rootEmail, "password": "wrong password!!"}, http.StatusUnauthorized, nil)
	}
	r := anon.do("POST", "/v1/auth/login", map[string]string{"email": rootEmail, "password": rootPass}, http.StatusTooManyRequests, nil)
	if r.header.Get("Retry-After") == "" {
		t.Fatal("no Retry-After")
	}
	// Unknown users get the same answer as a wrong password.
	if _, err := e.db.pool.Exec(context.Background(), `DELETE FROM login_attempts`); err != nil {
		t.Fatal(err)
	}
	r1 := anon.call("POST", "/v1/auth/login", map[string]string{"email": "ghost@example.com", "password": "whatever password"})
	r2 := anon.call("POST", "/v1/auth/login", map[string]string{"email": rootEmail, "password": "whatever password"})
	if r1.status != r2.status || string(r1.body) != string(r2.body) {
		t.Fatalf("answers differ: %s vs %s", r1.body, r2.body)
	}
}

func TestLoginLimitHoldsUnderConcurrentAttempts(t *testing.T) {
	e := newEnv(t, nil)
	anon := e.bearer("")
	var mu sync.Mutex
	counts := map[int]int{}
	var wg sync.WaitGroup
	for range 40 {
		wg.Go(func() {
			r := anon.call("POST", "/v1/auth/login", map[string]string{"email": rootEmail, "password": "wrong password!!"})
			mu.Lock()
			counts[r.status]++
			mu.Unlock()
		})
	}
	wg.Wait()
	// Only the first ten may be checked; the rest must be refused.
	if counts[http.StatusUnauthorized] != 10 || counts[http.StatusTooManyRequests] != 30 {
		t.Fatalf("answers = %v", counts)
	}
}

func TestLoginLimiterRefundsSuccess(t *testing.T) {
	ctx := context.Background()
	l := &loginLimiter{db: testDB(t), limit: 2, window: time.Minute}
	take := func(keys ...string) time.Duration {
		t.Helper()
		wait, err := l.take(ctx, keys...)
		if err != nil {
			t.Fatal(err)
		}
		return wait
	}
	if take("ip:a", "user:x") != 0 || take("ip:a", "user:y") != 0 {
		t.Fatal("first two attempts should pass")
	}
	if err := l.refund(ctx, "ip:a"); err != nil {
		t.Fatal(err)
	}
	if take("ip:a", "user:z") != 0 {
		t.Fatal("a refunded attempt should free a slot")
	}
	if wait := take("ip:a", "user:w"); wait <= 0 || wait > time.Minute {
		t.Fatalf("third counted attempt should wait up to a minute, got %v", wait)
	}
	// A refused attempt counts against nothing.
	var n int
	if err := l.db.pool.QueryRow(ctx, `SELECT count FROM login_attempts WHERE key = $1`, attemptKey("user:w")).Scan(&n); err != nil || n != 0 {
		t.Fatalf("refused attempt was counted: %d %v", n, err)
	}
	// Only hashes are stored.
	var raw int
	if err := l.db.pool.QueryRow(ctx, `SELECT count(*) FROM login_attempts WHERE key LIKE '%:%'`).Scan(&raw); err != nil || raw != 0 {
		t.Fatalf("%d keys stored in the clear (%v)", raw, err)
	}
	if err := l.reset(ctx, "ip:a"); err != nil {
		t.Fatal(err)
	}
	if take("ip:a", "user:v") != 0 {
		t.Fatal("a reset key should start over")
	}
}

// Two replicas share one database, so together they still allow only the
// limit.
func TestLoginLimitIsSharedBetweenReplicas(t *testing.T) {
	db := testDB(t)
	a := &loginLimiter{db: db, limit: 10, window: time.Minute}
	b := &loginLimiter{db: db, limit: 10, window: time.Minute}
	ctx := context.Background()
	var mu sync.Mutex
	passed := 0
	var wg sync.WaitGroup
	for i := range 30 {
		l := a
		if i%2 == 1 {
			l = b
		}
		wg.Go(func() {
			wait, err := l.take(ctx, "ip:203.0.113.9", "user:root@example.com")
			if err != nil {
				t.Error(err)
				return
			}
			if wait == 0 {
				mu.Lock()
				passed++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if passed != 10 {
		t.Fatalf("%d attempts passed across two replicas, want 10", passed)
	}
}

func TestRolesAndKeys(t *testing.T) {
	e := newEnv(t, nil)
	admin := e.bearer(adminToken)
	admin.do("POST", "/v1/tenants", map[string]any{"id": "shop", "name": "Shop", "hosts": []string{"api.shop.example"}, "upstream": "http://shop:8000", "owner_email": "owner@example.com"}, http.StatusCreated, nil)
	admin.do("POST", "/v1/tenants", map[string]any{"id": "blog", "name": "Blog", "hosts": []string{"api.blog.example"}, "upstream": "http://blog:8000"}, http.StatusCreated, nil)
	admin.do("POST", "/v1/tenants", map[string]any{"id": "bad", "name": "Bad", "hosts": []string{"api.shop.example"}, "upstream": "http://x"}, http.StatusConflict, nil)
	admin.do("POST", "/v1/tenants", map[string]any{"id": "B", "name": "", "hosts": []string{}, "upstream": "x"}, http.StatusUnprocessableEntity, nil)

	// The owner was invited without a password; a superadmin sets one.
	var users []User
	admin.do("GET", "/v1/users", nil, http.StatusOK, &users)
	var ownerID string
	for _, u := range users {
		if u.Email == "owner@example.com" {
			ownerID = u.ID
		}
	}
	admin.do("PATCH", "/v1/users/"+ownerID, map[string]any{"password": "owner password 123"}, http.StatusOK, nil)
	owner := e.login("owner@example.com", "owner password 123")
	owner.do("GET", "/v1/users", nil, http.StatusForbidden, nil)

	// Only a superadmin can give a new member a first password. An owner
	// who could would keep a way into that person's account.
	owner.do("PUT", "/v1/tenants/shop/members", map[string]any{"email": "dev@example.com", "role": "viewer", "password": "dev password 1234"}, http.StatusForbidden, nil)
	admin.do("PUT", "/v1/tenants/shop/members", map[string]any{"email": "dev@example.com", "role": "viewer", "password": "dev password 1234"}, http.StatusOK, nil)
	dev := e.login("dev@example.com", "dev password 1234")
	dev.do("GET", "/v1/tenants/shop/policy", nil, http.StatusOK, nil)

	// Disabling a user signs them out.
	var devUser User
	var all []User
	admin.do("GET", "/v1/users", nil, http.StatusOK, &all)
	for _, u := range all {
		if u.Email == "dev@example.com" {
			devUser = u
		}
	}
	admin.do("PATCH", "/v1/users/"+devUser.ID, map[string]any{"disabled": true}, http.StatusOK, nil)
	dev.do("GET", "/v1/tenants/shop/policy", nil, http.StatusUnauthorized, nil)

	// Owners see only their tenants.
	var list []map[string]any
	owner.do("GET", "/v1/tenants", nil, http.StatusOK, &list)
	if len(list) != 1 || list[0]["id"] != "shop" || list[0]["role"] != "owner" {
		t.Fatalf("owner tenants = %v", list)
	}
	owner.do("GET", "/v1/tenants/blog", nil, http.StatusNotFound, nil)
	owner.do("POST", "/v1/tenants", map[string]any{"id": "mine"}, http.StatusForbidden, nil)

	// A viewer key can read but not write.
	var created struct {
		Secret string `json:"secret"`
		Key    APIKey `json:"key"`
	}
	owner.do("POST", "/v1/tenants/shop/keys", map[string]any{"name": "dashboards", "role": "viewer"}, http.StatusCreated, &created)
	viewer := e.bearer(created.Secret)
	var p map[string]any
	r := viewer.do("GET", "/v1/tenants/shop/policy", nil, http.StatusOK, &p)
	if r.header.Get("ETag") != `"1"` {
		t.Fatalf("etag = %q", r.header.Get("ETag"))
	}
	viewer.do("PUT", "/v1/tenants/shop/policy", `{"rules":[]}`, http.StatusForbidden, nil)
	viewer.do("GET", "/v1/tenants/shop/members", nil, http.StatusForbidden, nil)
	viewer.do("GET", "/v1/tenants/blog/policy", nil, http.StatusNotFound, nil)
	viewer.do("GET", "/v1/bundle", nil, http.StatusForbidden, nil)

	// An admin key can publish, but cannot mint a stronger key or manage people.
	owner.do("POST", "/v1/tenants/shop/keys", map[string]any{"name": "ci", "role": "admin", "expires_in": "720h"}, http.StatusCreated, &created)
	ci := e.bearer(created.Secret)
	ci.do("POST", "/v1/tenants/shop/keys", map[string]any{"name": "x", "role": "owner"}, http.StatusForbidden, nil)
	ci.do("PUT", "/v1/tenants/shop/members", map[string]any{"email": "x@example.com", "role": "viewer"}, http.StatusForbidden, nil)

	policyBody := `{"default_rate_limit_per_minute": 100, "rules": [{"id": "bots", "action": "block", "match": {"user_agent_regex": "bot"}}]}`
	ci.do("PUT", "/v1/tenants/shop/policy", policyBody, http.StatusOK, nil, "If-Match", `"1"`)
	ci.do("PUT", "/v1/tenants/shop/policy", policyBody, http.StatusPreconditionFailed, nil, "If-Match", `"1"`)
	ci.do("PUT", "/v1/tenants/shop/policy", `{"rules": [{"id": "x", "action": "explode"}]}`, http.StatusUnprocessableEntity, nil)

	var check struct {
		Valid  bool     `json:"valid"`
		Errors []string `json:"errors"`
	}
	viewer.do("POST", "/v1/tenants/shop/policy/validate", `{"rules": [{"id": "x", "action": "explode"}]}`, http.StatusOK, &check)
	if check.Valid || len(check.Errors) == 0 {
		t.Fatalf("validate = %+v", check)
	}

	// Ask what the live policy would do with a request, and what a draft would.
	var res policyTestResult
	viewer.do("POST", "/v1/tenants/shop/policy/test", `{"request": {"path": "/x", "headers": {"User-Agent": "goodbot/1"}}}`, http.StatusOK, &res)
	if res.Action != "block" || res.Rule != "bots" || res.PolicyVersion != 2 {
		t.Fatalf("live test = %+v", res)
	}
	viewer.do("POST", "/v1/tenants/shop/policy/test", `{"request": {"headers": {"User-Agent": "Mozilla/5.0"}, "requests_per_minute": 150}}`, http.StatusOK, &res)
	if res.Action != "throttle" || !res.OverLimit || res.RateLimit != 100 {
		t.Fatalf("default limit test = %+v", res)
	}
	draft := `{"policy": {"rules": [{"id": "fake-chrome", "match": {"contradictions": ["any"]}, "action": "deceive"}]},
		"request": {"https": true, "headers": {"User-Agent": "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"}}}`
	viewer.do("POST", "/v1/tenants/shop/policy/test", draft, http.StatusOK, &res)
	if res.Action != "deceive" || res.Rule != "fake-chrome" || len(res.Contradictions) == 0 {
		t.Fatalf("draft test = %+v", res)
	}
	trip := `{"policy": {"rules": [{"id": "trip", "match": {"follows_canary": true}, "action": "tarpit", "tarpit": {"delay_ms": 5000, "max_seconds": 60}}]},
		"request": {"follows_canary": true}}`
	viewer.do("POST", "/v1/tenants/shop/policy/test", trip, http.StatusOK, &res)
	if res.Action != "tarpit" || res.Rule != "trip" || !slices.Contains(res.Contradictions, "follows_canary") {
		t.Fatalf("canary test = %+v", res)
	}
	viewer.do("POST", "/v1/tenants/shop/policy/test", `{"policy": {"rules": [{"id": "x", "action": "explode"}]}, "request": {}}`, http.StatusUnprocessableEntity, nil)
	viewer.do("POST", "/v1/tenants/shop/policy/test", `{"request": {"ip": "not-an-ip"}}`, http.StatusBadRequest, nil)
	viewer.do("POST", "/v1/tenants/shop/policy/test", `{"request": {}, "extra": 1}`, http.StatusBadRequest, nil)

	ci.do("POST", "/v1/tenants/shop/policy/rollback", map[string]any{"version": 1}, http.StatusOK, &p)
	if p["version"].(float64) != 3 {
		t.Fatalf("rollback version = %v", p["version"])
	}
	var hist []Revision
	viewer.do("GET", "/v1/tenants/shop/policy/history", nil, http.StatusOK, &hist)
	if len(hist) != 3 || hist[0].Author != "key:"+created.Key.Prefix {
		t.Fatalf("history = %+v", hist)
	}

	// Revoking a key stops it at once.
	owner.do("DELETE", "/v1/tenants/shop/keys/"+created.Key.ID, nil, http.StatusNoContent, nil)
	ci.do("GET", "/v1/tenants/shop/policy", nil, http.StatusUnauthorized, nil)

	var audit []AuditEntry
	owner.do("GET", "/v1/tenants/shop/audit", nil, http.StatusOK, &audit)
	if len(audit) < 6 || audit[0].Action != "key.revoke" {
		t.Fatalf("audit = %+v", audit)
	}

	// The export streams the same entries oldest first, plus its own.
	viewer.do("GET", "/v1/tenants/shop/audit/export", nil, http.StatusForbidden, nil)
	owner.do("GET", "/v1/tenants/shop/audit/export?since=yesterday", nil, http.StatusBadRequest, nil)
	exp := owner.do("GET", "/v1/tenants/shop/audit/export", nil, http.StatusOK, nil)
	if ct := exp.header.Get("Content-Type"); ct != "application/x-ndjson" {
		t.Fatalf("export content type = %q", ct)
	}
	if cd := exp.header.Get("Content-Disposition"); !strings.HasPrefix(cd, `attachment; filename="audit-shop-`) {
		t.Fatalf("export disposition = %q", cd)
	}
	lines := strings.Split(strings.TrimSpace(string(exp.body)), "\n")
	if len(lines) != len(audit)+1 {
		t.Fatalf("export has %d lines, want %d", len(lines), len(audit)+1)
	}
	var firstLine, lastLine AuditEntry
	if err := json.Unmarshal([]byte(lines[0]), &firstLine); err != nil || firstLine.ID != audit[len(audit)-1].ID {
		t.Fatalf("first exported = %+v, %v", firstLine, err)
	}
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &lastLine); err != nil || lastLine.Action != "audit.export" {
		t.Fatalf("last exported = %+v, %v", lastLine, err)
	}
	future := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	if r := owner.do("GET", "/v1/tenants/shop/audit/export?since="+future, nil, http.StatusOK, nil); len(r.body) != 0 {
		t.Fatalf("future export = %q", r.body)
	}

	// Patch changes only what is sent.
	var ti TenantInfo
	owner.do("PATCH", "/v1/tenants/shop", map[string]any{"name": "Shop EU"}, http.StatusOK, &ti)
	if ti.Name != "Shop EU" || ti.Upstream != "http://shop:8000" {
		t.Fatalf("patched = %+v", ti)
	}
	admin.do("PATCH", "/v1/tenants/shop", map[string]any{"hosts": []string{"api.blog.example"}}, http.StatusConflict, nil)

	// Only superadmins may move traffic. Sending the current values, as
	// the dashboard does when renaming, is still allowed.
	owner.do("PATCH", "/v1/tenants/shop", map[string]any{"upstream": "http://169.254.169.254"}, http.StatusForbidden, nil)
	owner.do("PATCH", "/v1/tenants/shop", map[string]any{"hosts": []string{"*"}}, http.StatusForbidden, nil)
	owner.do("PATCH", "/v1/tenants/shop", map[string]any{"name": "Shop", "hosts": []string{"api.shop.example"}, "upstream": "http://shop:8000"}, http.StatusOK, nil)
	admin.do("PATCH", "/v1/tenants/shop", map[string]any{"upstream": "http://shop-v2:8000"}, http.StatusOK, &ti)
	if ti.Upstream != "http://shop-v2:8000" {
		t.Fatalf("patched = %+v", ti)
	}
	owner.do("PATCH", "/v1/tenants/shop", map[string]any{"colour": "red"}, http.StatusBadRequest, nil)
}

func TestProxiesWatchTheBundle(t *testing.T) {
	e := newEnv(t, nil)
	proxy := e.bearer(readToken)
	admin := e.bearer(adminToken)

	proxy.do("GET", "/v1/tenants", nil, http.StatusForbidden, nil)
	var b bundle.Bundle
	proxy.do("GET", "/v1/bundle", nil, http.StatusOK, &b)
	start := b.Version

	proxy.do("GET", "/v1/bundle/watch?after="+itoa(start)+"&timeout=50ms", nil, http.StatusNoContent, nil)

	done := make(chan bundle.Bundle, 1)
	go func() {
		var got bundle.Bundle
		proxy.do("GET", "/v1/bundle/watch?after="+itoa(start)+"&timeout=10s", nil, http.StatusOK, &got)
		done <- got
	}()
	time.Sleep(100 * time.Millisecond)
	admin.do("POST", "/v1/tenants", shopInput(), http.StatusCreated, nil)
	select {
	case got := <-done:
		if got.Version <= start || len(got.Tenants) != 1 || got.Tenants[0].ID != "shop" {
			t.Fatalf("watched bundle = %+v", got)
		}
		if err := got.Validate(); err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("watch did not wake up")
	}
}

// After Postgres is restored from a backup, proxies may run a later
// version than it holds. They only take newer versions, so the control
// plane raises its own past theirs instead of leaving them stale.
func TestVersionCatchesUpWithProxies(t *testing.T) {
	e := newEnv(t, nil)
	proxy := e.bearer(readToken)
	admin := e.bearer(adminToken)
	admin.do("POST", "/v1/tenants", shopInput(), http.StatusCreated, nil)
	var b bundle.Bundle
	proxy.do("GET", "/v1/bundle", nil, http.StatusOK, &b)

	// A proxy that saw version b+40 before the restore.
	ahead := b.Version + 40
	var got bundle.Bundle
	proxy.do("GET", "/v1/bundle/watch?after="+itoa(ahead)+"&timeout=5s", nil, http.StatusOK, &got)
	if got.Version != ahead+1 || len(got.Tenants) != 1 {
		t.Fatalf("got version %d with %d tenants, want %d with the restored tenant", got.Version, len(got.Tenants), ahead+1)
	}
	// A proxy that is up to date just waits.
	proxy.do("GET", "/v1/bundle/watch?after="+itoa(got.Version)+"&timeout=50ms", nil, http.StatusNoContent, nil)

	// A version absurdly far ahead is not followed.
	proxy.do("GET", "/v1/bundle/watch?after="+itoa(got.Version+maxVersionGap+1)+"&timeout=50ms", nil, http.StatusNoContent, nil)
	proxy.do("GET", "/v1/bundle", nil, http.StatusOK, &b)
	if b.Version != got.Version {
		t.Fatalf("version moved to %d", b.Version)
	}
}

func TestPeopleReadTheirOwnWritesOnAnyReplica(t *testing.T) {
	e := newEnv(t, nil)

	// A second replica on the same database that never hears about changes.
	stale, err := e.db.Bundle(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	other, err := NewAPI(APIConfig{
		DB: e.db, Broadcaster: NewBroadcaster(stale), Logger: testLogger(),
		AdminToken: adminToken, ReadToken: readToken,
		Canaries: deception.NewMemoryRegistry(), Analytics: fakeAnalytics{},
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(other.Handler())
	t.Cleanup(srv.Close)
	e2 := &env{t: t, db: e.db, api: other, srv: srv}

	e.bearer(adminToken).do("POST", "/v1/tenants", shopInput(), http.StatusCreated, nil)

	var fresh, cached bundle.Bundle
	e2.bearer(adminToken).do("GET", "/v1/bundle", nil, http.StatusOK, &fresh)
	if fresh.Version <= stale.Version || len(fresh.Tenants) != 1 {
		t.Fatalf("superadmin got version %d with %d tenants, want the new one", fresh.Version, len(fresh.Tenants))
	}
	// Proxies keep reading the cache, which moves only on notifications.
	e2.bearer(readToken).do("GET", "/v1/bundle", nil, http.StatusOK, &cached)
	if cached.Version != stale.Version {
		t.Fatalf("proxy got version %d, want the cached %d", cached.Version, stale.Version)
	}
}

func TestCanariesAndAnalytics(t *testing.T) {
	e := newEnv(t, nil)
	admin := e.bearer(adminToken)
	admin.do("POST", "/v1/tenants", shopInput(), http.StatusCreated, nil)
	admin.do("POST", "/v1/tenants", map[string]any{"id": "blog", "name": "Blog", "hosts": []string{"api.blog.example"}, "upstream": "http://blog:8000"}, http.StatusCreated, nil)

	ctx := context.Background()
	_ = e.canaries.Record(ctx, deception.Sighting{Token: "123456789", TenantID: "shop", ClientID: "abc", FirstSeen: time.Now()})
	var s deception.Sighting
	admin.do("GET", "/v1/tenants/shop/canaries/123456789", nil, http.StatusOK, &s)
	if s.ClientID != "abc" {
		t.Fatalf("sighting = %+v", s)
	}
	admin.do("GET", "/v1/tenants/blog/canaries/123456789", nil, http.StatusNotFound, nil)
	admin.do("GET", "/v1/tenants/shop/canaries/999", nil, http.StatusNotFound, nil)

	var o analytics.Overview
	admin.do("GET", "/v1/tenants/shop/analytics/overview?window=15m", nil, http.StatusOK, &o)
	if o.Window != "15m0s" || o.Requests != 4 {
		t.Fatalf("overview = %+v", o)
	}
	admin.do("GET", "/v1/tenants/shop/analytics/overview?window=30d", nil, http.StatusBadRequest, nil)
	admin.do("GET", "/v1/tenants/shop/analytics/clients?limit=5", nil, http.StatusOK, nil)
	admin.do("GET", "/v1/tenants/shop/analytics/clients/c1", nil, http.StatusOK, nil)
	admin.do("GET", "/v1/tenants/shop/analytics/clients/zz", nil, http.StatusNotFound, nil)

	var chains []analytics.ChainSummary
	admin.do("GET", "/v1/tenants/shop/analytics/chains?limit=7", nil, http.StatusOK, &chains)
	if len(chains) != 1 || chains[0].Clients != 7 || chains[0].Members[0].ClientID != "shop" {
		t.Fatalf("chains = %+v", chains)
	}
	admin.do("GET", "/v1/tenants/shop/analytics/chains?limit=0", nil, http.StatusBadRequest, nil)

	var cohorts []analytics.Cohort
	admin.do("GET", "/v1/tenants/shop/analytics/cohorts?limit=5&window=30m", nil, http.StatusOK, &cohorts)
	if len(cohorts) != 1 || cohorts[0].Addresses != 5 || cohorts[0].UserAgent != "shop" {
		t.Fatalf("cohorts = %+v", cohorts)
	}
	admin.do("GET", "/v1/tenants/shop/analytics/cohorts?window=forever", nil, http.StatusBadRequest, nil)

	var hits []analytics.CanaryHit
	admin.do("GET", "/v1/tenants/shop/analytics/canaries?limit=3", nil, http.StatusOK, &hits)
	if len(hits) != 1 || hits[0].ClientID != "shop" || hits[0].Path != "/p/3" {
		t.Fatalf("canary hits = %+v", hits)
	}

	// Analytics calls are limited per caller; other endpoints are not.
	e.api.queries = newWindowLimiter(2, time.Minute)
	admin.do("GET", "/v1/tenants/shop/analytics/overview", nil, http.StatusOK, nil)
	admin.do("GET", "/v1/tenants/shop/analytics/chains", nil, http.StatusOK, nil)
	admin.do("GET", "/v1/tenants/shop/analytics/clients", nil, http.StatusTooManyRequests, nil)
	admin.do("GET", "/v1/tenants/shop/policy", nil, http.StatusOK, nil)
}

func TestNewAPIChecksTokens(t *testing.T) {
	db := &DB{}
	bc := NewBroadcaster(&bundle.Bundle{})
	for _, c := range []APIConfig{
		{DB: db, Broadcaster: bc, AdminToken: "short", ReadToken: readToken},
		{DB: db, Broadcaster: bc, AdminToken: adminToken, ReadToken: adminToken},
		{AdminToken: adminToken, ReadToken: readToken},
	} {
		if _, err := NewAPI(c); err == nil {
			t.Fatalf("accepted %+v", c)
		}
	}
}

func TestSafeNext(t *testing.T) {
	for in, want := range map[string]string{"/tenants/shop": "/tenants/shop", "": "/", "//evil.example": "/", "https://evil.example": "/", `/\evil`: "/"} {
		if got := safeNext(in); got != want {
			t.Errorf("safeNext(%q) = %q, want %q", in, got, want)
		}
	}
}

func itoa(v int64) string { return strconv.FormatInt(v, 10) }

// fakeIDP is a tiny OpenID provider: enough of the protocol to sign people
// in, with real signed tokens.
type fakeIDP struct {
	srv   *httptest.Server
	key   *rsa.PrivateKey
	mu    sync.Mutex
	codes map[string]string // code -> nonce
	email string
	sub   string
}

func newFakeIDP(t *testing.T) *fakeIDP {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeIDP{key: key, codes: map[string]string{}}
	mux := http.NewServeMux()
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"issuer":                                f.srv.URL,
			"authorization_endpoint":                f.srv.URL + "/authorize",
			"token_endpoint":                        f.srv.URL + "/token",
			"jwks_uri":                              f.srv.URL + "/keys",
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("/keys", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "k1", Algorithm: "RS256", Use: "sig"}}})
	})
	mux.HandleFunc("/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" {
			http.Error(w, "pkce required", http.StatusBadRequest)
			return
		}
		code, _ := newToken()
		f.mu.Lock()
		f.codes[code] = q.Get("nonce")
		f.mu.Unlock()
		back, _ := url.Parse(q.Get("redirect_uri"))
		bq := back.Query()
		bq.Set("code", code)
		bq.Set("state", q.Get("state"))
		back.RawQuery = bq.Encode()
		http.Redirect(w, r, back.String(), http.StatusFound)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.PostForm.Get("code_verifier") == "" {
			http.Error(w, "pkce required", http.StatusBadRequest)
			return
		}
		f.mu.Lock()
		nonce, ok := f.codes[r.PostForm.Get("code")]
		delete(f.codes, r.PostForm.Get("code"))
		f.mu.Unlock()
		if !ok {
			http.Error(w, "bad code", http.StatusBadRequest)
			return
		}
		signer, _ := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, (&jose.SignerOptions{}).WithHeader("kid", "k1"))
		claims := map[string]any{
			"iss": f.srv.URL, "sub": f.sub, "aud": "tarpit", "email": f.email, "email_verified": true, "nonce": nonce,
			"iat": time.Now().Unix(), "exp": time.Now().Add(time.Minute).Unix(),
		}
		tok, _ := jwt.Signed(signer).Claims(claims).Serialize()
		writeJSON(w, http.StatusOK, map[string]any{"access_token": "at", "token_type": "Bearer", "id_token": tok, "expires_in": 60})
	})
	return f
}

func TestSSOLogin(t *testing.T) {
	idp := newFakeIDP(t)
	// The redirect URL must point at the control plane, which does not
	// exist yet, so build OIDC after the test server starts.
	e := newEnv(t, nil)
	o, err := NewOIDC(context.Background(), OIDCConfig{Issuer: idp.srv.URL, ClientID: "tarpit", ClientSecret: "s", RedirectURL: e.srv.URL + "/v1/auth/oidc/callback", Label: "Acme SSO"})
	if err != nil {
		t.Fatal(err)
	}
	e.api.cfg.OIDC = o

	var cfg map[string]any
	e.bearer("").do("GET", "/v1/auth/config", nil, http.StatusOK, &cfg)
	if cfg["sso"] != true || cfg["sso_label"] != "Acme SSO" {
		t.Fatalf("auth config = %v", cfg)
	}

	// signIn follows the whole redirect dance and returns where the
	// browser ends up.
	signIn := func() (*http.Client, *url.URL) {
		jar, _ := cookiejar.New(nil)
		c := &http.Client{Jar: jar}
		resp, err := c.Get(e.srv.URL + "/v1/auth/oidc/login?next=/tenants/shop")
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return c, resp.Request.URL
	}

	// Not invited yet: sent back to the login page with a reason.
	idp.email, idp.sub = "carol@example.com", "carol-1"
	_, end := signIn()
	if end.Path != "/login" || end.Query().Get("error") != "not-invited" {
		t.Fatalf("uninvited ended at %s", end)
	}

	e.bearer(adminToken).do("POST", "/v1/tenants", shopInput(), http.StatusCreated, nil)
	e.bearer(adminToken).do("PUT", "/v1/tenants/shop/members", map[string]any{"email": "carol@example.com", "role": "analyst"}, http.StatusOK, nil)
	c, end := signIn()
	if end.Path != "/tenants/shop" {
		t.Fatalf("invited ended at %s", end)
	}
	me := &client{e: e, http: c}
	var who struct {
		User  User            `json:"user"`
		Roles map[string]Role `json:"roles"`
	}
	me.do("GET", "/v1/auth/me", nil, http.StatusOK, &who)
	if who.User.Email != "carol@example.com" || !who.User.SSO || who.Roles["shop"] != RoleAnalyst {
		t.Fatalf("me = %+v", who)
	}

	// A session alone must not give an SSO account a password of its own.
	var session struct {
		CSRF string `json:"csrf_token"`
	}
	me.do("GET", "/v1/auth/me", nil, http.StatusOK, &session)
	me.csrf = session.CSRF
	r := me.do("POST", "/v1/auth/password", map[string]string{"new_password": "a password set from a stolen session"}, http.StatusForbidden, nil)
	if !strings.Contains(string(r.body), "single sign-on") {
		t.Fatalf("refused for the wrong reason: %s", r.body)
	}

	// A forged callback without the flow cookie goes nowhere.
	resp, err := http.Get(e.srv.URL + "/v1/auth/oidc/callback?code=x&state=y")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.Request.URL.Query().Get("error") != "expired" {
		t.Fatalf("forged callback ended at %s", resp.Request.URL)
	}
}

// flakyAnalytics fails every query, and its Ping says whether the
// server is reachable.
type flakyAnalytics struct {
	fakeAnalytics
	reachable bool
}

func (f flakyAnalytics) Overview(context.Context, string, time.Duration) (*analytics.Overview, error) {
	return nil, errors.New("query failed")
}

func (f flakyAnalytics) Ping(context.Context) error {
	if f.reachable {
		return nil
	}
	return errors.New("connection refused")
}

func TestAnalyticsDownIsUnavailableNotInternal(t *testing.T) {
	e := newEnv(t, nil)
	e.bearer(adminToken).do("POST", "/v1/tenants", shopInput(), http.StatusCreated, nil)

	for _, tc := range []struct {
		reachable bool
		want      int
	}{
		{reachable: false, want: http.StatusServiceUnavailable},
		{reachable: true, want: http.StatusInternalServerError},
	} {
		b, err := e.db.Bundle(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		api, err := NewAPI(APIConfig{
			DB: e.db, Broadcaster: NewBroadcaster(b), Logger: testLogger(),
			AdminToken: adminToken, ReadToken: readToken,
			Analytics: flakyAnalytics{reachable: tc.reachable},
		})
		if err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(api.Handler())
		other := &env{t: t, db: e.db, api: api, srv: srv}
		other.bearer(adminToken).do("GET", "/v1/tenants/shop/analytics/overview", nil, tc.want, nil)
		// Policies do not depend on analytics.
		other.bearer(adminToken).do("GET", "/v1/tenants/shop/policy", nil, http.StatusOK, nil)
		srv.Close()
	}
}

func TestChangePassword(t *testing.T) {
	e := newEnv(t, nil)
	admin := e.bearer(adminToken)
	admin.do("POST", "/v1/tenants", shopInput(), http.StatusCreated, nil)
	var m struct {
		UserID string `json:"user_id"`
	}
	admin.do("PUT", "/v1/tenants/shop/members", map[string]any{"email": "dana@example.com", "role": "analyst"}, http.StatusOK, &m)
	if m.UserID == "" {
		t.Fatal("no user id for the new member")
	}
	admin.do("PATCH", "/v1/users/"+m.UserID, map[string]any{"password": "the first password"}, http.StatusOK, nil)

	dana := e.login("dana@example.com", "the first password")
	other := e.login("dana@example.com", "the first password")

	dana.do("POST", "/v1/auth/password", map[string]string{"current_password": "not it", "new_password": "a second password"}, http.StatusForbidden, nil)
	dana.do("POST", "/v1/auth/password", map[string]string{"current_password": "the first password", "new_password": "short"}, http.StatusUnprocessableEntity, nil)
	dana.do("POST", "/v1/auth/password", map[string]string{"current_password": "the first password", "new_password": "a second password"}, http.StatusNoContent, nil)

	// Every session ends, this one included, and only the new password works.
	dana.do("GET", "/v1/auth/me", nil, http.StatusUnauthorized, nil)
	other.do("GET", "/v1/auth/me", nil, http.StatusUnauthorized, nil)
	e.bearer("").do("POST", "/v1/auth/login", map[string]string{"email": "dana@example.com", "password": "the first password"}, http.StatusUnauthorized, nil)
	e.login("dana@example.com", "a second password")

	// Tokens belong to no person and have no password.
	admin.do("POST", "/v1/auth/password", map[string]string{"current_password": "x", "new_password": "a third password"}, http.StatusForbidden, nil)
}

func TestTenantReadsFollowRoles(t *testing.T) {
	e := newEnv(t, nil)
	root := e.login(rootEmail, rootPass)
	root.do("POST", "/v1/tenants", shopInput(), http.StatusCreated, nil)

	key := func(role Role) *client {
		var out struct {
			Secret string `json:"secret"`
		}
		root.do("POST", "/v1/tenants/shop/keys", map[string]any{"name": string(role), "role": role}, http.StatusCreated, &out)
		return e.bearer(out.Secret)
	}
	viewer, admin := key(RoleViewer), key(RoleAdmin)

	var ti TenantInfo
	viewer.do("GET", "/v1/tenants/shop", nil, http.StatusOK, &ti)
	if ti.ID != "shop" {
		t.Fatalf("tenant = %+v", ti)
	}
	viewer.do("GET", "/v1/tenants/shop/members", nil, http.StatusForbidden, nil)
	viewer.do("GET", "/v1/tenants/shop/keys", nil, http.StatusForbidden, nil)
	// A tenant the caller has no role in does not exist for them.
	root.do("POST", "/v1/tenants", map[string]any{"id": "blog", "name": "Blog", "hosts": []string{"blog.example"}, "upstream": "http://blog:8000"}, http.StatusCreated, nil)
	viewer.do("GET", "/v1/tenants/blog", nil, http.StatusNotFound, nil)

	var members []Member
	admin.do("GET", "/v1/tenants/shop/members", nil, http.StatusOK, &members)
	if len(members) != 1 || members[0].Email != rootEmail || members[0].Role != RoleOwner {
		t.Fatalf("members = %+v", members)
	}
	r := admin.do("GET", "/v1/tenants/shop/keys", nil, http.StatusOK, nil)
	var keys []APIKey
	if err := json.Unmarshal(r.body, &keys); err != nil || len(keys) != 2 {
		t.Fatalf("keys = %s (%v)", r.body, err)
	}
	if strings.Contains(string(r.body), "secret") || strings.Contains(string(r.body), "hash") {
		t.Fatalf("key list leaks secrets: %s", r.body)
	}
}

func TestPolicyVersions(t *testing.T) {
	e := newEnv(t, nil)
	admin := e.bearer(adminToken)
	admin.do("POST", "/v1/tenants", shopInput(), http.StatusCreated, nil)
	admin.do("PUT", "/v1/tenants/shop/policy", `{"rules":[{"id":"a","match":{"path_prefix":"/a"},"action":"block"}]}`, http.StatusOK, nil)
	admin.do("PUT", "/v1/tenants/shop/policy", `{"rules":[{"id":"b","match":{"path_prefix":"/b"},"action":"block"}]}`, http.StatusOK, nil)

	var hist []Revision
	admin.do("GET", "/v1/tenants/shop/policy/history", nil, http.StatusOK, &hist)
	if len(hist) < 2 {
		t.Fatalf("history = %+v", hist)
	}
	first := hist[len(hist)-1].Version
	r := admin.do("GET", fmt.Sprintf("/v1/tenants/shop/policy/versions/%d", first+1), nil, http.StatusOK, nil)
	if !strings.Contains(string(r.body), `"a"`) {
		t.Fatalf("version %d = %s", first+1, r.body)
	}
	for _, bad := range []string{"abc", "0", "-1"} {
		admin.do("GET", "/v1/tenants/shop/policy/versions/"+bad, nil, http.StatusBadRequest, nil)
	}
	admin.do("GET", "/v1/tenants/shop/policy/versions/9999", nil, http.StatusNotFound, nil)
}

func TestRemoveMember(t *testing.T) {
	e := newEnv(t, nil)
	root := e.login(rootEmail, rootPass)
	root.do("POST", "/v1/tenants", shopInput(), http.StatusCreated, nil)
	var m Member
	root.do("PUT", "/v1/tenants/shop/members", map[string]any{"email": "erin@example.com", "role": "analyst"}, http.StatusOK, &m)

	root.do("DELETE", "/v1/tenants/shop/members/"+m.UserID, nil, http.StatusNoContent, nil)
	var members []Member
	root.do("GET", "/v1/tenants/shop/members", nil, http.StatusOK, &members)
	for _, x := range members {
		if x.UserID == m.UserID {
			t.Fatal("removed member is still listed")
		}
	}

	// The last owner stays.
	var me struct {
		User User `json:"user"`
	}
	root.do("GET", "/v1/auth/me", nil, http.StatusOK, &me)
	root.do("DELETE", "/v1/tenants/shop/members/"+me.User.ID, nil, http.StatusConflict, nil)
}

func TestRevokedKeyStopsWorking(t *testing.T) {
	e := newEnv(t, nil)
	root := e.login(rootEmail, rootPass)
	root.do("POST", "/v1/tenants", shopInput(), http.StatusCreated, nil)
	var out struct {
		Key    APIKey `json:"key"`
		Secret string `json:"secret"`
	}
	root.do("POST", "/v1/tenants/shop/keys", map[string]any{"name": "ci", "role": "viewer"}, http.StatusCreated, &out)
	k := e.bearer(out.Secret)
	k.do("GET", "/v1/tenants/shop", nil, http.StatusOK, nil)

	root.do("DELETE", "/v1/tenants/shop/keys/"+out.Key.ID, nil, http.StatusNoContent, nil)
	k.do("GET", "/v1/tenants/shop", nil, http.StatusUnauthorized, nil)
	// A key id from another tenant, or none at all, is not found.
	root.do("DELETE", "/v1/tenants/shop/keys/no-such-key", nil, http.StatusNotFound, nil)
}

func TestAuditLogPages(t *testing.T) {
	e := newEnv(t, nil)
	admin := e.bearer(adminToken)
	admin.do("POST", "/v1/tenants", shopInput(), http.StatusCreated, nil)
	for i := range 3 {
		admin.do("PUT", "/v1/tenants/shop/policy", fmt.Sprintf(`{"rules":[{"id":"r%d","match":{"path_prefix":"/x"},"action":"block"}]}`, i), http.StatusOK, nil)
	}

	var page1, page2 []AuditEntry
	admin.do("GET", "/v1/tenants/shop/audit?limit=2", nil, http.StatusOK, &page1)
	if len(page1) != 2 || page1[0].ID <= page1[1].ID {
		t.Fatalf("first page = %+v, want two entries, newest first", page1)
	}
	admin.do("GET", fmt.Sprintf("/v1/tenants/shop/audit?limit=2&before=%d", page1[1].ID), nil, http.StatusOK, &page2)
	if len(page2) == 0 || page2[0].ID >= page1[1].ID {
		t.Fatalf("second page = %+v, want entries older than %d", page2, page1[1].ID)
	}
	for _, bad := range []string{"before=abc", "before=0", "limit=-1"} {
		admin.do("GET", "/v1/tenants/shop/audit?"+bad, nil, http.StatusBadRequest, nil)
	}
}

// An export can outlast the server's write timeout, as a big log on a slow
// link would, and must still arrive whole.
func TestAuditExportOutlastsTheWriteTimeout(t *testing.T) {
	e := newEnv(t, nil)
	admin := e.bearer(adminToken)
	admin.do("POST", "/v1/tenants", shopInput(), http.StatusCreated, nil)

	// The write deadline has passed before the handler writes anything.
	slow := httptest.NewUnstartedServer(e.api.Handler())
	slow.Config.WriteTimeout = time.Nanosecond
	slow.Start()
	t.Cleanup(slow.Close)

	req, _ := http.NewRequest(http.MethodGet, slow.URL+"/v1/tenants/shop/audit/export", nil)
	req.Header.Set("Authorization", "Bearer "+adminToken)
	resp, err := slow.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("export = %d, %v", resp.StatusCode, err)
	}
	lines := strings.Split(strings.TrimSpace(string(body)), "\n")
	var last AuditEntry
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &last); err != nil || last.Action != "audit.export" {
		t.Fatalf("export was cut short or ends with %+v: %v", last, err)
	}
}

func TestSuperadminsCannotLockThemselvesOut(t *testing.T) {
	e := newEnv(t, nil)
	root := e.login(rootEmail, rootPass)
	var me struct {
		User User `json:"user"`
	}
	root.do("GET", "/v1/auth/me", nil, http.StatusOK, &me)
	path := "/v1/users/" + me.User.ID
	root.do("PATCH", path, map[string]any{"disabled": true}, http.StatusConflict, nil)
	root.do("PATCH", path, map[string]any{"superadmin": false}, http.StatusConflict, nil)
	// Renaming yourself is fine.
	var u User
	root.do("PATCH", path, map[string]any{"name": "Root"}, http.StatusOK, &u)
	if u.Name != "Root" || !u.Superadmin {
		t.Fatalf("user = %+v", u)
	}

	// Only superadmins may change users at all.
	admin := e.bearer(adminToken)
	admin.do("POST", "/v1/tenants", shopInput(), http.StatusCreated, nil)
	var out struct {
		Secret string `json:"secret"`
	}
	admin.do("POST", "/v1/tenants/shop/keys", map[string]any{"name": "k", "role": "admin"}, http.StatusCreated, &out)
	e.bearer(out.Secret).do("PATCH", path, map[string]any{"name": "Mallory"}, http.StatusForbidden, nil)
}
