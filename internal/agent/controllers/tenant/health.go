package tenant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	guestexec "claudam/internal/agent/executors/guest"
	"claudam/internal/agent/executors/pve"
	"claudam/internal/core"
	"claudam/internal/guest/gwapi"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
)

// Health (04 §4.7): once every step is done and the tenant is Present,
// each pass observes the two VMs, corrects what drifted (through the
// engine's flapping protection) and reports the health conditions of
// 02 §7.2. Slow gateway checks come from the patrol loop (patrol.go).

// Health operation names (04 §4.7). Each is a fault-injection prefix.
const (
	opHealthGwStart    = "health.gw.start"
	opHealthGwRestart  = "health.gw.restart"
	opHealthGwApply    = "health.gw.apply"
	opHealthGwFW       = "health.gw.fw"
	opHealthWorkPower  = "health.work.power"
	opHealthWorkLimits = "health.work.limits"
)

// Health items of the flapping protection (one row each in health_state).
const (
	itemGatewayVM       = "gateway.vm"
	itemGatewayPower    = "gateway.power"
	itemGatewayServices = "gateway.services"
	itemGatewayConfig   = "gateway.config"
	itemGatewayFirewall = "gateway.firewall"
	itemWorkPower       = "work.power"
	itemWorkLimits      = "work.limits"
)

// healthEval is one pass over a tenant's health.
type healthEval struct {
	c       *Controller
	t       *tn
	prev    []resources.Condition
	now     string
	allowed bool // corrections may run (not paused, not halted)
	p       *patrol

	// bulk: PVE is starting or stopping all guests; both VMs count as in
	// progress (04 §4.7).
	bulk bool
	// busy is the first VM skipped because it is locked or has an active
	// task (04 §4.1: status.waiting).
	busy *resources.VMBusy

	conds []resources.Condition
	// redo: the gateway steps were marked for redo; the pass ends.
	redo bool
	// ConfigInSync accumulates its differences.
	syncReason string
	syncDiff   []string
}

// health evaluates the health conditions. It returns them in the order of
// 02 §7.2, or redo when the gateway is rebuilt by the steps; busy is a VM
// whose conditions were kept because it is locked or has an active task.
func (c *Controller) health(ctx context.Context, t *tn, prev *resources.TenantStatus) ([]resources.Condition, bool, *resources.VMBusy, error) {
	a := c.A
	p, err := c.loadPatrol(ctx, t.name)
	if err != nil {
		return nil, false, nil, err
	}
	h := &healthEval{c: c, t: t, prev: prev.Conditions, now: c.now(), p: p,
		allowed: !a.Paused() && a.Engine.Halted() == nil}
	if h.bulk, err = c.guestsBulkPending(ctx); err != nil {
		return nil, false, nil, err
	}
	if err := h.gateway(ctx); err != nil || h.redo {
		return nil, h.redo, nil, err
	}
	h.proxy(ctx)
	if err := h.work(ctx); err != nil {
		return nil, false, nil, err
	}
	h.configInSync(ctx)
	return h.conds, false, h.busy, nil
}

// waitOn remembers the first busy VM of this pass.
func (h *healthEval) waitOn(b *resources.VMBusy) {
	if h.busy == nil && b != nil {
		h.busy = b
	}
}

// guestsBulkPending reports whether PVE itself is starting or stopping
// all guests (04 §4.7): a startall or stopall runs, or the host booted
// less than GuestsBootWait ago and this boot's startall has not been seen.
// Both VMs of every tenant then count as in progress.
func (c *Controller) guestsBulkPending(ctx context.Context) (bool, error) {
	a := c.A
	since, _ := a.BootEpoch()
	seen, running, err := a.PVE.BulkGuestTasks(ctx, since)
	if err != nil || running {
		return running, err
	}
	up, ok := a.HostUptime()
	return ok && !seen && up < resources.GuestsBootWait, nil
}

