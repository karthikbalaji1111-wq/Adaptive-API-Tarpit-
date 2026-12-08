package controlplane

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// AuditEntry is one recorded change.
type AuditEntry struct {
	ID       int64           `json:"id"`
	At       time.Time       `json:"at"`
	TenantID *string         `json:"tenant_id"`
	Actor    string          `json:"actor"`
	Action   string          `json:"action"`
	Target   string          `json:"target"`
	Details  json.RawMessage `json:"details"`
}

// audit records an entry inside tx. tenantID may be empty for changes that
// are not about one tenant.
func audit(ctx context.Context, tx pgx.Tx, tenantID, actor, action, target string, details any) error {
	raw, err := json.Marshal(details)
	if err != nil {
		return err
	}
	var tid *string
	if tenantID != "" {
		tid = &tenantID
	}
	if _, err := tx.Exec(ctx, `INSERT INTO audit_log (tenant_id, actor, action, target, details) VALUES ($1, $2, $3, $4, $5)`,
		tid, actor, action, target, raw); err != nil {
		return fmt.Errorf("audit: %w", err)
	}
	return nil
}

// Audit records an entry on its own, for actions that change nothing else
// in the database, such as looking up who received a canary.
func (db *DB) Audit(ctx context.Context, tenantID, actor, action, target string, details any) error {
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		return audit(ctx, tx, tenantID, actor, action, target, details)
	})
}

// AuditLog returns a tenant's entries, newest first. Pass before as the id
// of the last entry seen to page back in time, or 0 to start at the top.
func (db *DB) AuditLog(ctx context.Context, tenantID string, before int64, limit int) ([]AuditEntry, error) {
	rows, err := db.pool.Query(ctx, `SELECT id, at, tenant_id, actor, action, target, details FROM audit_log
		WHERE tenant_id = $1 AND ($2 = 0 OR id < $2) ORDER BY id DESC LIMIT $3`, tenantID, before, limit)
	if err != nil {
		return nil, fmt.Errorf("audit log: %w", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[AuditEntry])
	if err != nil {
		return nil, fmt.Errorf("audit log: %w", err)
	}
	return out, nil
}

// EachAudit calls fn for every entry of a tenant since the given time,
// oldest first. Rows are read as they arrive, so a large log is never
// held in memory.
func (db *DB) EachAudit(ctx context.Context, tenantID string, since time.Time, fn func(AuditEntry) error) error {
	rows, err := db.pool.Query(ctx, `SELECT id, at, tenant_id, actor, action, target, details FROM audit_log
		WHERE tenant_id = $1 AND at >= $2 ORDER BY id`, tenantID, since)
	if err != nil {
		return fmt.Errorf("audit export: %w", err)
	}
	var e AuditEntry
	_, err = pgx.ForEachRow(rows, []any{&e.ID, &e.At, &e.TenantID, &e.Actor, &e.Action, &e.Target, &e.Details}, func() error {
		return fn(e)
	})
	if err != nil {
		return fmt.Errorf("audit export: %w", err)
	}
	return nil
}

// pruneBatch caps how many audit rows one delete removes, so a first
// prune of a large log never holds a long lock.
const pruneBatch = 5000

// PruneAudit deletes audit entries older than keep and returns how many
// went. It deletes in batches and stops early if ctx ends.
func (db *DB) PruneAudit(ctx context.Context, keep time.Duration) (int64, error) {
	cut := time.Now().Add(-keep)
	var total int64
	for {
		tag, err := db.pool.Exec(ctx, `DELETE FROM audit_log WHERE id IN (
			SELECT id FROM audit_log WHERE at < $1 ORDER BY at LIMIT $2)`, cut, pruneBatch)
		if err != nil {
			return total, fmt.Errorf("prune audit log: %w", err)
		}
		total += tag.RowsAffected()
		if tag.RowsAffected() < pruneBatch {
			return total, nil
		}
	}
}
