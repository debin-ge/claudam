package accesspoint

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	"claudam/internal/core"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
)

// status derives the AccessPoint status of one pass (02 §10.4).
func (c *Controller) status(ctx context.Context, p *ap, prev *resources.AccessPointStatus, inf *info, out reconcile.Outcome,
	health []resources.Condition, healthBusy *resources.VMBusy, accounts []resources.AccessAccountState) resources.AccessPointStatus {
	st := resources.AccessPointStatus{}
	st.ObservedGeneration = p.gen
	if out.Busy != nil {
		st.Waiting = c.waitingFor(prev, out.BusyStep, out.Busy)
	} else if healthBusy != nil {
		st.Waiting = c.waitingFor(prev, resources.WaitingHealth, healthBusy)
	}
	st.Conditions = append(append([]resources.Condition{}, out.Conditions...), health...)
	healthFalse := false
	for _, cd := range health {
		healthFalse = healthFalse || !cd.IsTrue()
	}
	st.EverReady = inf.EverReady
	// The only Blocked case of an access point (02 §10.4).
	if out.Blocked != nil && out.Blocked.Reason == resources.BlockedOwnershipConflict {
		st.Blocked = &resources.BlockedInfo{Reason: resources.BlockedOwnershipConflict, Step: out.Current, Since: c.now()}
		if prev.Blocked != nil && prev.Blocked.Reason == st.Blocked.Reason && prev.Blocked.Step == out.Current {
			st.Blocked.Since = prev.Blocked.Since
		}
	}
	st.Phase = resources.AccessPointPhase(resources.AccessPointPhaseInput{
		Blocked:         st.Blocked != nil,
		Failed:          out.Failed,
		StepsIncomplete: !out.AllDone,
		HealthFalse:     healthFalse,
		EverReady:       inf.EverReady,
	})
	st.Accounts = accounts
	c.fillObjects(ctx, p, &st, inf)
	return st
}

// fillObjects writes status.vm and status.forward.
func (c *Controller) fillObjects(ctx context.Context, p *ap, st *resources.AccessPointStatus, inf *info) {
	st.VM = &resources.AccessPointVM{VMID: p.spec.VMID, Incarnation: p.spec.Incarnation, Power: c.power(ctx, p),
		Template: inf.Template, ConfigDigest: inf.ConfigDigest}
	inSync, found := false, false
	for _, cd := range st.Conditions {
		if cd.Type == resources.CondPortForwardInSync {
			inSync, found = cd.IsTrue(), true
		}
	}
	if !found {
		for _, cd := range st.Conditions {
			if cd.Type == resources.CondAccessPointForwarded {
				inSync = cd.IsTrue()
			}
		}
	}
	st.Forward = &resources.AccessForward{Ports: core.AccessPortSpan(p.spec.Exposure.BasePort), InSync: inSync}
	if st.Accounts == nil {
		st.Accounts = []resources.AccessAccountState{}
	}
}

// power reads the access point's power state ("" when it is not there or
// not this incarnation).
func (c *Controller) power(ctx context.Context, p *ap) string {
	cfg, err := c.ours(ctx, p)
	if err != nil || cfg == nil {
		return ""
	}
	s, err := c.A.PVE.VMStatus(ctx, p.spec.VMID)
	if err != nil {
		return ""
	}
	return s.Status
}

// publishWaiting writes the status while the steps cannot start, or run
// again for a rebuild.
func (c *Controller) publishWaiting(ctx context.Context, p *ap, prev *resources.AccessPointStatus, inf *info, why *waiting) error {
	states, err := c.stepStates(ctx, p.name)
	if err != nil {
		return err
	}
	st := resources.AccessPointStatus{}
	st.ObservedGeneration = p.gen
	st.EverReady = inf.EverReady
	now := c.now()
	first := ""
	for _, s := range resources.AccessPointSteps {
		if first == "" && !p.done(states, s.Step) {
			first = s.Step
		}
	}
	at := why.step
	if at == "" {
		at = first
	}
	for _, s := range resources.AccessPointSteps {
		cd := resources.Condition{Type: s.Step, Class: resources.ClassStep, ObservedGeneration: p.gen, InputsDigest: p.digests[s.Step]}
		switch {
		case p.done(states, s.Step):
			cd.Status, cd.Reason = resources.CondTrue, resources.ReasonDone
		case s.Step == at:
			cd.Status, cd.Reason, cd.Message = resources.CondFalse, why.reason, why.msg
			if why.reason == resources.ReasonNotEvaluated {
				cd.Status = resources.CondUnknown // not its turn yet (02 §7)
			}
		default:
			cd.Status, cd.Reason = resources.CondUnknown, resources.ReasonNotEvaluated
		}
		st.Conditions = append(st.Conditions, withTransition(cd, prev.Conditions, now))
	}
	st.Phase = resources.AccessPointPhase(resources.AccessPointPhaseInput{PrereqMissing: !why.rebuild, EverReady: inf.EverReady, StepsIncomplete: true})
	st.Accounts, _ = c.accounts(ctx, p, prev, false)
	c.fillObjects(ctx, p, &st, inf)
	return c.publish(ctx, p, prev, inf, st)
}

