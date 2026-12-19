package tenant

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
)

// blockedReason maps the reason a step reports when it waits for an
// external decision to status.blocked.reason (02 §7.2). "" means the
// error is not one of the Blocked cases of 01 §5.5.
func blockedReason(condReason string) string {
	switch condReason {
	case "InsufficientCPU", "InsufficientMemory", "InsufficientDisk", resources.BlockedInsufficientCapacity:
		return resources.BlockedInsufficientCapacity
	case resources.BlockedOwnershipConflict:
		return resources.BlockedOwnershipConflict
	case resources.BlockedPendingNetworkChanges:
		return resources.BlockedPendingNetworkChanges
	case resources.BlockedForeignPendingSDNChanges:
		return resources.BlockedForeignPendingSDNChanges
	case resources.BlockedDeleteQuotaExceeded:
		return resources.BlockedDeleteQuotaExceeded
	case resources.BlockedBridgeNotRemoved:
		return resources.BlockedBridgeNotRemoved
	}
	for _, r := range resources.ProxySideReasons {
		if r == condReason {
			return resources.BlockedProxyCheckFailed
		}
	}
	return ""
}

// status derives the Tenant status of one pass (01 §4.3).
func (c *Controller) status(ctx context.Context, t *tn, prev *resources.TenantStatus, inf *info, out reconcile.Outcome, health []resources.Condition, healthBusy *resources.VMBusy) resources.TenantStatus {
	st := resources.TenantStatus{}
	if out.Busy != nil {
		st.Waiting = c.waitingFor(prev, out.BusyStep, out.Busy)
	} else if healthBusy != nil {
		st.Waiting = c.waitingFor(prev, resources.WaitingHealth, healthBusy)
	}
	st.ObservedGeneration = t.gen
	st.Conditions = append(out.Conditions, health...)
	healthFalse := false
	for _, cd := range health {
		healthFalse = healthFalse || !cd.IsTrue()
	}
	st.EverReady = inf.EverReady
	var blocked *resources.BlockedInfo
	if out.Blocked != nil {
		if br := blockedReason(out.Blocked.Reason); br != "" {
			blocked = &resources.BlockedInfo{Reason: br, Step: out.Current, Since: c.now()}
			if prev.Blocked != nil && prev.Blocked.Reason == br && prev.Blocked.Step == out.Current {
				blocked.Since = prev.Blocked.Since
			}
		}
	}
	st.Blocked = blocked
	st.Phase = resources.TenantPhase(resources.TenantPhaseInput{
		Blocked:         blocked != nil,
		Failed:          out.Failed,
		StepsIncomplete: !out.AllDone,
		HealthFalse:     healthFalse,
		EverReady:       inf.EverReady,
	})
	c.fillObjects(ctx, t, &st, inf)
	return st
}

// fillObjects writes status.gateway, status.work and egressIP.
func (c *Controller) fillObjects(ctx context.Context, t *tn, st *resources.TenantStatus, inf *info) {
	gw := &resources.GatewayStatus{VMID: t.spec.Gateway.VMID, Incarnation: t.spec.Gateway.Incarnation,
		Template: inf.GatewayTemplate, ConfigDigest: inf.ConfigDigest, SecretVersion: inf.SecretVersion}
	work := &resources.WorkStatus{VMID: t.spec.Work.VMID, Incarnation: t.spec.Work.Incarnation,
		Template: inf.WorkTemplate, SSHHostKeys: inf.SSHHostKeys, Software: c.softwareStatus(ctx, t, inf)}
	gw.Power = c.power(ctx, t.spec.Gateway.VMID, t.name)
	work.Power = c.power(ctx, t.spec.Work.VMID, t.name)
	st.Gateway, st.Work = gw, work
	st.EgressIP = inf.EgressIP
}

