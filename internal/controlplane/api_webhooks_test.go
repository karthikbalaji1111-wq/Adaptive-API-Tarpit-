package controlplane

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/alerts"
)

func TestWebhookAPI(t *testing.T) {
	e := newEnv(t, nil)
	admin := e.bearer(adminToken)
	admin.do("POST", "/v1/tenants", shopInput(), http.StatusCreated, nil)

	var key struct{ Secret string }
	admin.do("POST", "/v1/tenants/shop/keys", map[string]any{"name": "ci", "role": "analyst"}, http.StatusCreated, &key)
	analyst := e.bearer(key.Secret)
	analyst.do("GET", "/v1/tenants/shop/webhooks", nil, http.StatusForbidden, nil)

	// No sender yet, and the receiver below is plain http on loopback.
	admin.do("POST", "/v1/tenants/shop/webhooks", map[string]any{"url": "http://127.0.0.1:1/hook"}, http.StatusUnprocessableEntity, nil)
	e.api.cfg.WebhookRules = WebhookRules{AllowInsecure: true}

	var got []byte
	var sig string
	rcv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, _ = io.ReadAll(r.Body)
		sig = r.Header.Get(alerts.SignatureHeader)
	}))
	defer rcv.Close()

	var created struct {
		Webhook WebhookInfo
		Secret  string
	}
	admin.do("POST", "/v1/tenants/shop/webhooks", map[string]any{"url": rcv.URL, "events": []string{"chain.detected"}}, http.StatusCreated, &created)
	path := "/v1/tenants/shop/webhooks/" + created.Webhook.ID
	var fresh []WebhookInfo
	admin.do("GET", "/v1/tenants/shop/webhooks", nil, http.StatusOK, &fresh)
	if len(fresh) != 1 || fresh[0].LastDelivery != nil {
		t.Fatalf("a new webhook has a last delivery: %+v", fresh)
	}
	admin.do("POST", path+"/test", nil, http.StatusServiceUnavailable, nil)

	e.api.cfg.AlertSender = alerts.NewSender(alerts.SenderConfig{AllowPrivate: true, Attempts: 1})
	var ping struct {
		OK     bool
		Status int
	}
	admin.do("POST", path+"/test", nil, http.StatusOK, &ping)
	if !ping.OK || ping.Status != http.StatusOK {
		t.Fatalf("ping = %+v", ping)
	}
	if err := alerts.Verify([]byte(created.Secret), sig, got, time.Now(), alerts.DefaultTolerance); err != nil {
		t.Fatalf("receiver could not verify the ping: %v", err)
	}

	// By default the old secret keeps signing for a day beside the new one.
	var rotated struct {
		Secret         string
		OldSecretUntil *time.Time `json:"old_secret_until"`
	}
	admin.do("POST", path+"/rotate", nil, http.StatusOK, &rotated)
	if rotated.OldSecretUntil == nil || time.Until(*rotated.OldSecretUntil) < 23*time.Hour {
		t.Fatalf("rotated = %+v", rotated)
	}
	admin.do("POST", path+"/test", nil, http.StatusOK, nil)
	for _, s := range []string{rotated.Secret, created.Secret} {
		if err := alerts.Verify([]byte(s), sig, got, time.Now(), alerts.DefaultTolerance); err != nil {
			t.Fatalf("secret %s: %v", s[:10], err)
		}
	}
	admin.do("POST", path+"/rotate", map[string]any{"keep_old_secret_seconds": 0}, http.StatusOK, &rotated)
	if rotated.OldSecretUntil != nil {
		t.Fatalf("rotate now = %+v", rotated)
	}
	admin.do("POST", path+"/rotate", map[string]any{"keep_old_secret_seconds": 30 * 86400}, http.StatusUnprocessableEntity, nil)
	admin.do("POST", path+"/rotate", map[string]any{"keep": 1}, http.StatusBadRequest, nil)

	var ds []DeliveryInfo
	admin.do("GET", path+"/deliveries", nil, http.StatusOK, &ds)
	if len(ds) != 2 || ds[0].EventType != alerts.EventPing {
		t.Fatalf("deliveries = %+v", ds)
	}
	for range pingsPerMinute - 2 {
		admin.do("POST", path+"/test", nil, http.StatusOK, nil)
	}
	admin.do("POST", path+"/test", nil, http.StatusTooManyRequests, nil)

	var patched WebhookInfo
	admin.do("PATCH", path, map[string]any{"min_score": 95, "disabled": true}, http.StatusOK, &patched)
	if patched.MinScore != 95 || !patched.Disabled || patched.URL != rcv.URL {
		t.Fatalf("patched = %+v", patched)
	}
	admin.do("PATCH", path, map[string]any{"events": []string{"nope"}}, http.StatusUnprocessableEntity, nil)
	admin.do("PATCH", path, map[string]any{"secret": "mine"}, http.StatusBadRequest, nil)

	var list []WebhookInfo
	admin.do("GET", "/v1/tenants/shop/webhooks", nil, http.StatusOK, &list)
	if len(list) != 1 || list[0].ID != created.Webhook.ID {
		t.Fatalf("list = %+v", list)
	}
	if ld := list[0].LastDelivery; ld == nil || !ld.OK || ld.Status != http.StatusOK || time.Since(ld.At) > time.Minute {
		t.Fatalf("last delivery = %+v", ld)
	}
	admin.do("DELETE", path, nil, http.StatusNoContent, nil)
	admin.do("DELETE", path, nil, http.StatusNotFound, nil)
	admin.do("POST", path+"/test", nil, http.StatusNotFound, nil)
}
