package status

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"claudam/internal/agent/vault"
	"claudam/internal/control/proxies"
	"claudam/internal/control/tenants"
	"claudam/internal/guest/gwapi"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// Deriver applies the decisions to the database. Its hooks plug into the
// sync (sync.Hooks).
type Deriver struct {
	DB    *pg.DB
	Vault *vault.Vault
	Log   *slog.Logger
	Kick  func(host string)
	// MaxSwaps and Breaker are CLAUDAM_PROXY_MAX_SWAPS and CLAUDAM_PROXY_BREAKER.
	MaxSwaps, Breaker int
	Now               func() time.Time
	// AccessPointChanged runs after a committed status batch that carried
	// a host's AccessPoint status (the external check, 03 §3.2a).
	AccessPointChanged func(host string)
	// Routes is told when a tenant is delivered, which may have come with a
	// port open (08 rule 5.25), and when it is purged (03 §4.11).
	Routes *tenants.Routes

	mu      sync.Mutex
	pending map[string]*txState // per host, between OnStatus and AfterStatus
}

func (d *Deriver) log() *slog.Logger {
	if d.Log != nil {
		return d.Log
	}
	return slog.Default()
}

func (d *Deriver) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

// pendingEvent is written after the transaction commits.
type pendingEvent struct {
	host, code, kind, name, msg string
	details                     any
}

type txState struct {
	events []pendingEvent
	kicks  map[string]bool
	// accounts are hosts whose access point accounts may have changed:
	// a tenant became Ready for the first time or a work VM host key was
	// stored (03 §3.2a).
	accounts map[string]bool
	// accessPoints are hosts with a new AccessPoint status.
	accessPoints map[string]bool
	// delivered are tenants that became Ready for the first time.
	delivered []string
}

func newTxState() *txState {
	return &txState{kicks: map[string]bool{}, accounts: map[string]bool{}, accessPoints: map[string]bool{}}
}

// recomputeAccounts recomputes the account lists s collected, in tx.
func (d *Deriver) recomputeAccounts(ctx context.Context, tx pgx.Tx, s *txState) error {
	for h := range s.accounts {
		changed, err := tenants.RecomputeAccounts(ctx, tx, d.Vault, h)
		if err != nil {
			return err
		}
		if changed {
			s.kicks[h] = true
		}
	}
	return nil
}

func (s *txState) event(host, code, kind, name, msg string, details any) {
	s.events = append(s.events, pendingEvent{host, code, kind, name, msg, details})
}

func (d *Deriver) flush(ctx context.Context, s *txState) {
	for _, e := range s.events {
		var h *string
		if e.host != "" {
			host := e.host
			h = &host
		}
		if err := d.DB.AddEvent(ctx, h, resources.EventLevels[e.code], e.code, e.kind, e.name, e.msg, e.details); err != nil {
			d.log().Error("event not stored", "code", e.code, "err", err)
		}
	}
	for h := range s.kicks {
		if d.Kick != nil {
			d.Kick(h)
		}
	}
	for _, id := range s.delivered {
		d.Routes.Refresh(ctx, id)
	}
	for h := range s.accessPoints {
		if d.AccessPointChanged != nil {
			d.AccessPointChanged(h)
		}
	}
}

// ---------- sync hooks ----------

// OnStatus runs inside the status batch transaction (05 §2.6).
func (d *Deriver) OnStatus(ctx context.Context, tx pgx.Tx, host string, items []pg.StatusItem) error {
	s := newTxState()
	for _, it := range items {
		switch it.Kind {
		case resources.KindHostConfig:
			if err := hostPhase(ctx, tx, host, it); err != nil {
				return err
			}
		case resources.KindTenant:
			if err := d.evaluate(ctx, tx, s, it.Name); err != nil {
				return err
			}
			if err := storeWorkHostKey(ctx, tx, s, host, it); err != nil {
				return err
			}
			if err := finishHandover(ctx, tx, it.Name); err != nil {
				return err
			}
		case resources.KindAccessPoint:
			s.accessPoints[host] = true
		}
	}
	if err := d.recomputeAccounts(ctx, tx, s); err != nil {
		return err
	}
	d.mu.Lock()
	if d.pending == nil {
		d.pending = map[string]*txState{}
	}
	d.pending[host] = s
	d.mu.Unlock()
	return nil
}

