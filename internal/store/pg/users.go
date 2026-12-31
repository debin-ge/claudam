package pg

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// The user portal's accounts, login methods and sessions (05 §2.7).

// User is a users row, with whether a Google account is linked.
type User struct {
	ID    string
	Email string
	// PasswordHash is nil for an account that never set a password.
	PasswordHash *string
	DisabledAt   *time.Time
	TenantLimit  int
	TermsVersion string
	TermsAt      time.Time
	CreatedAt    time.Time
	LastLoginAt  *time.Time
	GoogleLinked bool
}

// UserSession is a user_sessions row. The token itself is never stored,
// only its SHA-256.
type UserSession struct {
	ID          string
	TokenSHA256 []byte
	UserID      string
	CreatedAt   time.Time
	LastUsedAt  time.Time
	ExpiresAt   time.Time
	// VerifiedAt is the last time the user proved who they are in this
	// session; the login counts (12 §3.6).
	VerifiedAt time.Time
	RevokedAt  *time.Time
	UserAgent  string
	Source     string
}

// ProviderGoogle is user_identities.provider.
const ProviderGoogle = "google"

// Refusals of the account operations below. Each leaves the database as
// it was.
var (
	ErrEmailTaken = errors.New("the address already has an account")
	// ErrIdentityInUse: the Google account is linked to another user, or
	// the user has another one linked.
	ErrIdentityInUse = errors.New("the identity is linked already")
	ErrUserDisabled  = errors.New("the account is disabled")
	// ErrCredentialChanged: the password that was checked is no longer the
	// account's.
	ErrCredentialChanged  = errors.New("the password changed in the meantime")
	ErrRegistrationClosed = errors.New("registration is closed")
	ErrSessionEnded       = errors.New("the session has ended")
	ErrLastLoginMethod    = errors.New("the account has no other way to log in")
	// ErrOwnsTenants: the user still has tenants, a pending request or an
	// unfinished handover.
	ErrOwnsTenants = errors.New("the user still has tenants or a pending request")
)

// EmailKey is the form addresses are compared in (05 §2.7).
func EmailKey(email string) string { return strings.ToLower(email) }

const userCols = `u.id, u.email, u.password_hash, u.disabled_at, u.tenant_limit, u.terms_version, u.terms_at, u.created_at, u.last_login_at,
	EXISTS (SELECT 1 FROM user_identities i WHERE i.user_id = u.id AND i.provider = 'google')`

func (u *User) dest() []any {
	return []any{&u.ID, &u.Email, &u.PasswordHash, &u.DisabledAt, &u.TenantLimit, &u.TermsVersion, &u.TermsAt, &u.CreatedAt, &u.LastLoginAt, &u.GoogleLinked}
}

func scanUser(r pgx.Row) (User, error) {
	var u User
	err := r.Scan(u.dest()...)
	return u, notFound(err)
}

// UserByID reads a user.
func (db *DB) UserByID(ctx context.Context, id string) (User, error) {
	return scanUser(db.Pool.QueryRow(ctx, `SELECT `+userCols+` FROM users u WHERE u.id = $1`, id))
}

// UserByEmail reads the user of an address, whatever its case.
func (db *DB) UserByEmail(ctx context.Context, email string) (User, error) {
	return scanUser(db.Pool.QueryRow(ctx, `SELECT `+userCols+` FROM users u WHERE u.email_key = $1`, EmailKey(email)))
}

// UserByIdentity reads the user a Google account is linked to.
func (db *DB) UserByIdentity(ctx context.Context, subject string) (User, error) {
	return scanUser(db.Pool.QueryRow(ctx, `SELECT `+userCols+` FROM users u JOIN user_identities l ON l.user_id = u.id
		WHERE l.provider = 'google' AND l.subject = $1`, subject))
}

// LockUser reads a user and locks the row. Every change that depends on an
// account's state takes this lock before any other (05 §2.8). It leaves
// room for the share locks of foreign keys: a transaction that holds a
// tenant may still write a row that names its owner.
func LockUser(ctx context.Context, tx pgx.Tx, id string) (User, error) {
	return scanUser(tx.QueryRow(ctx, `SELECT `+userCols+` FROM users u WHERE u.id = $1 FOR NO KEY UPDATE OF u`, id))
}

