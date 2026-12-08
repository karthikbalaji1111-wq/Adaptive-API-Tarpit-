package controlplane

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Role is what someone may do inside a tenant. Each role can do
// everything the roles below it can.
type Role string

// The roles, strongest first.
const (
	RoleOwner   Role = "owner"   // everything, including managing members
	RoleAdmin   Role = "admin"   // edit tenant settings, policies and keys
	RoleAnalyst Role = "analyst" // read everything, look up canaries
	RoleViewer  Role = "viewer"  // read dashboards and policies
	RoleNone    Role = ""
)

func (r Role) rank() int {
	switch r {
	case RoleOwner:
		return 4
	case RoleAdmin:
		return 3
	case RoleAnalyst:
		return 2
	case RoleViewer:
		return 1
	}
	return 0
}

// AtLeast reports whether r includes everything min may do.
func (r Role) AtLeast(min Role) bool { return r.rank() >= min.rank() && min.rank() > 0 }

// Valid reports whether r is a known role.
func (r Role) Valid() bool { return r.rank() > 0 }

// User is a person who can sign in to the dashboard.
type User struct {
	ID          string     `json:"id"`
	Email       string     `json:"email"`
	Name        string     `json:"name"`
	Superadmin  bool       `json:"superadmin"`
	Disabled    bool       `json:"disabled"`
	HasPassword bool       `json:"has_password"`
	SSO         bool       `json:"sso"`
	CreatedAt   time.Time  `json:"created_at"`
	LastLoginAt *time.Time `json:"last_login_at"`
}

const userColumns = `id::text, email, name, superadmin, disabled, password_hash IS NOT NULL, oidc_subject IS NOT NULL, created_at, last_login_at`

func scanUser(row pgx.Row) (User, error) {
	var u User
	err := row.Scan(&u.ID, &u.Email, &u.Name, &u.Superadmin, &u.Disabled, &u.HasPassword, &u.SSO, &u.CreatedAt, &u.LastLoginAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return u, ErrNotFound
	}
	return u, err
}

// NormalizeEmail lowercases and checks an email address.
func NormalizeEmail(email string) (string, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	addr, err := mail.ParseAddress(email)
	if err != nil || addr.Address != email || len(email) > 254 {
		return "", errors.New("invalid email address")
	}
	return email, nil
}

// UserByID returns a user.
func (db *DB) UserByID(ctx context.Context, id string) (User, error) {
	return scanUser(db.pool.QueryRow(ctx, `SELECT `+userColumns+` FROM users WHERE id::text = $1`, id))
}

// UserByEmail returns a user and their password hash, which is empty when
// they have none.
func (db *DB) UserByEmail(ctx context.Context, email string) (User, string, error) {
	var hash *string
	var u User
	err := db.pool.QueryRow(ctx, `SELECT `+userColumns+`, password_hash FROM users WHERE email = $1`, email).
		Scan(&u.ID, &u.Email, &u.Name, &u.Superadmin, &u.Disabled, &u.HasPassword, &u.SSO, &u.CreatedAt, &u.LastLoginAt, &hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return u, "", ErrNotFound
	}
	if err != nil {
		return u, "", fmt.Errorf("load user: %w", err)
	}
	if hash == nil {
		return u, "", nil
	}
	return u, *hash, nil
}

// EnsureSuperadmin creates the first superadmin if no user has that email
// yet. It never changes an existing user, so restarting with the same
// settings is harmless and an old bootstrap password cannot be used to
// reset a changed one.
func (db *DB) EnsureSuperadmin(ctx context.Context, email, password string) (bool, error) {
	email, err := NormalizeEmail(email)
	if err != nil {
		return false, err
	}
	hash, err := HashPassword(password)
	if err != nil {
		return false, err
	}
	created := false
	err = pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `INSERT INTO users (email, name, password_hash, superadmin) VALUES ($1, 'Administrator', $2, true)
			ON CONFLICT (email) DO NOTHING`, email, hash)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		created = true
		return audit(ctx, tx, "", "system", "user.bootstrap", email, map[string]any{"superadmin": true})
	})
	return created, err
}

