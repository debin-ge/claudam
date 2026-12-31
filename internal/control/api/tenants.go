package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"claudam/internal/control/proxies"
	"claudam/internal/control/scheduler"
	"claudam/internal/control/status"
	"claudam/internal/control/tenants"
	"claudam/internal/core"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// Tenants and proxies (03 §4.5, §4.6; M5-11).

func init() { extraRoutes = append(extraRoutes, (*Server).routesTenants) }

func (s *Server) routesTenants() {
	s.handle("POST /api/v1/tenants", s.postTenants)
	s.handle("GET /api/v1/tenants", s.listTenants)
	s.handle("GET /api/v1/tenants/{id}", s.getTenant)
	s.handle("GET /api/v1/tenants/{id}/history", s.getTenantHistory)
	s.handle("PATCH /api/v1/tenants/{id}", s.patchTenant)
	s.handle("DELETE /api/v1/tenants/{id}", s.deleteTenant)
	s.handle("GET /api/v1/tenants/{id}/credentials", s.tenantCredentials)
	s.handle("POST /api/v1/tenants/{id}/actions/verify", s.tenantAgentAction(resources.ActionVerify))
	s.handle("POST /api/v1/tenants/{id}/actions/restart-gateway-services", s.tenantAgentAction(resources.ActionRestartGatewayServices))
	s.handle("POST /api/v1/tenants/{id}/actions/retry", s.tenantAgentAction(resources.ActionRetry))
	s.handle("POST /api/v1/tenants/{id}/actions/rebuild-gateway", s.rebuildGateway)
	s.handle("POST /api/v1/tenants/{id}/actions/reset-work", s.resetWork)
	s.handle("POST /api/v1/tenants/{id}/actions/undelete", s.undelete)
	s.handle("PUT /api/v1/tenants/{id}/access-key", s.putAccessKey)
	s.handle("DELETE /api/v1/tenants/{id}/access-key", s.deleteAccessKey)
	s.handle("GET /api/v1/tenants/{id}/credentials/access-key", s.tenantLoginKey)
	s.handle("DELETE /api/v1/tenants/{id}/credentials/access-key", s.dropLoginKey)
	s.handle("POST /api/v1/tenants/{id}/actions/generate-access-key", s.generateAccessKey)

	s.handle("POST /api/v1/proxies/import", s.importProxies)
	s.handle("GET /api/v1/proxies", s.listProxies)
	s.handle("PATCH /api/v1/proxies/{id}", s.patchProxy)
	s.handle("DELETE /api/v1/proxies/{id}", s.deleteProxy)
	s.handle("POST /api/v1/proxies/{id}/test", s.checkProxy(false))
	s.handle("POST /api/v1/proxies/{id}/quality", s.checkProxy(true))
	s.handle("POST /api/v1/hosts/{h}/actions/resume-proxy-swap", s.resumeProxySwap)
}

// ---------- provisioning ----------

type postTenantsReq struct {
	Count int    `json:"count"`
	Host  string `json:"host" claudam:"optional"`
	Note  string `json:"note" claudam:"optional"`
}

func (s *Server) postTenants(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	Target(r, resources.KindTenant, "")
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	if key == "" || len(key) > 200 {
		return invalid("Idempotency-Key", "the Idempotency-Key header is required (at most 200 characters)")
	}
	var req postTenantsReq
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	if !validNote(req.Note) {
		return invalid("note", "note must be at most %d characters without control characters", maxTenantNote)
	}
	if req.Count < 1 || req.Count > scheduler.MaxCount {
		return invalid("count", "count must be 1 to %d", scheduler.MaxCount)
	}
	if req.Host != "" {
		if _, err := s.loadHost(ctx, req.Host); err != nil {
			return err
		}
	}
	res, err := s.Sched.Provision(ctx, scheduler.Request{Key: key, Count: req.Count, Host: req.Host, Note: req.Note})
	if errors.Is(err, scheduler.ErrKeyReused) {
		return Errorf(http.StatusUnprocessableEntity, resources.CodeIdempotencyKeyReused, "this Idempotency-Key was used with a different request")
	}
	if err != nil {
		return err
	}
	return Created(w, res)
}

// ---------- views ----------

