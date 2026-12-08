package alerts

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"golang.org/x/sync/errgroup"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/analytics"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/deception"
)

// Event types a webhook can ask for.
const (
	EventClientFlagged = "client.flagged"
	EventChainDetected = "chain.detected"
	EventCanaryFollow  = "canary.followed"
	EventPing          = "ping"
)

// EventTypes lists the types a webhook can subscribe to.
var EventTypes = []string{EventClientFlagged, EventChainDetected, EventCanaryFollow}

// DefaultMinScore is the risk score a client must reach before a webhook
// hears about it, unless the webhook sets its own.
const DefaultMinScore = 80

// Webhook is one place to send alerts.
type Webhook struct {
	ID       string
	TenantID string
	URL      string
	Events   []string
	MinScore float64
	Secret   []byte
	// OldSecret, when set, is a replaced secret that still signs
	// deliveries for a while, so receivers can switch over in their own time.
	OldSecret []byte
	Format    string // FormatJSON or FormatSlack; empty means JSON
}

// Wants reports whether the webhook subscribed to an event type.
func (w Webhook) Wants(event string) bool { return slices.Contains(w.Events, event) }

// Delivery is the record of one message sent.
type Delivery struct {
	WebhookID string
	TenantID  string
	EventID   string
	EventType string
	At        time.Time
	Result
}

// Store keeps webhooks and what was sent. The control plane's Postgres
// store is the real one.
type Store interface {
	ActiveWebhooks(ctx context.Context) ([]Webhook, error)
	// ClaimAlert records that key is about to be sent to a webhook. It
	// returns false when the same key was sent within cooldown, so one bot
	// does not raise the same alert every round.
	ClaimAlert(ctx context.Context, webhookID, key string, cooldown time.Duration) (bool, error)
	// ReleaseAlert undoes a claim whose delivery failed, so the alert is
	// tried again next round.
	ReleaseAlert(ctx context.Context, webhookID, key string) error
	RecordDelivery(ctx context.Context, d Delivery) error
}

// Source finds what to alert on. analytics.ClickHouse is the real one.
type Source interface {
	Clients(ctx context.Context, tenantID string, window time.Duration, limit int) ([]analytics.ClientSummary, error)
	Chains(ctx context.Context, tenantID string, window time.Duration, limit int) ([]analytics.ChainSummary, error)
	CanaryHits(ctx context.Context, tenantID string, window time.Duration, limit int) ([]analytics.CanaryHit, error)
}

// CanaryFollow is the data of a canary.followed alert: who asked for a
// canary record, and who it was first served to.
type CanaryFollow struct {
	analytics.CanaryHit
	Canary     string              `json:"canary,omitempty"`
	ReceivedBy *deception.Sighting `json:"received_by,omitempty"`
}

// WatcherConfig controls NewWatcher.
type WatcherConfig struct {
	Store  Store
	Source Source
	Sender *Sender

	// Canaries says who each canary was served to, for canary alerts.
	// Optional; without it those alerts leave received_by out.
	Canaries deception.Registry

	// Lead reports whether this replica should send this round, so that
	// several control plane replicas do not send the same alert. Nil means
	// always.
	Lead func(ctx context.Context) (bool, error)

	Interval    time.Duration // how often to look. Default 30s.
	Window      time.Duration // how far back to look. Default 15m.
	Cooldown    time.Duration // quiet time per alert. Default 6h.
	MaxPerRound int           // cap per webhook per round. Default 20.
	Parallel    int           // webhooks served at once. Default 8.

	Logger   *slog.Logger
	Registry prometheus.Registerer
}

// Watcher looks for new bots on a timer and tells each tenant's webhooks.
type Watcher struct {
	cfg    WatcherConfig
	sent   *prometheus.CounterVec
	rounds *prometheus.CounterVec
}

// NewWatcher checks cfg and fills in defaults.
func NewWatcher(cfg WatcherConfig) (*Watcher, error) {
	if cfg.Store == nil || cfg.Source == nil || cfg.Sender == nil {
		return nil, errors.New("alerts: store, source and sender are required")
	}
	if cfg.Interval <= 0 {
		cfg.Interval = 30 * time.Second
	}
	if cfg.Window <= 0 {
		cfg.Window = 15 * time.Minute
	}
	if cfg.Cooldown <= 0 {
		cfg.Cooldown = 6 * time.Hour
	}
	if cfg.MaxPerRound <= 0 {
		cfg.MaxPerRound = 20
	}
	if cfg.Parallel <= 0 {
		cfg.Parallel = 8
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	w := &Watcher{cfg: cfg, sent: prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: "tarpit", Name: "alerts_sent_total",
		Help: "Alert deliveries, by event type and outcome.",
	}, []string{"type", "outcome"})}
	w.rounds = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: "tarpit", Name: "alert_rounds_total",
		Help: "Alert checks, by outcome: ok, failed, or standby on replicas that do not lead.",
	}, []string{"outcome"})
	if cfg.Registry != nil {
		cfg.Registry.MustRegister(w.sent, w.rounds)
	}
	return w, nil
}

