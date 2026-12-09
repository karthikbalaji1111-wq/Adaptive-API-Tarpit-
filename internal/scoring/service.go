package scoring

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/redis/go-redis/v9"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/state"
)

// Source provides recent client behaviour. Warehouse is the real one.
type Source interface {
	RecentClients(ctx context.Context, window time.Duration, minRequests, maxClients int) ([]Client, error)
	SaveScores(ctx context.Context, at time.Time, results []Result) error
}

// ServiceConfig controls the scoring loop.
type ServiceConfig struct {
	Source Source
	Store  state.Store
	Redis  redis.UniversalClient
	Prefix string

	Interval    time.Duration // how often to score
	Window      time.Duration // how much recent traffic to look at
	ScoreTTL    time.Duration // how long a score stays valid
	MinRequests int           // clients with fewer requests are skipped
	MaxClients  int           // cap on clients scored per round

	Logger   *slog.Logger
	Registry prometheus.Registerer

	// Instance names this replica in the leader lock.
	Instance string
}

// Service runs the scorer on a timer. Several replicas can run for
// availability, and a Redis lock makes sure only one scores at a time.
type Service struct {
	cfg    ServiceConfig
	scorer *Scorer

	rounds   *prometheus.CounterVec
	clients  prometheus.Gauge
	duration prometheus.Histogram
	trained  prometheus.Gauge
}

// NewService loads the saved model, if any, and returns a ready service.
func NewService(ctx context.Context, cfg ServiceConfig) (*Service, error) {
	if cfg.Source == nil || cfg.Store == nil || cfg.Redis == nil {
		return nil, errors.New("scoring: source, store and redis are required")
	}
	if cfg.Interval <= 0 {
		cfg.Interval = 10 * time.Second
	}
	if cfg.Window <= 0 {
		cfg.Window = 10 * time.Minute
	}
	if cfg.ScoreTTL <= 0 {
		cfg.ScoreTTL = 15 * time.Minute
	}
	if cfg.MinRequests <= 0 {
		cfg.MinRequests = 3
	}
	if cfg.MaxClients <= 0 {
		cfg.MaxClients = 200_000
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.New(slog.DiscardHandler)
	}
	if cfg.Instance == "" {
		cfg.Instance = "scorer"
	}

	model := NewModel()
	raw, err := cfg.Redis.Get(ctx, cfg.Prefix+"scorer:model").Bytes()
	switch {
	case err == nil:
		if err := model.UnmarshalBinary(raw); err != nil {
			cfg.Logger.Warn("saved model is unreadable, starting fresh", "err", err)
			model = NewModel()
		} else {
			cfg.Logger.Info("loaded saved model", "trained", model.Trained)
		}
	case errors.Is(err, redis.Nil):
	default:
		return nil, fmt.Errorf("load model: %w", err)
	}

	s := &Service{
		cfg:    cfg,
		scorer: NewScorer(model),
		rounds: prometheus.NewCounterVec(prometheus.CounterOpts{
			Namespace: "tarpit", Name: "scorer_rounds_total",
			Help: "Scoring rounds, by outcome.",
		}, []string{"outcome"}),
		clients: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: "tarpit", Name: "scorer_clients",
			Help: "Clients scored in the last round.",
		}),
		duration: prometheus.NewHistogram(prometheus.HistogramOpts{
			Namespace: "tarpit", Name: "scorer_round_seconds",
			Help:    "Time taken by one scoring round.",
			Buckets: prometheus.ExponentialBuckets(0.05, 2, 10),
		}),
		trained: prometheus.NewGauge(prometheus.GaugeOpts{
			Namespace: "tarpit", Name: "scorer_model_trained_batches",
			Help: "Batches the model has learned from.",
		}),
	}
	if cfg.Registry != nil {
		cfg.Registry.MustRegister(s.rounds, s.clients, s.duration, s.trained)
	}
	return s, nil
}

