// Command tarpit-control runs the control plane: the API and dashboard
// operators use to manage tenants, policies, people and keys, and the
// source every proxy pulls its configuration from. Any number of replicas
// can run side by side against one Postgres.
package main

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"golang.org/x/sync/errgroup"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/alerts"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/analytics"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/chconn"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/config"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/controlplane"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/deception"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/fingerprint"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/telemetry"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/web"
)

// defaultAdminAddr is where health, readiness and metrics are served.
const defaultAdminAddr = ":9091"

func main() {
	// "healthcheck [live|ready]" asks a running service how it is, for
	// platforms that check health by running a command.
	if len(os.Args) > 1 && os.Args[1] == "healthcheck" {
		os.Exit(telemetry.Probe(cmp.Or(os.Getenv("TARPIT_ADMIN_ADDR"), defaultAdminAddr), os.Args[2:], os.Stderr))
	}
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "tarpit-control:", err)
		os.Exit(1)
	}
}

type settings struct {
	listenAddr, adminAddr string
	dbURL                 string
	adminToken, readToken string
	logLevel              string

	bootstrapEmail, bootstrapPassword string

	sessionTTL     time.Duration
	insecureCookie bool
	trustedProxies []string
	dashboard      bool

	redisAddrs    []string
	redisPassword string
	redisCluster  bool
	redisTLS      bool
	redisPrefix   string

	clickhouseDSN string

	alerts         bool
	alertsInterval time.Duration
	alertsCooldown time.Duration
	alertsPrivate  bool
	alertsHTTP     bool
	dashboardURL   string

	// auditDays is how long audit entries are kept. 0 keeps them forever.
	auditDays int

	oidc controlplane.OIDCConfig
}

func load(env *config.Env) (settings, error) {
	s := settings{
		listenAddr:        env.String("TARPIT_LISTEN_ADDR", ":8081"),
		adminAddr:         env.String("TARPIT_ADMIN_ADDR", defaultAdminAddr),
		dbURL:             env.Required("TARPIT_DATABASE_URL"),
		adminToken:        env.Required("TARPIT_ADMIN_TOKEN"),
		readToken:         env.Required("TARPIT_READ_TOKEN"),
		logLevel:          env.String("TARPIT_LOG_LEVEL", "info"),
		bootstrapEmail:    env.String("TARPIT_BOOTSTRAP_ADMIN_EMAIL", ""),
		bootstrapPassword: env.String("TARPIT_BOOTSTRAP_ADMIN_PASSWORD", ""),
		sessionTTL:        env.Duration("TARPIT_SESSION_TTL", 12*time.Hour),
		insecureCookie:    env.Bool("TARPIT_INSECURE_COOKIES", false),
		trustedProxies:    env.List("TARPIT_TRUSTED_PROXIES"),
		dashboard:         env.Bool("TARPIT_DASHBOARD", true),
		redisAddrs:        env.List("TARPIT_REDIS_ADDRS"),
		redisPassword:     env.String("TARPIT_REDIS_PASSWORD", ""),
		redisCluster:      env.Bool("TARPIT_REDIS_CLUSTER", false),
		redisTLS:          env.Bool("TARPIT_REDIS_TLS", false),
		redisPrefix:       env.String("TARPIT_REDIS_PREFIX", "tarpit:"),
		clickhouseDSN:     env.String("TARPIT_CLICKHOUSE_DSN", ""),
		alerts:            env.Bool("TARPIT_ALERTS", true),
		alertsInterval:    env.Duration("TARPIT_ALERTS_INTERVAL", 30*time.Second),
		alertsCooldown:    env.Duration("TARPIT_ALERTS_COOLDOWN", 6*time.Hour),
		alertsPrivate:     env.Bool("TARPIT_ALERTS_ALLOW_PRIVATE", false),
		alertsHTTP:        env.Bool("TARPIT_ALERTS_ALLOW_HTTP", false),
		dashboardURL:      env.String("TARPIT_DASHBOARD_URL", ""),
		auditDays:         env.Int("TARPIT_AUDIT_RETENTION_DAYS", 0),
		oidc: controlplane.OIDCConfig{
			Issuer:       env.String("TARPIT_OIDC_ISSUER", ""),
			ClientID:     env.String("TARPIT_OIDC_CLIENT_ID", ""),
			ClientSecret: env.String("TARPIT_OIDC_CLIENT_SECRET", ""),
			RedirectURL:  env.String("TARPIT_OIDC_REDIRECT_URL", ""),
			Label:        env.String("TARPIT_OIDC_LABEL", ""),
		},
	}
	if s.dashboardURL != "" {
		if u, err := url.Parse(s.dashboardURL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			env.Fail("TARPIT_DASHBOARD_URL must be an absolute http or https URL, such as https://tarpit.example.com")
		}
	}
	if s.auditDays < 0 || (s.auditDays > 0 && s.auditDays < 7) {
		env.Fail("TARPIT_AUDIT_RETENTION_DAYS must be 0, to keep every entry, or at least 7")
	}
	// A session shorter than this signs people out before they can use it.
	if s.sessionTTL < time.Minute {
		env.Fail("TARPIT_SESSION_TTL must be at least 1m")
	}
	if s.alertsInterval < 0 || s.alertsCooldown < 0 {
		env.Fail("TARPIT_ALERTS_INTERVAL and TARPIT_ALERTS_COOLDOWN cannot be negative")
	}
	if (s.bootstrapEmail == "") != (s.bootstrapPassword == "") {
		env.Fail("TARPIT_BOOTSTRAP_ADMIN_EMAIL and TARPIT_BOOTSTRAP_ADMIN_PASSWORD must be set together")
	}
	return s, env.Err()
}

