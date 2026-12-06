package controlplane

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"sort"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/policy"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// notifyChannel is the Postgres channel used to tell every control plane
// replica that a new policy was published.
const notifyChannel = "tarpit_policy_published"

// publishLockID is an arbitrary number used with pg_advisory_xact_lock so
// that two publishes never pick the same version number.
const publishLockID = 7_242_001

// Postgres is the Store used in production.
type Postgres struct {
	pool *pgxpool.Pool
}

// NewPostgres wraps a connection pool.
func NewPostgres(pool *pgxpool.Pool) *Postgres { return &Postgres{pool: pool} }

// Migrate applies any migrations that have not run yet. It holds an
// advisory lock while it works, so several replicas starting at once is safe.
func (s *Postgres) Migrate(ctx context.Context) error {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	defer conn.Release()

	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, publishLockID+1); err != nil {
		return fmt.Errorf("migrate lock: %w", err)
	}
	defer func() {
		_, _ = conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock($1)`, publishLockID+1)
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

// Latest implements Store.
func (s *Postgres) Latest(ctx context.Context) (*policy.Policy, error) {
	var body []byte
	err := s.pool.QueryRow(ctx, `SELECT body FROM policy_revisions ORDER BY version DESC LIMIT 1`).Scan(&body)
	if errors.Is(err, pgx.ErrNoRows) {
		return &policy.Policy{Rules: []policy.Rule{}}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("load latest policy: %w", err)
	}
	return decodeStored(body)
}

// Get implements Store.
func (s *Postgres) Get(ctx context.Context, version int64) (*policy.Policy, error) {
	var body []byte
	err := s.pool.QueryRow(ctx, `SELECT body FROM policy_revisions WHERE version = $1`, version).Scan(&body)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load policy %d: %w", version, err)
	}
	return decodeStored(body)
}

// Publish implements Store. The insert and the NOTIFY are in the same
// transaction, so replicas only hear about versions that really committed.
func (s *Postgres) Publish(ctx context.Context, p *policy.Policy, baseVersion int64, author string) (*policy.Policy, error) {
	next := *p
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, publishLockID); err != nil {
			return err
		}
		var current int64
		if err := tx.QueryRow(ctx, `SELECT COALESCE(MAX(version), 0) FROM policy_revisions`).Scan(&current); err != nil {
			return err
		}
		if baseVersion != AnyVersion && baseVersion != current {
			return ErrVersionConflict
		}

		next.Version = current + 1
		body, err := json.Marshal(&next)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO policy_revisions (version, body, author) VALUES ($1, $2, $3)`,
			next.Version, body, author); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `SELECT pg_notify($1, $2)`, notifyChannel, strconv.FormatInt(next.Version, 10))
		return err
	})
	if err != nil {
		if errors.Is(err, ErrVersionConflict) {
			return nil, err
		}
		return nil, fmt.Errorf("publish policy: %w", err)
	}
	return &next, nil
}

// History implements Store.
func (s *Postgres) History(ctx context.Context, limit int) ([]Revision, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT version, author, created_at FROM policy_revisions ORDER BY version DESC LIMIT $1`, limit)
	if err != nil {
		return nil, fmt.Errorf("policy history: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Revision, error) {
		var r Revision
		err := row.Scan(&r.Version, &r.Author, &r.CreatedAt)
		return r, err
	})
	if err != nil {
		return nil, fmt.Errorf("policy history: %w", err)
	}
	return out, nil
}

// Listen calls onPublish every time any replica publishes a policy. It
// reconnects on its own after errors and returns only when ctx is done.
// The callback also runs after every reconnect, because notifications sent
// while we were disconnected are lost.
func (s *Postgres) Listen(ctx context.Context, log *slog.Logger, onPublish func()) {
	backoff := 250 * time.Millisecond
	for ctx.Err() == nil {
		err := s.listenOnce(ctx, func() {
			backoff = 250 * time.Millisecond
			onPublish()
		})
		if ctx.Err() != nil {
			return
		}
		log.Warn("policy listener disconnected, retrying", "err", err, "in", backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 10*time.Second)
	}
}

func (s *Postgres) listenOnce(ctx context.Context, onPublish func()) error {
	pooled, err := s.pool.Acquire(ctx)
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
	onPublish()
	for {
		if _, err := conn.WaitForNotification(ctx); err != nil {
			return err
		}
		onPublish()
	}
}

func decodeStored(body []byte) (*policy.Policy, error) {
	// Stored policies were validated before saving, but we check again in
	// case the table was edited by hand.
	p, err := policy.Parse(body)
	if err != nil {
		return nil, fmt.Errorf("stored policy is invalid: %w", err)
	}
	return p, nil
}
