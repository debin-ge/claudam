package pg

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"claudam/internal/resources"
)

// Environment requests (05 §2.7, 12 §6). Every change locks the user first
// and the request second.

// States of a request.
const (
	RequestPending   = "Pending"
	RequestApproved  = "Approved"
	RequestRejected  = "Rejected"
	RequestWithdrawn = "Withdrawn"
)

// Refusals of the request operations.
var (
	ErrRequestPending = errors.New("the user has a pending request")
	ErrTenantLimit    = errors.New("the user has as many tenants as they may")
	ErrAlreadyDecided = errors.New("the request is no longer pending")
)

// EnvRequest is an environment_requests row. UserID is nil once the user
// closed the account; Purpose and Reason are empty then.
type EnvRequest struct {
	ID        string
	UserID    *string
	Purpose   string
	Software  []string
	State     string
	Reason    string
	TenantID  *string
	CreatedAt time.Time
	DecidedAt *time.Time
	DecidedBy string
	// Email is the user's address; empty with UserID nil.
	Email string
}

const requestCols = `r.id, r.user_id, r.purpose, r.software, r.state, r.reason, r.tenant_id, r.created_at, r.decided_at, r.decided_by,
	coalesce((SELECT u.email FROM users u WHERE u.id = r.user_id), '')`

func scanRequest(r pgx.Row) (EnvRequest, error) {
	var q EnvRequest
	err := r.Scan(&q.ID, &q.UserID, &q.Purpose, &q.Software, &q.State, &q.Reason, &q.TenantID, &q.CreatedAt, &q.DecidedAt, &q.DecidedBy, &q.Email)
	if q.Software == nil {
		q.Software = []string{}
	}
	return q, notFound(err)
}

// liveTenant is the condition that a tenants row t still counts: not
// deleted, whatever its handover.
const liveTenant = `t.phase NOT IN ('Deleted', 'Purged') AND t.purged_at IS NULL`

// CountTenants counts the tenants that are the user's; one being handed
// over counts for the user it is taken from (05 §2.8).
func CountTenants(ctx context.Context, tx pgx.Tx, userID string) (int, error) {
	var n int
	err := tx.QueryRow(ctx, `SELECT count(*) FROM tenants t WHERE t.owner_user_id = $1 AND `+liveTenant, userID).Scan(&n)
	return n, err
}

// NewRequest is a request to submit.
type NewRequest struct {
	Request EnvRequest
	UserID  string
	Session string
	Audit   Audit
}

// SubmitRequest stores a request of a user who has none pending and room
// for one more tenant.
func (db *DB) SubmitRequest(ctx context.Context, n NewRequest) error {
	return db.Tx(ctx, func(tx pgx.Tx) error {
		u, err := LockActive(ctx, tx, n.UserID, n.Session)
		if err != nil {
			return err
		}
		var pending bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM environment_requests WHERE user_id = $1 AND state = 'Pending')`, u.ID).Scan(&pending); err != nil {
			return err
		}
		if pending {
			return ErrRequestPending
		}
		have, err := CountTenants(ctx, tx, u.ID)
		if err != nil {
			return err
		}
		if have+1 > u.TenantLimit {
			return ErrTenantLimit
		}
		sw, err := json.Marshal(n.Request.Software)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO environment_requests (id, user_id, purpose, software, state, created_at) VALUES ($1, $2, $3, $4::jsonb, 'Pending', $5)`,
			n.Request.ID, u.ID, n.Request.Purpose, string(sw), n.Request.CreatedAt); err != nil {
			return err
		}
		if err := AddEventTx(ctx, tx, nil, resources.LevelInfo, resources.EvCPEnvironmentRequested, "", "", "a user asked for an environment",
			map[string]any{"request": n.Request.ID, "user": u.ID}); err != nil {
			return err
		}
		return AddAuditTx(ctx, tx, n.Audit)
	})
}

