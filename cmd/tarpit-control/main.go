// Command tarpit-control runs the control plane: the API operators use to
// change the policy, and the source every proxy pulls its policy from.
// Any number of replicas can run side by side against one Postgres.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/errgroup"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/config"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/controlplane"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/telemetry"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "tarpit-control:", err)
		os.Exit(1)
	}
}

func run() error {
	env := config.FromOS()
	var (
		listenAddr = env.String("TARPIT_LISTEN_ADDR", ":8081")
		adminAddr  = env.String("TARPIT_ADMIN_ADDR", ":9091")
		dbURL      = env.Required("TARPIT_DATABASE_URL")
		adminToken = env.Required("TARPIT_ADMIN_TOKEN")
		readToken  = env.Required("TARPIT_READ_TOKEN")
		logLevel   = env.String("TARPIT_LOG_LEVEL", "info")
	)
	if err := env.Err(); err != nil {
		return fmt.Errorf("config: %w", err)
	}
	log, err := telemetry.NewLogger(os.Stdout, logLevel, "tarpit-control")
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	pool, err := connect(ctx, dbURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	store := controlplane.NewPostgres(pool)
	if err := store.Migrate(ctx); err != nil {
		return err
	}
	initial, err := store.Latest(ctx)
	if err != nil {
		return err
	}

	api, err := controlplane.NewAPI(controlplane.APIConfig{
		Store:       store,
		Broadcaster: controlplane.NewBroadcaster(initial),
		Logger:      log,
		AdminToken:  adminToken,
		ReadToken:   readToken,
	})
	if err != nil {
		return err
	}
	log.Info("policy loaded", "version", initial.Version)

	srv := &http.Server{
		Addr:              listenAddr,
		Handler:           api.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		// Long polls hold a request open for up to a minute.
		WriteTimeout: 75 * time.Second,
		IdleTimeout:  120 * time.Second,
		ErrorLog:     slog.NewLogLogger(log.Handler(), slog.LevelWarn),
		BaseContext:  func(net.Listener) context.Context { return ctx },
	}
	reg := telemetry.NewRegistry()
	admin := &http.Server{
		Addr:              adminAddr,
		ReadHeaderTimeout: 5 * time.Second,
		Handler:           telemetry.AdminHandler(reg, telemetry.Check{Name: "postgres", Fn: pool.Ping}),
	}

	g, ctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		log.Info("control plane listening", "addr", listenAddr)
		// Long polls may be waiting, so allow the full poll time to drain.
		return telemetry.Serve(ctx, srv, 65*time.Second, srv.ListenAndServe)
	})
	g.Go(func() error {
		return telemetry.Serve(ctx, admin, 5*time.Second, admin.ListenAndServe)
	})
	g.Go(func() error {
		// Hear about publishes made through any replica.
		store.Listen(ctx, log, func() {
			if err := api.Refresh(ctx); err != nil && ctx.Err() == nil {
				log.Error("refresh policy", "err", err)
			}
		})
		return nil
	})
	g.Go(func() error {
		// A slow safety net in case a notification is ever missed.
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-t.C:
				if err := api.Refresh(ctx); err != nil && ctx.Err() == nil {
					log.Warn("periodic refresh", "err", err)
				}
			}
		}
	})

	err = g.Wait()
	log.Info("control plane stopped")
	return err
}

// connect opens the pool and waits for Postgres, which may still be
// starting when this service comes up.
func connect(ctx context.Context, dbURL string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(dbURL)
	if err != nil {
		return nil, fmt.Errorf("TARPIT_DATABASE_URL: %w", err)
	}
	cfg.MaxConns = 20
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
		time.Sleep(time.Second)
	}
}
