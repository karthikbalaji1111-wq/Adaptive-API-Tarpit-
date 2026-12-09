// Package chconn opens ClickHouse connections the same way for every
// service.
package chconn

import (
	"context"
	"fmt"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
)

// Open connects using a DSN such as clickhouse://user:pass@host:9000/tarpit
// and checks that the server answers.
func Open(ctx context.Context, dsn string, maxConns int) (driver.Conn, error) {
	conn, err := Connect(dsn, maxConns)
	if err != nil {
		return nil, err
	}
	if err := conn.Ping(ctx); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("clickhouse ping: %w", err)
	}
	return conn, nil
}

// Connect sets up a pool without waiting for the server. Connections
// are made on first use, so a service that can run without ClickHouse
// starts while it is down and uses it once it is back.
func Connect(dsn string, maxConns int) (driver.Conn, error) {
	opts, err := clickhouse.ParseDSN(dsn)
	if err != nil {
		return nil, fmt.Errorf("clickhouse dsn: %w", err)
	}
	opts.DialTimeout = 5 * time.Second
	opts.MaxOpenConns = maxConns
	conn, err := clickhouse.Open(opts)
	if err != nil {
		return nil, fmt.Errorf("clickhouse: %w", err)
	}
	return conn, nil
}