// FindOrLinkOIDCUser finds the user for an SSO login. A known subject wins.
// Otherwise a user with the same verified email is linked to the subject;
// this is how invited people sign in the first time. There is no
// self-signup: an email nobody was invited with gets ErrNotFound.
func (db *DB) FindOrLinkOIDCUser(ctx context.Context, subject, email string) (User, error) {
	u, err := scanUser(db.pool.QueryRow(ctx, `SELECT `+userColumns+` FROM users WHERE oidc_subject = $1`, subject))
	if !errors.Is(err, ErrNotFound) {
		return u, err
	}
	email, err = NormalizeEmail(email)
	if err != nil {
		return u, ErrNotFound
	}
	u, err = scanUser(db.pool.QueryRow(ctx, `UPDATE users SET oidc_subject = $2 WHERE email = $1 AND oidc_subject IS NULL
		RETURNING `+userColumns, email, subject))
	if err == nil {
		_ = db.Audit(ctx, "", email, "user.sso_link", email, map[string]any{"subject": subject})
	}
	return u, err
}

// TouchLogin records a successful login.
func (db *DB) TouchLogin(ctx context.Context, userID string) error {
	_, err := db.pool.Exec(ctx, `UPDATE users SET last_login_at = now() WHERE id::text = $1`, userID)
	return err
}

