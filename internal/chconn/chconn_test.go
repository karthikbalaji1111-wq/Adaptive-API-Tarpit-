package chconn

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestConnectRejectsBadDSN(t *testing.T) {
	if _, err := Connect("clickhouse://[::1", 1); err == nil || !strings.Contains(err.Error(), "dsn") {
		t.Fatalf("err = %v, want a DSN error", err)
	}
}

func TestConnectDoesNotDial(t *testing.T) {
	// Nothing listens on port 1, so this only works if no connection is made.
	conn, err := Connect("clickhouse://127.0.0.1:1/tarpit", 1)
	if err != nil {
		t.Fatalf("Connect should not need the server: %v", err)
	}
	defer func() { _ = conn.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := conn.Ping(ctx); err == nil {
		t.Fatal("ping should fail with no server")
	}
}

func TestOpenNeedsTheServer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := Open(ctx, "clickhouse://127.0.0.1:1/tarpit", 1); err == nil || !strings.Contains(err.Error(), "ping") {
		t.Fatalf("err = %v, want a ping error", err)
	}
}
