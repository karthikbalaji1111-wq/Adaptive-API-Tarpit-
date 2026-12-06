package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/bundle"
	"github.com/karthikbalaji1111-wq/adaptive-api-tarpit-/internal/policy"
)

// TenantInfo is a tenant without its policy, as listed in the dashboard.
type TenantInfo struct {
	ID            string    `json:"id"`
	Name          string    `json:"name"`
	Hosts         []string  `json:"hosts"`
	Upstream      string    `json:"upstream"`
	Disabled      bool      `json:"disabled"`
	PolicyVersion int64     `json:"policy_version"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// Revision describes one published policy version.
type Revision struct {
	Version   int64     `json:"version"`
	Author    string    `json:"author"`
	CreatedAt time.Time `json:"created_at"`
}

const tenantColumns = `t.id, t.name, t.hosts, t.upstream, t.disabled, t.created_at, t.updated_at,
	COALESCE((SELECT MAX(version) FROM policy_revisions p WHERE p.tenant_id = t.id), 0)`

func scanTenant(row pgx.Row) (TenantInfo, error) {
	var t TenantInfo
	err := row.Scan(&t.ID, &t.Name, &t.Hosts, &t.Upstream, &t.Disabled, &t.CreatedAt, &t.UpdatedAt, &t.PolicyVersion)
	return t, err
}

// ListTenants returns tenants by id. When ids is nil, every tenant is
// returned; this is for superadmins.
func (db *DB) ListTenants(ctx context.Context, ids []string) ([]TenantInfo, error) {
	q := `SELECT ` + tenantColumns + ` FROM tenants t WHERE $1::text[] IS NULL OR t.id = ANY($1) ORDER BY t.id`
	rows, err := db.pool.Query(ctx, q, ids)
	if err != nil {
		return nil, fmt.Errorf("list tenants: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (TenantInfo, error) { return scanTenant(r) })
	if err != nil {
		return nil, fmt.Errorf("list tenants: %w", err)
	}
	return out, nil
}

// GetTenant returns one tenant.
func (db *DB) GetTenant(ctx context.Context, id string) (TenantInfo, error) {
	t, err := scanTenant(db.pool.QueryRow(ctx, `SELECT `+tenantColumns+` FROM tenants t WHERE t.id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return t, ErrNotFound
	}
	return t, err
}

// TenantInput is what can be set when creating or changing a tenant.
type TenantInput struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Hosts    []string `json:"hosts"`
	Upstream string   `json:"upstream"`
	Disabled bool     `json:"disabled"`
}

func (in TenantInput) validate() error {
	t := bundle.Tenant{ID: in.ID, Name: in.Name, Hosts: in.Hosts, Upstream: in.Upstream, Policy: policy.Policy{Rules: []policy.Rule{}}}
	return invalid(t.Validate())
}

// CreateTenant adds a tenant with an empty policy, makes ownerID its owner
// when given, and records the change.
func (db *DB) CreateTenant(ctx context.Context, in TenantInput, ownerID string, actor string) (TenantInfo, error) {
	if err := in.validate(); err != nil {
		return TenantInfo{}, err
	}
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO tenants (id, name, hosts, upstream, disabled) VALUES ($1, $2, $3, $4, $5)`,
			in.ID, in.Name, in.Hosts, in.Upstream, in.Disabled)
		if isUniqueViolation(err) {
			return ErrExists
		}
		if err != nil {
			return err
		}
		if err := checkHostsFree(ctx, tx, in.ID, in.Hosts); err != nil {
			return err
		}
		empty, _ := json.Marshal(policy.Policy{Version: 1, Rules: []policy.Rule{}})
		if _, err := tx.Exec(ctx, `INSERT INTO policy_revisions (tenant_id, version, body, author) VALUES ($1, 1, $2, $3)`,
			in.ID, empty, actor); err != nil {
			return err
		}
		if ownerID != "" {
			if _, err := tx.Exec(ctx, `INSERT INTO memberships (user_id, tenant_id, role) VALUES ($1, $2, 'owner')`, ownerID, in.ID); err != nil {
				return err
			}
		}
		if err := audit(ctx, tx, in.ID, actor, "tenant.create", in.ID, in); err != nil {
			return err
		}
		return bumpConfig(ctx, tx)
	})
	if err != nil {
		return TenantInfo{}, wrapStoreErr("create tenant", err)
	}
	return db.GetTenant(ctx, in.ID)
}

// UpdateTenant changes a tenant's name, hosts, upstream or disabled flag.
func (db *DB) UpdateTenant(ctx context.Context, in TenantInput, actor string) (TenantInfo, error) {
	if err := in.validate(); err != nil {
		return TenantInfo{}, err
	}
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE tenants SET name = $2, hosts = $3, upstream = $4, disabled = $5, updated_at = now() WHERE id = $1`,
			in.ID, in.Name, in.Hosts, in.Upstream, in.Disabled)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		if err := checkHostsFree(ctx, tx, in.ID, in.Hosts); err != nil {
			return err
		}
		if err := audit(ctx, tx, in.ID, actor, "tenant.update", in.ID, in); err != nil {
			return err
		}
		return bumpConfig(ctx, tx)
	})
	if err != nil {
		return TenantInfo{}, wrapStoreErr("update tenant", err)
	}
	return db.GetTenant(ctx, in.ID)
}

// HostTakenError says which tenant already uses a host.
type HostTakenError struct{ Host, Tenant string }

func (e *HostTakenError) Error() string {
	return fmt.Sprintf("host %q is already used by tenant %q", e.Host, e.Tenant)
}

