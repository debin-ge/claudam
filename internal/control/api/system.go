package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"gopkg.in/yaml.v3"

	apidoc "claudam/api"
	"claudam/internal/control/accesspoint"
	"claudam/internal/control/backup"
	"claudam/internal/control/keys"
	"claudam/internal/control/proxies"
	"claudam/internal/control/status"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

func (s *Server) routesSystem() {
	s.handle("GET /api/v1/status", s.getStatus)
	s.handle("GET /api/v1/status/brief", s.getStatusBrief)
	s.handle("GET /api/v1/meta", s.getMeta)
	s.handle("GET /api/v1/events", s.getEvents)
	s.handle("GET /api/v1/actions/{id}", s.getAction)
	s.handle("GET /api/v1/system/ssh-public-key", func(w http.ResponseWriter, r *http.Request) error {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte(s.Keys.SSHPublic + "\n"))
		return nil
	})
	s.handle("POST /api/v1/system/backup", s.postBackup, readOnlyOK)
	s.handle("GET /api/v1/system/backup-remote", s.getBackupRemote)
	s.handle("PUT /api/v1/system/backup-remote", s.putBackupRemote)
	s.handle("DELETE /api/v1/system/backup-remote", s.deleteBackupRemote)
	s.handle("POST /api/v1/system/backup-remote/test", s.testBackupRemote)
	s.handle("GET /api/v1/openapi.json", func(w http.ResponseWriter, r *http.Request) error {
		var v any
		if err := yaml.Unmarshal(apidoc.Public, &v); err != nil {
			return err
		}
		return OK(w, v)
	})
}

// Connection reports a host's connection state (01 §5.1, 03 §4.2).
func (s *Server) Connection(lastContact *time.Time) string {
	return resources.ConnectionState(lastContact, s.Now())
}