// guard turns a fix into a refused one while corrections may not run:
// drift is still reported, nothing is corrected and nothing counts
// towards flapping (04 §4.7).
func (h *healthEval) guard(fix func(ctx context.Context) error) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		if !h.allowed {
			return reconcile.ErrPaused
		}
		return fix(ctx)
	}
}

// correct runs the engine's flapping-protected correction. A fix error is
// logged and reported through the condition, not returned: the other
// items are still evaluated.
func (h *healthEval) correct(ctx context.Context, item string, drift bool, fix func(ctx context.Context) error) (reconcile.HealthResult, error) {
	if !drift {
		fix = nil
	} else {
		fix = h.guard(fix)
	}
	res, err := h.c.A.Engine.Correct(ctx, kind, h.t.name, item, drift, fix)
	if err != nil && !errors.Is(err, reconcile.ErrPaused) {
		h.c.A.Log().Warn("health correction failed", "tenant", h.t.name, "item", item, "err", err)
	}
	return res, err
}

func (h *healthEval) set(typ string, ok bool, reason, msg string, details any) {
	cd := resources.Condition{Type: typ, Class: resources.ClassHealth, ObservedGeneration: h.t.gen,
		Status: resources.CondTrue, Reason: resources.ReasonHealthy}
	if !ok {
		cd.Status, cd.Reason, cd.Message = resources.CondFalse, reason, msg
	}
	if details != nil {
		cd.Details = rawJSON(details)
	}
	h.conds = append(h.conds, withTransition(cd, h.prev, h.now))
}

// keep carries the previous value over: the VM is locked or busy, so
// nothing is judged this pass (04 §4.7).
func (h *healthEval) keep(typ string) {
	if p, ok := h.prevCond(typ); ok {
		p.ObservedGeneration = h.t.gen
		h.conds = append(h.conds, p)
		return
	}
	h.set(typ, true, "", "", nil)
}

func (h *healthEval) prevCond(typ string) (resources.Condition, bool) {
	for _, p := range h.prev {
		if p.Type == typ {
			return p, true
		}
	}
	return resources.Condition{}, false
}

func (h *healthEval) diff(reason, what string) {
	if h.syncReason == "" {
		h.syncReason = reason
	}
	h.syncDiff = append(h.syncDiff, what)
}

func withTransition(c resources.Condition, prev []resources.Condition, now string) resources.Condition {
	for _, p := range prev {
		if p.Type == c.Type && p.Status == c.Status {
			c.LastTransitionTime = p.LastTransitionTime
		}
	}
	if c.LastTransitionTime == "" {
		c.LastTransitionTime = now
	}
	return c
}

func flapReason(res reconcile.HealthResult, reason string) string {
	if res.Flapping {
		return resources.ReasonFlapping
	}
	return reason
}

func (c *Controller) event(ctx context.Context, code, name, msg string, details map[string]any) error {
	return c.A.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		return reconcile.AppendEvent(tx, code, kind, name, msg, details)
	})
}

// ---------- gateway ----------