// checkHostsFree makes sure no other live tenant claims the same hosts.
// The config row lock taken by bumpConfig is not held yet here, so we take
// a table lock to stop two tenants grabbing the same host at once.
func checkHostsFree(ctx context.Context, tx pgx.Tx, id string, hosts []string) error {
	if _, err := tx.Exec(ctx, `LOCK TABLE tenants IN SHARE ROW EXCLUSIVE MODE`); err != nil {
		return err
	}
	var host, other string
	err := tx.QueryRow(ctx, `SELECT h, t.id FROM tenants t, unnest(t.hosts) h
		WHERE t.id <> $1 AND NOT t.disabled AND h = ANY($2) LIMIT 1`, id, hosts).Scan(&host, &other)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return &HostTakenError{Host: host, Tenant: other}
}

// Policy returns a tenant's active policy.
func (db *DB) Policy(ctx context.Context, tenantID string) (*policy.Policy, error) {
	return db.policyAt(ctx, tenantID, 0)
}

// PolicyVersion returns one past version of a tenant's policy.
func (db *DB) PolicyVersion(ctx context.Context, tenantID string, version int64) (*policy.Policy, error) {
	return db.policyAt(ctx, tenantID, version)
}

func (db *DB) policyAt(ctx context.Context, tenantID string, version int64) (*policy.Policy, error) {
	var body []byte
	err := db.pool.QueryRow(ctx, `SELECT body FROM policy_revisions WHERE tenant_id = $1 AND ($2 = 0 OR version = $2)
		ORDER BY version DESC LIMIT 1`, tenantID, version).Scan(&body)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load policy: %w", err)
	}
	return decodeStoredPolicy(body)
}

// PublishPolicy saves p as the tenant's next policy version. When
// baseVersion is not -1 and the tenant has moved on since, it fails with
// ErrVersionConflict, so two people editing at once cannot overwrite each
// other by accident.
func (db *DB) PublishPolicy(ctx context.Context, tenantID string, p *policy.Policy, baseVersion int64, actor string) (*policy.Policy, error) {
	next := *p
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		// Lock the tenant row so concurrent publishes take turns.
		var current int64
		err := tx.QueryRow(ctx, `SELECT COALESCE((SELECT MAX(version) FROM policy_revisions WHERE tenant_id = t.id), 0)
			FROM tenants t WHERE t.id = $1 FOR UPDATE`, tenantID).Scan(&current)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if baseVersion >= 0 && baseVersion != current {
			return ErrVersionConflict
		}
		next.Version = current + 1
		body, err := json.Marshal(&next)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO policy_revisions (tenant_id, version, body, author) VALUES ($1, $2, $3, $4)`,
			tenantID, next.Version, body, actor); err != nil {
			return err
		}
		details := map[string]any{"version": next.Version, "rules": len(next.Rules)}
		if err := audit(ctx, tx, tenantID, actor, "policy.publish", fmt.Sprintf("v%d", next.Version), details); err != nil {
			return err
		}
		return bumpConfig(ctx, tx)
	})
	if err != nil {
		return nil, wrapStoreErr("publish policy", err)
	}
	return &next, nil
}

// PolicyHistory lists a tenant's recent policy versions, newest first.
func (db *DB) PolicyHistory(ctx context.Context, tenantID string, limit int) ([]Revision, error) {
	rows, err := db.pool.Query(ctx, `SELECT version, author, created_at FROM policy_revisions
		WHERE tenant_id = $1 ORDER BY version DESC LIMIT $2`, tenantID, limit)
	if err != nil {
		return nil, fmt.Errorf("policy history: %w", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Revision])
	if err != nil {
		return nil, fmt.Errorf("policy history: %w", err)
	}
	return out, nil
}

// Bundle assembles every tenant and its active policy at the current
// configuration version. It reads in one repeatable-read transaction so
// the version and the contents always match.
func (db *DB) Bundle(ctx context.Context) (*bundle.Bundle, error) {
	b := &bundle.Bundle{Tenants: []bundle.Tenant{}}
	err := pgx.BeginTxFunc(ctx, db.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT version FROM config_version`).Scan(&b.Version); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT t.id, t.name, t.hosts, t.upstream, t.disabled, p.body
			FROM tenants t
			JOIN LATERAL (SELECT body FROM policy_revisions WHERE tenant_id = t.id ORDER BY version DESC LIMIT 1) p ON true
			ORDER BY t.id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var t bundle.Tenant
			var body []byte
			if err := rows.Scan(&t.ID, &t.Name, &t.Hosts, &t.Upstream, &t.Disabled, &body); err != nil {
				return err
			}
			p, err := decodeStoredPolicy(body)
			if err != nil {
				return fmt.Errorf("tenant %s: %w", t.ID, err)
			}
			t.Policy = *p
			b.Tenants = append(b.Tenants, t)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("load bundle: %w", err)
	}
	return b, nil
}

func decodeStoredPolicy(body []byte) (*policy.Policy, error) {
	// Stored policies were checked before saving, but we check again in
	// case the table was edited by hand.
	p, err := policy.Parse(body)
	if err != nil {
		return nil, fmt.Errorf("stored policy is invalid: %w", err)
	}
	return p, nil
}

// wrapStoreErr adds context to unexpected errors but leaves the ones
// callers check for untouched.
func wrapStoreErr(op string, err error) error {
	var taken *HostTakenError
	var bad *InvalidError
	switch {
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrExists), errors.Is(err, ErrVersionConflict),
		errors.Is(err, ErrLastOwner), errors.As(err, &taken), errors.As(err, &bad):
		return err
	}
	return fmt.Errorf("%s: %w", op, err)
}