// publish writes the status for the evaluated generation (01 §4.2) and
// records ACCESS_POINT_READY (once per incarnation) and
// ACCESS_POINT_FAILED.
func (c *Controller) publish(ctx context.Context, p *ap, prev *resources.AccessPointStatus, inf *info, st resources.AccessPointStatus) error {
	c.trackWait(p.name, &st)
	return c.A.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		cur, err := tx.GetResource(kind, p.name)
		if err != nil || cur.Generation != p.gen {
			return err
		}
		ready := st.Phase == resources.TenantReady
		if ready {
			st.EverReady = true
		}
		if _, err := reconcile.Publish(tx, kind, p.name, p.gen, st.Phase, st); err != nil {
			return err
		}
		if code, d := reachEvent(prev, &st); code != "" {
			msg := "sshd on the access point is reachable from the host again"
			if code == resources.EvAccessUnreachable {
				msg = "sshd on the access point is not reachable from the host"
			}
			if err := reconcile.AppendEvent(tx, code, kind, p.name, msg, d); err != nil {
				return err
			}
		}
		if ready && (!inf.EverReady || inf.ReadyInc != p.spec.Incarnation) {
			raw, err := tx.Meta(metaInfo(p.name))
			if err != nil {
				return err
			}
			cur := &info{}
			if raw != "" {
				if err := json.Unmarshal([]byte(raw), cur); err != nil {
					return err
				}
			}
			first := cur.ReadyInc != p.spec.Incarnation
			cur.EverReady, cur.ReadyInc = true, p.spec.Incarnation
			if err := tx.SetMeta(metaInfo(p.name), string(rawJSON(cur))); err != nil {
				return err
			}
			if first {
				if err := reconcile.AppendEvent(tx, resources.EvAccessPointReady, kind, p.name, "the access point is ready",
					map[string]any{"vmid": p.spec.VMID, "incarnation": p.spec.Incarnation, "generation": p.gen}); err != nil {
					return err
				}
			}
		}
		if st.Phase == prev.Phase || st.Phase != resources.TenantFailed {
			return nil
		}
		details := map[string]any{"from": prev.Phase, "to": st.Phase, "generation": p.gen}
		if st.Failed != nil {
			details["step"], details["reason"] = st.Failed.Step, st.Failed.Reason
		}
		for _, cd := range st.Conditions {
			if cd.Class == resources.ClassStep && cd.Status != resources.CondTrue {
				details["step"], details["reason"] = cd.Type, cd.Reason
				break
			}
		}
		if _, ok := details["step"]; !ok && len(st.Conditions) == 0 {
			details["step"] = "Delete"
		}
		return reconcile.AppendEvent(tx, resources.EvAccessPointFailed, kind, p.name, "the access point failed", details)
	})
}

// reachEvent is ACCESS_UNREACHABLE when SSHReachable turns false (or is
// false at its first evaluation), ACCESS_REACHABLE when it turns true
// again (02 §8).
func reachEvent(prev, st *resources.AccessPointStatus) (string, map[string]any) {
	find := func(cs []resources.Condition) *resources.Condition {
		for i := range cs {
			if cs[i].Type == resources.CondSSHReachable {
				return &cs[i]
			}
		}
		return nil
	}
	was, now := find(prev.Conditions), find(st.Conditions)
	switch {
	case now == nil:
		return "", nil
	case !now.IsTrue() && (was == nil || was.IsTrue()):
		d := map[string]any{"reason": now.Reason}
		var det map[string]any
		if json.Unmarshal(now.Details, &det) == nil {
			d["tenants"] = det["tenants"]
		}
		return resources.EvAccessUnreachable, d
	case now.IsTrue() && was != nil && !was.IsTrue():
		return resources.EvAccessReachable, map[string]any{"reason": was.Reason}
	}
	return "", nil
}

// ---------- waiting on a busy VM (04 §4.1) ----------

// waitingFor builds status.waiting; since is kept while the same wait goes
// on.
func (c *Controller) waitingFor(prev *resources.AccessPointStatus, step string, b *resources.VMBusy) *resources.WaitingInfo {
	w := &resources.WaitingInfo{Step: step, VMBusy: *b, Since: c.now(), Message: b.Message()}
	if pw := prev.Waiting; pw != nil && pw.Step == step && pw.VMID == b.VMID {
		w.Since = pw.Since
	}
	return w
}

// waitTrack follows one wait on someone else's task or lock.
type waitTrack struct {
	key   string
	start time.Duration // monotonic
}

// trackWait marks st.waiting overdue once a wait on someone else's task or
// lock has lasted WaitOverdue on the monotonic clock, as for a Tenant. The
// access point has no busy events of its own (02 §8).
func (c *Controller) trackWait(name string, st *resources.AccessPointStatus) {
	now := c.A.Clock().Mono()
	w := st.Waiting
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.waits == nil {
		c.waits = map[string]*waitTrack{}
	}
	if w == nil || !w.Foreign {
		delete(c.waits, name)
		return
	}
	key := w.Step + "/" + strconv.Itoa(w.VMID)
	tr := c.waits[name]
	if tr == nil || tr.key != key {
		tr = &waitTrack{key: key, start: now}
		c.waits[name] = tr
	}
	if now-tr.start >= resources.WaitOverdue {
		w.Overdue = true
	}
}