func (h *healthEval) gateway(ctx context.Context) error {
	c, t := h.c, h.t
	a := c.A
	vmid := t.spec.Gateway.VMID
	cfg, exists, err := a.PVE.VMConfig(ctx, vmid)
	if err != nil {
		return err
	}
	if !exists {
		res, err := h.correct(ctx, itemGatewayVM, true, func(ctx context.Context) error { return c.redoGateway(ctx, t) })
		if err == nil && res.Corrected {
			h.redo = true
			return nil
		}
		h.set(resources.CondGatewayRunning, false, flapReason(res, "Missing"), fmt.Sprintf("gateway VM %d is not there", vmid), nil)
		h.keep(resources.CondGatewayHealthy)
		return nil
	}
	if b, err := a.PVE.Busy(ctx, vmid, cfg); err != nil {
		return err
	} else if b != nil || h.bulk {
		h.waitOn(b)
		h.keep(resources.CondGatewayRunning)
		h.keep(resources.CondGatewayHealthy)
		return nil
	}
	if m, ok := parseOwner(cfg); !ok || m.Tenant != t.name || m.Role != core.MarkerRoleGateway || m.Incarnation != t.spec.Gateway.Incarnation {
		// Someone else's VM on our VMID: never touched (invariant 8).
		h.set(resources.CondGatewayRunning, false, "Missing", fmt.Sprintf("VM %d does not carry the gateway's marker", vmid), nil)
		h.keep(resources.CondGatewayHealthy)
		h.diff("MarkerMissing", "gateway marker")
		return nil
	}
	_, _ = h.correct(ctx, itemGatewayVM, false, nil)
	st, err := a.PVE.VMStatus(ctx, vmid)
	if err != nil {
		return err
	}
	if st.Status != "running" {
		res, err := h.correct(ctx, itemGatewayPower, true, func(ctx context.Context) error {
			if err := c.start(ctx, t, opHealthGwStart, vmid); err != nil {
				return err
			}
			c.resetPatrol(ctx, t.name)
			return c.event(ctx, resources.EvTenantGatewayRestarted, t.name, "gateway of "+t.name+" was stopped and is started again",
				map[string]any{"vmid": vmid, "what": "vm"})
		})
		h.set(resources.CondGatewayRunning, err == nil && res.Corrected, flapReason(res, "Stopped"),
			fmt.Sprintf("gateway VM %d is %s", vmid, st.Status), nil)
		h.keep(resources.CondGatewayHealthy)
	} else {
		_, _ = h.correct(ctx, itemGatewayPower, false, nil)
		h.set(resources.CondGatewayRunning, true, "", "", nil)
		h.services(ctx, cfg, time.Duration(st.Uptime)*time.Second)
	}
	// The gateway's VM firewall (04 §4.5 GatewayFirewalled).
	fwOK, err := c.checkFirewall(ctx, t)
	if errors.Is(err, errGatewayGone) {
		// Gone during this pass: the next one finds it missing (04 §4.7).
		return nil
	}
	if err != nil {
		return err
	}
	res, ferr := h.correct(ctx, itemGatewayFirewall, !fwOK, func(ctx context.Context) error {
		if err := c.writeFirewall(ctx, t, opHealthGwFW); err != nil {
			return err
		}
		return c.event(ctx, resources.EvTenantGatewayReconfigured, t.name, "firewall of the gateway of "+t.name+" was written back",
			map[string]any{"vmid": vmid, "what": "firewall"})
	})
	if errors.Is(ferr, errGatewayGone) {
		return nil
	}
	if !fwOK && (ferr != nil || !res.Corrected) {
		h.diff("FirewallRulesChanged", "gateway firewall")
	}
	h.sizes("gateway", cfg, t.spec.Gateway.Sizes)
	return nil
}

