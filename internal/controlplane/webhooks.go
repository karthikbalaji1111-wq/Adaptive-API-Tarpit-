package controlplane

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/alerts"
)

// WebhookSecretPrefix starts every webhook secret, so one is easy to spot
// if it leaks into a log or a repository.
const WebhookSecretPrefix = "whsec_"

// maxWebhooks caps webhooks per tenant.
const maxWebhooks = 10

// alertRetention is how long delivery records and alert claims are kept.
const alertRetention = 7 * 24 * time.Hour

// WebhookInfo is a webhook without its secret.
type WebhookInfo struct {
	ID        string    `json:"id"`
	TenantID  string    `json:"tenant_id"`
	URL       string    `json:"url"`
	Events    []string  `json:"events"`
	MinScore  float32   `json:"min_score"`
	Format    string    `json:"format"`
	Disabled  bool      `json:"disabled"`
	CreatedBy string    `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
	// OldSecretUntil is when a replaced secret stops signing deliveries,
	// if one still does.
	OldSecretUntil *time.Time `json:"old_secret_until,omitempty"`
	// LastDelivery is the latest delivery, filled in only when listing.
	LastDelivery *LastDelivery `json:"last_delivery,omitempty" db:"-"`
}

// LastDelivery says how a webhook's latest delivery went.
type LastDelivery struct {
	At     time.Time `json:"at"`
	OK     bool      `json:"ok"`
	Status int32     `json:"status"`
	Error  string    `json:"error,omitempty"`
}

const webhookColumns = `id::text, tenant_id, url, events, min_score, format, disabled, created_by, created_at,
	CASE WHEN old_secret_until > now() THEN old_secret_until END`

// fields lists where each of webhookColumns is scanned to.
func (w *WebhookInfo) fields() []any {
	return []any{&w.ID, &w.TenantID, &w.URL, &w.Events, &w.MinScore, &w.Format, &w.Disabled, &w.CreatedBy, &w.CreatedAt, &w.OldSecretUntil}
}

// liveOldSecret is the replaced secret while it still signs, else NULL.
const liveOldSecret = `CASE WHEN old_secret_until > now() THEN old_secret END` //nolint:gosec // a SQL expression, not a credential

// WebhookInput is what can be set on a webhook. Nil fields keep their
// current value on update.
type WebhookInput struct {
	URL      *string   `json:"url"`
	Events   *[]string `json:"events"`
	MinScore *float32  `json:"min_score"`
	Format   *string   `json:"format"`
	Disabled *bool     `json:"disabled"`
}

// apply copies the fields that are set onto w.
func (in WebhookInput) apply(w *WebhookInfo) {
	if in.URL != nil {
		w.URL = *in.URL
	}
	if in.Events != nil {
		w.Events = *in.Events
	}
	if in.MinScore != nil {
		w.MinScore = *in.MinScore
	}
	if in.Format != nil {
		w.Format = *in.Format
	}
	if in.Disabled != nil {
		w.Disabled = *in.Disabled
	}
}

// WebhookRules says what the store accepts.
type WebhookRules struct {
	// AllowInsecure allows plain http URLs, for local testing.
	AllowInsecure bool
}

func (r WebhookRules) check(w *WebhookInfo) error {
	if err := alerts.CheckURL(w.URL, r.AllowInsecure); err != nil {
		return invalid(err)
	}
	if len(w.Events) == 0 {
		return invalid(errors.New("pick at least one event"))
	}
	for _, e := range w.Events {
		if !slices.Contains(alerts.EventTypes, e) {
			return invalid(fmt.Errorf("unknown event %q, known events are %v", e, alerts.EventTypes))
		}
	}
	slices.Sort(w.Events)
	w.Events = slices.Compact(w.Events)
	if w.Format == "" {
		w.Format = alerts.FormatJSON
	}
	if !alerts.ValidFormat(w.Format) {
		return invalid(fmt.Errorf("format must be one of %v", alerts.Formats))
	}
	if w.MinScore < 0 || w.MinScore > 100 {
		return invalid(errors.New("min_score must be between 0 and 100"))
	}
	return nil
}

// CreateWebhook adds a webhook and returns its secret. This is the only
// time the secret is shown.
func (db *DB) CreateWebhook(ctx context.Context, tenantID string, in WebhookInput, rules WebhookRules, actor string) (string, WebhookInfo, error) {
	w := WebhookInfo{TenantID: tenantID, MinScore: alerts.DefaultMinScore, Events: alerts.EventTypes, Format: alerts.FormatJSON}
	in.apply(&w)
	if err := rules.check(&w); err != nil {
		return "", WebhookInfo{}, err
	}
	tok, err := newToken()
	if err != nil {
		return "", WebhookInfo{}, err
	}
	secret := WebhookSecretPrefix + tok
	err = pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		// The tenant row lock keeps two creates from both passing the cap.
		var n int
		if err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM webhooks WHERE tenant_id = t.id) FROM tenants t WHERE t.id = $1 FOR UPDATE`, tenantID).Scan(&n); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if n >= maxWebhooks {
			return invalid(fmt.Errorf("a tenant can have at most %d webhooks", maxWebhooks))
		}
		err := tx.QueryRow(ctx, `INSERT INTO webhooks (tenant_id, url, events, min_score, format, secret, disabled, created_by)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8) RETURNING `+webhookColumns,
			tenantID, w.URL, w.Events, w.MinScore, w.Format, secret, w.Disabled, actor).
			Scan(w.fields()...)
		if err != nil {
			return err
		}
		return audit(ctx, tx, tenantID, actor, "webhook.create", w.ID, map[string]any{"url": w.URL, "events": w.Events, "min_score": w.MinScore, "format": w.Format})
	})
	if err != nil {
		return "", WebhookInfo{}, wrapStoreErr("create webhook", err)
	}
	return secret, w, nil
}