// AfterStatus writes the events and kicks of a status batch once its
// transaction committed (dropped when it did not).
func (d *Deriver) AfterStatus(ctx context.Context, host string, committed bool) {
	d.mu.Lock()
	s := d.pending[host]
	delete(d.pending, host)
	d.mu.Unlock()
	if s != nil && committed {
		d.flush(ctx, s)
	}
}

// OnDelivered moves a tenant whose new generation the agent accepted.
func (d *Deriver) OnDelivered(ctx context.Context, host, kind, name string, gen int64) {
	if kind != resources.KindTenant {
		return
	}
	if err := d.Evaluate(ctx, name); err != nil {
		d.log().Error("tenant evaluation after delivery failed", "tenant", name, "err", err)
	}
}

// OnRejected marks a tenant whose spec the agent refused as Failed with
// the agent's code (03 §3.2).
func (d *Deriver) OnRejected(ctx context.Context, host, kind, name string, gen int64, code string) {
	if kind != resources.KindTenant {
		return
	}
	err := d.DB.Tx(ctx, func(tx pgx.Tx) error {
		t, err := tenants.Lock(ctx, tx, name)
		if err != nil {
			return err
		}
		r, _, err := tenants.LoadSpec(ctx, tx, host, name)
		if err != nil || r.Generation != gen {
			return err
		}
		switch t.Phase {
		case tenants.Scheduled, tenants.ProxySwapping, tenants.Updating, tenants.Declared, tenants.Converging:
			return tenants.SetPhase(ctx, tx, &t, tenants.Failed, tenants.ReasonRejectedPrefix+code, gen)
		}
		return nil
	})
	if err != nil && !errors.Is(err, pg.ErrNotFound) {
		d.log().Error("recording a rejected tenant failed", "tenant", name, "err", err)
	}
}

// OnPurged finishes a tenant the agent removed.
func (d *Deriver) OnPurged(ctx context.Context, host, kind, name string) error {
	if kind != resources.KindTenant {
		return nil
	}
	if err := d.DB.Tx(ctx, func(tx pgx.Tx) error { return tenants.Purge(ctx, tx, host, name) }); err != nil {
		return err
	}
	d.Routes.Refresh(ctx, name)
	return nil
}

// Evaluate re-derives one tenant in its own transaction.
func (d *Deriver) Evaluate(ctx context.Context, id string) error {
	s := newTxState()
	err := d.DB.Tx(ctx, func(tx pgx.Tx) error {
		if err := d.evaluate(ctx, tx, s, id); err != nil {
			return err
		}
		if err := finishHandover(ctx, tx, id); err != nil {
			return err
		}
		return d.recomputeAccounts(ctx, tx, s)
	})
	if err == nil {
		d.flush(ctx, s)
	}
	return err
}

// ReevaluateAll re-derives every live tenant (01 §5.6: once a minute).
func (d *Deriver) ReevaluateAll(ctx context.Context) error {
	rows, err := d.DB.Pool.Query(ctx, `SELECT id FROM tenants WHERE purged_at IS NULL AND host IS NOT NULL
		AND phase NOT IN ('Unschedulable', 'Requested', 'PendingDeletion', 'Purged') ORDER BY id`)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := d.Evaluate(ctx, id); err != nil && !errors.Is(err, pg.ErrNotFound) {
			return err
		}
	}
	return nil
}

// ---------- tenants ----------