// SetPassword changes a user's password and signs them out everywhere else.
func (db *DB) SetPassword(ctx context.Context, userID, password, actor string) error {
	hash, err := HashPassword(password)
	if err != nil {
		return invalid(err)
	}
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE users SET password_hash = $2 WHERE id::text = $1`, userID, hash)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		if _, err := tx.Exec(ctx, `DELETE FROM sessions WHERE user_id::text = $1`, userID); err != nil {
			return err
		}
		return audit(ctx, tx, "", actor, "user.password", userID, struct{}{})
	})
}

// ListUsers returns every user, for superadmins.
func (db *DB) ListUsers(ctx context.Context) ([]User, error) {
	rows, err := db.pool.Query(ctx, `SELECT `+userColumns+` FROM users ORDER BY email`)
	if err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (User, error) { return scanUser(r) })
	if err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	return out, nil
}

// UserUpdate holds the fields a superadmin may change. Nil fields stay as
// they are.
type UserUpdate struct {
	Name       *string `json:"name"`
	Disabled   *bool   `json:"disabled"`
	Superadmin *bool   `json:"superadmin"`
	Password   *string `json:"password"`
}

// UpdateUser changes a user. Disabling a user or changing their password
// also signs them out everywhere.
func (db *DB) UpdateUser(ctx context.Context, userID string, in UserUpdate, actor string) (User, error) {
	var hash *string
	if in.Password != nil {
		h, err := HashPassword(*in.Password)
		if err != nil {
			return User{}, invalid(err)
		}
		hash = &h
	}
	var u User
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		var err error
		u, err = scanUser(tx.QueryRow(ctx, `UPDATE users SET
				name = COALESCE($2, name),
				disabled = COALESCE($3, disabled),
				superadmin = COALESCE($4, superadmin),
				password_hash = COALESCE($5, password_hash)
			WHERE id::text = $1 RETURNING `+userColumns, userID, in.Name, in.Disabled, in.Superadmin, hash))
		if err != nil {
			return err
		}
		if u.Disabled || hash != nil {
			if _, err := tx.Exec(ctx, `DELETE FROM sessions WHERE user_id::text = $1`, userID); err != nil {
				return err
			}
		}
		details := map[string]any{"name": in.Name, "disabled": in.Disabled, "superadmin": in.Superadmin, "password_changed": hash != nil}
		return audit(ctx, tx, "", actor, "user.update", u.Email, details)
	})
	if err != nil {
		return User{}, wrapStoreErr("update user", err)
	}
	return u, nil
}

// Memberships returns the role a user has in each tenant.
func (db *DB) Memberships(ctx context.Context, userID string) (map[string]Role, error) {
	rows, err := db.pool.Query(ctx, `SELECT tenant_id, role FROM memberships WHERE user_id::text = $1`, userID)
	if err != nil {
		return nil, fmt.Errorf("memberships: %w", err)
	}
	defer rows.Close()
	out := map[string]Role{}
	for rows.Next() {
		var t string
		var r Role
		if err := rows.Scan(&t, &r); err != nil {
			return nil, err
		}
		out[t] = r
	}
	return out, rows.Err()
}

// Member is a user's role in one tenant.
type Member struct {
	UserID string `json:"user_id"`
	Email  string `json:"email"`
	Name   string `json:"name"`
	Role   Role   `json:"role"`
}

// Members lists a tenant's members.
func (db *DB) Members(ctx context.Context, tenantID string) ([]Member, error) {
	rows, err := db.pool.Query(ctx, `SELECT u.id::text, u.email, u.name, m.role FROM memberships m
		JOIN users u ON u.id = m.user_id WHERE m.tenant_id = $1 ORDER BY u.email`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("members: %w", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Member])
	if err != nil {
		return nil, fmt.Errorf("members: %w", err)
	}
	return out, nil
}

// ErrLastOwner stops a tenant from losing its last owner.
var ErrLastOwner = errors.New("a tenant must keep at least one owner")

// SetMember gives the person with email a role in a tenant. If nobody has
// that email yet, a user is created without a password; they sign in with
// SSO, or a password can be passed here to set one.
func (db *DB) SetMember(ctx context.Context, tenantID, email, name string, role Role, password, actor string) (Member, error) {
	email, err := NormalizeEmail(email)
	if err != nil {
		return Member{}, invalid(err)
	}
	if !role.Valid() {
		return Member{}, invalid(errors.New("role must be owner, admin, analyst or viewer"))
	}
	var hash *string
	if password != "" {
		h, err := HashPassword(password)
		if err != nil {
			return Member{}, invalid(err)
		}
		hash = &h
	}
	var m Member
	err = pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		// Only set the password for a brand new user. An admin of one tenant
		// must not be able to take over an account that exists elsewhere.
		err := tx.QueryRow(ctx, `INSERT INTO users (email, name, password_hash) VALUES ($1, $2, $3)
			ON CONFLICT (email) DO UPDATE SET email = EXCLUDED.email
			RETURNING id::text, email, name`, email, name, hash).Scan(&m.UserID, &m.Email, &m.Name)
		if err != nil {
			return err
		}
		var before Role
		err = tx.QueryRow(ctx, `SELECT role FROM memberships WHERE user_id::text = $1 AND tenant_id = $2 FOR UPDATE`, m.UserID, tenantID).Scan(&before)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if before == RoleOwner && role != RoleOwner {
			if err := checkOtherOwner(ctx, tx, tenantID, m.UserID); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO memberships (user_id, tenant_id, role) VALUES ($1::uuid, $2, $3)
			ON CONFLICT (user_id, tenant_id) DO UPDATE SET role = EXCLUDED.role`, m.UserID, tenantID, role); err != nil {
			return err
		}
		m.Role = role
		return audit(ctx, tx, tenantID, actor, "member.set", email, map[string]any{"role": role, "previous": before})
	})
	if err != nil {
		return Member{}, wrapMemberErr("set member", err)
	}
	return m, nil
}

// RemoveMember takes away a user's access to a tenant.
func (db *DB) RemoveMember(ctx context.Context, tenantID, userID, actor string) error {
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		var role Role
		err := tx.QueryRow(ctx, `DELETE FROM memberships WHERE user_id::text = $1 AND tenant_id = $2 RETURNING role`, userID, tenantID).Scan(&role)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if role == RoleOwner {
			if err := checkOtherOwner(ctx, tx, tenantID, userID); err != nil {
				return err
			}
		}
		return audit(ctx, tx, tenantID, actor, "member.remove", userID, map[string]any{"role": role})
	})
	return wrapMemberErr("remove member", err)
}

