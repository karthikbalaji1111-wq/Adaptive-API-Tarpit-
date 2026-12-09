package main

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/config"
)

func TestPoolConfigDefaults(t *testing.T) {
	cfg, err := poolConfig("postgres://tarpit@db:5432/tarpit?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MaxConns != 20 {
		t.Errorf("max conns = %d, want 20", cfg.MaxConns)
	}
	params := cfg.ConnConfig.RuntimeParams
	if params["application_name"] != "tarpit-control" || params["idle_in_transaction_session_timeout"] != "60s" {
		t.Errorf("runtime params = %v", params)
	}
	if params["tcp_keepalives_idle"] != "30" || params["tcp_keepalives_interval"] != "10" || params["tcp_keepalives_count"] != "3" {
		t.Errorf("keepalives = %v", params)
	}
}

func TestPoolConfigKeepsWhatTheURLSets(t *testing.T) {
	cfg, err := poolConfig("postgres://tarpit@db:5432/tarpit?pool_max_conns=50&application_name=ops&idle_in_transaction_session_timeout=5s&tcp_keepalives_idle=120")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MaxConns != 50 {
		t.Errorf("max conns = %d, want 50 from the URL", cfg.MaxConns)
	}
	params := cfg.ConnConfig.RuntimeParams
	if params["application_name"] != "ops" || params["idle_in_transaction_session_timeout"] != "5s" || params["tcp_keepalives_idle"] != "120" {
		t.Errorf("runtime params = %v", params)
	}
	if _, err := poolConfig("::not a url"); err == nil {
		t.Error("a bad URL should fail")
	}
}

// Postgres must accept every session setting the pool sends, or no
// connection opens at all. Runs when TARPIT_TEST_POSTGRES_DSN is set.
func TestPostgresAcceptsTheSessionSettings(t *testing.T) {
	dsn := os.Getenv("TARPIT_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("TARPIT_TEST_POSTGRES_DSN is not set")
	}
	cfg, err := poolConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	var name, idle, keepalive string
	err = pool.QueryRow(context.Background(),
		`SELECT current_setting('application_name'), current_setting('idle_in_transaction_session_timeout'), current_setting('tcp_keepalives_idle')`,
	).Scan(&name, &idle, &keepalive)
	if err != nil {
		t.Fatal(err)
	}
	// Over a Unix socket Postgres reports keepalives as 0, since there is
	// no TCP connection to probe.
	if name != "tarpit-control" || idle != "1min" || (keepalive != "30" && keepalive != "0") {
		t.Fatalf("settings = %q, %q, %q", name, idle, keepalive)
	}
}

func TestLoadRefusesSettingsThatCannotWork(t *testing.T) {
	base := map[string]string{
		"TARPIT_DATABASE_URL": "postgres://db/tarpit",
		"TARPIT_ADMIN_TOKEN":  "admin-token-0123456789abcdef0123456789",
		"TARPIT_READ_TOKEN":   "read-token-0123456789abcdef0123456789",
	}
	if _, err := load(config.FromMap(base)); err != nil {
		t.Fatalf("defaults refused: %v", err)
	}
	for key, value := range map[string]string{
		"TARPIT_SESSION_TTL":          "0s",
		"TARPIT_ALERTS_INTERVAL":      "-1s",
		"TARPIT_AUDIT_RETENTION_DAYS": "3",
		"TARPIT_DASHBOARD_URL":        "tarpit.example.com",
	} {
		env := map[string]string{key: value}
		for k, v := range base {
			env[k] = v
		}
		_, err := load(config.FromMap(env))
		if err == nil || !strings.Contains(err.Error(), key) {
			t.Errorf("%s=%s: got %v", key, value, err)
		}
	}
}
