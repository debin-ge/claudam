// Package scheduler places new tenants (01 §8.2): in one transaction it
// picks the host, admits the footprint, takes the smallest free slot and a
// Free proxy, generates the id, the work VM password, the platform key and
// the access point host key, and declares the full Tenant spec with its two secrets. Provisioning
// requests carry an idempotency key; tenants that do not fit wait as
// Unschedulable and are retried every minute.
package scheduler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"claudam/internal/agent/vault"
	"claudam/internal/control/proxies"
	"claudam/internal/control/software"
	"claudam/internal/control/tenants"
	"claudam/internal/core"
	"claudam/internal/faults"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// Scheduler places tenants. One instance per control plane; requests are
// serialized.
type Scheduler struct {
	DB    *pg.DB
	Vault *vault.Vault
	Log   *slog.Logger
	Kick  func(host string)
	Now   func() time.Time

	mu sync.Mutex
}

func (s *Scheduler) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// ErrKeyReused means the idempotency key came with a different request.
var ErrKeyReused = errors.New("idempotency key reused with a different request")

// MaxCount bounds one provisioning request.
const MaxCount = 240

// Request is POST /api/v1/tenants.
type Request struct {
	Key   string
	Count int
	Host  string
	Note  string
	// Software is the install items of every tenant of the batch, in
	// install order (03 §4.6).
	Software []string
}

// Hash is the request digest stored with the idempotency key. A request
// without install items hashes as it did before the field existed, so
// keys stored by an older control plane still match.
func (r Request) Hash() string {
	m := map[string]any{"count": r.Count, "host": r.Host, "note": r.Note}
	if len(r.Software) > 0 {
		m["software"] = r.Software
	}
	b, _ := json.Marshal(m)
	d := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(d[:])
}

// Brief is one tenant of the answer.
type Brief struct {
	ID    string `json:"id"`
	Phase string `json:"phase"`
}

// Result is the answer of a provisioning request.
type Result struct {
	Tenants       []Brief `json:"tenants"`
	Unschedulable int     `json:"unschedulable"`
}

type storedResponse struct {
	Complete bool    `json:"complete"`
	Result   *Result `json:"result,omitempty"`
}

// Provision schedules req.Count tenants. The same key returns the first
// answer; a request interrupted half-way is completed by its retry (05
// §2.3).
func (s *Scheduler) Provision(ctx context.Context, req Request) (Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	hash := req.Hash()
	var hashed string
	var raw []byte
	err := s.DB.Pool.QueryRow(ctx, `SELECT request_hash, response FROM idempotency_keys WHERE key = $1`, req.Key).Scan(&hashed, &raw)
	switch {
	case err == nil:
		if hashed != hash {
			return Result{}, ErrKeyReused
		}
		var sr storedResponse
		if json.Unmarshal(raw, &sr) == nil && sr.Complete && sr.Result != nil {
			return *sr.Result, nil
		}
	case !errors.Is(err, pgx.ErrNoRows):
		return Result{}, err
	}
	// Every name must exist and the list fit 02 §4.3 with the items'
	// current content (03 §4.6); a finished request keeps its answer
	// above. Scheduling copies the content again.
	if _, err := software.Resolve(ctx, s.DB.Pool, "software", req.Software); err != nil {
		return Result{}, err
	}
	have, err := tenants.List(ctx, s.DB.Pool, tenants.Filter{IdempotencyKey: req.Key, IncludePurged: true})
	if err != nil {
		return Result{}, err
	}
	hosts := map[string]bool{}
	for i := len(have); i < req.Count; i++ {
		var placedOn, id, unsched string
		if err := s.DB.Tx(ctx, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `INSERT INTO idempotency_keys (key, request_hash, response) VALUES ($1, $2, $3) ON CONFLICT (key) DO NOTHING`,
				req.Key, hash, json.RawMessage(`{"complete":false}`)); err != nil {
				return err
			}
			t, reason, err := s.provisionOne(ctx, tx, req)
			if err != nil {
				return err
			}
			placedOn, id, unsched = t.HostName(), t.ID, ""
			if t.Phase == tenants.Unschedulable {
				unsched = reason
			}
			faults.Point("schedule:pre-commit")
			return nil
		}); err != nil {
			return Result{}, err
		}
		if placedOn != "" {
			hosts[placedOn] = true
		}
		if unsched != "" {
			s.unschedulable(ctx, id, unsched)
		}
	}
	for h := range hosts {
		if s.Kick != nil {
			s.Kick(h)
		}
	}
	all, err := tenants.List(ctx, s.DB.Pool, tenants.Filter{IdempotencyKey: req.Key, IncludePurged: true})
	if err != nil {
		return Result{}, err
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].CreatedAt.Equal(all[j].CreatedAt) {
			return all[i].ID < all[j].ID
		}
		return all[i].CreatedAt.Before(all[j].CreatedAt)
	})
	res := Result{Tenants: []Brief{}}
	for _, t := range all {
		res.Tenants = append(res.Tenants, Brief{ID: t.ID, Phase: t.Phase})
		if t.Phase == tenants.Unschedulable {
			res.Unschedulable++
		}
	}
	b, _ := json.Marshal(storedResponse{Complete: true, Result: &res})
	if _, err := s.DB.Pool.Exec(ctx, `UPDATE idempotency_keys SET response = $2 WHERE key = $1`, req.Key, b); err != nil {
		return Result{}, err
	}
	return res, nil
}