func insertUserSession(ctx context.Context, tx pgx.Tx, s UserSession) error {
	_, err := tx.Exec(ctx, `INSERT INTO user_sessions (id, token_sha256, user_id, created_at, last_used_at, expires_at, verified_at, user_agent, source)
		VALUES ($1, $2, $3, $4, $4, $5, $4, $6, $7)`, s.ID, s.TokenSHA256, s.UserID, s.CreatedAt, s.ExpiresAt, s.UserAgent, s.Source)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE users SET last_login_at = $2 WHERE id = $1`, s.UserID, s.CreatedAt)
	return err
}

// revokeReplaced ends the session a login came with, if any.
func revokeReplaced(ctx context.Context, tx pgx.Tx, sum []byte, at time.Time) error {
	if len(sum) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE user_sessions SET revoked_at = $2 WHERE token_sha256 = $1 AND revoked_at IS NULL`, sum, at)
	return err
}

func linkIdentity(ctx context.Context, tx pgx.Tx, userID, subject string, at time.Time) error {
	_, err := tx.Exec(ctx, `INSERT INTO user_identities (provider, subject, user_id, created_at) VALUES ('google', $1, $2, $3)`, subject, userID, at)
	if IsUniqueViolation(err) {
		return ErrIdentityInUse
	}
	return err
}

// NewUser is an account to create, logged in at once.
type NewUser struct {
	User User
	// GoogleSubject links a Google account; empty: none.
	GoogleSubject string
	Session       UserSession
	// PilotOnly: a restricted trial runs, and it alone decides who may
	// register; InPilot is whether this address is on its list (09 §16.3).
	PilotOnly, InPilot bool
	// Replaces is the SHA-256 of the session token the request came with.
	Replaces []byte
	Audit    Audit
}

// CreateUser creates an account, its Google link and its first session,
// and writes the audit record, all or nothing. Whether accounts may be
// created is read again here: a link mailed before registration closed
// does not get past it (03 §4.12).
func (db *DB) CreateUser(ctx context.Context, n NewUser) error {
	return db.Tx(ctx, func(tx pgx.Tx) error {
		var open bool
		if err := tx.QueryRow(ctx, `SELECT registration_open FROM portal_settings FOR SHARE`).Scan(&open); err != nil {
			return err
		}
		if n.PilotOnly {
			open = n.InPilot
		}
		if !open {
			return ErrRegistrationClosed
		}
		u := n.User
		if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, email_key, password_hash, terms_version, terms_at, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $6)`, u.ID, u.Email, EmailKey(u.Email), u.PasswordHash, u.TermsVersion, u.CreatedAt); err != nil {
			if IsUniqueViolation(err) {
				return ErrEmailTaken
			}
			return err
		}
		if n.GoogleSubject != "" {
			if err := linkIdentity(ctx, tx, u.ID, n.GoogleSubject, u.CreatedAt); err != nil {
				return err
			}
		}
		if err := revokeReplaced(ctx, tx, n.Replaces, u.CreatedAt); err != nil {
			return err
		}
		if err := insertUserSession(ctx, tx, n.Session); err != nil {
			return err
		}
		return AddAuditTx(ctx, tx, n.Audit)
	})
}

// Login is a session to open for a user who just proved who they are.
type Login struct {
	Session UserSession
	// PasswordHash is the hash the password was checked against; the login
	// fails if it is no longer the account's. Nil: another proof.
	PasswordHash *string
	// GoogleSubject links a Google account in the same step; empty: none.
	GoogleSubject string
	// Replaces is the SHA-256 of the session token the request came with.
	Replaces []byte
	Audit    Audit
}

// LogIn opens the session, or refuses: the account may have been disabled
// or its password reset since it was looked at.
func (db *DB) LogIn(ctx context.Context, l Login) error {
	return db.Tx(ctx, func(tx pgx.Tx) error {
		u, err := LockUser(ctx, tx, l.Session.UserID)
		if err != nil {
			return err
		}
		if u.DisabledAt != nil {
			return ErrUserDisabled
		}
		if l.PasswordHash != nil && (u.PasswordHash == nil || *u.PasswordHash != *l.PasswordHash) {
			return ErrCredentialChanged
		}
		if l.GoogleSubject != "" {
			if err := linkIdentity(ctx, tx, u.ID, l.GoogleSubject, l.Session.CreatedAt); err != nil {
				return err
			}
		}
		if err := revokeReplaced(ctx, tx, l.Replaces, l.Session.CreatedAt); err != nil {
			return err
		}
		if err := insertUserSession(ctx, tx, l.Session); err != nil {
			return err
		}
		return AddAuditTx(ctx, tx, l.Audit)
	})
}

// UserSessionByHash reads the session whose token has this SHA-256 and its
// user, whatever their state; the caller decides whether it is valid.
func (db *DB) UserSessionByHash(ctx context.Context, sum []byte) (UserSession, User, error) {
	var s UserSession
	var u User
	err := db.Pool.QueryRow(ctx, `SELECT s.id, s.token_sha256, s.user_id, s.created_at, s.last_used_at, s.expires_at, s.verified_at, s.revoked_at,
		s.user_agent, s.source, `+userCols+` FROM user_sessions s JOIN users u ON u.id = s.user_id WHERE s.token_sha256 = $1`, sum).
		Scan(append([]any{&s.ID, &s.TokenSHA256, &s.UserID, &s.CreatedAt, &s.LastUsedAt, &s.ExpiresAt, &s.VerifiedAt, &s.RevokedAt,
			&s.UserAgent, &s.Source}, u.dest()...)...)
	return s, u, notFound(err)
}

// TouchUserSession moves last_used_at to at, at most once per
// SessionTouchEvery, and reports whether the row was written.
func (db *DB) TouchUserSession(ctx context.Context, id string, at time.Time) (bool, error) {
	tag, err := db.Pool.Exec(ctx, `UPDATE user_sessions SET last_used_at = $2
		WHERE id = $1 AND revoked_at IS NULL AND last_used_at <= $2::timestamptz - $3 * interval '1 second'`, id, at, int64(SessionTouchEvery/time.Second))
	return tag.RowsAffected() == 1, err
}

// VerifyUserSession records that the user proved who they are again. With
// a hash, it is the one the password was checked against.
func (db *DB) VerifyUserSession(ctx context.Context, id string, hash *string, at time.Time) error {
	return db.Tx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE user_sessions s SET verified_at = $2 FROM users u WHERE s.id = $1 AND s.revoked_at IS NULL
			AND u.id = s.user_id AND u.disabled_at IS NULL AND ($3::text IS NULL OR u.password_hash = $3)`, id, at, hash)
		if err == nil && tag.RowsAffected() == 0 {
			return ErrSessionEnded
		}
		return err
	})
}