func run() error {
	cfg, err := load(config.FromOS())
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	log, err := telemetry.NewLogger(os.Stdout, cfg.logLevel, "tarpit-control")
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	shutdownTracing, err := telemetry.SetupTracing(ctx, "tarpit-control", telemetry.Version())
	if err != nil {
		return fmt.Errorf("tracing: %w", err)
	}
	defer func() {
		flushCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = shutdownTracing(flushCtx)
	}()

	pool, err := connect(ctx, cfg.dbURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	db := controlplane.NewDB(pool)
	if err := db.Migrate(ctx); err != nil {
		return err
	}
	if cfg.bootstrapEmail != "" {
		created, err := db.EnsureSuperadmin(ctx, cfg.bootstrapEmail, cfg.bootstrapPassword)
		if err != nil {
			return fmt.Errorf("bootstrap admin: %w", err)
		}
		if created {
			log.Info("created the first superadmin", "email", cfg.bootstrapEmail)
		}
	}
	initial, err := db.Bundle(ctx)
	if err != nil {
		return err
	}

	resolver, err := fingerprint.NewIPResolver(cfg.trustedProxies)
	if err != nil {
		return fmt.Errorf("TARPIT_TRUSTED_PROXIES: %w", err)
	}
	checks := []telemetry.Check{{Name: "postgres", Fn: pool.Ping}}
	reg := telemetry.NewRegistry()
	apiCfg := controlplane.APIConfig{
		DB:            db,
		Broadcaster:   controlplane.NewBroadcaster(initial),
		Logger:        log,
		AdminToken:    cfg.adminToken,
		ReadToken:     cfg.readToken,
		SessionTTL:    cfg.sessionTTL,
		SecureCookies: !cfg.insecureCookie,
		ClientIP:      func(r *http.Request) string { return resolver.ClientIP(r).String() },
		WebhookRules:  controlplane.WebhookRules{AllowInsecure: cfg.alertsHTTP},
		Registry:      reg,
	}
	if cfg.insecureCookie {
		log.Warn("session cookies are not marked secure; use this only for local development")
	}

	if len(cfg.redisAddrs) > 0 {
		rc := redis.NewUniversalClient(&redis.UniversalOptions{
			Addrs:         cfg.redisAddrs,
			Password:      cfg.redisPassword,
			IsClusterMode: cfg.redisCluster,
			TLSConfig:     config.ClientTLS(cfg.redisTLS),
		})
		defer func() { _ = rc.Close() }()
		apiCfg.Canaries = deception.NewRedisRegistry(rc, cfg.redisPrefix)
		checks = append(checks, telemetry.Check{Name: "redis", Fn: func(ctx context.Context) error { return rc.Ping(ctx).Err() }, Optional: true})
	}

	if cfg.clickhouseDSN != "" {
		// Analytics are optional: policies, accounts and the dashboard
		// keep working while ClickHouse is down, and the analytics pages
		// come back on their own once it answers again.
		conn, err := chconn.Connect(cfg.clickhouseDSN, 8)
		if err != nil {
			return err
		}
		defer func() { _ = conn.Close() }()
		a := analytics.New(conn)
		if err := a.Ping(ctx); err != nil {
			log.Warn("clickhouse is not answering; analytics are unavailable until it does", "err", err)
		}
		apiCfg.Analytics = a
		checks = append(checks, telemetry.Check{Name: "clickhouse", Fn: a.Ping, Optional: true})
	}

	var watcher *alerts.Watcher
	if cfg.alerts {
		sender := alerts.NewSender(alerts.SenderConfig{
			AllowPrivate: cfg.alertsPrivate,
			UserAgent:    "tarpit-alerts/" + telemetry.Version(),
			DashboardURL: cfg.dashboardURL,
		})
		apiCfg.AlertSender = sender
		if cfg.alertsPrivate {
			log.Warn("webhooks may reach private addresses; use this only for local development")
		}
		// Alerts are found in traffic, so without ClickHouse there is
		// nothing to watch. Test deliveries still work.
		if apiCfg.Analytics != nil {
			leader := db.AlertLeader()
			defer leader.Release()
			watcher, err = alerts.NewWatcher(alerts.WatcherConfig{
				Store: db, Source: apiCfg.Analytics, Sender: sender, Lead: leader.Lead,
				Canaries: apiCfg.Canaries,
				Interval: cfg.alertsInterval, Cooldown: cfg.alertsCooldown,
				Logger: log, Registry: reg,
			})
			if err != nil {
				return err
			}
		}
	}

	if cfg.oidc.Issuer != "" {
		o, err := controlplane.NewOIDC(ctx, cfg.oidc)
		if err != nil {
			return err
		}
		apiCfg.OIDC = o
		log.Info("single sign-on enabled", "issuer", cfg.oidc.Issuer)
	}

	if cfg.dashboard {
		apiCfg.Dashboard = web.Handler()
	}

	api, err := controlplane.NewAPI(apiCfg)
	if err != nil {
		return err
	}
	log.Info("configuration loaded", "version", initial.Version, "tenants", len(initial.Tenants))

	srv := &http.Server{
		Addr:              cfg.listenAddr,
		Handler:           telemetry.TraceHandler(api.Handler(), "control"),
		ReadHeaderTimeout: 10 * time.Second,
		// Bodies are at most 1 MiB, so a client still sending after this
		// long is only holding a connection open.
		ReadTimeout: 30 * time.Second,
		// Long polls hold a request open for up to a minute.
		WriteTimeout:   75 * time.Second,
		IdleTimeout:    120 * time.Second,
		MaxHeaderBytes: 64 << 10,
		ErrorLog:       slog.NewLogLogger(log.Handler(), slog.LevelWarn),
		BaseContext:    func(net.Listener) context.Context { return ctx },
	}
	telemetry.WatchDependencies(reg, checks...)
	admin := telemetry.AdminServer(cfg.adminAddr, telemetry.AdminHandler(reg, checks...))

	g, ctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		log.Info("control plane listening", "addr", cfg.listenAddr)
		// Long polls may be waiting, so allow the full poll time to drain.
		return telemetry.Serve(ctx, srv, 65*time.Second, srv.ListenAndServe)
	})
	g.Go(func() error {
		return telemetry.Serve(ctx, admin, 5*time.Second, admin.ListenAndServe)
	})
	g.Go(func() error {
		// Hear about changes made through any replica.
		db.Listen(ctx, log, func() {
			if err := api.Refresh(ctx); err != nil && ctx.Err() == nil {
				log.Error("refresh configuration", "err", err)
			}
		})
		return nil
	})
	g.Go(func() error {
		maintain(ctx, log, api, db, time.Duration(cfg.auditDays)*24*time.Hour)
		return nil
	})
	if watcher != nil {
		g.Go(func() error { return watcher.Run(ctx) })
	}

	err = g.Wait()
	log.Info("control plane stopped")
	return err
}