// WithdrawRequest takes a user's own pending request back.
func (db *DB) WithdrawRequest(ctx context.Context, userID, session, id string, at time.Time, a Audit) error {
	return db.Tx(ctx, func(tx pgx.Tx) error {
		if _, err := LockActive(ctx, tx, userID, session); err != nil {
			return err
		}
		r, err := lockRequest(ctx, tx, id)
		if err != nil {
			return err
		}
		if r.UserID == nil || *r.UserID != userID {
			return ErrNotFound
		}
		if r.State != RequestPending {
			return ErrAlreadyDecided
		}
		if err := DecideRequest(ctx, tx, id, RequestWithdrawn, "", nil, Actor(userID), at); err != nil {
			return err
		}
		return AddAuditTx(ctx, tx, a)
	})
}

// Actor is audit_log.actor for a user of the portal.
func Actor(userID string) string { return "user:" + userID }

func lockRequest(ctx context.Context, tx pgx.Tx, id string) (EnvRequest, error) {
	return scanRequest(tx.QueryRow(ctx, `SELECT `+requestCols+` FROM environment_requests r WHERE r.id = $1 FOR UPDATE OF r`, id))
}

// LockRequest locks a request and the user it is from, the user first. A
// request whose user is gone comes with an empty User; it is decided.
func LockRequest(ctx context.Context, tx pgx.Tx, id string) (EnvRequest, User, error) {
	var u User
	r, err := scanRequest(tx.QueryRow(ctx, `SELECT `+requestCols+` FROM environment_requests r WHERE r.id = $1`, id))
	if err != nil {
		return r, u, err
	}
	if r.UserID != nil {
		if u, err = LockUser(ctx, tx, *r.UserID); err != nil && !errors.Is(err, ErrNotFound) {
			return r, u, err
		}
	}
	r, err = lockRequest(ctx, tx, id)
	return r, u, err
}

// DecideRequest ends a pending request the caller has locked.
func DecideRequest(ctx context.Context, tx pgx.Tx, id, state, reason string, tenant *string, by string, at time.Time) error {
	tag, err := tx.Exec(ctx, `UPDATE environment_requests SET state = $2, reason = $3, tenant_id = $4, decided_by = $5, decided_at = $6
		WHERE id = $1 AND state = 'Pending'`, id, state, reason, tenant, by, at)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrAlreadyDecided
	}
	return err
}

// RejectRequest refuses a pending request and tells the user why.
func (db *DB) RejectRequest(ctx context.Context, id, reason, by string, at time.Time) (EnvRequest, error) {
	var out EnvRequest
	err := db.Tx(ctx, func(tx pgx.Tx) error {
		r, u, err := LockRequest(ctx, tx, id)
		if err != nil {
			return err
		}
		if r.State != RequestPending {
			return ErrAlreadyDecided
		}
		if err := DecideRequest(ctx, tx, id, RequestRejected, reason, nil, by, at); err != nil {
			return err
		}
		if err := QueueNotice(ctx, tx, u.ID, NoticeRejected, NoticeData{Reason: reason}, at); err != nil {
			return err
		}
		out, err = lockRequest(ctx, tx, id)
		return err
	})
	return out, err
}

// RequestQuery selects requests, newest first.
type RequestQuery struct {
	State, UserID string
	// Before is the id of the last one of the page before.
	Before string
	Limit  int
}

// Requests lists requests.
func (db *DB) Requests(ctx context.Context, q RequestQuery) ([]EnvRequest, error) {
	rows, err := db.Pool.Query(ctx, `SELECT `+requestCols+` FROM environment_requests r
		WHERE ($1 = '' OR r.state = $1) AND ($2 = '' OR r.user_id = $2)
		AND ($3 = '' OR (r.created_at, r.id) < (SELECT b.created_at, b.id FROM environment_requests b WHERE b.id = $3))
		ORDER BY r.created_at DESC, r.id DESC LIMIT $4`, q.State, q.UserID, q.Before, q.Limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (EnvRequest, error) { return scanRequest(r) })
}

// PendingRequests counts the requests waiting for the operator.
func (db *DB) PendingRequests(ctx context.Context) (int, error) {
	var n int
	err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM environment_requests WHERE state = 'Pending'`).Scan(&n)
	return n, err
}