// services judges GatewayHealthy from the last `claudam-gw status` of the
// patrol loop. uptime is the gateway's, from PVE (07 §2.13).
func (h *healthEval) services(ctx context.Context, cfg map[string]string, uptime time.Duration) {
	c, t, p := h.c, h.t, h.p
	vmid := t.spec.Gateway.VMID
	if p.GatewayInc != t.spec.Gateway.Incarnation || !p.StatusRead {
		// Not read since the gateway was (re)configured: the step's own
		// check was the last word.
		h.set(resources.CondGatewayHealthy, true, "", "", nil)
		return
	}
	if p.StatusErr != "" {
		// Only reported: a timeout says nothing about what to correct.
		h.set(resources.CondGatewayHealthy, false, p.StatusErr, p.StatusMsg, nil)
		return
	}
	if len(p.Down) > 0 && uptime < resources.GatewayServicesGrace {
		// Just booted: the services may still be coming up (04 §4.7).
		// Not a correction; keep the condition and read again next tick.
		h.keep(resources.CondGatewayHealthy)
		c.markStale(ctx, t.name)
		return
	}
	if len(p.Down) > 0 {
		res, err := h.correct(ctx, itemGatewayServices, true, func(ctx context.Context) error {
			if _, err := c.gwRestart(ctx, t, opHealthGwRestart); err != nil {
				return err
			}
			c.resetPatrol(ctx, t.name)
			return c.event(ctx, resources.EvTenantGatewayRestarted, t.name, "services of the gateway of "+t.name+" were restarted",
				map[string]any{"vmid": vmid, "what": "services", "down": p.Down})
		})
		if err != nil || !res.Corrected {
			h.set(resources.CondGatewayHealthy, false, flapReason(res, "ServiceDown"), "not running: "+strings.Join(p.Down, ", "), nil)
			return
		}
	} else {
		_, _ = h.correct(ctx, itemGatewayServices, false, nil)
	}
	want, err := c.applyInput(ctx, t, cfg, false)
	if err != nil {
		h.set(resources.CondGatewayHealthy, false, "ConfigDrifted", err.Error(), nil)
		return
	}
	drifted := p.ConfigDigest != want.ConfigDigest
	if !drifted && p.FilesIntact {
		_, _ = h.correct(ctx, itemGatewayConfig, false, nil)
		h.set(resources.CondGatewayHealthy, true, "", "", nil)
		return
	}
	reason, msg := "FilesModified", "files rendered by claudam-gw were changed"
	if drifted {
		reason, msg = "ConfigDrifted", "the gateway's config digest differs from the declared one"
	}
	res, err := h.correct(ctx, itemGatewayConfig, true, func(ctx context.Context) error {
		if err := c.configure(ctx, t, opHealthGwStart, opHealthGwApply); err != nil {
			return err
		}
		c.resetPatrol(ctx, t.name)
		return c.event(ctx, resources.EvTenantGatewayReconfigured, t.name, "gateway of "+t.name+" was configured again",
			map[string]any{"vmid": vmid, "what": "config", "reason": reason})
	})
	h.set(resources.CondGatewayHealthy, err == nil && res.Corrected, flapReason(res, reason), msg, nil)
}

// redoGateway marks the gateway steps for redo (04 §4.7: the gateway VM
// is gone); the steps rebuild it.
func (c *Controller) redoGateway(ctx context.Context, t *tn) error {
	c.mu.Lock()
	delete(c.verified, t.name)
	c.mu.Unlock()
	return c.A.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		for _, s := range []string{resources.CondGatewayCreated, resources.CondGatewayFirewalled, resources.CondGatewayConfigured, resources.CondProxyVerified} {
			st, err := tx.GetStep(kind, t.name, s)
			if err != nil {
				return err
			}
			st.Kind, st.Name, st.Step = kind, t.name, s
			st.Done, st.FailStreak, st.NextAttemptAtMono = false, 0, 0
			st.LastErrorClass, st.LastError = "", ""
			if err := tx.PutStep(st); err != nil {
				return err
			}
		}
		if err := resetPatrolTx(tx, t.name, true); err != nil {
			return err
		}
		return reconcile.AppendEvent(tx, resources.EvTenantGatewayRecreated, kind, t.name,
			"gateway of "+t.name+" is gone and is rebuilt", map[string]any{"vmid": t.spec.Gateway.VMID})
	})
}