// Approval is the operator's yes to an environment request (12 §6).
type Approval struct {
	Request string
	// Software replaces the items the user chose; nil keeps them.
	Software *[]string
	// By is audit_log.actor of the operator.
	By string
}

// Approve opens a tenant for a pending request: the tenant, its owner, the
// request's end and the mail to the user come together or not at all. A
// request approved before gets the same tenant again.
func (s *Scheduler) Approve(ctx context.Context, a Approval) (Brief, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out Brief
	var host, unsched string
	err := s.DB.Tx(ctx, func(tx pgx.Tx) error {
		r, u, err := pg.LockRequest(ctx, tx, a.Request)
		if err != nil {
			return err
		}
		if r.State == pg.RequestApproved && r.TenantID != nil {
			t, err := tenants.Get(ctx, tx, *r.TenantID)
			out = Brief{ID: t.ID, Phase: t.Phase}
			return err
		}
		if r.State != pg.RequestPending {
			return pg.ErrAlreadyDecided
		}
		if u.DisabledAt != nil {
			return tenants.UserDisabled(u.ID)
		}
		have, err := pg.CountTenants(ctx, tx, u.ID)
		if err != nil {
			return err
		}
		if have+1 > u.TenantLimit {
			return pg.ErrTenantLimit
		}
		names := r.Software
		if a.Software != nil {
			names = *a.Software
		}
		if _, err := software.Resolve(ctx, tx, "software", names); err != nil {
			return err
		}
		t, reason, err := s.provisionOne(ctx, tx, Request{Software: names})
		if err != nil {
			return err
		}
		if err := tenants.Assign(ctx, tx, &t, &u.ID); err != nil {
			return err
		}
		at := s.now().UTC()
		if err := pg.DecideRequest(ctx, tx, r.ID, pg.RequestApproved, "", &t.ID, a.By, at); err != nil {
			return err
		}
		if err := pg.QueueNotice(ctx, tx, u.ID, pg.NoticeApproved, pg.NoticeData{Environment: t.ID}, at); err != nil {
			return err
		}
		out, host = Brief{ID: t.ID, Phase: t.Phase}, t.HostName()
		if t.Phase == tenants.Unschedulable {
			unsched = reason
		}
		faults.Point("schedule:pre-commit")
		return nil
	})
	if err != nil {
		return Brief{}, err
	}
	if unsched != "" {
		s.unschedulable(ctx, out.ID, unsched)
	}
	if host != "" && s.Kick != nil {
		s.Kick(host)
	}
	return out, nil
}