// power reads a VM's power state as PVE knows it ("" when the VM is not
// there or not ours).
func (c *Controller) power(ctx context.Context, vmid int, name string) string {
	cfg, ok, err := c.A.PVE.VMConfig(ctx, vmid)
	if err != nil || !ok {
		return ""
	}
	if m, ok := parseOwner(cfg); !ok || m.Tenant != name {
		return ""
	}
	s, err := c.A.PVE.VMStatus(ctx, vmid)
	if err != nil {
		return ""
	}
	return s.Status
}

func (c *Controller) now() string { return c.A.Clock().Now().UTC().Format(time.RFC3339) }

// publishWaiting writes a Pending status: the steps cannot start (01
// §4.3 priority 5), why says which and why.
func (c *Controller) publishWaiting(ctx context.Context, t *tn, prev *resources.TenantStatus, inf *info, why *waiting) error {
	var states map[string]sqlite.StepState
	if err := c.A.DB.View(ctx, func(tx *sqlite.Tx) error {
		var err error
		states, err = tx.ListSteps(kind, t.name)
		return err
	}); err != nil {
		return err
	}
	st := resources.TenantStatus{}
	st.ObservedGeneration = t.gen
	st.EverReady = inf.EverReady
	now := c.now()
	first := ""
	for _, s := range resources.TenantSteps {
		row := states[s.Step]
		if first == "" && !(row.Done && row.InputsDigest == t.digests[s.Step]) {
			first = s.Step
		}
	}
	at := why.step
	if at == "" {
		at = first
	}
	for _, s := range resources.TenantSteps {
		row := states[s.Step]
		cd := resources.Condition{Type: s.Step, Class: resources.ClassStep, ObservedGeneration: t.gen, InputsDigest: t.digests[s.Step]}
		switch {
		case row.Done && row.InputsDigest == t.digests[s.Step]:
			cd.Status, cd.Reason = resources.CondTrue, resources.ReasonDone
		case s.Step == at:
			cd.Status, cd.Reason, cd.Message = resources.CondFalse, why.reason, why.msg
			if why.reason == resources.ReasonNotEvaluated {
				cd.Status = resources.CondUnknown // not its turn yet (02 §7)
			}
		default:
			cd.Status, cd.Reason = resources.CondUnknown, resources.ReasonNotEvaluated
		}
		for _, p := range prev.Conditions {
			if p.Type == cd.Type && p.Status == cd.Status {
				cd.LastTransitionTime = p.LastTransitionTime
			}
		}
		if cd.LastTransitionTime == "" {
			cd.LastTransitionTime = now
		}
		st.Conditions = append(st.Conditions, cd)
	}
	st.Phase = resources.TenantPhase(resources.TenantPhaseInput{PrereqMissing: !why.rebuild, EverReady: inf.EverReady, StepsIncomplete: true})
	c.fillObjects(ctx, t, &st, inf)
	return c.publish(ctx, t, prev, st)
}