// maintain refreshes the configuration every 30 seconds, a safety net in
// case a notification is ever missed, and clears expired sessions and old
// alert records hourly, along with audit entries older than keepAudit
// when it is set.
func maintain(ctx context.Context, log *slog.Logger, api *controlplane.API, db *controlplane.DB, keepAudit time.Duration) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	lastSweep := time.Time{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if err := api.Refresh(ctx); err != nil && ctx.Err() == nil {
			log.Warn("periodic refresh", "err", err)
		}
		if time.Since(lastSweep) < time.Hour {
			continue
		}
		lastSweep = time.Now()
		n, err := db.DeleteExpiredSessions(ctx)
		switch {
		case err != nil && ctx.Err() == nil:
			log.Warn("session cleanup", "err", err)
		case n > 0:
			log.Info("removed expired sessions", "count", n)
		}
		if _, err := db.PruneAlerts(ctx); err != nil && ctx.Err() == nil {
			log.Warn("alert cleanup", "err", err)
		}
		if keepAudit > 0 {
			n, err := db.PruneAudit(ctx, keepAudit)
			switch {
			case err != nil && ctx.Err() == nil:
				log.Warn("audit cleanup", "err", err)
			case n > 0:
				log.Info("removed old audit entries", "count", n)
			}
		}
	}
}

