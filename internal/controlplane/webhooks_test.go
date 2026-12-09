package controlplane

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/alerts"
)

func ptr[T any](v T) *T { return &v }

func TestWebhookLifecycle(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	mustCreateTenant(t, db, "shop", "shop.example.com")
	rules := WebhookRules{}

	secret, w, err := db.CreateWebhook(ctx, "shop", WebhookInput{URL: ptr("https://hooks.example.com/a")}, rules, "ana")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(secret, WebhookSecretPrefix) || w.MinScore != alerts.DefaultMinScore || len(w.Events) != len(alerts.EventTypes) {
		t.Fatalf("defaults: %q %+v", secret, w)
	}

	full, err := db.Webhook(ctx, "shop", w.ID)
	if err != nil || string(full.Secret) != secret {
		t.Fatalf("webhook with secret: %+v %v", full, err)
	}
	if _, err := db.Webhook(ctx, "other", w.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("another tenant can read the webhook: %v", err)
	}

	up, err := db.UpdateWebhook(ctx, "shop", w.ID, WebhookInput{Events: &[]string{alerts.EventChainDetected}, MinScore: ptr[float32](90)}, rules, "ana")
	if err != nil || up.MinScore != 90 || len(up.Events) != 1 || up.URL != w.URL {
		t.Fatalf("update: %+v %v", up, err)
	}

	if w.Format != alerts.FormatJSON {
		t.Errorf("default format: %q", w.Format)
	}
	slack, err := db.UpdateWebhook(ctx, "shop", w.ID, WebhookInput{Format: ptr(alerts.FormatSlack)}, rules, "ana")
	if err != nil || slack.Format != alerts.FormatSlack {
		t.Fatalf("format: %+v %v", slack, err)
	}
	if full, _ := db.Webhook(ctx, "shop", w.ID); full.Format != alerts.FormatSlack {
		t.Errorf("format not read back: %q", full.Format)
	}

	// A rotation with a grace period keeps the old secret signing.
	newSecret, until, err := db.RotateWebhookSecret(ctx, "shop", w.ID, time.Hour, "ana")
	if err != nil || newSecret == secret || until == nil || time.Until(*until) < 59*time.Minute {
		t.Fatalf("rotate: %v %v", until, err)
	}
	hooks, err := db.ActiveWebhooks(ctx)
	if err != nil || len(hooks) != 1 || string(hooks[0].Secret) != newSecret || string(hooks[0].OldSecret) != secret ||
		hooks[0].MinScore != 90 || hooks[0].Format != alerts.FormatSlack {
		t.Fatalf("active: %+v %v", hooks, err)
	}
	if full, _ := db.Webhook(ctx, "shop", w.ID); string(full.OldSecret) != secret {
		t.Errorf("old secret not read back for test deliveries")
	}
	if list, _ := db.Webhooks(ctx, "shop"); len(list) != 1 || list[0].OldSecretUntil == nil {
		t.Errorf("list does not say when the old secret stops: %+v", list)
	}

	// Once the grace period is over the old secret is not used.
	if _, err := db.pool.Exec(ctx, `UPDATE webhooks SET old_secret_until = now() - interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	if hooks, _ := db.ActiveWebhooks(ctx); len(hooks) != 1 || hooks[0].OldSecret != nil {
		t.Errorf("an expired old secret is still used: %+v", hooks)
	}

	// Without a grace period the old secret stops at once.
	newest, until, err := db.RotateWebhookSecret(ctx, "shop", w.ID, 0, "ana")
	if err != nil || until != nil {
		t.Fatalf("rotate now: %v %v", until, err)
	}
	if hooks, _ := db.ActiveWebhooks(ctx); string(hooks[0].Secret) != newest || hooks[0].OldSecret != nil {
		t.Errorf("rotate now: %+v", hooks)
	}
	if _, _, err := db.RotateWebhookSecret(ctx, "shop", w.ID, MaxSecretGrace+time.Second, "ana"); !errors.As(err, new(*InvalidError)) {
		t.Errorf("too long a grace: %v", err)
	}
	if _, err := db.UpdateWebhook(ctx, "shop", w.ID, WebhookInput{Disabled: ptr(true)}, rules, "ana"); err != nil {
		t.Fatal(err)
	}
	if hooks, _ := db.ActiveWebhooks(ctx); len(hooks) != 0 {
		t.Errorf("disabled webhook is still active")
	}

	log, err := db.AuditLog(ctx, "shop", 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	var actions []string
	for _, e := range log {
		actions = append(actions, e.Action)
	}
	if got := strings.Join(actions, ","); !strings.Contains(got, "webhook.create") || !strings.Contains(got, "webhook.rotate_secret") {
		t.Errorf("audit: %s", got)
	}

	if err := db.DeleteWebhook(ctx, "shop", w.ID, "ana"); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteWebhook(ctx, "shop", w.ID, "ana"); !errors.Is(err, ErrNotFound) {
		t.Errorf("second delete: %v", err)
	}
}

func TestWebhookValidation(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	mustCreateTenant(t, db, "shop", "shop.example.com")

	bad := []WebhookInput{
		{URL: ptr("http://hooks.example.com")},
		{URL: ptr("https://hooks.example.com"), Events: &[]string{}},
		{URL: ptr("https://hooks.example.com"), Events: &[]string{"client.everything"}},
		{URL: ptr("https://hooks.example.com"), MinScore: ptr[float32](101)},
		{URL: ptr("https://hooks.example.com"), Format: ptr("xml")},
	}
	for _, in := range bad {
		var inv *InvalidError
		if _, _, err := db.CreateWebhook(ctx, "shop", in, WebhookRules{}, "ana"); !errors.As(err, &inv) {
			t.Errorf("%+v: got %v", in, err)
		}
	}
	if _, _, err := db.CreateWebhook(ctx, "shop", WebhookInput{URL: ptr("http://localhost:9000")}, WebhookRules{AllowInsecure: true}, "ana"); err != nil {
		t.Errorf("insecure allowed: %v", err)
	}
	if _, _, err := db.CreateWebhook(ctx, "nope", WebhookInput{URL: ptr("https://hooks.example.com")}, WebhookRules{}, "ana"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing tenant: %v", err)
	}
	for range maxWebhooks - 1 {
		if _, _, err := db.CreateWebhook(ctx, "shop", WebhookInput{URL: ptr("https://hooks.example.com")}, WebhookRules{}, "ana"); err != nil {
			t.Fatal(err)
		}
	}
	var inv *InvalidError
	if _, _, err := db.CreateWebhook(ctx, "shop", WebhookInput{URL: ptr("https://hooks.example.com")}, WebhookRules{}, "ana"); !errors.As(err, &inv) {
		t.Errorf("cap: %v", err)
	}
}

func TestAlertClaimsAndDeliveries(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	mustCreateTenant(t, db, "shop", "shop.example.com")
	_, w, err := db.CreateWebhook(ctx, "shop", WebhookInput{URL: ptr("https://hooks.example.com")}, WebhookRules{}, "ana")
	if err != nil {
		t.Fatal(err)
	}

	ok, err := db.ClaimAlert(ctx, w.ID, "client.flagged:bot", time.Hour)
	if err != nil || !ok {
		t.Fatalf("first claim: %v %v", ok, err)
	}
	if ok, _ := db.ClaimAlert(ctx, w.ID, "client.flagged:bot", time.Hour); ok {
		t.Error("claimed twice within the cooldown")
	}
	if ok, _ := db.ClaimAlert(ctx, w.ID, "client.flagged:bot", time.Nanosecond); !ok {
		t.Error("claim after the cooldown was refused")
	}
	if err := db.ReleaseAlert(ctx, w.ID, "client.flagged:bot"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := db.ClaimAlert(ctx, w.ID, "client.flagged:bot", time.Hour); !ok {
		t.Error("claim after release was refused")
	}

	d := alerts.Delivery{WebhookID: w.ID, TenantID: "shop", EventID: "e1", EventType: alerts.EventPing, At: time.Now(),
		Result: alerts.Result{Status: 503, Attempts: 3, Err: "receiver answered 503", Took: 1500 * time.Millisecond}}
	if err := db.RecordDelivery(ctx, d); err != nil {
		t.Fatal(err)
	}
	got, err := db.WebhookDeliveries(ctx, "shop", w.ID, 10)
	if err != nil || len(got) != 1 || got[0].Status != 503 || got[0].Attempts != 3 || got[0].DurationMS != 1500 {
		t.Fatalf("deliveries: %+v %v", got, err)
	}
	if _, err := db.WebhookDeliveries(ctx, "other", w.ID, 10); !errors.Is(err, ErrNotFound) {
		t.Errorf("another tenant read deliveries: %v", err)
	}

	// A delivery for a webhook deleted mid round is dropped quietly.
	if err := db.DeleteWebhook(ctx, "shop", w.ID, "ana"); err != nil {
		t.Fatal(err)
	}
	if err := db.RecordDelivery(ctx, d); err != nil {
		t.Errorf("record for a deleted webhook: %v", err)
	}
	if _, err := db.PruneAlerts(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestAlertLeaderIsExclusive(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	a, b := db.AlertLeader(), db.AlertLeader()
	if ok, err := a.Lead(ctx); err != nil || !ok {
		t.Fatalf("a: %v %v", ok, err)
	}
	if ok, err := a.Lead(ctx); err != nil || !ok {
		t.Fatalf("a again: %v %v", ok, err)
	}
	if ok, _ := b.Lead(ctx); ok {
		t.Fatal("both lead")
	}
	a.Release()
	if ok, err := b.Lead(ctx); err != nil || !ok {
		t.Fatalf("b after release: %v %v", ok, err)
	}
	b.Release()
}

// When the leader's connection dies, as it does when its replica's host
// goes away, Postgres frees the lock and another replica takes over. The
// old leader notices on its next try and steps down.
func TestAlertLeaderFailsOver(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	a, b := db.AlertLeader(), db.AlertLeader()
	if ok, err := a.Lead(ctx); err != nil || !ok {
		t.Fatalf("a: %v %v", ok, err)
	}
	pid := a.conn.Conn().PgConn().PID()
	var killed bool
	if err := db.pool.QueryRow(ctx, `SELECT pg_terminate_backend($1)`, pid).Scan(&killed); err != nil || !killed {
		t.Fatalf("terminate: %v %v", killed, err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		ok, err := b.Lead(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("b never took over")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if ok, _ := a.Lead(ctx); ok {
		t.Fatal("a still thinks it leads")
	}
	b.Release()
	if ok, err := a.Lead(ctx); err != nil || !ok {
		t.Fatalf("a after b let go: %v %v", ok, err)
	}
	a.Release()
}