// unschedulable records that a new tenant has to wait.
func (s *Scheduler) unschedulable(ctx context.Context, id, reason string) {
	_ = s.DB.AddEvent(ctx, nil, resources.LevelWarning, resources.EvCPTenantUnschedulable, resources.KindTenant, id,
		"tenant cannot be scheduled yet: "+reason, nil)
}

// provisionOne registers a new id and tries to place it.
func (s *Scheduler) provisionOne(ctx context.Context, tx pgx.Tx, req Request) (tenants.Tenant, string, error) {
	id, err := core.NewIDUnique(func(key string) (bool, error) {
		var one int
		err := tx.QueryRow(ctx, `SELECT 1 FROM id_registry WHERE id_lower = $1`, key).Scan(&one)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return err == nil, err
	})
	if err != nil {
		return tenants.Tenant{}, "", err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO id_registry (id_lower, id) VALUES ($1, $2)`, core.IDKey(id), id); err != nil {
		return tenants.Tenant{}, "", err
	}
	var key *string
	if req.Key != "" {
		key = &req.Key
	}
	names := req.Software
	if names == nil {
		names = []string{}
	}
	sw, err := json.Marshal(names)
	if err != nil {
		return tenants.Tenant{}, "", err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, phase, idempotency_key, note, software) VALUES ($1, 'Requested', $2, $3, $4::jsonb)`,
		id, key, req.Note, string(sw)); err != nil {
		return tenants.Tenant{}, "", err
	}
	t, err := tenants.Lock(ctx, tx, id)
	if err != nil {
		return t, "", err
	}
	reason, err := s.place(ctx, tx, &t, req.Host)
	if err != nil {
		return t, "", err
	}
	if reason != "" {
		err = tenants.SetPhase(ctx, tx, &t, tenants.Unschedulable, reason, 0)
	}
	return t, reason, err
}

// Reschedule retries the Unschedulable tenants, oldest first (01 §5.6).
func (s *Scheduler) Reschedule(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.DB.Pool.Query(ctx, `SELECT id FROM tenants WHERE phase = 'Unschedulable' AND purged_at IS NULL ORDER BY created_at, id`)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, id := range ids {
		var host string
		err := s.DB.Tx(ctx, func(tx pgx.Tx) error {
			t, err := tenants.Lock(ctx, tx, id)
			if err != nil || t.Phase != tenants.Unschedulable {
				return err
			}
			reason, err := s.place(ctx, tx, &t, "")
			if err != nil {
				return err
			}
			if reason != "" {
				return tenants.SetPhase(ctx, tx, &t, tenants.Unschedulable, reason, 0)
			}
			host = t.HostName()
			faults.Point("schedule:pre-commit")
			return nil
		})
		if err != nil {
			return err
		}
		if host != "" && s.Kick != nil {
			s.Kick(host)
		}
	}
	return nil
}