// publish writes the status for the evaluated generation (01 §4.2) and
// records the phase events.
func (c *Controller) publish(ctx context.Context, t *tn, prev *resources.TenantStatus, st resources.TenantStatus) error {
	c.trackWait(ctx, t.name, &st)
	return c.A.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		cur, err := tx.GetResource(kind, t.name)
		if err != nil || cur.Generation != t.gen {
			return err
		}
		if _, err := reconcile.Publish(tx, kind, t.name, t.gen, st.Phase, st); err != nil {
			return err
		}
		if st.Phase == prev.Phase {
			return nil
		}
		details := map[string]any{"from": prev.Phase, "to": st.Phase, "generation": t.gen}
		switch st.Phase {
		case resources.TenantReady:
			return reconcile.AppendEvent(tx, resources.EvTenantReady, kind, t.name, "tenant "+t.name+" is ready", details)
		case resources.TenantBlocked:
			if st.Blocked != nil {
				details["reason"], details["step"] = st.Blocked.Reason, st.Blocked.Step
			}
			return reconcile.AppendEvent(tx, resources.EvTenantBlocked, kind, t.name, "tenant "+t.name+" is blocked", details)
		case resources.TenantFailed:
			if st.Failed != nil {
				details["step"], details["reason"] = st.Failed.Step, st.Failed.Reason
			}
			for _, cd := range st.Conditions {
				if cd.Class == resources.ClassStep && cd.Status != resources.CondTrue {
					details["step"], details["reason"] = cd.Type, cd.Reason
					if cd.Type == resources.CondWorkSoftwareInstalled {
						// Which item, never its log tail (02 §8).
						var d struct {
							Item     *string `json:"item"`
							Revision *int64  `json:"revision"`
						}
						if json.Unmarshal(cd.Details, &d) == nil && d.Item != nil && d.Revision != nil {
							details["item"], details["revision"] = *d.Item, *d.Revision
						}
					}
					break
				}
			}
			return reconcile.AppendEvent(tx, resources.EvTenantStepFailed, kind, t.name, "tenant "+t.name+" failed", details)
		case resources.TenantDeleted:
			return reconcile.AppendEvent(tx, resources.EvTenantDeleted, kind, t.name, "tenant "+t.name+" was deleted", details)
		}
		return nil
	})
}

func rawJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

// ---------- waiting on a busy VM (04 §4.1) ----------

// waitingFor builds status.waiting for a busy VM; since is kept while the
// same wait goes on.
func (c *Controller) waitingFor(prev *resources.TenantStatus, step string, b *resources.VMBusy) *resources.WaitingInfo {
	w := &resources.WaitingInfo{Step: step, VMBusy: *b, Since: c.now(), Message: b.Message()}
	if p := prev.Waiting; p != nil && p.Step == step && p.VMID == b.VMID {
		w.Since = p.Since
	}
	return w
}

// waitTrack follows one wait on someone else's task or lock.
type waitTrack struct {
	key      string
	start    time.Duration // agent monotonic clock
	reported bool
	last     resources.WaitingInfo
}

func waitKey(w *resources.WaitingInfo) string { return fmt.Sprintf("%s/%d", w.Step, w.VMID) }

// trackWait marks st.waiting overdue once a wait on someone else's task or
// lock has lasted WaitOverdue on the monotonic clock, recording
// TENANT_VM_BUSY once, and TENANT_VM_BUSY_CLEARED when that wait ends. A
// restart of the agent starts the count again.
func (c *Controller) trackWait(ctx context.Context, name string, st *resources.TenantStatus) {
	now := c.A.Clock().Mono()
	w := st.Waiting
	var ended *waitTrack
	report := false
	c.waitMu.Lock()
	if c.waits == nil {
		c.waits = map[string]*waitTrack{}
	}
	tr := c.waits[name]
	switch {
	case w == nil || !w.Foreign:
		ended, tr = tr, nil
		delete(c.waits, name)
	case tr == nil || tr.key != waitKey(w):
		ended = tr
		tr = &waitTrack{key: waitKey(w), start: now}
		c.waits[name] = tr
	}
	overdue := resources.WaitOverdue
	if c.WaitOverdue > 0 {
		overdue = c.WaitOverdue
	}
	if tr != nil {
		if now-tr.start >= overdue {
			w.Overdue = true
			report, tr.reported = !tr.reported, true
		}
		tr.last = *w
	}
	c.waitMu.Unlock()
	if ended != nil && ended.reported {
		d := waitDetails(ended.last)
		d["waitedSeconds"] = int64((now - ended.start).Seconds())
		_ = c.event(ctx, resources.EvTenantVMBusyCleared, name, fmt.Sprintf("tenant %s no longer waits on VM %d", name, ended.last.VMID), d)
	}
	if report {
		_ = c.event(ctx, resources.EvTenantVMBusy, name, "tenant "+name+": "+w.Message, waitDetails(*w))
	}
}

func waitDetails(w resources.WaitingInfo) map[string]any {
	b, _ := json.Marshal(w)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return m
}
