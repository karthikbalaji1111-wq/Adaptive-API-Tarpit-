package controlplane

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/policy"
)

// testDB gives each test its own fresh database on the server named by
// TARPIT_TEST_POSTGRES_DSN, so tests can run in parallel and never see
// each other's rows.
func testDB(t *testing.T) *DB {
	t.Helper()
	db := emptyDB(t)
	if err := db.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	return db
}

// emptyDB is testDB without the tables.
func emptyDB(t *testing.T) *DB {
	t.Helper()
	dsn := os.Getenv("TARPIT_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("TARPIT_TEST_POSTGRES_DSN is not set")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	name := "tarpit_test_" + hex.EncodeToString(b)
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}

	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.Database = name
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		_, _ = admin.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
		_ = admin.Close(ctx)
	})
	return NewDB(pool)
}

func mustCreateTenant(t *testing.T, db *DB, id string, hosts ...string) TenantInfo {
	t.Helper()
	ti, err := db.CreateTenant(context.Background(), TenantInput{ID: id, Name: strings.ToUpper(id), Hosts: hosts, Upstream: "http://" + id + ".internal:8000"}, "", "test")
	if err != nil {
		t.Fatal(err)
	}
	return ti
}

func TestMigrateIsRepeatable(t *testing.T) {
	db := testDB(t)
	if err := db.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// Every replica migrates as it starts, and a rollout starts several at
// once. The lock lets one do the work while the rest wait for it.
func TestReplicasMigrateTogether(t *testing.T) {
	db := emptyDB(t)
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Go(func() { errs <- db.Migrate(context.Background()) })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	var applied int
	if err := db.pool.QueryRow(context.Background(), `SELECT count(*) FROM schema_migrations`).Scan(&applied); err != nil {
		t.Fatal(err)
	}
	names, _ := fs.Glob(migrationFiles, "migrations/*.sql")
	if applied != len(names) {
		t.Fatalf("%d migrations recorded, want %d", applied, len(names))
	}
}

func TestTenantsAndBundle(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()

	b, err := db.Bundle(ctx)
	if err != nil || b.Version != 0 || len(b.Tenants) != 0 {
		t.Fatalf("empty bundle = %+v, %v", b, err)
	}

	shop := mustCreateTenant(t, db, "shop", "api.shop.example")
	if shop.PolicyVersion != 1 {
		t.Fatalf("new tenant policy version = %d", shop.PolicyVersion)
	}
	mustCreateTenant(t, db, "blog", "api.blog.example", "blog.example")

	_, err = db.CreateTenant(ctx, TenantInput{ID: "shop", Name: "Again", Hosts: []string{"x.example"}, Upstream: "http://x"}, "", "test")
	if !errors.Is(err, ErrExists) {
		t.Fatalf("duplicate id: %v", err)
	}
	_, err = db.CreateTenant(ctx, TenantInput{ID: "thief", Name: "Thief", Hosts: []string{"api.shop.example"}, Upstream: "http://x"}, "", "test")
	var taken *HostTakenError
	if !errors.As(err, &taken) || taken.Tenant != "shop" {
		t.Fatalf("shared host: %v", err)
	}
	_, err = db.CreateTenant(ctx, TenantInput{ID: "X", Name: "", Hosts: nil, Upstream: "ftp://x"}, "", "test")
	var bad *InvalidError
	if !errors.As(err, &bad) {
		t.Fatalf("invalid tenant: %v", err)
	}

	p := &policy.Policy{DefaultRateLimit: 100, Rules: []policy.Rule{{ID: "bots", Action: policy.ActionBlock, Match: policy.Match{UserAgentRegex: "bot"}}}}
	saved, err := db.PublishPolicy(ctx, "shop", p, 1, "alice@example.com")
	if err != nil || saved.Version != 2 {
		t.Fatalf("publish = %+v, %v", saved, err)
	}
	if _, err := db.PublishPolicy(ctx, "shop", p, 1, "bob@example.com"); !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("stale publish: %v", err)
	}
	if _, err := db.PublishPolicy(ctx, "nope", p, -1, "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown tenant: %v", err)
	}

	got, err := db.Policy(ctx, "shop")
	if err != nil || got.Version != 2 || len(got.Rules) != 1 {
		t.Fatalf("policy = %+v, %v", got, err)
	}
	old, err := db.PolicyVersion(ctx, "shop", 1)
	if err != nil || old.Version != 1 || len(old.Rules) != 0 {
		t.Fatalf("old policy = %+v, %v", old, err)
	}
	hist, err := db.PolicyHistory(ctx, "shop", 10)
	if err != nil || len(hist) != 2 || hist[0].Version != 2 || hist[0].Author != "alice@example.com" {
		t.Fatalf("history = %+v, %v", hist, err)
	}

	b, err = db.Bundle(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Two creates and one publish.
	if b.Version != 3 || len(b.Tenants) != 2 || b.Tenants[1].ID != "shop" || b.Tenants[1].Policy.Version != 2 {
		t.Fatalf("bundle = %+v", b)
	}
	if err := b.Validate(); err != nil {
		t.Fatal(err)
	}

	// Disabling frees a tenant's hosts for another one.
	if _, err := db.UpdateTenant(ctx, TenantInput{ID: "blog", Name: "Blog", Hosts: []string{"blog.example"}, Upstream: "http://b", Disabled: true}, "test"); err != nil {
		t.Fatal(err)
	}
	mustCreateTenant(t, db, "newblog", "blog.example")

	entries, err := db.AuditLog(ctx, "shop", 0, 10)
	if err != nil || len(entries) != 2 || entries[0].Action != "policy.publish" || entries[1].Action != "tenant.create" {
		t.Fatalf("audit = %+v, %v", entries, err)
	}
	page, err := db.AuditLog(ctx, "shop", entries[0].ID, 10)
	if err != nil || len(page) != 1 {
		t.Fatalf("audit page = %+v, %v", page, err)
	}
}