// connect opens the pool and waits for Postgres, which may still be
// starting when this service comes up.
func connect(ctx context.Context, dbURL string) (*pgxpool.Pool, error) {
	cfg, err := poolConfig(dbURL)
	if err != nil {
		return nil, err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, err
	}

	deadline := time.Now().Add(60 * time.Second)
	for {
		pingCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		err = pool.Ping(pingCtx)
		cancel()
		if err == nil {
			return pool, nil
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			pool.Close()
			return nil, fmt.Errorf("postgres not reachable: %w", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}

// poolConfig reads the database URL and fills in defaults the URL does
// not set itself: 20 connections, a name that shows up in
// pg_stat_activity, and a limit on how long a session may sit idle inside
// a transaction, so a stuck request cannot hold row locks for long.
func poolConfig(dbURL string) (*pgxpool.Config, error) {
	cfg, err := pgxpool.ParseConfig(dbURL)
	if err != nil {
		return nil, fmt.Errorf("TARPIT_DATABASE_URL: %w", err)
	}
	if !strings.Contains(dbURL, "pool_max_conns") {
		cfg.MaxConns = 20
	}
	params := cfg.ConnConfig.RuntimeParams
	if params["application_name"] == "" {
		params["application_name"] = "tarpit-control"
	}
	if params["idle_in_transaction_session_timeout"] == "" {
		params["idle_in_transaction_session_timeout"] = "60s"
	}
	// The alert sender is chosen by a lock held on one connection. If its
	// replica's node dies, Postgres keeps the lock until it notices the
	// connection is gone, which by default can take two hours. Probing an
	// idle connection after 30 seconds, then every 10, frees it within a
	// minute or so.
	for name, value := range map[string]string{
		"tcp_keepalives_idle":     "30",
		"tcp_keepalives_interval": "10",
		"tcp_keepalives_count":    "3",
	} {
		if params[name] == "" {
			params[name] = value
		}
	}
	return cfg, nil
}
