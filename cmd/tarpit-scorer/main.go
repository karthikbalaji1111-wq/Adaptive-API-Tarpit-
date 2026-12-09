// Command tarpit-scorer reads recent traffic from ClickHouse, scores every
// active client, and writes the scores to Redis for the proxies to use.
package main

import (
	"cmp"
	"context"
	"crypto/tls"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/redis/go-redis/v9"
	"golang.org/x/sync/errgroup"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/config"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/events"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/scoring"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/state"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/telemetry"
)

// defaultAdminAddr is where health, readiness and metrics are served.
const defaultAdminAddr = ":9093"

func main() {
	// "healthcheck [live|ready]" asks a running service how it is, for
	// platforms that check health by running a command.
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		os.Exit(telemetry.Probe(cmp.Or(os.Getenv("TARPIT_ADMIN_ADDR"), defaultAdminAddr), os.Args[2:], os.Stderr))
	}
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "tarpit-scorer:", err)
		os.Exit(1)
	}
}

func run() error {
	env := config.FromOS()
	var (
		adminAddr     = env.String("TARPIT_ADMIN_ADDR", defaultAdminAddr)
		chDSN         = env.Required("TARPIT_CLICKHOUSE_DSN")
		chKafka       = env.List("TARPIT_CLICKHOUSE_KAFKA_BROKERS")
		chCluster     = env.String("TARPIT_CLICKHOUSE_CLUSTER", "")
		kafkaBrokers  = env.List("TARPIT_KAFKA_BROKERS")
		partitions    = env.Int("TARPIT_KAFKA_PARTITIONS", 6)
		replicas      = env.Int("TARPIT_KAFKA_REPLICAS", 1)
		topic         = env.String("TARPIT_KAFKA_TOPIC", "tarpit.requests")
		retention     = env.Int("TARPIT_RETENTION_DAYS", 30)
		redisAddrs    = env.List("TARPIT_REDIS_ADDRS")
		redisPassword = env.String("TARPIT_REDIS_PASSWORD", "")
		redisCluster  = env.Bool("TARPIT_REDIS_CLUSTER", false)
		redisTLS      = env.Bool("TARPIT_REDIS_TLS", false)
		kafkaTLS      = env.Bool("TARPIT_KAFKA_TLS", false)
		prefix        = env.String("TARPIT_REDIS_PREFIX", "tarpit:")
		interval      = env.Duration("TARPIT_SCORE_INTERVAL", 10*time.Second)
		window        = env.Duration("TARPIT_SCORE_WINDOW", 10*time.Minute)
		ttl           = env.Duration("TARPIT_SCORE_TTL", 15*time.Minute)
		minRequests   = env.Int("TARPIT_SCORE_MIN_REQUESTS", 3)
		logLevel      = env.String("TARPIT_LOG_LEVEL", "info")
	)
	if len(redisAddrs) == 0 {
		env.Fail("TARPIT_REDIS_ADDRS is required")
	}
	checkScoring(env, interval, window, ttl, retention)
	if err := env.Err(); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	log, err := telemetry.NewLogger(os.Stdout, logLevel, "tarpit-scorer")
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Make sure the topic exists before ClickHouse subscribes to it.
	if len(kafkaBrokers) > 0 {
		if err := ensureTopic(ctx, kafkaBrokers, config.ClientTLS(kafkaTLS), topic, partitions, replicas); err != nil {
			return err
		}
	}

	wh, err := connectWarehouse(ctx, chDSN)
	if err != nil {
		return err
	}
	defer wh.Close()
	if err := wh.Migrate(ctx, scoring.SchemaConfig{
		RetentionDays: retention,
		KafkaBrokers:  chKafka,
		KafkaTopic:    topic,
		KafkaTLS:      kafkaTLS,
		Cluster:       chCluster,
	}); err != nil {
		return err
	}

	rdb := redis.NewUniversalClient(&redis.UniversalOptions{
		Addrs:         redisAddrs,
		Password:      redisPassword,
		IsClusterMode: redisCluster,
		TLSConfig:     config.ClientTLS(redisTLS),
	})
	defer rdb.Close()

	reg := telemetry.NewRegistry()
	host, _ := os.Hostname()
	svc, err := scoring.NewService(ctx, scoring.ServiceConfig{
		Source:      wh,
		Store:       state.NewRedis(rdb, prefix),
		Redis:       rdb,
		Prefix:      prefix,
		Interval:    interval,
		Window:      window,
		ScoreTTL:    ttl,
		MinRequests: minRequests,
		Logger:      log,
		Registry:    reg,
		Instance:    fmt.Sprintf("%s-%d", host, os.Getpid()),
	})
	if err != nil {
		return err
	}

	checks := []telemetry.Check{
		{Name: "clickhouse", Fn: wh.Ping},
		{Name: "redis", Fn: func(ctx context.Context) error { return rdb.Ping(ctx).Err() }},
	}
	telemetry.WatchDependencies(reg, checks...)
	admin := telemetry.AdminServer(adminAddr, telemetry.AdminHandler(reg, checks...))

	g, ctx := errgroup.WithContext(ctx)
	g.Go(func() error { return telemetry.Serve(ctx, admin, 5*time.Second, admin.ListenAndServe) })
	g.Go(func() error {
		log.Info("scorer running", "interval", interval, "window", window)
		return svc.Run(ctx)
	})
	err = g.Wait()
	log.Info("scorer stopped")
	return err
}

func ensureTopic(ctx context.Context, brokers []string, tlsCfg *tls.Config, topic string, partitions, replicas int) error {
	if partitions < 1 || partitions > 10_000 || replicas < 1 || replicas > 32 {
		return fmt.Errorf("kafka partitions must be 1 to 10000 and replicas 1 to 32")
	}
	deadline := time.Now().Add(60 * time.Second)
	for {
		err := events.EnsureTopic(ctx, brokers, tlsCfg, topic, int32(partitions), int16(replicas))
		if err == nil || time.Now().After(deadline) || ctx.Err() != nil {
			return err
		}
		time.Sleep(2 * time.Second)
	}
}

// connectWarehouse retries for a while, since ClickHouse can take a few
// seconds to start in a fresh environment.
func connectWarehouse(ctx context.Context, dsn string) (*scoring.Warehouse, error) {
	deadline := time.Now().Add(90 * time.Second)
	for {
		wh, err := scoring.OpenWarehouse(ctx, dsn)
		if err == nil {
			return wh, nil
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return nil, err
		}
		time.Sleep(2 * time.Second)
	}
}

// checkScoring refuses settings that would quietly do the wrong thing,
// such as scores that run out before the next round replaces them.
func checkScoring(env *config.Env, interval, window, ttl time.Duration, retention int) {
	switch {
	case interval <= 0:
		env.Fail("TARPIT_SCORE_INTERVAL must be positive")
	case window < interval:
		env.Fail("TARPIT_SCORE_WINDOW must be at least TARPIT_SCORE_INTERVAL")
	case ttl <= interval:
		env.Fail("TARPIT_SCORE_TTL must be longer than TARPIT_SCORE_INTERVAL, or scores run out between rounds")
	}
	if retention < 1 {
		env.Fail("TARPIT_RETENTION_DAYS must be at least 1")
	}
}