// place picks a host for t and declares it. It returns a reason when no
// host fits; nothing is changed then. A tenant with install items copies
// their current content and needs a host whose agent is at revision 3
// with its upgrade confirmed (03 §3.2). Items deleted while it waited are
// skipped: once it is placed they leave its list and an event names them
// (the owner's rule of 2026-12-17); a list over the limits of 02 §4.3, or
// without an item another one requires in front of it, is SoftwareInvalid.
// Of several reasons the first of NoFreeProxy, InsufficientCapacity,
// AgentTooOld, NoSchedulableHost wins.
func (s *Scheduler) place(ctx context.Context, tx pgx.Tx, t *tenants.Tenant, only string) (string, error) {
	names, deleted, err := software.Existing(ctx, tx, t.Software)
	if err != nil {
		return "", err
	}
	items, err := software.Resolve(ctx, tx, "software", names)
	if _, invalid := resources.AsError(err); invalid {
		return tenants.ReasonSoftwareInvalid, nil
	}
	if err != nil {
		return "", err
	}
	hosts, err := s.DB.ListHosts(ctx)
	if err != nil {
		return "", err
	}
	reason := tenants.ReasonNoSchedulableHost
	for _, h := range hosts {
		if only != "" && h.Name != only {
			continue
		}
		hs, err := s.Evaluate(ctx, tx, h.Name)
		if err != nil {
			return "", err
		}
		if !hs.Schedulable {
			continue
		}
		if len(items) > 0 && !hs.SoftwareReady() {
			if reason == tenants.ReasonNoSchedulableHost {
				reason = tenants.ReasonAgentTooOld
			}
			continue
		}
		if hs.Storage == "" || !hs.Fits {
			reason = tenants.ReasonInsufficientCapacity
			continue
		}
		sp, err := tx.Begin(ctx) // savepoint: a missing proxy undoes the slot
		if err != nil {
			return "", err
		}
		r, err := s.declare(ctx, sp, t, h, hs, items)
		if err != nil || r != "" {
			_ = sp.Rollback(ctx)
			if err != nil {
				return "", err
			}
			if r == tenants.ReasonNoFreeProxy {
				return r, nil // the pool is global: no other host helps
			}
			reason = r
			continue
		}
		if err := sp.Commit(ctx); err != nil {
			return "", err
		}
		if len(deleted) > 0 {
			if err := tenants.SetSoftware(ctx, tx, t, names); err != nil {
				return "", err
			}
			host := h.Name
			if err := pg.AddEventTx(ctx, tx, &host, resources.LevelWarning, resources.EvCPTenantSoftwareSkipped, resources.KindTenant, t.ID,
				"scheduled without the deleted install items "+strings.Join(deleted, ", "), map[string]any{"skipped": deleted}); err != nil {
				return "", err
			}
		}
		return "", nil
	}
	return reason, nil
}

// declare writes everything of a placed tenant (05 §2.6 "开通一组").
func (s *Scheduler) declare(ctx context.Context, tx pgx.Tx, t *tenants.Tenant, h pg.Host, hs HostState, items []resources.SoftwareItem) (string, error) {
	var slot int
	err := tx.QueryRow(ctx, `SELECT slot FROM slots WHERE host = $1 AND tenant_id IS NULL ORDER BY slot LIMIT 1 FOR UPDATE SKIP LOCKED`, h.Name).Scan(&slot)
	if errors.Is(err, pgx.ErrNoRows) {
		return tenants.ReasonInsufficientCapacity, nil
	}
	if err != nil {
		return "", err
	}
	p, err := proxies.Take(ctx, tx, t.ID)
	if errors.Is(err, proxies.ErrNoFreeProxy) {
		return tenants.ReasonNoFreeProxy, nil
	}
	if err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `UPDATE slots SET tenant_id = $3, released_at = NULL WHERE host = $1 AND slot = $2`, h.Name, slot, t.ID); err != nil {
		return "", err
	}
	if _, err := tx.Exec(ctx, `UPDATE tenants SET host = $2, slot = $3, proxy_id = $4, updated_at = now() WHERE id = $1`, t.ID, h.Name, slot, p.ID); err != nil {
		return "", err
	}
	hn, sl, pid := h.Name, slot, p.ID
	t.Host, t.Slot, t.ProxyID = &hn, &sl, &pid
	pw, err := tenants.NewWorkPassword()
	if err != nil {
		return "", err
	}
	key, err := tenants.NewPlatformKey(t.ID)
	if err != nil {
		return "", err
	}
	defer clear(key.PrivatePEM)
	if err := tenants.StoreWorkPassword(ctx, tx, s.Vault, t.ID, pw.Plain); err != nil {
		return "", err
	}
	if err := tenants.StorePlatformKey(ctx, tx, s.Vault, t.ID, key.PrivatePEM); err != nil {
		return "", err
	}
	// The access point host key goes with the tenant (08 rule 5.14); a key
	// registered before scheduling may already have produced one.
	if _, err := tenants.EnsureAccessHostKey(ctx, tx, s.Vault, t.ID); err != nil {
		return "", err
	}
	// The login key the platform generates for the tenant (08 rule 5.18),
	// unless a key was registered before scheduling.
	if _, err := tenants.EnsureLoginKey(ctx, tx, s.Vault, t.ID, s.now().UTC()); err != nil {
		return "", err
	}
	pver, err := tenants.StoreProxySecret(ctx, tx, s.Vault, h.Name, t.ID, p)
	if err != nil {
		return "", err
	}
	wver, err := tenants.StorePasswordSecret(ctx, tx, s.Vault, h.Name, t.ID, pw.Hash)
	if err != nil {
		return "", err
	}
	spec := tenants.BuildSpec(tenants.SpecParams{ID: t.ID, Storage: hs.Storage, HostNumber: h.HostNumber, Slot: slot,
		GatewayTemplate: hs.GatewayTemplate, WorkTemplate: hs.WorkTemplate, Proxy: p,
		ProxySecretVersion: pver, PasswordSecretVersion: wver, PlatformPublicKey: key.PublicLine, Software: items})
	gen, err := tenants.PutSpec(ctx, tx, h.Name, t.ID, spec)
	if err != nil {
		return "", fmt.Errorf("declaring tenant %s: %w", t.ID, err)
	}
	return "", tenants.SetPhase(ctx, tx, t, tenants.Scheduled, "", gen)
}

