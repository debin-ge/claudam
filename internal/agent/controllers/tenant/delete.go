package tenant

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"claudam/internal/agent"
	"claudam/internal/agent/executors/pve"
	"claudam/internal/agent/sdntx"
	"claudam/internal/core"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
)

// ---------- delete quota (01 §6.3; 04 §4.6 step 1) ----------

type quotaKind string

const (
	quotaDelete quotaKind = "delete" // deleting a tenant
	quotaReset  quotaKind = "reset"  // reinstalling the work VM
)

// After an agent restart the window is rebuilt conservatively (05 §3.4):
// a counted operation stays counted if either clock puts it in the window;
// a grant counts only if both clocks say it is still valid.
//
// takeQuota counts one destructive operation against the hourly quota.
// The count is on disk with the operation, so a restart does not count it
// twice. Over the quota the tenant is held until Retry (scope DeleteQuota)
// or AllowBulkDelete grants one; the window passing does not release it.
func (c *Controller) takeQuota(ctx context.Context, t *tn, k quotaKind) error {
	a := c.A
	hs, err := c.hostSpec(ctx)
	if err != nil {
		return err
	}
	limit := hs.Policies.DeleteQuotaPerHour
	if limit <= 0 {
		limit = resources.DeleteQuotaDefault
	}
	if limit > resources.DeleteQuotaHardMax {
		limit = resources.DeleteQuotaHardMax
	}
	inc := t.spec.Work.Incarnation
	held, newlyHeld := false, false
	err = a.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		inf, err := readInfo(tx, t.name)
		if err != nil {
			return err
		}
		if (k == quotaDelete && inf.DeleteCounted) || (k == quotaReset && inf.ResetCounted >= inc) {
			return nil
		}
		wasHeld := (k == quotaDelete && inf.DeleteHeld) || (k == quotaReset && inf.ResetHeld)
		take := false
		if !wasHeld {
			if err := agent.PruneDeleteGuard(tx, a.Clock()); err != nil {
				return err
			}
			used, err := agent.DeleteQuotaUsed(tx, a.Clock())
			if err != nil {
				return err
			}
			take = used < limit
		}
		if !take {
			// A grant (Retry DeleteQuota or AllowBulkDelete) lets it pass.
			gs, err := tx.ListDeleteGrants()
			if err != nil {
				return err
			}
			for _, g := range gs {
				if (g.Tenant == "" || g.Tenant == t.name) && agent.DeleteGrantValid(g, a.Clock()) {
					if err := tx.UseDeleteGrant(g.ID); err != nil {
						return err
					}
					take = true
					break
				}
			}
		}
		if !take {
			held, newlyHeld = true, !wasHeld
			if k == quotaDelete {
				inf.DeleteHeld = true
			} else {
				inf.ResetHeld = true
			}
			if newlyHeld {
				if err := reconcile.AppendEvent(tx, resources.EvDeleteQuotaExceeded, kind, t.name,
					fmt.Sprintf("%s of %s held: more than %d destructive operations within an hour", k, t.name, limit),
					map[string]any{"limit": limit, "operation": string(k)}); err != nil {
					return err
				}
			}
			return writeInfo(tx, t.name, inf)
		}
		if err := tx.AddDeleteGuard(sqlite.DeleteGuardRow{AtMono: int64(a.Clock().Mono()), At: a.Clock().Now().UTC().Format(time.RFC3339), Run: a.Clock().Run(), Tenant: t.name, Kind: string(k)}); err != nil {
			return err
		}
		if k == quotaDelete {
			inf.DeleteCounted, inf.DeleteHeld = true, false
		} else {
			inf.ResetCounted, inf.ResetHeld = inc, false
		}
		return writeInfo(tx, t.name, inf)
	})
	if err != nil {
		return err
	}
	if held {
		e := reconcile.Blocked(resources.BlockedDeleteQuotaExceeded, "the hourly delete quota (%d) is used up; Retry with scope DeleteQuota or AllowBulkDelete", limit)
		e.Details = map[string]any{"limit": limit, "operation": string(k)}
		return e
	}
	return nil
}