// Run checks on every tick until ctx ends.
func (w *Watcher) Run(ctx context.Context) error {
	t := time.NewTicker(w.cfg.Interval)
	defer t.Stop()
	for {
		if err := w.boundedRound(ctx); err != nil && ctx.Err() == nil {
			w.cfg.Logger.Error("alert round failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// boundedRound runs a round with a time limit, so a stuck query or a slow
// receiver cannot stop later rounds. Alerts it did not reach are found
// again next time.
func (w *Watcher) boundedRound(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, max(2*w.cfg.Interval, time.Minute))
	defer cancel()
	return w.Round(ctx)
}

// Round runs one check if this replica leads.
func (w *Watcher) Round(ctx context.Context) (err error) {
	defer func() {
		if err != nil {
			w.rounds.WithLabelValues("failed").Inc()
		}
	}()
	if w.cfg.Lead != nil {
		lead, err := w.cfg.Lead(ctx)
		if err != nil {
			return err
		}
		if !lead {
			w.rounds.WithLabelValues("standby").Inc()
			return nil
		}
	}
	if err := w.check(ctx); err != nil {
		return err
	}
	w.rounds.WithLabelValues("ok").Inc()
	return nil
}

// check looks for news in every tenant that has a webhook.
func (w *Watcher) check(ctx context.Context) error {
	hooks, err := w.cfg.Store.ActiveWebhooks(ctx)
	if err != nil {
		return err
	}
	byTenant := map[string][]Webhook{}
	for _, h := range hooks {
		byTenant[h.TenantID] = append(byTenant[h.TenantID], h)
	}

	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(w.cfg.Parallel)
	var mu sync.Mutex
	var errs []error
	for tenant, hooks := range byTenant {
		g.Go(func() error {
			if err := w.tenant(gctx, tenant, hooks); err != nil {
				mu.Lock()
				errs = append(errs, fmt.Errorf("tenant %s: %w", tenant, err))
				mu.Unlock()
			}
			return nil
		})
	}
	_ = g.Wait()
	return errors.Join(errs...)
}

// candidate is one thing worth an alert, before it is matched to webhooks.
type candidate struct {
	event string
	key   string
	score float64
	data  any
}

func (w *Watcher) tenant(ctx context.Context, tenant string, hooks []Webhook) error {
	var found []candidate
	if slices.ContainsFunc(hooks, func(h Webhook) bool { return h.Wants(EventClientFlagged) }) {
		clients, err := w.cfg.Source.Clients(ctx, tenant, w.cfg.Window, 100)
		if err != nil {
			return err
		}
		for _, c := range clients {
			found = append(found, candidate{event: EventClientFlagged, key: c.ClientID, score: c.RiskScore, data: c})
		}
	}
	if slices.ContainsFunc(hooks, func(h Webhook) bool { return h.Wants(EventChainDetected) }) {
		chains, err := w.cfg.Source.Chains(ctx, tenant, w.cfg.Window, 20)
		if err != nil {
			return err
		}
		for _, c := range chains {
			found = append(found, candidate{event: EventChainDetected, key: c.ChainID, score: c.PeakRisk, data: c})
		}
	}
	if slices.ContainsFunc(hooks, func(h Webhook) bool { return h.Wants(EventCanaryFollow) }) {
		hits, err := w.cfg.Source.CanaryHits(ctx, tenant, w.cfg.Window, 50)
		if err != nil {
			return err
		}
		for _, h := range hits {
			found = append(found, candidate{event: EventCanaryFollow, key: h.ClientID, data: w.traceCanary(ctx, h)})
		}
	}
	var errs []error
	for _, h := range hooks {
		if err := w.webhook(ctx, h, found); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// traceCanary finds which id in the path was the canary, and who it was
// served to. Ids the registry does not know are skipped.
func (w *Watcher) traceCanary(ctx context.Context, h analytics.CanaryHit) CanaryFollow {
	out := CanaryFollow{CanaryHit: h}
	if w.cfg.Canaries == nil {
		return out
	}
	for seg := range strings.SplitSeq(h.Path, "/") {
		if !deception.LooksLikeCanary(seg) {
			continue
		}
		if s, err := w.cfg.Canaries.Lookup(ctx, seg); err == nil {
			out.Canary, out.ReceivedBy = seg, s
			break
		}
	}
	return out
}

// webhook sends what one webhook asked for. It stops at the first failed
// delivery, so a receiver that is down gets one try per round, and gives
// the failed alert back so it goes out once the receiver is up again.
func (w *Watcher) webhook(ctx context.Context, h Webhook, found []candidate) error {
	sent := 0
	for _, c := range found {
		if sent >= w.cfg.MaxPerRound {
			return nil
		}
		if !h.Wants(c.event) || (c.event == EventClientFlagged && c.score < h.MinScore) {
			continue
		}
		key := c.event + ":" + c.key
		ok, err := w.cfg.Store.ClaimAlert(ctx, h.ID, key, w.cfg.Cooldown)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		sent++
		if d := w.Deliver(ctx, h, c.event, c.data); !d.OK() {
			return w.cfg.Store.ReleaseAlert(context.WithoutCancel(ctx), h.ID, key)
		}
	}
	return nil
}

// Deliver sends one message to a webhook now and records how it went.
// The API uses it directly for test pings.
func (w *Watcher) Deliver(ctx context.Context, h Webhook, event string, data any) Delivery {
	msg := Message{ID: NewID(), Type: event, Tenant: h.TenantID, At: time.Now().UTC(), Data: data}
	d := Delivery{WebhookID: h.ID, TenantID: h.TenantID, EventID: msg.ID, EventType: event, At: msg.At}
	d.Result = w.cfg.Sender.Send(ctx, h, msg)
	outcome := "ok"
	if !d.OK() {
		outcome = "failed"
		w.cfg.Logger.Warn("alert delivery failed", "tenant", h.TenantID, "webhook", h.ID, "event", event,
			"status", d.Status, "attempts", d.Attempts, "err", d.Err)
	}
	w.sent.WithLabelValues(event, outcome).Inc()
	// The record outlives a cancelled round, so it is written even then.
	if err := w.cfg.Store.RecordDelivery(context.WithoutCancel(ctx), d); err != nil {
		w.cfg.Logger.Warn("could not record alert delivery", "err", err)
	}
	return d
}

// NewID returns a random delivery id.
func NewID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