// ---------- host evaluation ----------

// Usage is one capacity dimension as the scheduler sees it.
type Usage struct {
	Limit   int64 `json:"limit"`
	Used    int64 `json:"used"`    // the VMs that exist (reported by the agent)
	Pending int64 `json:"pending"` // declared VMs not created yet
}

func (u Usage) free() int64 { return u.Limit - u.Used - u.Pending }

// HostState is a host's schedulability and capacity (03 §4.3).
type HostState struct {
	Schedulable     bool             `json:"schedulable"`
	Reasons         []string         `json:"unschedulableReasons"`
	CPU             *Usage           `json:"cpu"`
	Memory          *Usage           `json:"memory"`
	Storages        map[string]Usage `json:"storage"`
	SlotsFree       int              `json:"slotsFree"`
	TenantsFit      int              `json:"tenantsFit"`
	Storage         string           `json:"-"` // where the next tenant goes
	Fits            bool             `json:"-"`
	GatewayTemplate string           `json:"-"`
	WorkTemplate    string           `json:"-"`
	// AgentRevision is the agent's schema revision; UpgradeConfirmed says
	// the running agent is the last confirmed version (03 §3.2).
	AgentRevision    int  `json:"-"`
	UpgradeConfirmed bool `json:"-"`
}

// SoftwareReady reports whether a tenant with install items may go to
// the host: its agent knows them and cannot be rolled back to a version
// that does not (03 §3.2, 04 §13 item 30).
func (hs HostState) SoftwareReady() bool {
	return hs.AgentRevision >= resources.RevisionWorkSoftware && hs.UpgradeConfirmed
}

// Footprint of a default tenant.
func request(overheadMiB int64) (cores, memMiB, diskGiB int64) {
	g, w := tenants.GatewaySizes, tenants.WorkSizes
	return int64(g.Cores + w.Cores), g.MemoryMiB + w.MemoryMiB + 2*overheadMiB, g.DiskGiB + w.DiskGiB
}

