package api

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"claudam/internal/resources"
)

// The second batch of 03 §4.9 (M9-09): audit log, backup records, the
// action list, a proxy's history, marking events seen, and the sessions.
// Every list is newest first and pages with before/limit/nextBefore.

func init() { extraRoutes = append(extraRoutes, (*Server).routesSecondBatch) }

func (s *Server) routesSecondBatch() {
	s.handle("GET /api/v1/audit", s.listAudit)
	s.handle("GET /api/v1/system/backups", s.listBackups)
	s.handle("GET /api/v1/actions", s.listActions)
	s.handle("GET /api/v1/proxies/{id}/history", s.proxyHistory)
	s.handle("POST /api/v1/events/ack", s.ackEvents)
	s.handle("GET /api/v1/sessions", s.listSessions)
	// Like logout, a revocation is taken while read-only.
	s.handle("DELETE /api/v1/sessions/{id}", s.revokeSession, readOnlyOK)
}

const (
	pageDefault = 50
	pageMax     = 200
	// maxAckIDs is the most events one ack marks (03 §4.9).
	maxAckIDs = 200
)

// pageLimit reads limit: 50 by default, at most 200.
func pageLimit(r *http.Request) (int, error) {
	v := r.URL.Query().Get("limit")
	if v == "" {
		return pageDefault, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > pageMax {
		return 0, invalid("limit", "limit must be 1 to %d", pageMax)
	}
	return n, nil
}

// beforeID reads a numeric before (nil when absent).
func beforeID(r *http.Request) (*int64, error) {
	v := r.URL.Query().Get("before")
	if v == "" {
		return nil, nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 1 {
		return nil, invalid("before", "before must be an id from the previous page")
	}
	return &n, nil
}

// page answers {items, nextBefore}: nextBefore is the last item's id when
// the page is full, else null.
func page[T any](w http.ResponseWriter, items []T, limit int, id func(T) any) error {
	var next any
	if len(items) == limit && limit > 0 {
		next = id(items[len(items)-1])
	}
	return OK(w, map[string]any{"items": items, "nextBefore": next})
}

func utc(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

// ---------- audit ----------

type auditTarget struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

type auditRow struct {
	ID        int64           `json:"id"`
	At        time.Time       `json:"at"`
	Actor     string          `json:"actor"`
	Source    string          `json:"source"`
	Method    string          `json:"method"`
	Path      string          `json:"path"`
	Target    *auditTarget    `json:"target"`
	Status    int             `json:"status"`
	ErrorCode *string         `json:"errorCode"`
	Summary   json.RawMessage `json:"summary"`
	Digest    string          `json:"digest"`
}

func (s *Server) listAudit(w http.ResponseWriter, r *http.Request) error {
	limit, err := pageLimit(r)
	if err != nil {
		return err
	}
	before, err := beforeID(r)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	rows, err := s.DB.Pool.Query(r.Context(), `SELECT id, at, actor, source, method, path, target_kind, target_name, result_status, error_code,
		request_summary, request_digest FROM audit_log
		WHERE ($1::bigint IS NULL OR id < $1) AND ($2 = '' OR target_name = $2) AND ($3 = '' OR actor = $3)
		ORDER BY id DESC LIMIT $4`, before, q.Get("target"), q.Get("actor"), limit)
	if err != nil {
		return err
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (auditRow, error) {
		var a auditRow
		var kind, name string
		if err := row.Scan(&a.ID, &a.At, &a.Actor, &a.Source, &a.Method, &a.Path, &kind, &name, &a.Status, &a.ErrorCode, &a.Summary, &a.Digest); err != nil {
			return a, err
		}
		a.At = a.At.UTC()
		if kind != "" || name != "" {
			a.Target = &auditTarget{Kind: kind, Name: name}
		}
		return a, nil
	})
	if err != nil {
		return err
	}
	return page(w, items, limit, func(a auditRow) any { return a.ID })
}

// ---------- backups ----------

type backupRemoteRow struct {
	At     time.Time `json:"at"`
	Result string    `json:"result"`
}

type backupRow struct {
	ID        int64            `json:"id"`
	At        time.Time        `json:"at"`
	File      string           `json:"file"`
	SizeBytes int64            `json:"sizeBytes"`
	SHA256    string           `json:"sha256"`
	Result    string           `json:"result"`
	Epoch     int64            `json:"epoch"`
	Remote    *backupRemoteRow `json:"remote"`
}

func (s *Server) listBackups(w http.ResponseWriter, r *http.Request) error {
	limit, err := pageLimit(r)
	if err != nil {
		return err
	}
	before, err := beforeID(r)
	if err != nil {
		return err
	}
	rows, err := s.DB.Pool.Query(r.Context(), `SELECT id, at, path, size_bytes, sha256, result, epoch, remote_at, remote_result
		FROM backups WHERE ($1::bigint IS NULL OR id < $1) ORDER BY id DESC LIMIT $2`, before, limit)
	if err != nil {
		return err
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (backupRow, error) {
		var b backupRow
		var path string
		var remAt *time.Time
		var remResult *string
		if err := row.Scan(&b.ID, &b.At, &path, &b.SizeBytes, &b.SHA256, &b.Result, &b.Epoch, &remAt, &remResult); err != nil {
			return b, err
		}
		b.At, b.File = b.At.UTC(), filepath.Base(path)
		if path == "" {
			b.File = ""
		}
		if remAt != nil {
			b.Remote = &backupRemoteRow{At: remAt.UTC()}
			if remResult != nil {
				b.Remote.Result = *remResult
			}
		}
		return b, nil
	})
	if err != nil {
		return err
	}
	return page(w, items, limit, func(b backupRow) any { return b.ID })
}

// ---------- actions ----------

type actionTarget struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

type actionRow struct {
	ID         string          `json:"id"`
	Host       string          `json:"host"`
	Kind       string          `json:"kind"`
	Target     actionTarget    `json:"target"`
	State      string          `json:"state"`
	Reason     string          `json:"reason"`
	Result     json.RawMessage `json:"result"`
	IssuedAt   time.Time       `json:"issuedAt"`
	ExpiresAt  time.Time       `json:"expiresAt"`
	FinishedAt *time.Time      `json:"finishedAt"`
}

// listActions: newest first by id, which is a ULID and so sorts by issue
// time.
func (s *Server) listActions(w http.ResponseWriter, r *http.Request) error {
	limit, err := pageLimit(r)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	rows, err := s.DB.Pool.Query(r.Context(), `SELECT id, host, kind, target_kind, target_name, state, reason, result,
		issued_at, expires_at, finished_at FROM actions
		WHERE ($1 = '' OR host = $1) AND ($2 = '' OR target_name = $2) AND ($3 = '' OR kind = $3) AND ($4 = '' OR state = $4)
		AND ($5 = '' OR id < $5) ORDER BY id DESC LIMIT $6`,
		q.Get("host"), q.Get("target"), q.Get("kind"), q.Get("state"), q.Get("before"), limit)
	if err != nil {
		return err
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (actionRow, error) {
		var a actionRow
		err := row.Scan(&a.ID, &a.Host, &a.Kind, &a.Target.Kind, &a.Target.Name, &a.State, &a.Reason, &a.Result,
			&a.IssuedAt, &a.ExpiresAt, &a.FinishedAt)
		a.IssuedAt, a.ExpiresAt, a.FinishedAt = a.IssuedAt.UTC(), a.ExpiresAt.UTC(), utc(a.FinishedAt)
		if len(a.Result) == 0 {
			a.Result = json.RawMessage("null")
		}
		return a, err
	})
	if err != nil {
		return err
	}
	return page(w, items, limit, func(a actionRow) any { return a.ID })
}

// ---------- a proxy's history ----------

type proxyHistoryRow struct {
	ID      int64           `json:"id"`
	At      time.Time       `json:"at"`
	From    string          `json:"from"`
	To      string          `json:"to"`
	Tenant  *string         `json:"tenant"`
	Reason  string          `json:"reason"`
	Details json.RawMessage `json:"details"`
}

func (s *Server) proxyHistory(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		return Errorf(http.StatusNotFound, resources.CodeNotFound, "no proxy %s", r.PathValue("id"))
	}
	limit, err := pageLimit(r)
	if err != nil {
		return err
	}
	before, err := beforeID(r)
	if err != nil {
		return err
	}
	var exists bool
	if err := s.DB.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM proxies WHERE id = $1)`, id).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return Errorf(http.StatusNotFound, resources.CodeNotFound, "no proxy %d", id)
	}
	rows, err := s.DB.Pool.Query(ctx, `SELECT id, at, from_state, to_state, tenant_id, reason, details FROM proxy_history
		WHERE proxy_id = $1 AND ($2::bigint IS NULL OR id < $2) ORDER BY id DESC LIMIT $3`, id, before, limit)
	if err != nil {
		return err
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (proxyHistoryRow, error) {
		var h proxyHistoryRow
		err := row.Scan(&h.ID, &h.At, &h.From, &h.To, &h.Tenant, &h.Reason, &h.Details)
		h.At = h.At.UTC()
		if len(h.Details) == 0 {
			h.Details = json.RawMessage("null")
		}
		return h, err
	})
	if err != nil {
		return err
	}
	return page(w, items, limit, func(h proxyHistoryRow) any { return h.ID })
}

// ---------- events marked seen ----------

func (s *Server) ackEvents(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		IDs []int64 `json:"ids"`
	}
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	if len(req.IDs) < 1 || len(req.IDs) > maxAckIDs {
		return invalid("ids", "ids must hold 1 to %d event ids", maxAckIDs)
	}
	at := s.Now().UTC().Truncate(time.Second)
	n, err := s.DB.AckEvents(r.Context(), req.IDs, at)
	if err != nil {
		return err
	}
	return OK(w, map[string]any{"acknowledged": n, "at": at.Format(time.RFC3339)})
}

// ---------- sessions ----------

type sessionRow struct {
	ID            string    `json:"id"`
	Scope         string    `json:"scope"`
	Label         string    `json:"label"`
	Actor         string    `json:"actor"`
	CreatedAt     time.Time `json:"createdAt"`
	LastUsedAt    time.Time `json:"lastUsedAt"`
	ExpiresAt     time.Time `json:"expiresAt"`
	IdleExpiresAt time.Time `json:"idleExpiresAt"`
	UserAgent     string    `json:"userAgent"`
	Current       bool      `json:"current"`
}

// liveSessions lists the sessions that would still authenticate on the
// wall clock: not revoked, before both deadlines, and of a kind that
// still counts: an operate session of the password login, or a read
// session issued under the current admin token (03 §4.9 step 2). Never
// the token or its digest.
func (s *Server) liveSessions(ctx context.Context) ([]sessionRow, error) {
	now := s.Now()
	rows, err := s.DB.Pool.Query(ctx, `SELECT id, scope, label, actor, created_at, last_used_at, expires_at, user_agent
		FROM sessions WHERE revoked_at IS NULL AND expires_at > $1 AND (
			(auth = 'password' AND scope = 'operate' AND last_used_at > $2) OR
			(auth = 'token' AND scope = 'read' AND last_used_at > $3 AND admin_token_fp = $4))
		ORDER BY created_at DESC, id`, now, now.Add(-s.SessionIdle), now.Add(-s.ReadSessionIdle), adminTokenFP(s.Keys.Token))
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (sessionRow, error) {
		var x sessionRow
		err := row.Scan(&x.ID, &x.Scope, &x.Label, &x.Actor, &x.CreatedAt, &x.LastUsedAt, &x.ExpiresAt, &x.UserAgent)
		idle := s.SessionIdle
		if x.Scope == sessionScopeRead {
			idle = s.ReadSessionIdle
		}
		x.IdleExpiresAt = x.LastUsedAt.Add(idle).UTC()
		x.CreatedAt, x.LastUsedAt, x.ExpiresAt = x.CreatedAt.UTC(), x.LastUsedAt.UTC(), x.ExpiresAt.UTC()
		return x, err
	})
	if out == nil {
		out = []sessionRow{}
	}
	return out, err
}

func (s *Server) listSessions(w http.ResponseWriter, r *http.Request) error {
	items, err := s.liveSessions(r.Context())
	if err != nil {
		return err
	}
	if p := info(r).principal; p != nil && p.session != nil {
		for i := range items {
			items[i].Current = items[i].ID == p.session.ID
		}
	}
	return OK(w, map[string]any{"items": items})
}

// revokeSession revokes another live session (03 §4.9); one's own is
// logout's job.
func (s *Server) revokeSession(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	Target(r, "Session", id)
	if p := info(r).principal; p != nil && p.session != nil && p.session.ID == id {
		return Errorf(http.StatusConflict, resources.CodeConflict, "this is the session making the request; log out with DELETE /api/v1/session")
	}
	live, err := s.liveSessions(r.Context())
	if err != nil {
		return err
	}
	found := false
	for _, x := range live {
		found = found || x.ID == id
	}
	if !found {
		return Errorf(http.StatusNotFound, resources.CodeNotFound, "no live session %s", id)
	}
	// Revoked by another request since the list was read: that one did it.
	revoked, err := s.DB.RevokeSession(r.Context(), id, s.Now())
	if err != nil {
		return err
	}
	if !revoked {
		return Errorf(http.StatusNotFound, resources.CodeNotFound, "no live session %s", id)
	}
	s.forgetSession(id)
	w.WriteHeader(http.StatusNoContent)
	return nil
}
