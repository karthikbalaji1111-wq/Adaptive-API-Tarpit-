// Package controlplane is the service that owns configuration and access.
//
// Operators manage tenants, policies, people and keys through its API. It
// keeps everything in Postgres, records every change in an audit log, and
// pushes each new configuration bundle to all proxies within moments.
package controlplane

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"sort"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// notifyChannel is the Postgres channel used to tell every control plane
// replica that the configuration changed.
const notifyChannel = "tarpit_config_changed"

// migrateLockID is an arbitrary number used with pg_advisory_lock so that
// replicas starting at the same time do not run migrations twice.
const migrateLockID = 7_242_002

// Errors returned by the store.
var (
	ErrNotFound        = errors.New("not found")
	ErrExists          = errors.New("already exists")
	ErrVersionConflict = errors.New("changed by someone else, reload and try again")
)

// InvalidError means the caller sent something that cannot be saved. The
// API answers it with 422 and the message.
type InvalidError struct{ Err error }

func (e *InvalidError) Error() string { return e.Err.Error() }
func (e *InvalidError) Unwrap() error { return e.Err }

func invalid(err error) error {
	if err == nil {
		return nil
	}
	return &InvalidError{Err: err}
}

// DB is the Postgres store.
type DB struct {
	pool *pgxpool.Pool
}

// NewDB wraps a connection pool.
func NewDB(pool *pgxpool.Pool) *DB { return &DB{pool: pool} }

// Ping checks the connection.
func (db *DB) Ping(ctx context.Context) error { return db.pool.Ping(ctx) }

// Migrate applies any migrations that have not run yet.
func (db *DB) Migrate(ctx context.Context) error {
	conn, err := db.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	defer conn.Release()

	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, migrateLockID); err != nil {
		return fmt.Errorf("migrate lock: %w", err)
	}
	defer func() {
		_, _ = conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock($1)`, migrateLockID)
	}()

	if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		name TEXT PRIMARY KEY, applied_at TIMESTAMPTZ NOT NULL DEFAULT now())`); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}

	names, err := fs.Glob(migrationFiles, "migrations/*.sql")
	if err != nil {
		return err
	}
	sort.Strings(names)
	for _, name := range names {
		var done bool
		if err := conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE name = $1)`, name).Scan(&done); err != nil {
			return fmt.Errorf("migrate %s: %w", name, err)
		}
		if done {
			continue
		}
		sql, err := migrationFiles.ReadFile(name)
		if err != nil {
			return err
		}
		err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, string(sql)); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO schema_migrations (name) VALUES ($1)`, name)
			return err
		})
		if err != nil {
			return fmt.Errorf("migrate %s: %w", name, err)
		}
	}
	return nil
}

// bumpConfig raises the configuration version inside tx and tells every
// replica about it once tx commits. Any change that proxies must see goes
// through here. The row lock it takes also puts such changes in a single
// order, so two of them can never get the same version.
func bumpConfig(ctx context.Context, tx pgx.Tx) error {
	var v int64
	if err := tx.QueryRow(ctx, `UPDATE config_version SET version = version + 1 RETURNING version`).Scan(&v); err != nil {
		return fmt.Errorf("bump config version: %w", err)
	}
	if _, err := tx.Exec(ctx, `SELECT pg_notify($1, $2)`, notifyChannel, strconv.FormatInt(v, 10)); err != nil {
		return fmt.Errorf("notify: %w", err)
	}
	return nil
}

// CatchUpVersion raises the configuration version past seen when the
// database is behind it. That happens when Postgres is restored from a
// backup while proxies run a later version: they only take newer
// versions, so without this they would ignore every change until the
// count passed theirs again. It reports whether it raised anything.
func (db *DB) CatchUpVersion(ctx context.Context, seen int64) (bool, error) {
	raised := false
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		var v int64
		err := tx.QueryRow(ctx, `UPDATE config_version SET version = $1 + 1 WHERE version < $1 RETURNING version`, seen).Scan(&v)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		raised = true
		_, err = tx.Exec(ctx, `SELECT pg_notify($1, $2)`, notifyChannel, strconv.FormatInt(v, 10))
		return err
	})
	if err != nil {
		return false, fmt.Errorf("catch up config version: %w", err)
	}
	return raised, nil
}

// Listen calls onChange every time the configuration changes, through any
// replica. It reconnects on its own and returns only when ctx is done. It
// also calls onChange after every reconnect, because notifications sent
// while disconnected are lost.
func (db *DB) Listen(ctx context.Context, log *slog.Logger, onChange func()) {
	backoff := 250 * time.Millisecond
	for ctx.Err() == nil {
		err := db.listenOnce(ctx, func() {
			backoff = 250 * time.Millisecond
			onChange()
		})
		if ctx.Err() != nil {
			return
		}
		log.Warn("config listener disconnected, retrying", "err", err, "in", backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 10*time.Second)
	}
}

func (db *DB) listenOnce(ctx context.Context, onChange func()) error {
	pooled, err := db.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	// LISTEN state belongs to the connection, so take it out of the pool
	// for good and close it when we are done.
	conn := pooled.Hijack()
	defer conn.Close(context.WithoutCancel(ctx))

	if _, err := conn.Exec(ctx, "LISTEN "+pgx.Identifier{notifyChannel}.Sanitize()); err != nil {
		return err
	}
	onChange()
	for {
		if _, err := conn.WaitForNotification(ctx); err != nil {
			return err
		}
		onChange()
	}
}

// isUniqueViolation reports whether err is a duplicate key error.
func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}