// input gathers the decision input of a locked tenant.
func (d *Deriver) input(ctx context.Context, tx pgx.Tx, t tenants.Tenant) (Input, resources.TenantSpec, error) {
	host := t.HostName()
	in := Input{Phase: t.Phase, Reason: t.PhaseReason, EverReady: t.EverReady}
	r, spec, err := tenants.LoadSpec(ctx, tx, host, t.ID)
	if err != nil {
		return in, spec, err
	}
	in.Generation, in.Delivered, in.Absent = r.Generation, r.DeliveredGeneration, spec.State == resources.StateAbsent
	if t.ProxyID != nil {
		p, err := proxies.Get(ctx, tx, *t.ProxyID)
		if err != nil {
			return in, spec, err
		}
		if p.BelongsTo(t.ID) {
			in.CurrentProxy = p.Endpoint()
		}
	}
	var obs int64
	var phase string
	var body []byte
	err = tx.QueryRow(ctx, `SELECT observed_generation, phase, status FROM resource_status WHERE host = $1 AND kind = 'Tenant' AND name = $2`,
		host, t.ID).Scan(&obs, &phase, &body)
	if errors.Is(err, pgx.ErrNoRows) {
		return in, spec, nil
	}
	if err != nil {
		return in, spec, err
	}
	var st resources.TenantStatus
	if err := json.Unmarshal(body, &st); err != nil {
		return in, spec, err
	}
	in.HasStatus, in.Observed, in.AgentPhase, in.AgentEverReady = true, obs, phase, st.EverReady
	if m := spec.Work.Meridian; m != nil && st.Work != nil && st.Work.Incarnation == spec.Work.Incarnation && st.ObservedGeneration == in.Generation {
		if it, ok := resources.MeridianItem(spec.Work.Software, m.Port); ok {
			for _, p := range st.Work.Software {
				if p.Name == it.Name && p.Revision == it.Revision && p.State == resources.SoftwareDone {
					for _, c := range st.Conditions {
						if c.Type == resources.CondWorkSoftwareInstalled && c.Status == resources.CondTrue && c.ObservedGeneration == in.Generation {
							in.MeridianVerified = true
						}
					}
				}
			}
		}
	}
	if st.Blocked != nil {
		in.BlockedReason = st.Blocked.Reason
	}
	if st.Failed != nil {
		in.FailReason = st.Failed.Reason // a delete out of retries (02 §4.2)
	}
	for i := range st.Conditions {
		c := st.Conditions[i]
		if c.Type == resources.CondProxyVerified {
			in.ProxyVerified = &c
		}
		if in.FailReason == "" && c.Class == resources.ClassStep && c.Status == resources.CondFalse {
			in.FailReason = c.Reason
		}
		if in.DegradedReason == "" && c.Class == resources.ClassHealth && c.Status == resources.CondFalse {
			in.DegradedReason = c.Type + "/" + c.Reason
		}
	}
	return in, spec, nil
}