// gwRestart runs `claudam-gw restart-services` (04 §6.6) through the queue
// under op: it changes the gateway, so it is a mutation with fault points.
func (c *Controller) gwRestart(ctx context.Context, t *tn, op string) (*gwapi.RestartOutput, error) {
	vmid := t.spec.Gateway.VMID
	var res guestexec.Result
	tool := c.gwTool(ctx, t)
	err := c.A.Engine.Do(ctx, reconcile.Op{Name: op, Owner: t.owner, ObjectType: "vm", ObjectID: strconv.Itoa(vmid), NoIntent: true,
		Send: func(ctx context.Context) (string, error) {
			var err error
			res, err = c.G.Run(ctx, guestexec.Call{VMID: vmid, Kind: resources.GuestCallGWRestartServices,
				Argv: []string{tool, "restart-services"}})
			return "", err
		}})
	if err != nil {
		return nil, err
	}
	var out gwapi.RestartOutput
	if res.Truncated || json.Unmarshal(res.Stdout, &out) != nil || out.Schema != gwapi.Schema {
		return nil, fmt.Errorf("claudam-gw restart-services output unparseable (exit %d)", res.ExitCode)
	}
	if !out.OK {
		return nil, fmt.Errorf("claudam-gw restart-services: %s", limit(out.Error, 200))
	}
	return &out, nil
}

// ---------- proxy ----------

// proxy judges ProxyHealthy from the patrol's streak of proxy-side
// verdicts (01 §9.4) and records the transitions.
func (h *healthEval) proxy(ctx context.Context) {
	c, t, p := h.c, h.t, h.p
	streak := 0
	if p.GatewayInc == t.spec.Gateway.Incarnation {
		streak = p.ProxyStreak
	}
	ok := streak < resources.ProxyHealthFailuresToFalse
	g := t.spec.Gateway
	details := map[string]any{"proxy": fmt.Sprintf("%s:%d", g.Proxy.Address, g.Proxy.Port), "streak": streak}
	if p.EgressIP != "" {
		details["egressIP"] = p.EgressIP
	}
	if p.Verdict != "" {
		details["verdict"] = p.Verdict
	}
	h.set(resources.CondProxyHealthy, ok, p.ProxyReason, fmt.Sprintf("the proxy failed %d checks in a row: %s", streak, p.ProxyReason), details)
	prev, had := h.prevCond(resources.CondProxyHealthy)
	switch {
	case !ok && (!had || prev.IsTrue()):
		_ = c.event(ctx, resources.EvTenantProxyUnhealthy, t.name, "proxy of "+t.name+" is unhealthy: "+p.ProxyReason, details)
	case ok && had && !prev.IsTrue():
		_ = c.event(ctx, resources.EvTenantProxyRecovered, t.name, "proxy of "+t.name+" recovered", details)
	}
}

// ---------- work VM ----------

func (h *healthEval) work(ctx context.Context) error {
	c, t := h.c, h.t
	a := c.A
	w := t.spec.Work
	cfg, exists, err := a.PVE.VMConfig(ctx, w.VMID)
	if err != nil {
		return err
	}
	if !exists {
		// Only reported, never rebuilt: the tenant's data is on it.
		h.set(resources.CondWorkPower, false, "Missing", fmt.Sprintf("work VM %d is not there", w.VMID), nil)
		if prev, had := h.prevCond(resources.CondWorkPower); !had || prev.Reason != "Missing" {
			_ = c.event(ctx, resources.EvTenantWorkMissing, t.name, "work VM of "+t.name+" is gone", map[string]any{"vmid": w.VMID})
		}
		return nil
	}
	if b, err := a.PVE.Busy(ctx, w.VMID, cfg); err != nil {
		return err
	} else if b != nil || h.bulk {
		h.waitOn(b)
		h.keep(resources.CondWorkPower)
		return nil
	}
	if m, ok := parseOwner(cfg); !ok || m.Tenant != t.name || m.Role != core.MarkerRoleWork || m.Incarnation != w.Incarnation {
		h.set(resources.CondWorkPower, false, "Missing", fmt.Sprintf("VM %d does not carry the work VM's marker", w.VMID), nil)
		h.diff("MarkerMissing", "work marker")
		return nil
	}
	if err := h.workPower(ctx, cfg); err != nil {
		return err
	}
	// Disk limits: not a step input, written back here (04 §4.7).
	want := diskValue(cfg["scsi0"], workLimits(w.DiskLimits))
	drift := normValue("scsi0", cfg["scsi0"]) != normValue("scsi0", want)
	res, lerr := h.correct(ctx, itemWorkLimits, drift, func(ctx context.Context) error {
		return c.setConfig(ctx, t, opHealthWorkLimits, w.VMID, pve.Params{"scsi0": want})
	})
	if drift && (lerr != nil || !res.Corrected) {
		h.diff("DiskLimitsDiffer", "work disk limits")
	}
	h.sizes("work", cfg, w.Sizes)
	return nil
}