func (s *Server) getStatus(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	in, err := s.DB.GetInstance(ctx)
	if err != nil {
		return err
	}
	out := map[string]any{"controller": s.controllerView(in)}

	hosts, err := s.hostSummaries(ctx)
	if err != nil {
		return err
	}
	out["hosts"] = hosts

	byPhase, err := countBy(ctx, s.DB, `SELECT phase, count(*) FROM tenants WHERE purged_at IS NULL GROUP BY phase`)
	if err != nil {
		return err
	}
	// The same rule as the tenant list's attention (03 §4.6): the phase,
	// a stuck delete, or a wait past WaitOverdue (04 §4.1). At most 100
	// are listed; attentionTotal counts them all (03 §4.9).
	attention := []map[string]any{}
	attentionTotal := 0
	rows, err := s.DB.Pool.Query(ctx, `WITH a AS (
		SELECT t.id, t.phase, CASE WHEN `+attentionPhaseSQL+` THEN t.phase_reason
			ELSE coalesce(rs.status->'waiting'->>'message', '') END AS reason
		FROM tenants t LEFT JOIN resource_status rs ON rs.host = t.host AND rs.kind = 'Tenant' AND rs.name = t.id
		WHERE t.purged_at IS NULL AND (`+attentionPhaseSQL+` OR (rs.status->'waiting'->>'overdue')::boolean IS TRUE))
		SELECT id, phase, reason, count(*) OVER () FROM a ORDER BY id LIMIT 100`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id, ph, reason string
		if err := rows.Scan(&id, &ph, &reason, &attentionTotal); err != nil {
			rows.Close()
			return err
		}
		attention = append(attention, map[string]any{"id": id, "phase": ph, "reason": reason})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	out["tenants"] = map[string]any{"byPhase": byPhase, "attention": attention, "attentionTotal": attentionTotal}

	pool, err := proxies.Summarize(ctx, s.DB)
	if err != nil {
		return err
	}
	out["proxies"] = pool

	// The newest by event time, not the oldest by id (03 §4.2).
	crit, err := s.DB.RecentEvents(ctx, resources.LevelCritical, s.Now().Add(-24*time.Hour), 20)
	if err != nil {
		return err
	}
	recent := make([]any, 0, len(crit))
	for _, e := range crit {
		recent = append(recent, eventJSON(e))
	}
	out["events"] = map[string]any{"criticalSince": recent}

	var lastAt *time.Time
	var lastResult *string
	err = s.DB.Pool.QueryRow(ctx, `SELECT at, result FROM backups ORDER BY id DESC LIMIT 1`).Scan(&lastAt, &lastResult)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	rem, err := backup.GetRemote(ctx, s.DB)
	if err != nil {
		return err
	}
	remote := map[string]any{"configured": rem != nil, "lastAt": nil, "lastResult": nil, "lastObject": nil}
	if rem != nil {
		remote["lastAt"], remote["lastResult"], remote["lastObject"] = rem.LastAt, rem.LastResult, rem.LastObject
	}
	lastOkAt, err := s.lastBackupOK(ctx)
	if err != nil {
		return err
	}
	if lastAt != nil {
		u := lastAt.UTC()
		lastAt = &u
	}
	out["backup"] = map[string]any{"lastAt": lastAt, "lastResult": lastResult, "lastOkAt": lastOkAt, "remote": remote}
	held := []map[string]any{}
	rows, err = s.DB.Pool.Query(ctx, `SELECT host, kind, name, generation, held_reason FROM resources
		WHERE held_reason IS NOT NULL AND deleted_at IS NULL ORDER BY host, kind, name`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var h, k, n, reason string
		var g int64
		if err := rows.Scan(&h, &k, &n, &g, &reason); err != nil {
			rows.Close()
			return err
		}
		held = append(held, map[string]any{"host": h, "kind": k, "name": n, "generation": g, "reason": reason})
	}
	rows.Close()
	out["held"] = held
	if out["portal"], err = s.portalView(ctx); err != nil {
		return err
	}
	return OK(w, out)
}

// portalView is the portal object of status and status/brief.
func (s *Server) portalView(ctx context.Context) (map[string]any, error) {
	var waiting, issues, paused, ending int
	var off string
	err := s.DB.Pool.QueryRow(ctx, `SELECT count(*) FILTER(WHERE o.state='Paid' AND g.order_id IS NULL),
 count(*) FILTER(WHERE `+pg.OrderAttentionSQL+`),(SELECT count(*) FROM tenant_terms WHERE state='Suspended'),(SELECT count(*) FROM tenant_terms WHERE state='Ending'),(SELECT cleanup_off FROM commerce_settings) FROM orders o
 LEFT JOIN term_grants g ON g.order_id=o.id LEFT JOIN tenants t ON t.id=o.tenant_id`).Scan(&waiting, &issues, &paused, &ending, &off)
	return map[string]any{"enabled": s.Portal != nil, "outstanding": waiting, "issues": issues, "suspended": paused, "ending": ending, "cleanupOff": off}, err
}

// attentionPhaseSQL is the phase half of attention() for tenants t.
var attentionPhaseSQL = `(t.phase IN ('Failed', 'Blocked', 'Degraded', 'Unschedulable') OR (t.phase = 'Deleting' AND t.phase_reason LIKE '` +
	status.DeleteReasonPrefix + `%'))`

// lastBackupOK is the time of the newest successful backup (nil if none).
func (s *Server) lastBackupOK(ctx context.Context) (*time.Time, error) {
	var at *time.Time
	err := s.DB.Pool.QueryRow(ctx, `SELECT max(at) FROM backups WHERE result = 'ok'`).Scan(&at)
	if at != nil {
		u := at.UTC()
		at = &u
	}
	return at, err
}

// getStatusBrief is GET /api/v1/status/brief, the status bar's poll
// (03 §4.9).
func (s *Server) getStatusBrief(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	in, err := s.DB.GetInstance(ctx)
	if err != nil {
		return err
	}
	lastOkAt, err := s.lastBackupOK(ctx)
	if err != nil {
		return err
	}
	portal, err := s.portalView(ctx)
	if err != nil {
		return err
	}
	return OK(w, map[string]any{"controller": s.controllerView(in), "backup": map[string]any{"lastOkAt": lastOkAt}, "portal": portal})
}

// controllerView is the controller object of status and status/brief.
func (s *Server) controllerView(in pg.Instance) map[string]any {
	ro := in.ReadOnlyReason
	if ro == nil && (in.Epoch != s.Keys.Inst().Epoch || in.ControllerID != s.Keys.Inst().ControllerID) {
		reason := "epoch in the key directory does not match the database"
		ro = &reason
	}
	return map[string]any{"id": in.ControllerID, "epoch": in.Epoch, "epochLabel": keys.EpochLabel(in.Epoch), "readOnly": ro, "version": s.Version}
}

func countBy(ctx context.Context, db *pg.DB, q string) (map[string]int64, error) {
	rows, err := db.Pool.Query(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var k string
		var n int64
		if err := rows.Scan(&k, &n); err != nil {
			return nil, err
		}
		out[k] = n
	}
	return out, rows.Err()
}

func (s *Server) hostSummaries(ctx context.Context) ([]map[string]any, error) {
	rows, err := s.DB.Pool.Query(ctx, `SELECT h.name, h.phase, h.cordoned, COALESCE(a.version, ''), a.last_contact_at,
		COALESCE(rs.status->'firewall'->>'state', ''), a.write_blocked_reason, h.proxy_swap_suspended, h.proxy_fail_streak,
		(SELECT count(*) FROM tenants t WHERE t.host = h.name AND t.purged_at IS NULL)
		FROM hosts h LEFT JOIN agents a ON a.host = h.name
		LEFT JOIN resource_status rs ON rs.host = h.name AND rs.kind = 'HostConfig' AND rs.name = h.name
		WHERE h.phase <> 'Removed' ORDER BY h.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var name, phase, ver, fw string
		var cordoned, suspended bool
		var last *time.Time
		var writeBlocked *string
		var streak int
		var count int64
		if err := rows.Scan(&name, &phase, &cordoned, &ver, &last, &fw, &writeBlocked, &suspended, &streak, &count); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{"name": name, "phase": phase, "connection": s.Connection(last), "cordoned": cordoned,
			"schedulable": false, "agentVersion": ver, "firewall": fw, "tenants": count, "capacity": nil,
			"writeBlocked": writeBlocked, "proxySwap": map[string]any{"suspended": suspended, "failStreak": streak}})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	for _, h := range out {
		if s.Sched == nil {
			break
		}
		if hs, err := s.Sched.Evaluate(ctx, s.DB.Pool, h["name"].(string)); err == nil {
			h["schedulable"] = hs.Schedulable
			h["capacity"] = map[string]any{"slotsFree": hs.SlotsFree, "tenantsFit": hs.TenantsFit}
		}
	}
	for _, h := range out {
		sum, err := accesspoint.GetSummary(ctx, s.DB, h["name"].(string))
		if err != nil {
			return nil, err
		}
		h["accessPoint"] = sum
	}
	return out, nil
}

func eventJSON(e pg.Event) map[string]any {
	m := map[string]any{"id": e.ID, "time": e.Time.UTC().Format(time.RFC3339), "level": e.Level, "code": e.Code, "message": e.Message,
		"acknowledgedAt": nil}
	if e.AcknowledgedAt != nil {
		m["acknowledgedAt"] = e.AcknowledgedAt.UTC().Format(time.RFC3339)
	}
	if e.Host != nil {
		m["host"] = *e.Host
	}
	if e.ResourceKind != "" {
		m["resource"] = map[string]any{"kind": e.ResourceKind, "name": e.ResourceName}
	}
	if len(e.Details) > 0 {
		m["details"] = json.RawMessage(e.Details)
	}
	return m
}

// getEvents lists events (03 §4.2): by id after `after`, or with
// order=desc newest first by event time, paged by an opaque cursor
// (03 §4.9). code, since and acknowledged filter both orders.
func (s *Server) getEvents(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	eq := pg.EventQuery{Limit: limit, Level: q.Get("level"), Host: q.Get("host"), Resource: q.Get("resource"), Code: q.Get("code")}
	if v := q.Get("since"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			return invalid("since", "since must be an RFC 3339 time")
		}
		eq.Since = &t
	}
	switch q.Get("acknowledged") {
	case "":
	case "true", "false":
		v := q.Get("acknowledged") == "true"
		eq.Acknowledged = &v
	default:
		return invalid("acknowledged", `acknowledged must be "true" or "false"`)
	}
	switch q.Get("order") {
	case "", "asc":
		if q.Get("cursor") != "" {
			return invalid("cursor", "cursor goes with order=desc; use after")
		}
		eq.After, _ = strconv.ParseInt(q.Get("after"), 10, 64)
	case "desc":
		if q.Get("after") != "" {
			return invalid("after", "order=desc pages with cursor, not after")
		}
		eq.Desc = true
		if c := q.Get("cursor"); c != "" {
			t, id, ok := parseEventCursor(c)
			if !ok {
				return invalid("cursor", "cursor is not one this API returned")
			}
			eq.BeforeTime, eq.BeforeID = &t, id
		}
	default:
		return invalid("order", `order must be "asc" or "desc"`)
	}
	evs, err := s.DB.QueryEvents(r.Context(), eq)
	if err != nil {
		return err
	}
	items := make([]any, 0, len(evs))
	var last int64
	for _, e := range evs {
		items = append(items, eventJSON(e))
		last = e.ID
	}
	if !eq.Desc {
		return OK(w, map[string]any{"items": items, "lastId": last})
	}
	var next *string
	if n := len(evs); n > 0 && n == effectiveLimit(limit) {
		c := eventCursor(evs[n-1])
		next = &c
	}
	return OK(w, map[string]any{"items": items, "nextCursor": next})
}

func effectiveLimit(limit int) int {
	if limit <= 0 || limit > 1000 {
		return 200
	}
	return limit
}

// eventCursor is the position after e in the newest-first order.
func eventCursor(e pg.Event) string {
	return base64.RawURLEncoding.EncodeToString([]byte(e.Time.UTC().Format(time.RFC3339Nano) + "|" + strconv.FormatInt(e.ID, 10)))
}

func parseEventCursor(c string) (time.Time, int64, bool) {
	b, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return time.Time{}, 0, false
	}
	ts, ids, ok := strings.Cut(string(b), "|")
	if !ok {
		return time.Time{}, 0, false
	}
	t, err := time.Parse(time.RFC3339Nano, ts)
	if err != nil {
		return time.Time{}, 0, false
	}
	id, err := strconv.ParseInt(ids, 10, 64)
	if err != nil || id < 0 {
		return time.Time{}, 0, false
	}
	return t, id, true
}

func (s *Server) getAction(w http.ResponseWriter, r *http.Request) error {
	a, result, err := s.DB.GetAction(r.Context(), r.PathValue("id"))
	if err != nil {
		return err
	}
	return OK(w, map[string]any{"id": a.ID, "host": a.Host, "kind": a.Kind, "target": map[string]any{"kind": a.TargetKind, "name": a.TargetName},
		"state": a.State, "reason": a.Reason, "result": result, "expiresAt": a.ExpiresAt.UTC().Format(time.RFC3339)})
}

// postBackup makes a backup now (03 §4.7); allowed while read-only.
func (s *Server) postBackup(w http.ResponseWriter, r *http.Request) error {
	if s.Backups == nil {
		return Errorf(http.StatusServiceUnavailable, resources.CodeInternal, "backups are not configured")
	}
	res, err := s.Backups.Once(r.Context())
	if err != nil {
		return Errorf(http.StatusInternalServerError, resources.CodeInternal, "backup failed: %v", err)
	}
	return OK(w, res)
}

// getBackupRemote shows the upload configuration without its secret
// (03 §4.2, 08 §8.5); null when uploads are off.
func (s *Server) getBackupRemote(w http.ResponseWriter, r *http.Request) error {
	rem, err := backup.GetRemote(r.Context(), s.DB)
	if err != nil {
		return err
	}
	return OK(w, rem)
}

// putBackupRemote stores the upload configuration (03 §4.2). The audit
// summary drops secretAccessKey by name; the answer never carries it.
// The newest good backup is then uploaded in the background (08 §2.16).
func (s *Server) putBackupRemote(w http.ResponseWriter, r *http.Request) error {
	var in backup.RemoteInput
	if err := DecodeJSON(r, &in); err != nil {
		return err
	}
	rem, err := backup.SaveRemote(r.Context(), s.DB, s.Keys.Master, in)
	if err != nil {
		return err
	}
	if s.Backups != nil {
		go func() {
			if _, err := s.Backups.UploadLatest(s.Jobs, true); err != nil {
				s.Log.Warn("backup upload after a configuration change", "err", err)
			}
		}()
	}
	return OK(w, rem)
}

// deleteBackupRemote turns uploads off (03 §4.2); the bucket is untouched.
// testBackupRemote writes the fixed test object with the given settings
// and reads it back, saving nothing (03 §4.2). A failure on the storage
// side is a 200 with the result.
func (s *Server) testBackupRemote(w http.ResponseWriter, r *http.Request) error {
	if s.Backups == nil {
		return Errorf(http.StatusServiceUnavailable, resources.CodeInternal, "backups are not configured")
	}
	var in backup.RemoteInput
	if err := DecodeJSON(r, &in); err != nil {
		return err
	}
	res, err := s.Backups.TestRemote(r.Context(), in)
	if err != nil {
		return err
	}
	return OK(w, res)
}

func (s *Server) deleteBackupRemote(w http.ResponseWriter, r *http.Request) error {
	if err := RequireConfirm(r.URL.Query().Get("confirm"), "backup-remote"); err != nil {
		return err
	}
	found, err := backup.DeleteRemote(r.Context(), s.DB)
	if err != nil {
		return err
	}
	if !found {
		return Errorf(http.StatusNotFound, resources.CodeNotFound, "backup uploads are not configured")
	}
	return OK(w, map[string]any{"deleted": true})
}