type proxyRef struct {
	ID      int64  `json:"id"`
	Address string `json:"address"`
	Port    int    `json:"port"`
	State   string `json:"state"`
}

func (s *Server) tenantStatus(r *http.Request, t tenants.Tenant) (json.RawMessage, resources.TenantStatus) {
	var ts resources.TenantStatus
	if t.Host == nil {
		return nil, ts
	}
	st, err := s.DB.GetStatus(r.Context(), *t.Host, resources.KindTenant, t.ID)
	if err != nil {
		return nil, ts
	}
	_ = json.Unmarshal(st.Status, &ts)
	return st.Status, ts
}

// attention says whether a tenant needs the operator, and why: its phase,
// a delete that is stuck (Deleting with a Delete/ reason, 03 §4.6), or a
// wait on someone else's task or lock past WaitOverdue (04 §4.1).
func attention(t tenants.Tenant, ts resources.TenantStatus) (bool, string) {
	switch t.Phase {
	case tenants.Failed, tenants.Blocked, tenants.Degraded, tenants.Unschedulable:
		return true, t.PhaseReason
	case tenants.Deleting:
		if strings.HasPrefix(t.PhaseReason, status.DeleteReasonPrefix) {
			return true, t.PhaseReason
		}
	}
	if w := ts.Waiting; w != nil && w.Overdue {
		return true, w.Message
	}
	return false, t.PhaseReason
}

func (s *Server) listTenants(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	list, err := tenants.List(r.Context(), s.DB.Pool, tenants.Filter{Phase: q.Get("phase"), Host: q.Get("host"), After: q.Get("after"), Owner: q.Get("owner"), Limit: limit})
	if err != nil {
		return err
	}
	ctx := r.Context()
	revs := map[string]int{}
	access, err := tenants.AccessStates(ctx, s.DB.Pool, list, func(host string) int {
		if rev, ok := revs[host]; ok {
			return rev
		}
		if a, err := s.DB.GetAgent(ctx, host); err == nil {
			revs[host] = a.SchemaRevision
		}
		return revs[host]
	})
	if err != nil {
		return err
	}
	gens, err := tenantGenerations(ctx, s.DB, list)
	if err != nil {
		return err
	}
	owners, err := tenants.Owners(ctx, s.DB.Pool, list...)
	if err != nil {
		return err
	}
	out := []map[string]any{}
	for _, t := range list {
		raw, ts := s.tenantStatus(r, t)
		att, reason := attention(t, ts)
		v := map[string]any{"id": t.ID, "host": t.Host, "slot": t.Slot, "phase": t.Phase, "reason": reason,
			"egressIP": nilIfEmpty(ts.EgressIP), "deliveredAt": t.DeliveredAt, "attention": att,
			"note": t.Note, "createdAt": t.CreatedAt, "accessState": access[t.ID], "generation": nil, "observedGeneration": nil, "owner": nil}
		if t.OwnerID != nil {
			v["owner"] = owners[*t.OwnerID]
		}
		if g, ok := gens[t.ID]; ok {
			v["generation"] = g
		}
		if raw != nil {
			v["observedGeneration"] = ts.ObservedGeneration
		}
		out = append(out, v)
	}
	return OK(w, map[string]any{"tenants": out})
}