// RevokeUserSession ends one session of a user and reports whether it was
// still live. Someone else's session is not found.
func (db *DB) RevokeUserSession(ctx context.Context, userID, id string, at time.Time) (bool, error) {
	tag, err := db.Pool.Exec(ctx, `UPDATE user_sessions SET revoked_at = $3 WHERE id = $1 AND user_id = $2 AND revoked_at IS NULL`, id, userID, at)
	return tag.RowsAffected() == 1, err
}

// RevokeUserSessions ends every session of a user but keep (empty: all).
func RevokeUserSessions(ctx context.Context, tx pgx.Tx, userID, keep string, at time.Time) error {
	_, err := tx.Exec(ctx, `UPDATE user_sessions SET revoked_at = $3 WHERE user_id = $1 AND id <> $2 AND revoked_at IS NULL`, userID, keep, at)
	return err
}

// UserSessions lists the sessions of a user that are still live at now
// under the idle limit, the last used first.
func (db *DB) UserSessions(ctx context.Context, userID string, now time.Time, idle time.Duration) ([]UserSession, error) {
	rows, err := db.Pool.Query(ctx, `SELECT id, user_id, created_at, last_used_at, expires_at, verified_at, user_agent, source FROM user_sessions
		WHERE user_id = $1 AND revoked_at IS NULL AND expires_at > $2 AND last_used_at > $2::timestamptz - $3 * interval '1 second'
		ORDER BY last_used_at DESC, id`, userID, now, int64(idle/time.Second))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (UserSession, error) {
		var s UserSession
		err := r.Scan(&s.ID, &s.UserID, &s.CreatedAt, &s.LastUsedAt, &s.ExpiresAt, &s.VerifiedAt, &s.UserAgent, &s.Source)
		return s, err
	})
}

// PruneUserSessions deletes the sessions dead since before cutoff, by the
// same rules as PruneSessions.
func (db *DB) PruneUserSessions(ctx context.Context, cutoff time.Time, idle time.Duration) (int64, error) {
	tag, err := db.Pool.Exec(ctx, `DELETE FROM user_sessions WHERE revoked_at < $1::timestamptz OR expires_at < $1::timestamptz
		OR last_used_at < $1::timestamptz - $2::bigint * interval '1 second'`, cutoff, int64(idle/time.Second))
	return tag.RowsAffected(), err
}

// PasswordChange is a new password for an account.
type PasswordChange struct {
	UserID string
	Hash   string
	// KeepSession stays logged in; every other session ends. Empty ends
	// them all (a password reset).
	KeepSession string
	At          time.Time
	Audit       Audit
}