// Webhooks lists a tenant's webhooks.
func (db *DB) Webhooks(ctx context.Context, tenantID string) ([]WebhookInfo, error) {
	rows, err := db.pool.Query(ctx, `SELECT `+webhookColumns+` FROM webhooks WHERE tenant_id = $1 ORDER BY created_at`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("list webhooks: %w", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[WebhookInfo])
	if err != nil {
		return nil, fmt.Errorf("list webhooks: %w", err)
	}
	if len(out) == 0 {
		return out, nil
	}
	// The latest delivery of each, one index lookup per webhook.
	rows, err = db.pool.Query(ctx, `SELECT DISTINCT ON (d.webhook_id) d.webhook_id::text, d.at, d.status, d.error
		FROM webhook_deliveries d JOIN webhooks w ON w.id = d.webhook_id
		WHERE w.tenant_id = $1 ORDER BY d.webhook_id, d.id DESC`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("list webhooks: %w", err)
	}
	last := map[string]*LastDelivery{}
	var id string
	var d LastDelivery
	_, err = pgx.ForEachRow(rows, []any{&id, &d.At, &d.Status, &d.Error}, func() error {
		ld := d
		ld.OK = d.Error == "" && d.Status >= 200 && d.Status < 300
		last[id] = &ld
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list webhooks: %w", err)
	}
	for i := range out {
		out[i].LastDelivery = last[out[i].ID]
	}
	return out, nil
}

// Webhook returns one webhook with its secret, ready to send to.
func (db *DB) Webhook(ctx context.Context, tenantID, id string) (alerts.Webhook, error) {
	var w alerts.Webhook
	var secret string
	var score float32
	var old *string
	err := db.pool.QueryRow(ctx, `SELECT id::text, tenant_id, url, events, min_score, format, secret, `+liveOldSecret+` FROM webhooks
		WHERE id::text = $1 AND tenant_id = $2`, id, tenantID).Scan(&w.ID, &w.TenantID, &w.URL, &w.Events, &score, &w.Format, &secret, &old)
	if errors.Is(err, pgx.ErrNoRows) {
		return w, ErrNotFound
	}
	if err != nil {
		return w, fmt.Errorf("webhook: %w", err)
	}
	w.MinScore = float64(score)
	w.Secret = []byte(secret)
	if old != nil {
		w.OldSecret = []byte(*old)
	}
	return w, nil
}

// UpdateWebhook changes the fields set in in.
func (db *DB) UpdateWebhook(ctx context.Context, tenantID, id string, in WebhookInput, rules WebhookRules, actor string) (WebhookInfo, error) {
	var w WebhookInfo
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `SELECT `+webhookColumns+` FROM webhooks WHERE id::text = $1 AND tenant_id = $2 FOR UPDATE`, id, tenantID).
			Scan(w.fields()...)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		in.apply(&w)
		if err := rules.check(&w); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE webhooks SET url = $3, events = $4, min_score = $5, format = $6, disabled = $7
			WHERE id::text = $1 AND tenant_id = $2`, id, tenantID, w.URL, w.Events, w.MinScore, w.Format, w.Disabled); err != nil {
			return err
		}
		return audit(ctx, tx, tenantID, actor, "webhook.update", id, map[string]any{
			"url": w.URL, "events": w.Events, "min_score": w.MinScore, "format": w.Format, "disabled": w.Disabled})
	})
	if err != nil {
		return WebhookInfo{}, wrapStoreErr("update webhook", err)
	}
	return w, nil
}

// MaxSecretGrace is the longest a replaced secret may keep signing.
const MaxSecretGrace = 7 * 24 * time.Hour

// RotateWebhookSecret gives a webhook a new secret and returns it. The
// current secret keeps signing deliveries, beside the new one, for grace,
// and the returned time says until when. With no grace it stops at once.
// A secret replaced earlier and still in its grace period is dropped.
func (db *DB) RotateWebhookSecret(ctx context.Context, tenantID, id string, grace time.Duration, actor string) (string, *time.Time, error) {
	if grace < 0 || grace > MaxSecretGrace {
		return "", nil, invalid(fmt.Errorf("the old secret can be kept for at most %s", MaxSecretGrace))
	}
	tok, err := newToken()
	if err != nil {
		return "", nil, err
	}
	secret := WebhookSecretPrefix + tok
	var until *time.Time
	err = pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `UPDATE webhooks SET
				old_secret = CASE WHEN $4 > 0 THEN secret END,
				old_secret_until = CASE WHEN $4 > 0 THEN now() + make_interval(secs => $4) END,
				secret = $3
			WHERE id::text = $1 AND tenant_id = $2 RETURNING old_secret_until`, id, tenantID, secret, grace.Seconds()).Scan(&until)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		return audit(ctx, tx, tenantID, actor, "webhook.rotate_secret", id, map[string]any{"grace_seconds": grace.Seconds()})
	})
	if err != nil {
		return "", nil, wrapStoreErr("rotate webhook secret", err)
	}
	return secret, until, nil
}

// DeleteWebhook removes a webhook with its history.
func (db *DB) DeleteWebhook(ctx context.Context, tenantID, id, actor string) error {
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `DELETE FROM webhooks WHERE id::text = $1 AND tenant_id = $2`, id, tenantID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return audit(ctx, tx, tenantID, actor, "webhook.delete", id, struct{}{})
	})
}

// DeliveryInfo is one recorded delivery.
type DeliveryInfo struct {
	ID         int64     `json:"id"`
	At         time.Time `json:"at"`
	EventID    string    `json:"event_id"`
	EventType  string    `json:"event_type"`
	Status     int32     `json:"status"`
	Attempts   int32     `json:"attempts"`
	Error      string    `json:"error"`
	DurationMS float32   `json:"duration_ms"`
}

// WebhookDeliveries lists a webhook's recent deliveries, newest first.
func (db *DB) WebhookDeliveries(ctx context.Context, tenantID, id string, limit int) ([]DeliveryInfo, error) {
	var exists bool
	if err := db.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM webhooks WHERE id::text = $1 AND tenant_id = $2)`, id, tenantID).Scan(&exists); err != nil {
		return nil, fmt.Errorf("deliveries: %w", err)
	}
	if !exists {
		return nil, ErrNotFound
	}
	rows, err := db.pool.Query(ctx, `SELECT id, at, event_id, event_type, status, attempts, error, duration_ms
		FROM webhook_deliveries WHERE webhook_id::text = $1 ORDER BY id DESC LIMIT $2`, id, limit)
	if err != nil {
		return nil, fmt.Errorf("deliveries: %w", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[DeliveryInfo])
	if err != nil {
		return nil, fmt.Errorf("deliveries: %w", err)
	}
	return out, nil
}

// The methods below let the alert watcher use the store.

// ActiveWebhooks returns every webhook that is switched on, on tenants
// that are switched on.
func (db *DB) ActiveWebhooks(ctx context.Context) ([]alerts.Webhook, error) {
	rows, err := db.pool.Query(ctx, `SELECT w.id::text, w.tenant_id, w.url, w.events, w.min_score, w.format, w.secret,
		CASE WHEN w.old_secret_until > now() THEN w.old_secret END
		FROM webhooks w JOIN tenants t ON t.id = w.tenant_id
		WHERE NOT w.disabled AND NOT t.disabled ORDER BY w.tenant_id, w.created_at`)
	if err != nil {
		return nil, fmt.Errorf("active webhooks: %w", err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (alerts.Webhook, error) {
		var w alerts.Webhook
		var score float32
		var secret string
		var old *string
		err := r.Scan(&w.ID, &w.TenantID, &w.URL, &w.Events, &score, &w.Format, &secret, &old)
		w.MinScore = float64(score)
		w.Secret = []byte(secret)
		if old != nil {
			w.OldSecret = []byte(*old)
		}
		return w, err
	})
}

// ClaimAlert records key as sent unless it was sent within cooldown.
func (db *DB) ClaimAlert(ctx context.Context, webhookID, key string, cooldown time.Duration) (bool, error) {
	tag, err := db.pool.Exec(ctx, `INSERT INTO alert_claims (webhook_id, key) VALUES ($1::uuid, $2)
		ON CONFLICT (webhook_id, key) DO UPDATE SET sent_at = now()
		WHERE alert_claims.sent_at < now() - make_interval(secs => $3)`, webhookID, key, cooldown.Seconds())
	if err != nil {
		return false, fmt.Errorf("claim alert: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// ReleaseAlert forgets a claim, so the alert is sent again next round.
func (db *DB) ReleaseAlert(ctx context.Context, webhookID, key string) error {
	_, err := db.pool.Exec(ctx, `DELETE FROM alert_claims WHERE webhook_id = $1::uuid AND key = $2`, webhookID, key)
	return err
}

// RecordDelivery stores how a delivery went.
func (db *DB) RecordDelivery(ctx context.Context, d alerts.Delivery) error {
	_, err := db.pool.Exec(ctx, `INSERT INTO webhook_deliveries (webhook_id, at, event_id, event_type, status, attempts, error, duration_ms)
		SELECT $1::uuid, $2, $3, $4, $5, $6, $7, $8 WHERE EXISTS (SELECT 1 FROM webhooks WHERE id = $1::uuid)`,
		d.WebhookID, d.At, d.EventID, d.EventType, d.Status, d.Attempts, d.Err, float32(d.Took.Seconds()*1000))
	return err
}

// PruneAlerts deletes delivery records and claims older than a week.
func (db *DB) PruneAlerts(ctx context.Context) (int64, error) {
	cut := time.Now().Add(-alertRetention)
	a, err := db.pool.Exec(ctx, `DELETE FROM webhook_deliveries WHERE at < $1`, cut)
	if err != nil {
		return 0, err
	}
	b, err := db.pool.Exec(ctx, `DELETE FROM alert_claims WHERE sent_at < $1`, cut)
	if err != nil {
		return 0, err
	}
	return a.RowsAffected() + b.RowsAffected(), nil
}

// alertLockID is the advisory lock that picks which replica sends alerts.
const alertLockID = 7_242_003

// Leader holds a Postgres advisory lock on its own connection. Postgres
// drops the lock if the connection or the replica dies, so another
// replica takes over on its next try.
type Leader struct {
	pool *pgxpool.Pool
	id   int64

	mu   sync.Mutex
	conn *pgxpool.Conn
}

// AlertLeader returns the leader lock for sending alerts.
func (db *DB) AlertLeader() *Leader { return &Leader{pool: db.pool, id: alertLockID} }

// Lead reports whether this replica holds the lock, taking it if free.
func (l *Leader) Lead(ctx context.Context) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.conn != nil {
		// Still holding it, as long as the connection is alive.
		if err := l.conn.Ping(ctx); err == nil {
			return true, nil
		}
		l.drop()
	}
	conn, err := l.pool.Acquire(ctx)
	if err != nil {
		return false, err
	}
	var ok bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, l.id).Scan(&ok); err != nil {
		conn.Release()
		return false, err
	}
	if !ok {
		conn.Release()
		return false, nil
	}
	l.conn = conn
	return true, nil
}

// Release gives the lock up, for a clean shutdown.
func (l *Leader) Release() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.conn != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_, _ = l.conn.Exec(ctx, `SELECT pg_advisory_unlock($1)`, l.id)
		l.conn.Release()
		l.conn = nil
	}
}

// drop closes a dead connection so its lock cannot linger in the pool.
func (l *Leader) drop() {
	_ = l.conn.Conn().Close(context.Background())
	l.conn.Release()
	l.conn = nil
}