// workPower keeps the work VM's power and onboot as spec.work.power says;
// Unmanaged leaves both alone.
func (h *healthEval) workPower(ctx context.Context, cfg map[string]string) error {
	c, t := h.c, h.t
	a := c.A
	w := t.spec.Work
	if w.Power == resources.PowerUnmanaged {
		_, _ = h.correct(ctx, itemWorkPower, false, nil)
		h.set(resources.CondWorkPower, true, "", "", nil)
		return nil
	}
	st, err := a.PVE.VMStatus(ctx, w.VMID)
	if err != nil {
		return err
	}
	running := w.Power == resources.PowerRunning
	onboot := cfg["onboot"] == "1"
	reason, wantStatus, wantOnboot := "ShouldBeRunning", "running", 1
	if !running {
		reason, wantStatus, wantOnboot = "ShouldBeStopped", "stopped", 0
	}
	drift := st.Status != wantStatus || onboot != running
	res, err := h.correct(ctx, itemWorkPower, drift, func(ctx context.Context) error {
		// onboot first: a host reboot in between keeps the declared state.
		if onboot != running {
			if err := c.setConfig(ctx, t, opHealthWorkPower, w.VMID, pve.Params{"onboot": wantOnboot}); err != nil {
				return err
			}
		}
		if st.Status == wantStatus {
			return nil
		}
		if running {
			return c.start(ctx, t, opHealthWorkPower, w.VMID)
		}
		return a.Engine.Do(ctx, reconcile.Op{Name: opHealthWorkPower, Owner: t.owner, ObjectType: "vm", ObjectID: strconv.Itoa(w.VMID), NoIntent: true,
			Send: func(ctx context.Context) (string, error) { return a.PVE.Shutdown(ctx, w.VMID, c.StopTimeout) }})
	})
	h.set(resources.CondWorkPower, !drift || (err == nil && res.Corrected), reason,
		fmt.Sprintf("work VM %d is %s (onboot %v), declared %s", w.VMID, st.Status, onboot, w.Power), nil)
	return nil
}

// ---------- ConfigInSync ----------

// sizes compares cores, memory and the disk size with the declaration;
// a difference is only reported (02 §7.2 SizesChanged).
func (h *healthEval) sizes(role string, cfg map[string]string, s resources.Sizes) {
	if d := baselineDiff(cfg, pve.Params{"cores": s.Cores, "memory": s.MemoryMiB}); len(d) > 0 {
		h.diff("SizesChanged", role+" "+strings.Join(d, ","))
	}
	if diskGiB(cfg["scsi0"]) < s.DiskGiB {
		h.diff("SizesChanged", role+" disk")
	}
}

func (h *healthEval) configInSync(ctx context.Context) {
	ok := len(h.syncDiff) == 0
	var details any
	if !ok {
		details = map[string]any{"diff": h.syncDiff}
	}
	h.set(resources.CondConfigInSync, ok, h.syncReason, "differs from the declaration: "+strings.Join(h.syncDiff, "; "), details)
	if prev, had := h.prevCond(resources.CondConfigInSync); !ok && (!had || prev.IsTrue()) {
		_ = h.c.event(ctx, resources.EvTenantConfigDrift, h.t.name, "configuration of "+h.t.name+" drifted", map[string]any{"diff": h.syncDiff})
	}
}