// SetUserPassword stores a new password hash and ends the other sessions.
// With KeepSession, that session must still be live.
func (db *DB) SetUserPassword(ctx context.Context, c PasswordChange) error {
	return db.Tx(ctx, func(tx pgx.Tx) error {
		if _, err := LockActive(ctx, tx, c.UserID, c.KeepSession); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE users SET password_hash = $2 WHERE id = $1`, c.UserID, c.Hash); err != nil {
			return err
		}
		if err := RevokeUserSessions(ctx, tx, c.UserID, c.KeepSession, c.At); err != nil {
			return err
		}
		return AddAuditTx(ctx, tx, c.Audit)
	})
}

// LockActive locks a user who is not disabled and, with a session id,
// checks that the session is still live.
func LockActive(ctx context.Context, tx pgx.Tx, userID, session string) (User, error) {
	u, err := LockUser(ctx, tx, userID)
	if err != nil {
		return u, err
	}
	if u.DisabledAt != nil {
		return u, ErrUserDisabled
	}
	if session != "" {
		var live bool
		err := tx.QueryRow(ctx, `SELECT revoked_at IS NULL FROM user_sessions WHERE id = $1 AND user_id = $2`, session, userID).Scan(&live)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && !live) {
			return u, ErrSessionEnded
		}
		if err != nil {
			return u, err
		}
	}
	return u, nil
}

// AcceptTerms records the version of the terms a user agreed to.
func (db *DB) AcceptTerms(ctx context.Context, userID, version string, at time.Time) error {
	tag, err := db.Pool.Exec(ctx, `UPDATE users SET terms_version = $2, terms_at = $3 WHERE id = $1 AND disabled_at IS NULL`, userID, version, at)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// LinkGoogle links a Google account to a logged-in user.
func (db *DB) LinkGoogle(ctx context.Context, userID, session, subject string, at time.Time, a Audit) error {
	return db.Tx(ctx, func(tx pgx.Tx) error {
		if _, err := LockActive(ctx, tx, userID, session); err != nil {
			return err
		}
		if err := linkIdentity(ctx, tx, userID, subject, at); err != nil {
			return err
		}
		return AddAuditTx(ctx, tx, a)
	})
}

// UnlinkGoogle removes a user's Google account. An account without a
// password keeps it: it would have no way to log in left.
func (db *DB) UnlinkGoogle(ctx context.Context, userID string, a Audit) error {
	return db.Tx(ctx, func(tx pgx.Tx) error {
		u, err := LockActive(ctx, tx, userID, "")
		if err != nil {
			return err
		}
		if !u.GoogleLinked {
			return ErrNotFound
		}
		if u.PasswordHash == nil {
			return ErrLastLoginMethod
		}
		if _, err := tx.Exec(ctx, `DELETE FROM user_identities WHERE user_id = $1 AND provider = 'google'`, userID); err != nil {
			return err
		}
		return AddAuditTx(ctx, tx, a)
	})
}

// UserPatch is what the operator changes about an account; nil fields stay.
type UserPatch struct {
	Disabled    *bool
	TenantLimit *int
	At          time.Time
}

// PatchUser changes an account. Disabling ends every session of it and
// deletes the Meridian keys of its tenants in the same step; requests and
// tenants stay as they are (12 §6). The caller then has the service routes
// read again.
func (db *DB) PatchUser(ctx context.Context, id string, p UserPatch) (User, error) {
	var out User
	err := db.Tx(ctx, func(tx pgx.Tx) error {
		u, err := LockUser(ctx, tx, id)
		if err != nil {
			return err
		}
		if p.TenantLimit != nil {
			if err := CheckReservations(ctx, tx, u.ID, *p.TenantLimit, 0); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE users SET tenant_limit = $2 WHERE id = $1`, id, *p.TenantLimit); err != nil {
				return err
			}
		}
		if p.Disabled != nil && *p.Disabled != (u.DisabledAt != nil) {
			if _, err := tx.Exec(ctx, `UPDATE users SET disabled_at = CASE WHEN $2 THEN $3::timestamptz END WHERE id = $1`, id, *p.Disabled, p.At); err != nil {
				return err
			}
		}
		if p.Disabled != nil && *p.Disabled {
			if err := RevokeUserSessions(ctx, tx, id, "", p.At); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `DELETE FROM meridian_keys k USING tenants t WHERE t.id = k.tenant_id AND t.owner_user_id = $1`, id); err != nil {
				return err
			}
		}
		out, err = LockUser(ctx, tx, id)
		return err
	})
	return out, err
}

