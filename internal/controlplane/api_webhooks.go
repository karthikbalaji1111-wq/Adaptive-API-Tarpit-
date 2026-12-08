package controlplane

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/alerts"
)

// pingTimeout caps a test delivery, retries included, so the caller is
// not kept waiting on a slow receiver.
const pingTimeout = 15 * time.Second

// pingsPerMinute caps test deliveries per webhook, so the button cannot be
// used to flood someone else's endpoint.
const pingsPerMinute = 5

func (a *API) listWebhooks(w http.ResponseWriter, r *http.Request, _ *principal, id string) {
	hooks, err := a.db.Webhooks(r.Context(), id)
	if err != nil {
		a.internalError(w, "webhooks", err)
		return
	}
	if hooks == nil {
		hooks = []WebhookInfo{}
	}
	writeJSON(w, http.StatusOK, hooks)
}

// createWebhook returns the signing secret once.
func (a *API) createWebhook(w http.ResponseWriter, r *http.Request, p *principal, id string) {
	var in WebhookInput
	if !readJSON(w, r, &in) {
		return
	}
	secret, hook, err := a.db.CreateWebhook(r.Context(), id, in, a.cfg.WebhookRules, p.actor)
	if err != nil {
		a.storeError(w, "create webhook", err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"webhook": hook, "secret": secret})
}

func (a *API) patchWebhook(w http.ResponseWriter, r *http.Request, p *principal, id string) {
	var in WebhookInput
	if !readJSON(w, r, &in) {
		return
	}
	hook, err := a.db.UpdateWebhook(r.Context(), id, r.PathValue("webhook"), in, a.cfg.WebhookRules, p.actor)
	if err != nil {
		a.storeError(w, "update webhook", err)
		return
	}
	writeJSON(w, http.StatusOK, hook)
}

func (a *API) deleteWebhook(w http.ResponseWriter, r *http.Request, p *principal, id string) {
	if err := a.db.DeleteWebhook(r.Context(), id, r.PathValue("webhook"), p.actor); err != nil {
		a.storeError(w, "delete webhook", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// defaultSecretGrace is how long a replaced secret keeps signing when the
// caller does not say.
const defaultSecretGrace = 24 * time.Hour

// rotateWebhook returns the new signing secret once. The body is optional:
// {"keep_old_secret_seconds": N} sets how long the old one keeps signing.
func (a *API) rotateWebhook(w http.ResponseWriter, r *http.Request, p *principal, id string) {
	body, ok := readBody(w, r)
	if !ok {
		return
	}
	in := struct {
		KeepOldSecretSeconds *float64 `json:"keep_old_secret_seconds"`
	}{}
	if len(bytes.TrimSpace(body)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&in); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
			return
		}
	}
	grace := defaultSecretGrace
	if in.KeepOldSecretSeconds != nil {
		grace = time.Duration(*in.KeepOldSecretSeconds * float64(time.Second))
	}
	secret, until, err := a.db.RotateWebhookSecret(r.Context(), id, r.PathValue("webhook"), grace, p.actor)
	if err != nil {
		a.storeError(w, "rotate webhook secret", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"secret": secret, "old_secret_until": until})
}

func (a *API) webhookDeliveries(w http.ResponseWriter, r *http.Request, _ *principal, id string) {
	limit, ok := queryLimit(w, r, 50)
	if !ok {
		return
	}
	ds, err := a.db.WebhookDeliveries(r.Context(), id, r.PathValue("webhook"), limit)
	if err != nil {
		a.storeError(w, "webhook deliveries", err)
		return
	}
	if ds == nil {
		ds = []DeliveryInfo{}
	}
	writeJSON(w, http.StatusOK, ds)
}

// pingWebhook sends a test message now, so people can check their
// receiver before a real alert depends on it.
func (a *API) pingWebhook(w http.ResponseWriter, r *http.Request, _ *principal, id string) {
	if a.cfg.AlertSender == nil {
		writeError(w, http.StatusServiceUnavailable, "alerts are not set up on this control plane")
		return
	}
	hook, err := a.db.Webhook(r.Context(), id, r.PathValue("webhook"))
	if err != nil {
		a.storeError(w, "webhook", err)
		return
	}
	if wait := a.pings.take("hook:" + hook.ID); wait > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		writeError(w, http.StatusTooManyRequests, "too many test deliveries, try again in a minute")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), pingTimeout)
	defer cancel()
	msg := alerts.Message{ID: alerts.NewID(), Type: alerts.EventPing, Tenant: id, At: time.Now().UTC(),
		Data: map[string]string{"message": "Test delivery from the tarpit control plane."}}
	res := a.cfg.AlertSender.Send(ctx, hook, msg)
	d := alerts.Delivery{WebhookID: hook.ID, TenantID: id, EventID: msg.ID, EventType: msg.Type, At: msg.At, Result: res}
	if err := a.db.RecordDelivery(context.WithoutCancel(r.Context()), d); err != nil {
		a.log.Warn("could not record test delivery", "err", err)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": res.OK(), "status": res.Status, "attempts": res.Attempts, "error": res.Err,
		"duration_ms": float64(res.Took.Microseconds()) / 1000,
	})
}