func checkOtherOwner(ctx context.Context, tx pgx.Tx, tenantID, userID string) error {
	// Lock all owner rows so two owners cannot demote each other at once.
	rows, err := tx.Query(ctx, `SELECT user_id::text FROM memberships WHERE tenant_id = $1 AND role = 'owner' FOR UPDATE`, tenantID)
	if err != nil {
		return err
	}
	owners, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, o := range owners {
		if o != userID {
			return nil
		}
	}
	return ErrLastOwner
}

func wrapMemberErr(op string, err error) error {
	if err == nil {
		return nil
	}
	return wrapStoreErr(op, err)
}

// APIKey describes a key without the secret part.
type APIKey struct {
	ID         string     `json:"id"`
	TenantID   string     `json:"tenant_id"`
	Name       string     `json:"name"`
	Prefix     string     `json:"prefix"`
	Role       Role       `json:"role"`
	CreatedBy  string     `json:"created_by"`
	CreatedAt  time.Time  `json:"created_at"`
	ExpiresAt  *time.Time `json:"expires_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
	RevokedAt  *time.Time `json:"revoked_at"`
}

const keyColumns = `id::text, tenant_id, name, prefix, role, created_by, created_at, expires_at, last_used_at, revoked_at`

// maxAPIKeys caps the keys a tenant can have that are neither revoked
// nor expired, so a runaway script cannot fill the table.
const maxAPIKeys = 50

// CreateAPIKey makes a new key and returns it in full. This is the only
// time the full key is available.
func (db *DB) CreateAPIKey(ctx context.Context, tenantID, name string, role Role, ttl time.Duration, actor string) (string, APIKey, error) {
	if role == RoleOwner || !role.Valid() {
		return "", APIKey{}, invalid(errors.New("key role must be admin, analyst or viewer"))
	}
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 100 {
		return "", APIKey{}, invalid(errors.New("name must be 1 to 100 characters"))
	}
	tok, err := newToken()
	if err != nil {
		return "", APIKey{}, err
	}
	secret := APIKeyPrefix + tok
	var expires *time.Time
	if ttl > 0 {
		t := time.Now().Add(ttl)
		expires = &t
	}
	var k APIKey
	err = pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		// The tenant row lock keeps two creates from both passing the cap.
		var live int
		if err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM api_keys WHERE tenant_id = t.id AND revoked_at IS NULL
			AND (expires_at IS NULL OR expires_at > now())) FROM tenants t WHERE t.id = $1 FOR UPDATE`, tenantID).Scan(&live); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if live >= maxAPIKeys {
			return invalid(fmt.Errorf("a tenant can have at most %d live API keys; revoke one first", maxAPIKeys))
		}
		err := tx.QueryRow(ctx, `INSERT INTO api_keys (tenant_id, name, prefix, hash, role, created_by, expires_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING `+keyColumns,
			tenantID, name, secret[:len(APIKeyPrefix)+6], hashToken(secret), role, actor, expires).
			Scan(&k.ID, &k.TenantID, &k.Name, &k.Prefix, &k.Role, &k.CreatedBy, &k.CreatedAt, &k.ExpiresAt, &k.LastUsedAt, &k.RevokedAt)
		if err != nil {
			return err
		}
		return audit(ctx, tx, tenantID, actor, "key.create", k.ID, map[string]any{"name": name, "role": role, "prefix": k.Prefix})
	})
	if err != nil {
		return "", APIKey{}, wrapStoreErr("create key", err)
	}
	return secret, k, nil
}