// Run scores on every tick until ctx ends.
func (s *Service) Run(ctx context.Context) error {
	t := time.NewTicker(s.cfg.Interval)
	defer t.Stop()
	for {
		if err := s.Round(ctx); err != nil && ctx.Err() == nil {
			s.cfg.Logger.Error("scoring round failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// Round runs one scoring pass if this replica holds the lock.
func (s *Service) Round(ctx context.Context) error {
	lead, err := s.lead(ctx)
	if err != nil {
		s.rounds.WithLabelValues("error").Inc()
		return err
	}
	if !lead {
		s.rounds.WithLabelValues("standby").Inc()
		return nil
	}

	start := time.Now()
	defer func() { s.duration.Observe(time.Since(start).Seconds()) }()

	// The lock lasts three intervals from now. A round that runs past two
	// gives up, so it can never still be writing after the lock has gone
	// to another replica.
	ctx, cancel := context.WithTimeout(ctx, roundLimit*s.cfg.Interval)
	defer cancel()

	clients, err := s.cfg.Source.RecentClients(ctx, s.cfg.Window, s.cfg.MinRequests, s.cfg.MaxClients)
	if err != nil {
		s.rounds.WithLabelValues("error").Inc()
		return err
	}
	results := s.scorer.Score(clients)

	scores := make(map[string]float64, len(results))
	for _, r := range results {
		// Proxies keep state per tenant, so the key carries both.
		scores[r.TenantID+":"+r.ClientID] = r.Score
	}
	if err := s.cfg.Store.SetScores(ctx, scores, s.cfg.ScoreTTL); err != nil {
		s.rounds.WithLabelValues("error").Inc()
		return err
	}
	// The history table is for people, not for the proxies, so a failure
	// here is logged but does not fail the round.
	if err := s.cfg.Source.SaveScores(ctx, start, results); err != nil {
		s.cfg.Logger.Warn("could not save score history", "err", err)
	}
	if err := s.saveModel(ctx); err != nil {
		s.cfg.Logger.Warn("could not save model", "err", err)
	}

	s.clients.Set(float64(len(results)))
	s.trained.Set(float64(s.scorer.Model().Trained))
	s.rounds.WithLabelValues("ok").Inc()
	s.cfg.Logger.Debug("scoring round done", "clients", len(results), "took", time.Since(start))
	return nil
}

// lockIntervals is how many intervals the leader lock lasts, and
// roundLimit how many a round may take. The limit must stay below the
// lock, or two replicas could score at once.
const (
	lockIntervals = 3
	roundLimit    = 2
)

// lead takes or renews the leader lock. The lock lasts three intervals, so
// if the leader dies another replica takes over within about half a minute.
func (s *Service) lead(ctx context.Context) (bool, error) {
	key := s.cfg.Prefix + "scorer:leader"
	ttl := lockIntervals * s.cfg.Interval
	ok, err := s.cfg.Redis.SetNX(ctx, key, s.cfg.Instance, ttl).Result()
	if err != nil {
		return false, fmt.Errorf("leader lock: %w", err)
	}
	if ok {
		return true, nil
	}
	// Someone holds it. If it is us, extend it.
	renewed, err := renewScript.Run(ctx, s.cfg.Redis, []string{key}, s.cfg.Instance, ttl.Milliseconds()).Int()
	if err != nil {
		return false, fmt.Errorf("leader renew: %w", err)
	}
	return renewed == 1, nil
}

var renewScript = redis.NewScript(`
if redis.call('GET', KEYS[1]) == ARGV[1] then
  return redis.call('PEXPIRE', KEYS[1], ARGV[2])
end
return 0
`)

func (s *Service) saveModel(ctx context.Context) error {
	b, err := s.scorer.Model().MarshalBinary()
	if err != nil {
		return err
	}
	return s.cfg.Redis.Set(ctx, s.cfg.Prefix+"scorer:model", b, 0).Err()
}