func readInfo(tx *sqlite.Tx, name string) (*info, error) {
	raw, err := tx.Meta(metaInfo(name))
	if err != nil {
		return nil, err
	}
	inf := &info{}
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), inf); err != nil {
			return nil, err
		}
	}
	return inf, nil
}

func writeInfo(tx *sqlite.Tx, name string, inf *info) error {
	return tx.SetMeta(metaInfo(name), string(rawJSON(inf)))
}

// ---------- deleting a tenant (04 §4.6) ----------

// remove runs the eight delete steps. Each step observes first and skips
// what is already gone, so the whole flow can be redone from anywhere.
func (c *Controller) remove(ctx context.Context, t *tn, prev *resources.TenantStatus, inf *info) (reconcile.Result, error) {
	err := c.deleteSteps(ctx, t)
	st := resources.TenantStatus{}
	st.ObservedGeneration = t.gen
	st.EverReady = inf.EverReady
	st.EgressIP = ""
	in := resources.TenantPhaseInput{Absent: true, DeleteDone: err == nil}
	res := reconcile.Result{}
	switch {
	case err == nil:
	case reconcile.ClassOf(err) == reconcile.ClassBlocked:
		in.Blocked = true
		reason := blockedReason(reconcile.ReasonOf(err))
		if reason == "" {
			reason = reconcile.ReasonOf(err)
		}
		st.Blocked = &resources.BlockedInfo{Reason: reason, Step: "Delete", Since: c.now()}
		if prev.Blocked != nil && prev.Blocked.Reason == reason {
			st.Blocked.Since = prev.Blocked.Since
		}
		res.RequeueAfter = resources.ResyncTenant
	case reconcile.ClassOf(err) == reconcile.ClassInProgress, reconcile.ClassOf(err) == reconcile.ClassPaused,
		reconcile.ClassOf(err) == reconcile.ClassGlobal:
		res.RequeueAfter = 5 * time.Second
		if b, ok := reconcile.BusyOf(err); ok {
			st.Waiting = c.waitingFor(prev, resources.WaitingDelete, &b)
		}
	default:
		failed, ferr := c.deleteFailure(ctx, t, err)
		if ferr != nil {
			return res, ferr
		}
		in.Failed = failed != nil
		res.RequeueAfter = 10 * time.Second
		if failed != nil {
			res.RequeueAfter = resources.ResyncTenant
			failed.Since = c.now()
			if prev.Failed != nil {
				failed.Since = prev.Failed.Since
			}
			st.Failed = failed
		}
	}
	if err == nil {
		c.clearDeleteFailures(ctx, t)
	}
	st.Phase = resources.TenantPhase(in)
	if err != nil && !in.Blocked {
		st.Conditions = []resources.Condition{}
	}
	if perr := c.publish(ctx, t, prev, st); perr != nil {
		return res, perr
	}
	if err != nil && reconcile.ClassOf(err) != reconcile.ClassBlocked {
		c.A.Log().Info("tenant delete not finished", "tenant", t.name, "err", err)
	}
	return res, nil
}

// errDeleteExhausted: the delete flow is out of retries; it stays Failed
// until Retry (scope Steps) clears the streak.
var errDeleteExhausted = errors.New("delete failed")

// deleteFailure counts consecutive delete failures against the retry
// budget; past it the tenant is Failed until Retry (scope Steps) and the
// returned status.failed says why (02 §4.2). The row keeps the reason in
// LastErrorClass ("class:reason") and the scrubbed first line of the error.
func (c *Controller) deleteFailure(ctx context.Context, t *tn, cause error) (*resources.FailedInfo, error) {
	budget := c.Budget
	if budget <= 0 {
		budget = c.A.Engine.RetryBudget(ctx)
	}
	secrets := c.groupSecrets(ctx, t)
	var row sqlite.StepState
	err := c.A.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		st, err := tx.GetStep(kind, t.name, stepDelete)
		if err != nil {
			return err
		}
		st.Kind, st.Name, st.Step = kind, t.name, stepDelete
		if errors.Is(cause, errDeleteExhausted) {
			// Already over the budget: the streak and the first error
			// that exhausted it stay as they are.
			row = st
			return nil
		}
		reason := reconcile.ReasonOf(cause)
		if reason == "" {
			reason = resources.ReasonDeleteFailed
		}
		st.FailStreak++
		st.LastErrorClass = string(reconcile.ClassOf(cause)) + ":" + reason
		st.LastError = resources.FailedMessage(cause.Error(), secrets...)
		row = st
		return tx.PutStep(st)
	})
	if err != nil || row.FailStreak < budget {
		return nil, err
	}
	return deleteFailedInfo(row, secrets), nil
}