// Evaluate checks a host against 01 §5.1 and computes its capacity from
// the agent's report plus the declared tenants whose VMs do not exist yet.
func (s *Scheduler) Evaluate(ctx context.Context, q tenants.Querier, host string) (HostState, error) {
	hs := HostState{Reasons: []string{}, Storages: map[string]Usage{}}
	var phase string
	var cordoned bool
	var lastContact *time.Time
	var schemaRev int
	var blocked *string
	var gwT, workT *string
	err := q.QueryRow(ctx, `SELECT h.phase, h.cordoned, a.last_contact_at, COALESCE(a.schema_revision, 0), a.write_blocked_reason,
		h.default_gateway_template, h.default_work_template
		FROM hosts h LEFT JOIN agents a ON a.host = h.name WHERE h.name = $1`, host).
		Scan(&phase, &cordoned, &lastContact, &schemaRev, &blocked, &gwT, &workT)
	if errors.Is(err, pgx.ErrNoRows) {
		return hs, pg.ErrNotFound
	}
	if err != nil {
		return hs, err
	}
	reasons := []string{}
	if phase != "Ready" {
		reasons = append(reasons, "phase is "+phase+", not Ready")
	}
	// The same connection state the API shows (01 §5.1).
	if resources.ConnectionState(lastContact, s.now()) == resources.ConnOffline {
		reasons = append(reasons, "agent is offline")
	}
	if cordoned {
		reasons = append(reasons, "cordoned")
	}
	// Tenants need only what revision 1 knows; an agent too old for the
	// access point keeps scheduling (03 §3.2a).
	if schemaRev < resources.RevisionBase {
		reasons = append(reasons, fmt.Sprintf("agent schema revision %d is older than %d", schemaRev, resources.RevisionBase))
	}
	if blocked != nil {
		reasons = append(reasons, "writes are blocked: "+*blocked)
	}
	if gwT == nil || workT == nil || *gwT == "" || *workT == "" {
		reasons = append(reasons, "no default templates")
	} else {
		hs.GatewayTemplate, hs.WorkTemplate = *gwT, *workT
	}

	// HostConfig: spec for the VM overhead, status for the firewall and
	// the capacity report.
	var specB, statusB []byte
	var gen, obs int64
	err = q.QueryRow(ctx, `SELECT r.spec_bytes, r.generation, COALESCE(rs.status, 'null'::jsonb), COALESCE(rs.observed_generation, 0)
		FROM resources r LEFT JOIN resource_status rs ON rs.host = r.host AND rs.kind = r.kind AND rs.name = r.name
		WHERE r.host = $1 AND r.kind = 'HostConfig' AND r.name = $1`, host).Scan(&specB, &gen, &statusB, &obs)
	if errors.Is(err, pgx.ErrNoRows) {
		hs.Reasons = append(reasons, "no HostConfig declared")
		return hs, nil
	}
	if err != nil {
		return hs, err
	}
	var hcSpec resources.HostConfigSpec
	if err := json.Unmarshal(specB, &hcSpec); err != nil {
		return hs, err
	}
	var hcStatus resources.HostConfigStatus
	_ = json.Unmarshal(statusB, &hcStatus)
	hs.AgentRevision = schemaRev
	hs.UpgradeConfirmed = hcStatus.Agent.UpgradeConfirmed()
	if hcStatus.Firewall.State != resources.FirewallConfirmed {
		reasons = append(reasons, "firewall is not Confirmed")
	}
	var rep resources.CapacityReport
	if len(hcStatus.Capacity) == 0 || json.Unmarshal(hcStatus.Capacity, &rep) != nil || rep.CPU.LimitCores == 0 {
		reasons = append(reasons, "capacity not reported yet")
	} else {
		pc, pm, pd, err := s.pending(ctx, q, host, hcSpec.Capacity.VMOverheadMiB)
		if err != nil {
			return hs, err
		}
		hs.CPU = &Usage{Limit: rep.CPU.LimitCores, Used: rep.CPU.UsedCores, Pending: pc}
		hs.Memory = &Usage{Limit: rep.Memory.LimitMiB, Used: rep.Memory.UsedMiB, Pending: pm}
		for n, st := range rep.Storage {
			hs.Storages[n] = Usage{Limit: st.LimitGiB, Used: st.UsedGiB, Pending: pd[n]}
		}
	}
	if err := q.QueryRow(ctx, `SELECT count(*) FROM slots WHERE host = $1 AND tenant_id IS NULL`, host).Scan(&hs.SlotsFree); err != nil {
		return hs, err
	}
	if hs.CPU != nil {
		rc, rm, rd := request(hcSpec.Capacity.VMOverheadMiB)
		names := make([]string, 0, len(hs.Storages))
		for n := range hs.Storages {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			if hs.Storage == "" || hs.Storages[n].free() > hs.Storages[hs.Storage].free() {
				hs.Storage = n
			}
		}
		fit := min(hs.CPU.free()/rc, hs.Memory.free()/rm)
		var disk int64
		for _, n := range names {
			disk += max(hs.Storages[n].free(), 0) / rd
		}
		fit = min(fit, disk, int64(hs.SlotsFree))
		hs.TenantsFit = int(max(fit, 0))
		hs.Fits = hs.Storage != "" && hs.CPU.free() >= rc && hs.Memory.free() >= rm && hs.Storages[hs.Storage].free() >= rd && hs.SlotsFree > 0
	}
	hs.Reasons = reasons
	hs.Schedulable = len(reasons) == 0
	return hs, nil
}

