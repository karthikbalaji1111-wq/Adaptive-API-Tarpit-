package controlplane

import (
	"errors"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// authConfig tells the sign in page which methods are available.
func (a *API) authConfig(w http.ResponseWriter, _ *http.Request) {
	out := map[string]any{"password": true, "sso": false}
	if a.cfg.OIDC != nil {
		out["sso"] = true
		out["sso_label"] = a.cfg.OIDC.label
	}
	writeJSON(w, http.StatusOK, out)
}

// login signs in with email and password. Failures are rate limited per
// address and per account, and every failure gets the same answer, so the
// endpoint cannot be used to find out which emails have accounts.
func (a *API) login(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	email, _ := NormalizeEmail(in.Email)
	ipKey, userKey := "ip:"+a.cfg.ClientIP(r), "user:"+email
	if wait := max(a.limiter.blocked(ipKey), a.limiter.blocked(userKey)); wait > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		writeError(w, http.StatusTooManyRequests, "too many failed sign in attempts, try again later")
		return
	}

	u, hash, err := a.db.UserByEmail(r.Context(), email)
	if err != nil && !errors.Is(err, ErrNotFound) {
		a.internalError(w, "login", err)
		return
	}
	if hash == "" {
		// Spend the same time as a real check.
		hash = dummyHash
	}
	if !CheckPassword(hash, in.Password) || err != nil || u.Disabled {
		a.limiter.fail(ipKey)
		a.limiter.fail(userKey)
		_ = a.db.Audit(r.Context(), "", email, "auth.login_failed", email, map[string]any{"ip": a.cfg.ClientIP(r)})
		writeError(w, http.StatusUnauthorized, "wrong email or password")
		return
	}
	a.limiter.reset(userKey)

	s, err := a.startSession(w, r, u.ID)
	if err != nil {
		a.internalError(w, "login", err)
		return
	}
	a.writeMe(w, r, s)
}

// startSession creates a session and sets its cookie.
func (a *API) startSession(w http.ResponseWriter, r *http.Request, userID string) (Session, error) {
	tok, s, err := a.db.CreateSession(r.Context(), userID, a.cfg.SessionTTL)
	if err != nil {
		return Session{}, err
	}
	if err := a.db.TouchLogin(r.Context(), userID); err != nil {
		a.log.Warn("could not record login time", "err", err)
	}
	_ = a.db.Audit(r.Context(), "", s.User.Email, "auth.login", s.User.Email, map[string]any{"ip": a.cfg.ClientIP(r)})
	a.setCookie(w, SessionCookie, tok, "/", time.Until(s.ExpiresAt))
	return s, nil
}

func (a *API) logout(w http.ResponseWriter, r *http.Request, p *principal) {
	if c, err := r.Cookie(SessionCookie); err == nil && p.session != nil {
		if err := a.db.DeleteSession(r.Context(), c.Value); err != nil {
			a.internalError(w, "logout", err)
			return
		}
	}
	a.setCookie(w, SessionCookie, "", "/", -1)
	w.WriteHeader(http.StatusNoContent)
}

// me says who is signed in, what they may do, and the CSRF token the
// dashboard must send back on changes.
func (a *API) me(w http.ResponseWriter, r *http.Request, p *principal) {
	if p.session == nil {
		writeJSON(w, http.StatusOK, map[string]any{"actor": p.actor, "superadmin": p.superadmin})
		return
	}
	a.writeMe(w, r, *p.session)
}

func (a *API) writeMe(w http.ResponseWriter, r *http.Request, s Session) {
	roles, err := a.db.Memberships(r.Context(), s.User.ID)
	if err != nil {
		a.internalError(w, "me", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"user":       s.User,
		"roles":      roles,
		"csrf_token": s.CSRFToken,
		"expires_at": s.ExpiresAt,
	})
}

// changePassword lets a signed in user change their own password. It needs
// the current one, so a session left open on a shared screen is not enough.
func (a *API) changePassword(w http.ResponseWriter, r *http.Request, p *principal) {
	if p.user == nil {
		writeError(w, http.StatusForbidden, "only signed in users have passwords")
		return
	}
	var in struct {
		Current string `json:"current_password"`
		New     string `json:"new_password"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	_, hash, err := a.db.UserByEmail(r.Context(), p.user.Email)
	if err != nil {
		a.internalError(w, "change password", err)
		return
	}
	// SSO-only users have no current password and may set a first one.
	if hash != "" && !CheckPassword(hash, in.Current) {
		writeError(w, http.StatusForbidden, "current password is wrong")
		return
	}
	if err := a.db.SetPassword(r.Context(), p.user.ID, in.New, p.actor); err != nil {
		a.storeError(w, "change password", err)
		return
	}
	// Setting a password signs out every session, including this one.
	a.setCookie(w, SessionCookie, "", "/", -1)
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) listUsers(w http.ResponseWriter, r *http.Request, p *principal) {
	if !p.superadmin {
		writeError(w, http.StatusForbidden, "only superadmins can list users")
		return
	}
	us, err := a.db.ListUsers(r.Context())
	if err != nil {
		a.internalError(w, "list users", err)
		return
	}
	writeJSON(w, http.StatusOK, us)
}

// patchUser lets a superadmin rename, disable, promote or reset the
// password of any user.
func (a *API) patchUser(w http.ResponseWriter, r *http.Request, p *principal) {
	if !p.superadmin {
		writeError(w, http.StatusForbidden, "only superadmins can change users")
		return
	}
	var in UserUpdate
	if !readJSON(w, r, &in) {
		return
	}
	id := r.PathValue("user")
	// Locking yourself out by accident is easy and hard to undo.
	if p.user != nil && p.user.ID == id && ((in.Disabled != nil && *in.Disabled) || (in.Superadmin != nil && !*in.Superadmin)) {
		writeError(w, http.StatusConflict, "you cannot disable or demote yourself")
		return
	}
	u, err := a.db.UpdateUser(r.Context(), id, in, p.actor)
	if err != nil {
		a.storeError(w, "update user", err)
		return
	}
	writeJSON(w, http.StatusOK, u)
}

// loginLimiter counts failed sign ins per key in fixed windows. It lives
// in memory, so each replica counts on its own; with N replicas an
// attacker gets at most N times the limit, which is still tiny.
type loginLimiter struct {
	mu     sync.Mutex
	limit  int
	window time.Duration
	seen   map[string]*attempts
	now    func() time.Time
}

type attempts struct {
	count int
	until time.Time
}

func newLoginLimiter(limit int, window time.Duration) *loginLimiter {
	return &loginLimiter{limit: limit, window: window, seen: map[string]*attempts{}, now: time.Now}
}

// blocked returns how long key must wait, or zero.
func (l *loginLimiter) blocked(key string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	a, ok := l.seen[key]
	if !ok {
		return 0
	}
	now := l.now()
	if now.After(a.until) {
		delete(l.seen, key)
		return 0
	}
	if a.count >= l.limit {
		return a.until.Sub(now)
	}
	return 0
}

func (l *loginLimiter) fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	// Keep memory bounded under a flood of distinct keys by dropping
	// entries that have run out.
	if len(l.seen) > 100_000 {
		for k, a := range l.seen {
			if now.After(a.until) {
				delete(l.seen, k)
			}
		}
	}
	a, ok := l.seen[key]
	if !ok || now.After(a.until) {
		a = &attempts{until: now.Add(l.window)}
		l.seen[key] = a
	}
	a.count++
}

func (l *loginLimiter) reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.seen, key)
}