// deleteFailedInfo is status.failed from the delete bookkeeping row. A row
// written before the reason was kept has a bare class: DeleteFailed.
func deleteFailedInfo(row sqlite.StepState, secrets []string) *resources.FailedInfo {
	_, reason, _ := strings.Cut(row.LastErrorClass, ":")
	if reason == "" {
		reason = resources.ReasonDeleteFailed
	}
	return &resources.FailedInfo{Step: stepDelete, Reason: reason, Message: resources.FailedMessage(row.LastError, secrets...)}
}

// groupSecrets are the secret values of this group that must not show in
// status.failed.message, including both representations of the TLS key.
// A secret that cannot be read has nothing to replace.
func (c *Controller) groupSecrets(ctx context.Context, t *tn) []string {
	var out []string
	var cred resources.ProxyCredentialsData
	if c.A.SecretData(ctx, t.spec.Gateway.Proxy.Credentials, &cred) == nil {
		out = append(out, cred.Username, cred.Password)
	}
	if m := t.spec.Work.Meridian; m != nil {
		var d resources.MeridianKeyData
		if c.A.SecretData(ctx, m.Key, &d) == nil && d.Valid() {
			out = append(out, d.Key, d.PrivateKey, base64.StdEncoding.EncodeToString([]byte(d.PrivateKey)))
		}
	}
	var hash resources.PasswordHashData
	if c.A.SecretData(ctx, t.spec.Work.RootPasswordHash, &hash) == nil {
		out = append(out, hash.Hash)
	}
	return out
}

// stepDelete is the bookkeeping row of the delete flow's failures.
const stepDelete = "Delete"

func (c *Controller) clearDeleteFailures(ctx context.Context, t *tn) {
	_ = c.A.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		st, err := tx.GetStep(kind, t.name, stepDelete)
		if err != nil || st.FailStreak == 0 {
			return err
		}
		st.FailStreak, st.LastErrorClass, st.LastError = 0, "", ""
		return tx.PutStep(st)
	})
}