func TestPruneAudit(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	mustCreateTenant(t, db, "shop", "api.shop.example")
	// Age most of the log past the cut, in more rows than one batch holds.
	if _, err := db.pool.Exec(ctx, `INSERT INTO audit_log (tenant_id, actor, action, at)
		SELECT 'shop', 'test', 'old.entry', now() - interval '100 days' FROM generate_series(1, $1)`, pruneBatch+7); err != nil {
		t.Fatal(err)
	}
	n, err := db.PruneAudit(ctx, 90*24*time.Hour)
	if err != nil || n != pruneBatch+7 {
		t.Fatalf("pruned %d, %v", n, err)
	}
	left, err := db.AuditLog(ctx, "shop", 0, 10)
	if err != nil || len(left) != 1 || left[0].Action != "tenant.create" {
		t.Fatalf("left = %+v, %v", left, err)
	}
	if n, err := db.PruneAudit(ctx, 90*24*time.Hour); err != nil || n != 0 {
		t.Fatalf("second prune = %d, %v", n, err)
	}
}

func TestListenSeesChanges(t *testing.T) {
	db := testDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var calls atomic.Int32
	changed := make(chan struct{}, 10)
	go db.Listen(ctx, testLogger(), func() {
		calls.Add(1)
		changed <- struct{}{}
	})
	// The first call comes right after connecting.
	waitFor(t, changed)
	mustCreateTenant(t, db, "shop", "api.shop.example")
	waitFor(t, changed)
	if calls.Load() < 2 {
		t.Fatalf("calls = %d", calls.Load())
	}
}

func waitFor(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out")
	}
}