// tenantGenerations reads the declared generation of each tenant on a
// host, in one query.
func tenantGenerations(ctx context.Context, db *pg.DB, list []tenants.Tenant) (map[string]int64, error) {
	var hosts, ids []string
	for _, t := range list {
		if t.Host != nil {
			hosts, ids = append(hosts, *t.Host), append(ids, t.ID)
		}
	}
	out := map[string]int64{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := db.Pool.Query(ctx, `SELECT r.name, r.generation FROM resources r
		JOIN unnest($1::text[], $2::text[]) AS x(host, id) ON r.host = x.host AND r.name = x.id
		WHERE r.kind = 'Tenant' AND r.deleted_at IS NULL`, hosts, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var g int64
		if err := rows.Scan(&id, &g); err != nil {
			return nil, err
		}
		out[id] = g
	}
	return out, rows.Err()
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (s *Server) getTenant(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	t, err := tenants.Get(ctx, s.DB.Pool, r.PathValue("id"))
	if err != nil {
		return err
	}
	v := map[string]any{"id": t.ID, "host": t.Host, "slot": t.Slot, "phase": t.Phase, "reason": t.PhaseReason, "proxySwaps": t.ProxySwaps,
		"everReady": t.EverReady, "deliveredAt": t.DeliveredAt, "deleteAfter": t.DeleteAfter, "note": t.Note, "createdAt": t.CreatedAt,
		"purgedAt": t.PurgedAt, "software": t.Software, "generation": nil, "spec": nil, "status": nil, "proxy": nil}
	if t.Host != nil {
		if res, err := s.DB.GetResource(ctx, *t.Host, resources.KindTenant, t.ID); err == nil {
			spec, err := specView(res.SpecBytes)
			if err != nil {
				return err
			}
			v["generation"], v["spec"] = res.Generation, spec
		}
		if st, _ := s.tenantStatus(r, t); st != nil {
			v["status"] = st
		}
	}
	if t.PurgedAt == nil && t.ProxyID != nil {
		if p, err := proxies.GetDB(ctx, s.DB, *t.ProxyID); err == nil && p.BelongsTo(t.ID) {
			v["proxy"] = proxyRef{ID: p.ID, Address: p.Address, Port: p.Port, State: p.State}
		}
	}
	acc, err := s.accessView(r, t)
	if err != nil {
		return err
	}
	v["access"] = acc
	if term, err := pg.ReadTerm(ctx, s.DB.Pool, t.ID, s.Now()); err != nil {
		return err
	} else if term != nil {
		v["term"] = term
	}
	if v["owner"], v["ownership"], err = tenants.Ownership(ctx, s.DB.Pool, t); err != nil {
		return err
	}
	if v["services"], err = s.Tenants.ServicesView(ctx, s.DB.Pool, t); err != nil {
		return err
	}
	// The latest 20, oldest first; older ones through the history route
	// (03 §4.9).
	h, total, err := tenants.HistoryPage(ctx, s.DB.Pool, t.ID, 0, detailHistory)
	if err != nil {
		return err
	}
	slices.Reverse(h)
	v["history"], v["historyTotal"] = h, total
	return OK(w, v)
}

// specView is the declaration as the tenant detail shows it (03 §4.6):
// each install item's script is replaced by its scriptSha256. A
// declaration without items is returned byte for byte.
func specView(b []byte) (json.RawMessage, error) {
	var probe struct {
		Work struct {
			Software []resources.SoftwareItem `json:"software"`
		} `json:"work"`
	}
	if err := json.Unmarshal(b, &probe); err != nil {
		return nil, err
	}
	if len(probe.Work.Software) == 0 {
		return json.RawMessage(b), nil
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(b, &doc); err != nil {
		return nil, err
	}
	var work map[string]json.RawMessage
	if err := json.Unmarshal(doc["work"], &work); err != nil {
		return nil, err
	}
	type shown struct {
		Name           string `json:"name"`
		Revision       int64  `json:"revision"`
		ScriptSHA256   string `json:"scriptSha256"`
		Verify         string `json:"verify"`
		TimeoutSeconds int    `json:"timeoutSeconds"`
	}
	list := make([]shown, 0, len(probe.Work.Software))
	for _, it := range probe.Work.Software {
		list = append(list, shown{Name: it.Name, Revision: it.Revision, ScriptSHA256: resources.SoftwareScriptSHA256(it.Script),
			Verify: it.Verify, TimeoutSeconds: it.TimeoutSeconds})
	}
	var err error
	if work["software"], err = json.Marshal(list); err != nil {
		return nil, err
	}
	if doc["work"], err = json.Marshal(work); err != nil {
		return nil, err
	}
	out, err := json.Marshal(doc)
	return json.RawMessage(out), err
}

// detailHistory is how many history entries the tenant detail carries.
const detailHistory = 20

// getTenantHistory is GET /api/v1/tenants/{id}/history: newest first,
// older than entry `before`, at most 200 (03 §4.9).
func (s *Server) getTenantHistory(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	t, err := tenants.Get(ctx, s.DB.Pool, r.PathValue("id"))
	if err != nil {
		return err
	}
	q := r.URL.Query()
	var before int64
	if v := q.Get("before"); v != "" {
		if before, err = strconv.ParseInt(v, 10, 64); err != nil || before < 1 {
			return invalid("before", "before must be a history entry id")
		}
	}
	limit := 50
	if v := q.Get("limit"); v != "" {
		if limit, err = strconv.Atoi(v); err != nil || limit < 1 || limit > 200 {
			return invalid("limit", "limit must be 1 to 200")
		}
	}
	h, total, err := tenants.HistoryPage(ctx, s.DB.Pool, t.ID, before, limit)
	if err != nil {
		return err
	}
	return OK(w, map[string]any{"items": h, "total": total})
}

// accessView is a tenant's access object (03 §4.6).
func (s *Server) accessView(r *http.Request, t tenants.Tenant) (tenants.AccessView, error) {
	ctx := r.Context()
	var addr string
	var rev int
	if t.Host != nil {
		h, err := s.DB.GetHost(ctx, *t.Host)
		if err != nil {
			return tenants.AccessView{}, err
		}
		addr = h.Address
		if a, err := s.DB.GetAgent(ctx, *t.Host); err == nil {
			rev = a.SchemaRevision
		}
	}
	return tenants.View(ctx, s.DB.Pool, s.Keys.Master, t, addr, rev)
}

type accessKeyReq struct {
	PublicKey string `json:"publicKey"`
}

// putAccessKey registers the tenant's public key (03 §4.6). The audit
// keeps only the key's type and fingerprint.
func (s *Server) putAccessKey(w http.ResponseWriter, r *http.Request) error {
	t, err := s.loadTenant(r)
	if err != nil {
		return err
	}
	AuditSummary(r, map[string]any{"publicKey": "[not recorded]"})
	var req accessKeyReq
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	k, err := tenants.ParseAccessKey(req.PublicKey)
	if err != nil {
		return err
	}
	AuditSummary(r, map[string]any{"type": k.Type, "fingerprint": k.Fingerprint()})
	if err := s.Tenants.SetAccessKey(r.Context(), t.ID, k); err != nil {
		return err
	}
	if t, err = tenants.Get(r.Context(), s.DB.Pool, t.ID); err != nil {
		return err
	}
	acc, err := s.accessView(r, t)
	if err != nil {
		return err
	}
	return OK(w, map[string]any{"access": acc})
}

// deleteAccessKey revokes the tenant's public key; 204 even if none was
// registered (03 §4.6).
func (s *Server) deleteAccessKey(w http.ResponseWriter, r *http.Request) error {
	t, err := s.loadTenant(r)
	if err != nil {
		return err
	}
	if err := s.Tenants.ClearAccessKey(r.Context(), t.ID); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// tenantLoginKey returns the login private key the platform generated for
// the tenant (03 §4.6, 08 rule 5.18). Like credentials it is a read audited
// here, with a fixed summary that never holds the key.
func (s *Server) tenantLoginKey(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	status := http.StatusOK
	var code *string
	summary := map[string]any{"credentials": "accessKey"}
	defer func() {
		b, _ := json.Marshal(summary)
		s.addAudit(pg.Audit{Method: r.Method, Path: r.URL.Path, TargetKind: resources.KindTenant, TargetName: id,
			RequestSummary: b, ResultStatus: status, ErrorCode: code, Actor: info(r).actor})
	}()
	fail := func(st int, c string, err error) error {
		status, code = st, &c
		return err
	}
	t, err := tenants.Get(r.Context(), s.DB.Pool, id)
	if errors.Is(err, pg.ErrNotFound) {
		return fail(http.StatusNotFound, resources.CodeNotFound, Errorf(http.StatusNotFound, resources.CodeNotFound, "no tenant %s", id))
	}
	if err != nil {
		return fail(http.StatusInternalServerError, resources.CodeInternal, err)
	}
	if err := RequireConfirm(r.URL.Query().Get("confirm"), t.ID); err != nil {
		return fail(http.StatusBadRequest, resources.CodeConfirmationRequired, err)
	}
	key, fp, err := tenants.LoginPrivateKey(r.Context(), s.DB.Pool, s.Keys.Master, t.ID)
	var re *resources.Error
	if errors.As(err, &re) && re.Code == resources.CodeNotFound {
		return fail(http.StatusNotFound, resources.CodeNotFound, err)
	}
	if err != nil {
		return fail(http.StatusInternalServerError, resources.CodeInternal, err)
	}
	defer clear(key)
	summary["fingerprint"] = fp
	w.Header().Set("Cache-Control", "no-store")
	return OK(w, map[string]any{"id": t.ID, "fingerprint": fp, "fileName": tenants.LoginKeyFileName(t.ID), "privateKey": string(key)})
}

// dropLoginKey deletes the stored login private key; 204 even if none is
// stored (03 §4.6).
func (s *Server) dropLoginKey(w http.ResponseWriter, r *http.Request) error {
	t, err := s.loadTenant(r)
	if err != nil {
		return err
	}
	if err := RequireConfirm(r.URL.Query().Get("confirm"), t.ID); err != nil {
		return err
	}
	if err := s.Tenants.DropLoginPrivateKey(r.Context(), t.ID); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

type generateAccessKeyReq struct {
	Confirm string `json:"confirm"`
}

// generateAccessKey generates a new login key and registers its public key
// (03 §4.6). It answers {access}, never the private key; the audit keeps
// the new key's type and fingerprint.
func (s *Server) generateAccessKey(w http.ResponseWriter, r *http.Request) error {
	t, err := s.loadTenant(r)
	if err != nil {
		return err
	}
	var req generateAccessKeyReq
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	if err := RequireConfirm(req.Confirm, t.ID); err != nil {
		return err
	}
	fp, err := s.Tenants.GenerateAccessKey(r.Context(), t.ID)
	if err != nil {
		return err
	}
	AuditSummary(r, map[string]any{"type": resources.KeyTypeEd25519, "fingerprint": fp})
	if t, err = tenants.Get(r.Context(), s.DB.Pool, t.ID); err != nil {
		return err
	}
	acc, err := s.accessView(r, t)
	if err != nil {
		return err
	}
	return OK(w, map[string]any{"access": acc})
}

// loadTenant resolves a tenant for a change and checks its host.
func (s *Server) loadTenant(r *http.Request) (tenants.Tenant, error) {
	id := r.PathValue("id")
	Target(r, resources.KindTenant, id)
	t, err := tenants.Get(r.Context(), s.DB.Pool, id)
	if errors.Is(err, pg.ErrNotFound) {
		return t, Errorf(http.StatusNotFound, resources.CodeNotFound, "no tenant %s", id)
	}
	if err != nil {
		return t, err
	}
	if t.Host != nil {
		return t, s.CheckHostWritable(r.Context(), *t.Host)
	}
	return t, nil
}

// ---------- changes ----------

type patchTenantReq struct {
	Proxy      json.RawMessage           `json:"proxy" claudam:"optional"`
	Work       *patchWork                `json:"work" claudam:"optional"`
	DiskLimits *resources.DiskLimitsSpec `json:"diskLimits" claudam:"optional"`
	Limits     *resources.LimitsSpec     `json:"limits" claudam:"optional"`
	Software   *[]string                 `json:"software" claudam:"optional"`
	Note       *string                   `json:"note" claudam:"optional"`
}

// onlyNote: the request changes the note and nothing the agent sees.
func (r *patchTenantReq) onlyNote() bool {
	return r.Note != nil && !r.hasProxy() && r.Work == nil && r.DiskLimits == nil && r.Limits == nil && r.Software == nil
}

// hasProxy: proxy was given; null counts as absent (03 §4.9).
func (r *patchTenantReq) hasProxy() bool {
	p := bytes.TrimSpace(r.Proxy)
	return len(p) > 0 && string(p) != "null"
}

// maxTenantNote is the longest note PATCH takes, in characters (03 §4.9).
const maxTenantNote = 200

func validNote(n string) bool {
	if utf8.RuneCountInString(n) > maxTenantNote || !utf8.ValidString(n) {
		return false
	}
	for _, c := range n {
		if unicode.IsControl(c) {
			return false
		}
	}
	return true
}

type patchWork struct {
	Power string `json:"power"`
}

// patchTenant checks in the order of 03 §4.9: an unknown tenant is 404,
// then the body is 400, then the tenant's and host's state. The note alone
// does not look at the host (it is not sent there).
func (s *Server) patchTenant(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id := r.PathValue("id")
	Target(r, resources.KindTenant, id)
	t, err := tenants.Get(ctx, s.DB.Pool, id)
	if errors.Is(err, pg.ErrNotFound) {
		return Errorf(http.StatusNotFound, resources.CodeNotFound, "no tenant %s", id)
	}
	if err != nil {
		return err
	}
	var req patchTenantReq
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	if req.Note != nil && !validNote(*req.Note) {
		return invalid("note", "note must be at most %d characters without control characters", maxTenantNote)
	}
	if req.onlyNote() {
		return s.patchTenantNote(w, r, t, *req.Note)
	}
	if t.Host != nil {
		if err := s.CheckHostWritable(ctx, *t.Host); err != nil {
			return err
		}
	}
	var p tenants.Patch
	if req.hasProxy() {
		var auto string
		if json.Unmarshal(req.Proxy, &auto) == nil {
			if auto != "auto" {
				return invalid("proxy", `proxy must be "auto" or {"id": n}`)
			}
			p.Proxy = &tenants.ProxyChoice{Auto: true}
		} else {
			var ref struct {
				ID int64 `json:"id"`
			}
			if err := resources.DecodeStrict(req.Proxy, &ref); err != nil || ref.ID < 1 {
				return invalid("proxy", `proxy must be "auto" or {"id": n}`)
			}
			p.Proxy = &tenants.ProxyChoice{ID: ref.ID}
		}
	}
	if req.Work != nil {
		pw := req.Work.Power
		p.WorkPower = &pw
	}
	p.DiskLimits, p.Limits = req.DiskLimits, req.Limits
	if req.Software != nil {
		list := *req.Software
		if list == nil {
			list = []string{}
		}
		p.Software = &list
	}
	// In Apply's transaction: a refused change leaves the note as it was,
	// and a note that cannot be written undoes the change.
	p.Note = req.Note
	gen, err := s.Tenants.Apply(ctx, t.ID, p)
	if err != nil {
		return err
	}
	out := map[string]any{"generation": gen}
	if req.Note != nil {
		out["note"] = *req.Note
	}
	return OK(w, out)
}

// patchTenantNote changes only the note and answers the generation the
// tenant is at (null before it is scheduled).
func (s *Server) patchTenantNote(w http.ResponseWriter, r *http.Request, t tenants.Tenant, note string) error {
	ctx := r.Context()
	id := t.ID
	if err := tenants.SetNote(ctx, s.DB.Pool, id, note); err != nil {
		return err
	}
	var gen any
	if t.Host != nil {
		if res, err := s.DB.GetResource(ctx, *t.Host, resources.KindTenant, id); err == nil {
			gen = res.Generation
		} else if !errors.Is(err, pg.ErrNotFound) {
			return err
		}
	}
	return OK(w, map[string]any{"generation": gen, "note": note})
}

type templateReq struct {
	Template string `json:"template" claudam:"optional"`
}

func (s *Server) rebuildGateway(w http.ResponseWriter, r *http.Request) error {
	t, err := s.loadTenant(r)
	if err != nil {
		return err
	}
	var req templateReq
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	gen, err := s.Tenants.RebuildGateway(r.Context(), t.ID, req.Template)
	if err != nil {
		return err
	}
	return OK(w, map[string]any{"generation": gen})
}

type resetWorkReq struct {
	Confirm  string `json:"confirm"`
	Template string `json:"template" claudam:"optional"`
}

func (s *Server) resetWork(w http.ResponseWriter, r *http.Request) error {
	t, err := s.loadTenant(r)
	if err != nil {
		return err
	}
	var req resetWorkReq
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	if err := RequireConfirm(req.Confirm, t.ID); err != nil {
		return err
	}
	gen, err := s.Tenants.ResetWork(r.Context(), t.ID, req.Template)
	if err != nil {
		return err
	}
	return OK(w, map[string]any{"generation": gen})
}

func (s *Server) deleteTenant(w http.ResponseWriter, r *http.Request) error {
	t, err := s.loadTenant(r)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	if err := RequireConfirm(q.Get("confirm"), t.ID); err != nil {
		return err
	}
	grace := s.DeleteGrace
	if g := q.Get("grace"); g != "" {
		n, err := strconv.Atoi(g)
		if err != nil || n < 0 || n > 30*86400 {
			return invalid("grace", "grace must be 0 to 2592000 seconds")
		}
		grace = time.Duration(n) * time.Second
	}
	out, err := s.Tenants.Destroy(r.Context(), t.ID, grace)
	if err != nil {
		return err
	}
	return OK(w, map[string]any{"id": out.ID, "phase": out.Phase, "deleteAfter": out.DeleteAfter})
}

func (s *Server) undelete(w http.ResponseWriter, r *http.Request) error {
	t, err := s.loadTenant(r)
	if err != nil {
		return err
	}
	if err := DecodeJSON(r, &resources.Empty{}); err != nil {
		return err
	}
	out, err := s.Tenants.Undelete(r.Context(), t.ID)
	if err != nil {
		return err
	}
	return OK(w, map[string]any{"id": out.ID, "phase": out.Phase})
}

// tenantCredentials returns the work VM's root password (03 §4.6). The
// request is audited like a change, without the answer.
func (s *Server) tenantCredentials(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	t, err := tenants.Get(r.Context(), s.DB.Pool, id)
	if err != nil {
		return err
	}
	confirm := r.URL.Query().Get("confirm")
	status := http.StatusOK
	var code *string
	// A read, so not audited by the middleware: written here, with who
	// read it (05 §2.5).
	defer func() {
		s.addAudit(pg.Audit{Method: r.Method, Path: r.URL.Path, TargetKind: resources.KindTenant, TargetName: id,
			RequestSummary: json.RawMessage(`{"credentials":"read"}`), ResultStatus: status, ErrorCode: code, Actor: info(r).actor})
	}()
	if err := RequireConfirm(confirm, t.ID); err != nil {
		status = http.StatusBadRequest
		c := resources.CodeConfirmationRequired
		code = &c
		return err
	}
	pw, err := tenants.WorkPasswordPlain(r.Context(), s.DB, s.Keys.Master, t.ID)
	if err != nil {
		status = http.StatusNotFound
		c := resources.CodeNotFound
		code = &c
		return err
	}
	w.Header().Set("Cache-Control", "no-store")
	return OK(w, map[string]any{"id": t.ID, "user": "root", "password": pw})
}

// tenantAgentAction sends verify, restart-gateway-services or retry to the
// agent (02 §6.2).
func (s *Server) tenantAgentAction(kind string) func(w http.ResponseWriter, r *http.Request) error {
	return func(w http.ResponseWriter, r *http.Request) error {
		ctx := r.Context()
		t, err := s.loadTenant(r)
		if err != nil {
			return err
		}
		if t.Host == nil || t.PurgedAt != nil {
			return Errorf(http.StatusConflict, resources.CodeConflict, "tenant %s is not on a host", t.ID)
		}
		res, err := s.DB.GetResource(ctx, *t.Host, resources.KindTenant, t.ID)
		if err != nil {
			return err
		}
		var params, pre any
		switch kind {
		case resources.ActionVerify:
			p := &resources.VerifyParams{}
			if err := DecodeJSON(r, p); err != nil {
				return err
			}
			params, pre = p, resources.GenerationPre{Generation: res.Generation}
		case resources.ActionRestartGatewayServices:
			if err := DecodeJSON(r, &resources.Empty{}); err != nil {
				return err
			}
			var spec resources.TenantSpec
			if err := json.Unmarshal(res.SpecBytes, &spec); err != nil {
				return err
			}
			params, pre = resources.Empty{}, resources.GatewayIncarnationPre{GatewayIncarnation: spec.Gateway.Incarnation}
		case resources.ActionRetry:
			p := &resources.RetryParams{}
			if len(bytes.TrimSpace(Body(r))) == 0 {
				p.Scope = resources.RetryScopeSteps
			} else if err := DecodeJSON(r, p); err != nil {
				return err
			}
			switch p.Scope {
			case resources.RetryScopeSteps, resources.RetryScopeFlapping, resources.RetryScopeDeleteQuota:
			default:
				return invalid("scope", "scope must be Steps, Flapping or DeleteQuota")
			}
			params, pre = p, resources.GenerationPre{Generation: res.Generation}
		}
		id, err := s.InsertAction(ctx, *t.Host, kind, resources.KindTenant, t.ID, pre, params)
		if err != nil {
			return err
		}
		return Accepted(w, map[string]any{"actionId": id})
	}
}

// ---------- proxies ----------

func (s *Server) importProxies(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	Target(r, "Proxy", "")
	body := Body(r)
	ct := r.Header.Get("Content-Type")
	// The body holds passwords: the audit keeps only its size.
	AuditSummary(r, map[string]any{"contentType": ct, "bodyBytes": len(body)})
	entries, skips, err := proxies.Parse(ctx, body, ct, s.Resolve)
	for i := range entries {
		defer func(e *proxies.Entry) { e.Password = "" }(&entries[i])
	}
	if err != nil {
		return invalid("body", "%v", err)
	}
	n, more, err := proxies.Import(ctx, s.DB, s.Keys.Master, entries)
	if err != nil {
		return err
	}
	skips = append(skips, more...)
	if skips == nil {
		skips = []proxies.Skip{}
	}
	return OK(w, map[string]any{"imported": n, "skipped": skips})
}

func (s *Server) listProxies(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	state := q.Get("state")
	if state != "" && !contains(proxies.States, state) {
		return invalid("state", "unknown state %q", state)
	}
	after, _ := strconv.ParseInt(q.Get("after"), 10, 64)
	limit, _ := strconv.Atoi(q.Get("limit"))
	list, err := proxies.List(r.Context(), s.DB, state, after, limit)
	if err != nil {
		return err
	}
	if list == nil {
		list = []proxies.Proxy{}
	}
	return OK(w, map[string]any{"proxies": list})
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func proxyID(r *http.Request) (int64, error) {
	Target(r, "Proxy", r.PathValue("id"))
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		return 0, pg.ErrNotFound
	}
	return id, nil
}

func (s *Server) patchProxy(w http.ResponseWriter, r *http.Request) error {
	id, err := proxyID(r)
	if err != nil {
		return err
	}
	var req proxies.Changes
	if !utf8.Valid(Body(r)) {
		return invalid("body", "expected UTF-8")
	}
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	if req.Note != nil && !validNote(*req.Note) {
		return invalid("note", "note must be at most 200 characters without control characters")
	}
	p, err := proxies.Edit(r.Context(), s.DB, s.Keys.Master, id, req, s.Resolve)
	if err != nil {
		return err
	}
	return OK(w, p)
}

func (s *Server) checkProxy(quality bool) func(http.ResponseWriter, *http.Request) error {
	return func(w http.ResponseWriter, r *http.Request) error {
		id, err := proxyID(r)
		if err != nil {
			return err
		}
		if err := DecodeJSON(r, &struct{}{}); err != nil {
			return err
		}
		result, err := proxies.Check(r.Context(), s.DB, s.Keys.Master, id, quality)
		if err != nil {
			return err
		}
		return OK(w, result)
	}
}

func (s *Server) deleteProxy(w http.ResponseWriter, r *http.Request) error {
	id, err := proxyID(r)
	if err != nil {
		return err
	}
	if err := RequireConfirm(r.URL.Query().Get("confirm"), strconv.FormatInt(id, 10)); err != nil {
		return err
	}
	if err := proxies.Delete(r.Context(), s.DB, id); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) resumeProxySwap(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	host := r.PathValue("h")
	Target(r, resources.KindHostConfig, host)
	if _, err := s.loadHost(ctx, host); err != nil {
		return err
	}
	if err := proxies.Resume(ctx, s.DB, host); err != nil {
		return err
	}
	// Re-evaluate the tenants held by the breaker now rather than in a
	// minute.
	if s.Status != nil {
		ids, err := tenantsOn(r, s, host)
		if err != nil {
			return err
		}
		for _, id := range ids {
			if err := s.Status.Evaluate(ctx, id); err != nil {
				return err
			}
		}
	}
	return OK(w, map[string]any{"host": host, "proxySwapSuspended": false})
}

func tenantsOn(r *http.Request, s *Server, host string) ([]string, error) {
	rows, err := s.DB.Pool.Query(r.Context(), `SELECT id FROM tenants WHERE host = $1 AND phase = 'Blocked' AND purged_at IS NULL ORDER BY id`, host)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

var _ = core.IDLength