func (c *Controller) deleteSteps(ctx context.Context, t *tn) error {
	a := c.A
	budget := c.Budget
	if budget <= 0 {
		budget = c.A.Engine.RetryBudget(ctx)
	}
	var ds sqlite.StepState
	if err := a.DB.View(ctx, func(tx *sqlite.Tx) error {
		var err error
		ds, err = tx.GetStep(kind, t.name, stepDelete)
		return err
	}); err != nil {
		return err
	}
	if ds.FailStreak >= budget {
		return fmt.Errorf("%w %d times: %s", errDeleteExhausted, ds.FailStreak, ds.LastError)
	}
	vms := []struct {
		vmid int
		role string
		op   string
	}{{t.spec.Work.VMID, core.MarkerRoleWork, opDelWork}, {t.spec.Gateway.VMID, core.MarkerRoleGateway, opDelGw}}
	// Which of the two VMs are ours and still there.
	type target struct {
		vmid int
		m    core.Marker
		op   string
	}
	var targets []target
	for _, v := range vms {
		cfg, ok, err := a.PVE.VMConfig(ctx, v.vmid)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		if b, err := a.PVE.Busy(ctx, v.vmid, cfg); err != nil {
			return err
		} else if b != nil {
			return pve.BusyError(b)
		}
		m, ok := parseOwner(cfg)
		if !ok || m.Tenant != t.name || m.Role != v.role {
			continue // not ours: never touched (invariant 8)
		}
		targets = append(targets, target{v.vmid, m, v.op})
	}
	vnet, err := c.vnet(ctx, t)
	if blocked := reconcile.ClassOf(err) == reconcile.ClassBlocked; err != nil && !blocked {
		return err
	} else if blocked {
		vnet = nil // someone else's VNet of that name: not ours to delete
	}
	if len(targets) > 0 || vnet != nil {
		// Step 1: the quota, counted once per delete.
		if err := c.takeQuota(ctx, t, quotaDelete); err != nil {
			return err
		}
	}
	// Step 2: stop both before deleting either.
	for _, tg := range targets {
		st, err := a.PVE.VMStatus(ctx, tg.vmid)
		if err != nil {
			return err
		}
		if st.Exists && st.Status != "stopped" {
			vmid := tg.vmid
			if err := a.Engine.Do(ctx, reconcile.Op{Name: opDelStop, Owner: t.owner, ObjectType: "vm", ObjectID: strconv.Itoa(vmid), NoIntent: true,
				Send: func(ctx context.Context) (string, error) { return a.PVE.Shutdown(ctx, vmid, c.StopTimeout) }}); err != nil {
				return err
			}
		}
	}
	// Steps 3, 4 (with the marker checked by destroy) and 6.
	for _, tg := range targets {
		if err := c.destroy(ctx, t, tg.vmid, tg.m, 0, true, tg.op); err != nil {
			return err
		}
	}
	for _, v := range vms {
		if err := c.removeFWFile(ctx, t, v.vmid); err != nil {
			return err
		}
	}
	// Step 5: no volume left on the storages the tenant used.
	for _, s := range []string{t.spec.Storage} {
		for _, v := range vms {
			vols, err := a.PVE.StorageContent(ctx, s, v.vmid, "")
			if err != nil {
				return err
			}
			for _, vol := range vols {
				if vol.VMID == v.vmid {
					return reconcile.InProgress("volume %s of VM %d is still on %s", vol.VolID, v.vmid, s)
				}
			}
		}
	}
	if vnet == nil {
		// Deleted before; its bridge may have stayed in the kernel with
		// something else on it (04 §4.6 step 8, 07 §2.31).
		return c.SDN.Sweep(ctx, t.owner, []string{t.spec.Network.VNet})
	}
	// Step 7: no NIC on the VNet.
	list, err := a.PVE.ListVMs(ctx)
	if err != nil {
		return err
	}
	for _, v := range list {
		cfg, ok, err := a.PVE.VMConfig(ctx, v.VMID)
		if err != nil {
			return err
		}
		for k, val := range cfg {
			if ok && strings.HasPrefix(k, "net") && strings.Contains(","+val+",", ",bridge="+t.spec.Network.VNet+",") {
				return reconcile.Transient(resources.ReasonNICsAttached, "VM %d still has a NIC on %s", v.VMID, t.spec.Network.VNet)
			}
		}
	}
	// Step 8: delete the VNet and apply.
	var writes []sdntx.Write
	if vnet["state"] != "deleted" {
		writes = append(writes, sdntx.Write{Method: http.MethodDelete, Path: "vnets/" + t.spec.Network.VNet})
	}
	return c.SDN.Commit(ctx, sdntx.Change{Owner: t.owner, VNets: []string{t.spec.Network.VNet}, Writes: writes,
		Absent: []string{t.spec.Network.VNet}})
}

// ---------- crash recovery ----------

// resolveIntent decides a pending clone intent after a restart (04 §4.1):
// a locked VM or an active task on the VMID is still in progress.
func (c *Controller) resolveIntent(ctx context.Context, t *tn, in sqlite.Intent) (reconcile.Resolution, error) {
	pc := c.A.PVE
	if in.Op != opGwClone && in.Op != opWorkClone {
		return reconcile.Abort, nil
	}
	vmid, _ := strconv.Atoi(in.ObjectID)
	cfg, exists, err := pc.VMConfig(ctx, vmid)
	if err != nil {
		return reconcile.KeepPending, err
	}
	if exists {
		if cfg["lock"] != "" {
			return reconcile.KeepPending, nil
		}
		return reconcile.Commit, nil
	}
	busy, err := pc.InProgress(ctx, vmid, nil)
	if err != nil || busy {
		return reconcile.KeepPending, err
	}
	return reconcile.Abort, nil
}