// pending sums the declared VMs of host's tenants whose creation step is
// not done yet: the agent's report does not count them.
func (s *Scheduler) pending(ctx context.Context, q tenants.Querier, host string, overhead int64) (int64, int64, map[string]int64, error) {
	disk := map[string]int64{}
	rows, err := q.Query(ctx, `SELECT r.spec_bytes, COALESCE(rs.status, 'null'::jsonb)
		FROM tenants t JOIN resources r ON r.host = t.host AND r.kind = 'Tenant' AND r.name = t.id
		LEFT JOIN resource_status rs ON rs.host = r.host AND rs.kind = r.kind AND rs.name = r.name
		WHERE t.host = $1 AND t.purged_at IS NULL AND r.deleted_at IS NULL`, host)
	if err != nil {
		return 0, 0, nil, err
	}
	defer rows.Close()
	var cores, mem int64
	for rows.Next() {
		var specB, statusB []byte
		if err := rows.Scan(&specB, &statusB); err != nil {
			return 0, 0, nil, err
		}
		var spec resources.TenantSpec
		if err := json.Unmarshal(specB, &spec); err != nil {
			return 0, 0, nil, err
		}
		if spec.State != resources.StatePresent {
			continue
		}
		var st resources.TenantStatus
		_ = json.Unmarshal(statusB, &st)
		done := map[string]bool{}
		for _, c := range st.Conditions {
			done[c.Type] = c.IsTrue()
		}
		for _, vm := range []struct {
			step  string
			sizes resources.Sizes
		}{{resources.CondGatewayCreated, spec.Gateway.Sizes}, {resources.CondWorkCreated, spec.Work.Sizes}} {
			if done[vm.step] {
				continue
			}
			cores += int64(vm.sizes.Cores)
			mem += vm.sizes.MemoryMiB + overhead
			disk[spec.Storage] += vm.sizes.DiskGiB
		}
	}
	return cores, mem, disk, rows.Err()
}

// CleanupKeys forgets idempotency keys older than 24 hours (03 §4.1).
func (s *Scheduler) CleanupKeys(ctx context.Context) error {
	cut := s.now().Add(-24 * time.Hour)
	return s.DB.Tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE tenants SET idempotency_key = NULL WHERE idempotency_key IN
			(SELECT key FROM idempotency_keys WHERE created_at < $1)`, cut); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM idempotency_keys WHERE created_at < $1`, cut)
		return err
	})
}