// APIKeys lists a tenant's keys, including revoked ones.
func (db *DB) APIKeys(ctx context.Context, tenantID string) ([]APIKey, error) {
	rows, err := db.pool.Query(ctx, `SELECT `+keyColumns+` FROM api_keys WHERE tenant_id = $1 ORDER BY created_at DESC`, tenantID)
	if err != nil {
		return nil, fmt.Errorf("list keys: %w", err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[APIKey])
	if err != nil {
		return nil, fmt.Errorf("list keys: %w", err)
	}
	return out, nil
}

// RevokeAPIKey stops a key from working.
func (db *DB) RevokeAPIKey(ctx context.Context, tenantID, keyID, actor string) error {
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE api_keys SET revoked_at = now() WHERE id::text = $1 AND tenant_id = $2 AND revoked_at IS NULL`, keyID, tenantID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return audit(ctx, tx, tenantID, actor, "key.revoke", keyID, struct{}{})
	})
}

// AuthenticateAPIKey returns the key for a secret if it is live.
func (db *DB) AuthenticateAPIKey(ctx context.Context, secret string) (APIKey, error) {
	if !strings.HasPrefix(secret, APIKeyPrefix) || len(secret) > 100 {
		return APIKey{}, errBadToken
	}
	var k APIKey
	// Updating last_used_at at most once a minute keeps hot keys from
	// turning every request into a write.
	err := db.pool.QueryRow(ctx, `WITH k AS (
			SELECT * FROM api_keys WHERE hash = $1 AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > now())
		), touched AS (
			UPDATE api_keys SET last_used_at = now() FROM k
			WHERE api_keys.id = k.id AND (k.last_used_at IS NULL OR k.last_used_at < now() - interval '1 minute')
		)
		SELECT `+keyColumns+` FROM k`, hashToken(secret)).
		Scan(&k.ID, &k.TenantID, &k.Name, &k.Prefix, &k.Role, &k.CreatedBy, &k.CreatedAt, &k.ExpiresAt, &k.LastUsedAt, &k.RevokedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return k, ErrNotFound
	}
	return k, err
}

// Session is a signed in dashboard user.
type Session struct {
	User      User
	CSRFToken string
	ExpiresAt time.Time
}

// CreateSession signs a user in and returns the session token for the
// cookie.
func (db *DB) CreateSession(ctx context.Context, userID string, ttl time.Duration) (string, Session, error) {
	tok, err := newToken()
	if err != nil {
		return "", Session{}, err
	}
	csrf, err := newToken()
	if err != nil {
		return "", Session{}, err
	}
	expires := time.Now().Add(ttl)
	if _, err := db.pool.Exec(ctx, `INSERT INTO sessions (id_hash, user_id, csrf_token, expires_at) VALUES ($1, $2::uuid, $3, $4)`,
		hashToken(tok), userID, csrf, expires); err != nil {
		return "", Session{}, fmt.Errorf("create session: %w", err)
	}
	u, err := db.UserByID(ctx, userID)
	if err != nil {
		return "", Session{}, err
	}
	return tok, Session{User: u, CSRFToken: csrf, ExpiresAt: expires}, nil
}

// SessionByToken returns the live session for a cookie value.
func (db *DB) SessionByToken(ctx context.Context, token string) (Session, error) {
	if len(token) != 43 {
		return Session{}, errBadToken
	}
	var s Session
	u := &s.User
	err := db.pool.QueryRow(ctx, `SELECT u.id::text, u.email, u.name, u.superadmin, u.disabled, u.password_hash IS NOT NULL,
			u.oidc_subject IS NOT NULL, u.created_at, u.last_login_at, s.csrf_token, s.expires_at
		FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.id_hash = $1 AND s.expires_at > now()`, hashToken(token)).
		Scan(&u.ID, &u.Email, &u.Name, &u.Superadmin, &u.Disabled, &u.HasPassword, &u.SSO, &u.CreatedAt, &u.LastLoginAt, &s.CSRFToken, &s.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return s, ErrNotFound
	}
	return s, err
}

// DeleteSession signs a session out.
func (db *DB) DeleteSession(ctx context.Context, token string) error {
	_, err := db.pool.Exec(ctx, `DELETE FROM sessions WHERE id_hash = $1`, hashToken(token))
	return err
}

// DeleteExpiredSessions clears out old sessions and returns how many went.
func (db *DB) DeleteExpiredSessions(ctx context.Context) (int64, error) {
	tag, err := db.pool.Exec(ctx, `DELETE FROM sessions WHERE expires_at <= now()`)
	return tag.RowsAffected(), err
}
