package pg

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Session is a sessions row (05 §2.5): a web admin login. The session
// token itself is never stored, only its SHA-256.
type Session struct {
	ID          string
	TokenSHA256 []byte
	// AdminTokenFP is empty for a session from the password login: only
	// the read sessions the admin token gave end with it (08 rule 8.9).
	AdminTokenFP []byte
	Scope        string
	// Auth is how it was obtained: "password" (operate) or "token" (read);
	// rows from before migration 13 are all "token" (05 §2.5).
	Auth  string
	Label string
	Actor string
	// ReauthAt is the last one-time code entered for it (login or
	// reauthentication); nil for a token session.
	ReauthAt   *time.Time
	CreatedAt  time.Time
	LastUsedAt time.Time
	ExpiresAt  time.Time
	RevokedAt  *time.Time
	UserAgent  string
	// Host is the public name the login came in on, in lower case; empty
	// for a token session.
	Host string
}

// Session auth values (05 §2.5).
const (
	SessionAuthPassword = "password"
	SessionAuthToken    = "token"
)

// SessionTouchEvery bounds how often last_used_at is written (11 §3.2).
const SessionTouchEvery = time.Minute

// CreateSession inserts a session.
func CreateSession(ctx context.Context, tx pgx.Tx, s Session) error {
	fp := s.AdminTokenFP
	if fp == nil {
		fp = []byte{}
	}
	auth := s.Auth
	if auth == "" {
		auth = SessionAuthToken
	}
	_, err := tx.Exec(ctx, `INSERT INTO sessions (id, token_sha256, admin_token_fp, scope, auth, label, actor, created_at, last_used_at, expires_at, user_agent, reauth_at, host)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $8, $9, $10, $11, $12)`,
		s.ID, s.TokenSHA256, fp, s.Scope, auth, s.Label, s.Actor, s.CreatedAt, s.ExpiresAt, s.UserAgent, s.ReauthAt, strings.ToLower(s.Host))
	return err
}

// SessionByHash reads the session whose token has this SHA-256, whatever
// its state; the caller decides whether it is still valid.
func (db *DB) SessionByHash(ctx context.Context, sum []byte) (Session, error) {
	var s Session
	err := db.Pool.QueryRow(ctx, `SELECT id, token_sha256, admin_token_fp, scope, auth, label, actor, reauth_at, created_at, last_used_at, expires_at, revoked_at, user_agent, host
		FROM sessions WHERE token_sha256 = $1`, sum).
		Scan(&s.ID, &s.TokenSHA256, &s.AdminTokenFP, &s.Scope, &s.Auth, &s.Label, &s.Actor, &s.ReauthAt, &s.CreatedAt, &s.LastUsedAt, &s.ExpiresAt, &s.RevokedAt, &s.UserAgent, &s.Host)
	return s, notFound(err)
}

// SetSessionReauth records a one-time code entered for a live session
// (03 §4.9 step 4). It reports whether the session was still unrevoked.
func SetSessionReauth(ctx context.Context, tx pgx.Tx, id string, at time.Time) (bool, error) {
	tag, err := tx.Exec(ctx, `UPDATE sessions SET reauth_at = $2 WHERE id = $1 AND revoked_at IS NULL`, id, at)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// RevokeAllSessions revokes every live session (a new password and
// authenticator, 08 rule 8.9) and returns their ids.
func RevokeAllSessions(ctx context.Context, tx pgx.Tx, at time.Time) ([]string, error) {
	rows, err := tx.Query(ctx, `UPDATE sessions SET revoked_at = $1 WHERE revoked_at IS NULL RETURNING id`, at)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// RevokeSessionsExcept revokes every unrevoked session but keep (an
// empty keep revokes them all) and returns their ids.
func RevokeSessionsExcept(ctx context.Context, tx pgx.Tx, keep string, at time.Time) ([]string, error) {
	rows, err := tx.Query(ctx, `UPDATE sessions SET revoked_at = $1 WHERE revoked_at IS NULL AND id <> $2 RETURNING id`, at, keep)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// RevokeSessionsOfOtherHosts revokes the web admin's sessions that began on
// a name that is not one of hosts, and says how many: their cookie, which
// pages can read, stays with a name that is somebody else's now (11 §2.4).
func (db *DB) RevokeSessionsOfOtherHosts(ctx context.Context, hosts []string, at time.Time) (int64, error) {
	keep := make([]string, 0, len(hosts))
	for _, h := range hosts {
		keep = append(keep, strings.ToLower(h))
	}
	tag, err := db.Pool.Exec(ctx, `UPDATE sessions SET revoked_at = $1 WHERE revoked_at IS NULL AND auth = 'password' AND host <> ALL ($2::text[])`, at, keep)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// TouchSession moves last_used_at to at, at most once per
// SessionTouchEvery. It reports whether the row was written.
func (db *DB) TouchSession(ctx context.Context, id string, at time.Time) (bool, error) {
	tag, err := db.Pool.Exec(ctx, `UPDATE sessions SET last_used_at = $2
		WHERE id = $1 AND revoked_at IS NULL AND last_used_at <= $2::timestamptz - $3 * interval '1 second'`, id, at, int64(SessionTouchEvery/time.Second))
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// RevokeSessionHash revokes the session whose token has this SHA-256, if
// it is not revoked yet, and returns its id ("" if there was none).
func RevokeSessionHash(ctx context.Context, tx pgx.Tx, sum []byte, at time.Time) (string, error) {
	var id string
	err := tx.QueryRow(ctx, `UPDATE sessions SET revoked_at = $2 WHERE token_sha256 = $1 AND revoked_at IS NULL RETURNING id`, sum, at).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// RevokeSession revokes one session by id. It reports whether it was
// still unrevoked.
func (db *DB) RevokeSession(ctx context.Context, id string, at time.Time) (bool, error) {
	tag, err := db.Pool.Exec(ctx, `UPDATE sessions SET revoked_at = $2 WHERE id = $1 AND revoked_at IS NULL`, id, at)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// DeleteAllSessions empties the table (takeover, 03 §3.7).
func DeleteAllSessions(ctx context.Context, tx pgx.Tx) (int64, error) {
	tag, err := tx.Exec(ctx, `DELETE FROM sessions`)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// PruneSessions deletes the sessions that have been dead since before
// cutoff (05 §2.5): revoked, past their maximum, or idle for longer than
// their idle limit: readIdle for read sessions, idle for the others. A
// session refused for a changed admin token, or an operate session from
// before the password login, stops being used, so it falls under the idle
// rule too.
func (db *DB) PruneSessions(ctx context.Context, cutoff time.Time, idle, readIdle time.Duration) (int64, error) {
	tag, err := db.Pool.Exec(ctx, `DELETE FROM sessions WHERE revoked_at < $1::timestamptz OR expires_at < $1::timestamptz
		OR last_used_at < $1::timestamptz - (CASE WHEN scope = 'read' THEN $3::bigint ELSE $2::bigint END) * interval '1 second'`,
		cutoff, int64(idle/time.Second), int64(readIdle/time.Second))
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