// DeleteUser closes an account: its login methods, sessions and waiting
// notifications go with it, its old requests lose what the user wrote and
// what was answered (12 §8.2). With a session, the user does it and it
// must be live. The audit record is written in the same step when a is not
// nil.
func (db *DB) DeleteUser(ctx context.Context, id, session string, a *Audit) error {
	return db.Tx(ctx, func(tx pgx.Tx) error {
		if session != "" {
			if _, err := LockActive(ctx, tx, id, session); err != nil {
				return err
			}
		} else if _, err := LockUser(ctx, tx, id); err != nil {
			return err
		}
		var busy bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM tenants t WHERE (t.owner_user_id = $1 OR t.next_owner_user_id = $1) AND `+liveTenant+`)
			OR EXISTS (SELECT 1 FROM environment_requests WHERE user_id = $1 AND state = 'Pending')
            OR EXISTS (SELECT 1 FROM orders o LEFT JOIN term_grants g ON g.order_id=o.id WHERE o.user_id=$1 AND
              (o.held OR (o.state<>'Closed' AND g.order_id IS NULL) OR EXISTS(SELECT 1 FROM payment_adjustments a WHERE a.order_id=o.id AND a.state IN ('Disputed','RefundPending'))))`, id).Scan(&busy); err != nil {
			return err
		}
		if busy {
			return ErrOwnsTenants
		}
		if _, err := tx.Exec(ctx, `UPDATE environment_requests SET purpose = '', reason = '' WHERE user_id = $1`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE tenants SET owner_user_id = NULL, ownership_state = 'Unassigned' WHERE owner_user_id = $1`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM users WHERE id = $1`, id); err != nil {
			return err
		}
		if a == nil {
			return nil
		}
		return AddAuditTx(ctx, tx, *a)
	})
}

// OwnedTenant is a tenant of a user, as the operator's list of users shows
// it.
type OwnedTenant struct {
	ID             string `json:"id"`
	Phase          string `json:"phase"`
	OwnershipState string `json:"ownershipState"`
}

// UserSummary is a user with the tenants that are theirs.
type UserSummary struct {
	User    User
	Tenants []OwnedTenant
}

// UserQuery selects users, newest first.
type UserQuery struct {
	// Disabled keeps only disabled (true) or active users (false).
	Disabled *bool
	// Q is a part of the address, or a whole id.
	Q string
	// ID is one user.
	ID string
	// Before is the id of the last user of the page before.
	Before string
	Limit  int
}

// Users lists users.
func (db *DB) Users(ctx context.Context, q UserQuery) ([]UserSummary, error) {
	rows, err := db.Pool.Query(ctx, `SELECT `+userCols+`, coalesce((SELECT jsonb_agg(jsonb_build_object('id', t.id, 'phase', t.phase, 'ownershipState', t.ownership_state) ORDER BY t.id)
			FROM tenants t WHERE t.owner_user_id = u.id AND `+liveTenant+`), '[]')
		FROM users u WHERE ($1::boolean IS NULL OR (u.disabled_at IS NOT NULL) = $1)
		AND ($2 = '' OR u.id = $2 OR strpos(u.email_key, lower($2)) > 0) AND ($3 = '' OR u.id = $3)
		AND ($4 = '' OR (u.created_at, u.id) < (SELECT b.created_at, b.id FROM users b WHERE b.id = $4))
		ORDER BY u.created_at DESC, u.id DESC LIMIT $5`, q.Disabled, q.Q, q.ID, q.Before, q.Limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (UserSummary, error) {
		var s UserSummary
		err := r.Scan(append(s.User.dest(), &s.Tenants)...)
		return s, err
	})
}

// ownedTenant is the condition that a tenants row t belongs to user $1 and
// is there to be seen: a handover hides it from both sides, and a deleted
// tenant is gone (12 §6, 05 §2.8).
const ownedTenant = `t.owner_user_id = $1 AND t.ownership_state = 'Assigned' AND ` + liveTenant

// OwnsTenant returns ErrNotFound unless the tenant is the user's.
// Someone else's, a deleted and an unknown one are the same.
func (db *DB) OwnsTenant(ctx context.Context, userID, tenantID string) error {
	var one int
	return notFound(db.Pool.QueryRow(ctx, `SELECT 1 FROM tenants t WHERE `+ownedTenant+` AND t.id = $2`, userID, tenantID).Scan(&one))
}
