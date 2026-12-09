package controlplane

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/rand/v2"
	"slices"
	"time"
)

// loginLimiter counts failed sign ins in Postgres, so every control plane
// replica shares one count and running more replicas gives an attacker no
// more guesses.
type loginLimiter struct {
	db     *DB
	limit  int
	window time.Duration
}

func attemptKey(k string) string {
	sum := sha256.Sum256([]byte(k))
	return hex.EncodeToString(sum[:])
}

func attemptKeys(keys []string) []string {
	out := make([]string, len(keys))
	for i, k := range keys {
		out[i] = attemptKey(k)
	}
	// Rows are locked in one order everywhere, so two sign ins never wait
	// on each other's locks.
	slices.Sort(out)
	return slices.Compact(out)
}

// take counts one attempt against every key and returns zero, or, when
// any key has used up its attempts, counts nothing and returns how long
// to wait. The rows stay locked from the check to the count, so attempts
// sent at the same moment to different replicas cannot slip past together.
func (l *loginLimiter) take(ctx context.Context, keys ...string) (time.Duration, error) {
	hashed := attemptKeys(keys)
	tx, err := l.db.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("login limit: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, `INSERT INTO login_attempts (key, count, until)
		SELECT k, 0, clock_timestamp() FROM unnest($1::text[]) AS k ORDER BY k
		ON CONFLICT (key) DO NOTHING`, hashed); err != nil {
		return 0, fmt.Errorf("login limit: %w", err)
	}
	// Lock first, then read in a new statement, which sees what the
	// attempts that held the locks before us wrote.
	if _, err := tx.Exec(ctx, `SELECT 1 FROM login_attempts WHERE key = ANY($1) ORDER BY key FOR UPDATE`, hashed); err != nil {
		return 0, fmt.Errorf("login limit: %w", err)
	}
	var waitSeconds float64
	if err := tx.QueryRow(ctx, `SELECT coalesce(extract(epoch FROM max(until - clock_timestamp())), 0)::float8
		FROM login_attempts WHERE key = ANY($1) AND until > clock_timestamp() AND count >= $2`, hashed, l.limit).Scan(&waitSeconds); err != nil {
		return 0, fmt.Errorf("login limit: %w", err)
	}
	wait := time.Duration(waitSeconds * float64(time.Second))
	if wait > 0 {
		return wait, tx.Commit(ctx)
	}
	if _, err := tx.Exec(ctx, `UPDATE login_attempts SET
		count = CASE WHEN until <= clock_timestamp() THEN 1 ELSE count + 1 END,
		until = CASE WHEN until <= clock_timestamp() THEN clock_timestamp() + $2::interval ELSE until END
		WHERE key = ANY($1)`, hashed, l.window.String()); err != nil {
		return 0, fmt.Errorf("login limit: %w", err)
	}
	// Now and then, clear out counts that ran out long ago.
	if rand.IntN(100) == 0 { //nolint:gosec // only spreads out cleanup
		if _, err := tx.Exec(ctx, `DELETE FROM login_attempts WHERE until < now() - interval '1 day'`); err != nil {
			return 0, fmt.Errorf("login limit: %w", err)
		}
	}
	return 0, tx.Commit(ctx)
}

// refund gives back one attempt, for one that turned out to succeed.
func (l *loginLimiter) refund(ctx context.Context, key string) error {
	_, err := l.db.pool.Exec(ctx, `UPDATE login_attempts SET count = greatest(count - 1, 0) WHERE key = $1`, attemptKey(key))
	return err
}

// reset forgets every attempt against a key.
func (l *loginLimiter) reset(ctx context.Context, key string) error {
	_, err := l.db.pool.Exec(ctx, `DELETE FROM login_attempts WHERE key = $1`, attemptKey(key))
	return err
}
