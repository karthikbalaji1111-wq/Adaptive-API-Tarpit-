// Package chtest gives each test package its own ClickHouse database.
// go test runs packages in parallel, and tests that drop and recreate the
// same tables in one shared database would trip over each other.
package chtest

import (
	"context"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/chconn"
)

// DSN returns a DSN for a fresh database named after the one in
// TARPIT_TEST_CLICKHOUSE_DSN plus name, creating it. It skips the test
// when the variable is not set.
func DSN(t testing.TB, name string) string {
	t.Helper()
	base := os.Getenv("TARPIT_TEST_CLICKHOUSE_DSN")
	if base == "" {
		t.Skip("TARPIT_TEST_CLICKHOUSE_DSN is not set")
	}
	u, err := url.Parse(base)
	if err != nil {
		t.Fatalf("TARPIT_TEST_CLICKHOUSE_DSN: %v", err)
	}
	db := strings.Trim(u.Path, "/")
	if db == "" {
		db = "default"
	}
	db += "_" + name
	ctx := context.Background()
	conn, err := chconn.Open(ctx, base, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.Exec(ctx, "DROP DATABASE IF EXISTS "+db); err != nil {
		t.Fatal(err)
	}
	if err := conn.Exec(ctx, "CREATE DATABASE "+db); err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + db
	return u.String()
}