func (d *Deriver) evaluate(ctx context.Context, tx pgx.Tx, s *txState, id string) error {
	t, err := tenants.Lock(ctx, tx, id)
	if errors.Is(err, pg.ErrNotFound) {
		return nil
	}
	if err != nil || t.PurgedAt != nil || t.Host == nil {
		return err
	}
	for range 6 {
		in, spec, err := d.input(ctx, tx, t)
		if errors.Is(err, pg.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if egress, ok := in.Passed(); ok && t.ProxyID != nil {
			if err := d.pass(ctx, tx, s, &t, in, &spec, egress); err != nil {
				return err
			}
			if t.Phase == tenants.ProxySwapping {
				return nil
			}
		}
		dec := Decide(in)
		if dec.To == tenants.Ready && !t.EverReady {
			if blocked, err := pg.DeliveryBlocked(ctx, tx, id); err != nil || blocked {
				return err
			}
		}
		// A takeover can restore the phase before the matching installation
		// evidence. Confirm the incarnation even if the phase is unchanged.
		if dec.To == tenants.Ready && (t.MeridianReadyInc != nil || spec.Work.Meridian != nil) &&
			(t.MeridianReadyInc == nil || *t.MeridianReadyInc != spec.Work.Incarnation) {
			if spec.Work.Meridian != nil && !in.MeridianVerified {
				return nil
			}
			t.MeridianReadyInc = &spec.Work.Incarnation
			if _, err := tx.Exec(ctx, `DELETE FROM meridian_ports WHERE tenant_id=$1 AND incarnation < $2`, id, spec.Work.Incarnation); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE tenants SET meridian_ready_inc=$2 WHERE id=$1`, id, spec.Work.Incarnation); err != nil {
				return err
			}
			if t.EverReady {
				s.delivered = append(s.delivered, t.ID)
			}
		}
		switch {
		case dec.ProxyFailure:
			return d.proxyFailure(ctx, tx, s, &t, in, &spec, dec)
		case dec.To == "" || (dec.To == t.Phase && dec.Reason == t.PhaseReason):
			return nil
		}
		from := t.Phase
		if err := tenants.SetPhase(ctx, tx, &t, dec.To, dec.Reason, in.Generation); err != nil {
			return err
		}
		if dec.To == tenants.Ready && !t.EverReady {
			deliveredAt := d.now().UTC()
			if _, err := tx.Exec(ctx, `UPDATE tenants SET ever_ready = true, delivered_at = COALESCE(delivered_at, $2) WHERE id = $1`, t.ID, deliveredAt); err != nil {
				return err
			}
			t.EverReady = true
			if err := pg.Grant(ctx, tx, id, deliveredAt, false); err != nil {
				return err
			}
			s.accounts[t.HostName()] = true
			s.delivered = append(s.delivered, t.ID)
			if t.Ownership == tenants.Assigned && t.OwnerID != nil {
				// Delivered (12 §6): the mail is queued in the same step, so
				// it is neither lost nor sent twice.
				if err := pg.QueueNotice(ctx, tx, *t.OwnerID, pg.NoticeDelivered, pg.NoticeData{Environment: t.ID}, d.now().UTC()); err != nil {
					return err
				}
			}
		}
		if from == t.Phase {
			return nil // a new reason only
		}
	}
	return nil
}

// finishHandover gives a tenant to its next owner once nothing of the old
// one is left (05 §2.8).
func finishHandover(ctx context.Context, tx pgx.Tx, id string) error {
	t, err := tenants.Lock(ctx, tx, id)
	if errors.Is(err, pg.ErrNotFound) {
		return nil
	}
	if err != nil || t.Ownership != tenants.Transferring {
		return err
	}
	_, err = tenants.FinishHandover(ctx, tx, &t)
	return err
}

// storeWorkHostKey stores the work VM host key from a tenant's mirrored
// status (03 §3.2a) and marks the host's accounts for recomputing when it
// stored one.
func storeWorkHostKey(ctx context.Context, tx pgx.Tx, s *txState, host string, it pg.StatusItem) error {
	t, err := tenants.Get(ctx, tx, it.Name)
	if errors.Is(err, pg.ErrNotFound) {
		return nil
	}
	if err != nil || t.PurgedAt != nil || t.HostName() != host {
		return err
	}
	_, spec, err := tenants.LoadSpec(ctx, tx, host, it.Name)
	if errors.Is(err, pg.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	var st resources.TenantStatus
	if err := json.Unmarshal(it.Status, &st); err != nil {
		return nil // not a status this control plane can read: nothing to store
	}
	stored, err := tenants.StoreWorkHostKey(ctx, tx, it.Name, it.Phase, spec, st)
	if stored {
		s.accounts[host] = true
	}
	return err
}

// pass records the first pass of the current assignment: the egress IP,
// the breaker reset, and the global egress duplicate check (01 §8.3).
func (d *Deriver) pass(ctx context.Context, tx pgx.Tx, s *txState, t *tenants.Tenant, in Input, spec *resources.TenantSpec, egress string) error {
	host := t.HostName()
	first, dup, err := proxies.RecordPass(ctx, tx, *t.ProxyID, egress)
	if err != nil || !first {
		return err
	}
	if !dup {
		return proxies.CountPass(ctx, tx, host)
	}
	if t.EverReady || in.AgentEverReady {
		// In use: report only (01 §10.5).
		if _, err := tx.Exec(ctx, `UPDATE proxies SET last_checked_at = now() WHERE id = $1`, *t.ProxyID); err != nil {
			return err
		}
		s.event(host, resources.EvCPProxyMarkedBad, resources.KindTenant, t.ID, "egress IP "+egress+" is already used by another tenant",
			map[string]any{"proxy": in.CurrentProxy, "egressIP": egress, "verdict": gwapi.VerdictEgressDuplicate})
		return nil
	}
	return d.proxyFailure(ctx, tx, s, t, in, spec, Decision{ProxyFailure: true, Verdict: gwapi.VerdictEgressDuplicate})
}

// proxyFailure handles a proxy-side failure of the current proxy (01
// §8.3): mark and count it once, then stop on the breaker, fail after the
// last swap, or swap.
func (d *Deriver) proxyFailure(ctx context.Context, tx pgx.Tx, s *txState, t *tenants.Tenant, in Input, spec *resources.TenantSpec, dec Decision) error {
	host := t.HostName()
	cur := *t.ProxyID
	markAs := proxies.Bad
	if dec.Verdict == gwapi.VerdictEgressDuplicate {
		markAs = proxies.Duplicate
	}
	info := map[string]any{"proxy": in.CurrentProxy, "verdict": dec.Verdict, "generation": in.Generation}
	if !dec.Counted {
		if err := proxies.Transition(ctx, tx, cur, markAs, dec.Verdict, info); err != nil {
			return err
		}
		s.event(host, resources.EvCPProxyMarkedBad, resources.KindTenant, t.ID, "proxy "+in.CurrentProxy+" marked "+markAs+": "+dec.Verdict, info)
		tripped, err := proxies.CountFailure(ctx, tx, host, cur, d.Breaker)
		if err != nil {
			return err
		}
		if tripped {
			s.event(host, resources.EvCPProxySwapSuspended, "", "", "automatic proxy swaps on "+host+" are suspended: several proxies failed in a row",
				map[string]any{"tenant": t.ID, "remedy": "POST /api/v1/hosts/" + host + "/actions/resume-proxy-swap"})
			return tenants.SetPhase(ctx, tx, t, tenants.Blocked, tenants.ReasonProxySwapSuspended, in.Generation)
		}
	} else {
		b, err := proxies.GetBreaker(ctx, tx, host)
		if err != nil {
			return err
		}
		if b.Suspended {
			return tenants.SetPhase(ctx, tx, t, tenants.Blocked, tenants.ReasonProxySwapSuspended, in.Generation)
		}
	}
	if t.ProxySwaps >= d.MaxSwaps {
		return tenants.SetPhase(ctx, tx, t, tenants.Failed, tenants.ReasonProxySwapLimit, in.Generation)
	}
	sp, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	if _, err := tenants.SwapProxy(ctx, sp, d.Vault, t, spec, tenants.ProxyChoice{Auto: true}, markAs, dec.Verdict, info); err != nil {
		_ = sp.Rollback(ctx)
		if errors.Is(err, proxies.ErrNoFreeProxy) {
			return tenants.SetPhase(ctx, tx, t, tenants.Blocked, tenants.ReasonNoFreeProxy, in.Generation)
		}
		return err
	}
	gen, err := tenants.PutSpec(ctx, sp, host, t.ID, *spec)
	if err != nil {
		_ = sp.Rollback(ctx)
		return err
	}
	if _, err := sp.Exec(ctx, `UPDATE tenants SET proxy_swaps = proxy_swaps + 1 WHERE id = $1`, t.ID); err != nil {
		_ = sp.Rollback(ctx)
		return err
	}
	if err := sp.Commit(ctx); err != nil {
		return err
	}
	t.ProxySwaps++
	s.kicks[host] = true
	return tenants.SetPhase(ctx, tx, t, tenants.ProxySwapping, dec.Verdict, gen)
}

// ---------- hosts (01 §5.1) ----------

// hostPhase follows the HostConfig phase once the host is past
// enrollment and the reported generation is current.
func hostPhase(ctx context.Context, tx pgx.Tx, host string, it pg.StatusItem) error {
	var gen int64
	if err := tx.QueryRow(ctx, `SELECT generation FROM resources WHERE host = $1 AND kind = 'HostConfig' AND name = $1`, host).Scan(&gen); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	}
	if it.ObservedGeneration != gen {
		return nil
	}
	to := "Converging"
	switch it.Phase {
	case resources.HostReady, resources.HostDegraded, resources.HostMaintenance, resources.HostPaused:
		to = it.Phase
	}
	_, err := tx.Exec(ctx, `UPDATE hosts SET phase = $2, updated_at = now() WHERE name = $1 AND phase IN ('Converging', 'Ready', 'Degraded', 'Maintenance', 'Paused')
		AND phase <> $2`, host, to)
	return err
}