func TestAccounts(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	mustCreateTenant(t, db, "shop", "api.shop.example")

	created, err := db.EnsureSuperadmin(ctx, "Root@Example.com", "a long enough password")
	if err != nil || !created {
		t.Fatalf("bootstrap = %v, %v", created, err)
	}
	if created, err := db.EnsureSuperadmin(ctx, "root@example.com", "another long password"); err != nil || created {
		t.Fatalf("second bootstrap = %v, %v", created, err)
	}
	root, hash, err := db.UserByEmail(ctx, "root@example.com")
	if err != nil || !root.Superadmin || !CheckPassword(hash, "a long enough password") {
		t.Fatalf("root = %+v, %v", root, err)
	}

	alice, err := db.SetMember(ctx, "shop", "alice@example.com", "Alice", RoleOwner, "alice password 1", "root")
	if err != nil || alice.Role != RoleOwner {
		t.Fatalf("set member = %+v, %v", alice, err)
	}
	if _, err := db.SetMember(ctx, "shop", "bob@example.com", "", RoleViewer, "", "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetMember(ctx, "shop", "not an email", "", RoleViewer, "", "alice"); !errors.As(err, new(*InvalidError)) {
		t.Fatalf("bad email: %v", err)
	}
	// Re-adding an existing user must not change their password.
	if _, err := db.SetMember(ctx, "shop", "alice@example.com", "", RoleOwner, "attacker password", "mallory"); err != nil {
		t.Fatal(err)
	}
	_, hash, _ = db.UserByEmail(ctx, "alice@example.com")
	if !CheckPassword(hash, "alice password 1") {
		t.Fatal("existing user's password was replaced")
	}

	// The last owner cannot leave or be demoted.
	if _, err := db.SetMember(ctx, "shop", "alice@example.com", "", RoleAdmin, "", "alice"); !errors.Is(err, ErrLastOwner) {
		t.Fatalf("demote last owner: %v", err)
	}
	if err := db.RemoveMember(ctx, "shop", alice.UserID, "alice"); !errors.Is(err, ErrLastOwner) {
		t.Fatalf("remove last owner: %v", err)
	}
	members, err := db.Members(ctx, "shop")
	if err != nil || len(members) != 2 {
		t.Fatalf("members = %+v, %v", members, err)
	}
	roles, err := db.Memberships(ctx, alice.UserID)
	if err != nil || roles["shop"] != RoleOwner {
		t.Fatalf("roles = %v, %v", roles, err)
	}

	// Keys.
	secret, key, err := db.CreateAPIKey(ctx, "shop", "ci", RoleAdmin, 0, "alice")
	if err != nil || !strings.HasPrefix(secret, APIKeyPrefix) || !strings.HasPrefix(secret, key.Prefix) {
		t.Fatalf("create key = %q %+v %v", secret, key, err)
	}
	got, err := db.AuthenticateAPIKey(ctx, secret)
	if err != nil || got.ID != key.ID || got.Role != RoleAdmin {
		t.Fatalf("auth key = %+v, %v", got, err)
	}
	if _, err := db.AuthenticateAPIKey(ctx, secret+"x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("wrong key: %v", err)
	}
	if _, _, err := db.CreateAPIKey(ctx, "shop", "x", RoleOwner, 0, "alice"); !errors.As(err, new(*InvalidError)) {
		t.Fatalf("owner key: %v", err)
	}
	if err := db.RevokeAPIKey(ctx, "shop", key.ID, "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AuthenticateAPIKey(ctx, secret); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoked key: %v", err)
	}
	short, _, err := db.CreateAPIKey(ctx, "shop", "short", RoleViewer, time.Millisecond, "alice")
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	if _, err := db.AuthenticateAPIKey(ctx, short); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired key: %v", err)
	}

	// Live keys are capped; revoked and expired ones do not count.
	for i := 0; ; i++ {
		_, _, err := db.CreateAPIKey(ctx, "shop", fmt.Sprintf("bulk %d", i), RoleViewer, 0, "alice")
		if errors.As(err, new(*InvalidError)) {
			// The first key was revoked and the short one expired.
			if i != maxAPIKeys {
				t.Fatalf("cap hit after %d more keys, want %d", i, maxAPIKeys)
			}
			break
		}
		if err != nil || i > maxAPIKeys {
			t.Fatalf("bulk key %d: %v", i, err)
		}
	}
	if _, _, err := db.CreateAPIKey(ctx, "nope", "x", RoleViewer, 0, "alice"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("key for a missing tenant: %v", err)
	}

	// Sessions.
	tok, s, err := db.CreateSession(ctx, alice.UserID, time.Hour)
	if err != nil || s.User.Email != "alice@example.com" || s.CSRFToken == "" {
		t.Fatalf("session = %+v, %v", s, err)
	}
	back, err := db.SessionByToken(ctx, tok)
	if err != nil || back.User.ID != alice.UserID || back.CSRFToken != s.CSRFToken {
		t.Fatalf("session lookup = %+v, %v", back, err)
	}
	// A new password signs out every session.
	if err := db.SetPassword(ctx, alice.UserID, "a brand new password", "alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SessionByToken(ctx, tok); !errors.Is(err, ErrNotFound) {
		t.Fatalf("session after password change: %v", err)
	}
	if err := db.SetPassword(ctx, alice.UserID, "short", "alice"); !errors.As(err, new(*InvalidError)) {
		t.Fatalf("short password: %v", err)
	}
	if _, _, err := db.CreateSession(ctx, alice.UserID, -time.Second); err != nil {
		t.Fatal(err)
	}
	if n, err := db.DeleteExpiredSessions(ctx); err != nil || n != 1 {
		t.Fatalf("expired sessions = %d, %v", n, err)
	}

	// SSO: an invited email links on first login, then the subject wins.
	u, err := db.FindOrLinkOIDCUser(ctx, "idp|123", "Bob@Example.com")
	if err != nil || u.Email != "bob@example.com" || !u.SSO {
		t.Fatalf("sso link = %+v, %v", u, err)
	}
	u, err = db.FindOrLinkOIDCUser(ctx, "idp|123", "changed@example.com")
	if err != nil || u.Email != "bob@example.com" {
		t.Fatalf("sso by subject = %+v, %v", u, err)
	}
	if _, err := db.FindOrLinkOIDCUser(ctx, "idp|999", "stranger@example.com"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("uninvited sso: %v", err)
	}
	// A second identity cannot take over an account already linked.
	if _, err := db.FindOrLinkOIDCUser(ctx, "idp|456", "bob@example.com"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("relink: %v", err)
	}
}

func TestPasswords(t *testing.T) {
	h, err := HashPassword("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if !CheckPassword(h, "correct horse battery") || CheckPassword(h, "correct horse battery!") {
		t.Fatal("password check is wrong")
	}
	h2, _ := HashPassword("correct horse battery")
	if h == h2 {
		t.Fatal("hashes must be salted")
	}
	for _, bad := range []string{"", "plain", "$argon2id$v=19$m=999999999,t=1,p=1$c2FsdA$a2V5", "$bcrypt$x$y$z$w"} {
		if CheckPassword(bad, "x") {
			t.Fatalf("accepted %q", bad)
		}
	}
	if _, err := HashPassword("short"); err == nil {
		t.Fatal("short password accepted")
	}
}

func TestRoles(t *testing.T) {
	if !RoleOwner.AtLeast(RoleAdmin) || RoleViewer.AtLeast(RoleAnalyst) || RoleNone.AtLeast(RoleViewer) || RoleOwner.AtLeast(RoleNone) {
		t.Fatal("role order is wrong")
	}
}
