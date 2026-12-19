package accesspoint

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"claudam/internal/agent/capacity"
	guestexec "claudam/internal/agent/executors/guest"
	"claudam/internal/agent/executors/host"
	"claudam/internal/agent/vmconf"
	"claudam/internal/guest/apapi"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
)

// Health items of the flapping protection (04 §14.7).
const (
	itemVM       = "ap.vm"
	itemPower    = "ap.power"
	itemServices = "ap.services"
	itemConfig   = "ap.config"
	itemFirewall = "ap.firewall"
	itemForward  = "ap.forward"
)

// healthEval is one pass over the access point's health (04 §14.6).
type healthEval struct {
	c       *Controller
	p       *ap
	prev    []resources.Condition
	now     string
	allowed bool // corrections may run (not paused, not halted)
	pat     *patrol
	bulk    bool

	conds []resources.Condition
	busy  *resources.VMBusy
	// redo: the VM is gone and the steps were marked for redo.
	redo bool
	// running: the access point of this incarnation runs (for accounts).
	running    bool
	syncReason string
	syncDiff   []string
}

// health evaluates the health conditions but AccountsInSync (added by the
// accounts pass). allDone: all four steps are done; with only the first
// three (the forward waits for the switches) the VM is still looked at so
// the accounts know whether it runs, but no condition is kept.
func (c *Controller) health(ctx context.Context, p *ap, prev *resources.AccessPointStatus, allDone bool) (*healthEval, error) {
	a := c.A
	pat, err := c.loadPatrol(ctx, p.name)
	if err != nil {
		return nil, err
	}
	h := &healthEval{c: c, p: p, prev: prev.Conditions, now: c.now(), pat: pat,
		allowed: !a.Paused() && a.Engine.Halted() == nil}
	if !allDone {
		// Only whether it runs, for the accounts: no condition is kept and
		// nothing is corrected while a step is not done.
		cfg, err := c.ours(ctx, p)
		if err != nil || cfg == nil {
			return h, err
		}
		if busy, err := a.PVE.InProgress(ctx, p.spec.VMID, cfg); err != nil || busy {
			return h, err
		}
		st, err := a.PVE.VMStatus(ctx, p.spec.VMID)
		if err != nil {
			return h, err
		}
		h.running = st.Status == "running"
		return h, nil
	}
	if h.bulk, err = c.guestsBulkPending(ctx); err != nil {
		return nil, err
	}
	if err := h.vm(ctx); err != nil || h.redo {
		return h, err
	}
	if err := h.forward(ctx); err != nil {
		return h, err
	}
	h.reachable()
	h.configInSync()
	return h, nil
}

// guestsBulkPending: PVE itself starts or stops all guests (04 §4.7).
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

func (h *healthEval) correct(ctx context.Context, item string, drift bool, fix func(ctx context.Context) error) (reconcile.HealthResult, error) {
	if !drift {
		fix = nil
	} else if fix != nil {
		inner := fix
		fix = func(ctx context.Context) error {
			if !h.allowed {
				return reconcile.ErrPaused
			}
			return inner(ctx)
		}
	}
	res, err := h.c.A.Engine.Correct(ctx, kind, h.p.name, item, drift, fix)
	if err != nil && !errors.Is(err, reconcile.ErrPaused) {
		h.c.A.Log().Warn("health correction failed", "accessPoint", h.p.name, "item", item, "err", err)
	}
	return res, err
}

func (h *healthEval) set(typ string, ok bool, reason, msg string, details any) {
	cd := resources.Condition{Type: typ, Class: resources.ClassHealth, ObservedGeneration: h.p.gen,
		Status: resources.CondTrue, Reason: resources.ReasonHealthy}
	if !ok {
		cd.Status, cd.Reason, cd.Message = resources.CondFalse, reason, msg
	}
	if details != nil {
		cd.Details = rawJSON(details)
	}
	h.conds = append(h.conds, withTransition(cd, h.prev, h.now))
}

// keep carries the previous value over (locked or busy VM, 04 §4.7).
func (h *healthEval) keep(typ string) {
	for _, p := range h.prev {
		if p.Type == typ {
			p.ObservedGeneration = h.p.gen
			h.conds = append(h.conds, p)
			return
		}
	}
	h.set(typ, true, "", "", nil)
}

func (h *healthEval) diff(reason, what string) {
	if h.syncReason == "" {
		h.syncReason = reason
	}
	h.syncDiff = append(h.syncDiff, what)
}

func flapReason(res reconcile.HealthResult, reason string) string {
	if res.Flapping {
		return resources.ReasonFlapping
	}
	return reason
}

// ---------- the VM ----------

func (h *healthEval) vm(ctx context.Context) error {
	c, p := h.c, h.p
	a := c.A
	vmid := p.spec.VMID
	cfg, exists, err := a.PVE.VMConfig(ctx, vmid)
	if err != nil {
		return err
	}
	if !exists {
		res, err := h.correct(ctx, itemVM, true, func(ctx context.Context) error { return c.redo(ctx, p) })
		if err == nil && res.Corrected {
			h.redo = true
			return nil
		}
		h.set(resources.CondAccessPointRunning, false, flapReason(res, "Missing"), fmt.Sprintf("access point VM %d is not there", vmid), nil)
		h.keep(resources.CondAccessPointHealthy)
		return nil
	}
	if b, err := a.PVE.Busy(ctx, vmid, cfg); err != nil {
		return err
	} else if b != nil || h.bulk {
		if b != nil && h.busy == nil {
			h.busy = b
		}
		h.keep(resources.CondAccessPointRunning)
		h.keep(resources.CondAccessPointHealthy)
		return nil
	}
	if m, ok := apMarker(cfg); !ok || m.Incarnation != p.spec.Incarnation {
		// Someone else's VM on our VMID: never touched (invariant 8).
		h.set(resources.CondAccessPointRunning, false, "Missing", fmt.Sprintf("VM %d does not carry the access point's marker", vmid), nil)
		h.keep(resources.CondAccessPointHealthy)
		h.diff("MarkerMissing", "access point marker")
		return nil
	}
	_, _ = h.correct(ctx, itemVM, false, nil)
	st, err := a.PVE.VMStatus(ctx, vmid)
	if err != nil {
		return err
	}
	if st.Status != "running" {
		res, err := h.correct(ctx, itemPower, true, func(ctx context.Context) error {
			if err := c.start(ctx, p, opHealthStart); err != nil {
				return err
			}
			c.resetPatrol(ctx, p.name)
			return c.event(ctx, resources.EvAccessPointRestarted, p.name, "the access point was stopped and is started again",
				map[string]any{"vmid": vmid, "what": "vm"})
		})
		h.running = err == nil && res.Corrected
		h.set(resources.CondAccessPointRunning, h.running, flapReason(res, "Stopped"), fmt.Sprintf("access point VM %d is %s", vmid, st.Status), nil)
		h.keep(resources.CondAccessPointHealthy)
	} else {
		_, _ = h.correct(ctx, itemPower, false, nil)
		h.running = true
		h.set(resources.CondAccessPointRunning, true, "", "", nil)
		h.services(ctx, cfg, time.Duration(st.Uptime)*time.Second)
	}
	// The VM firewall (AccessPointFirewalled).
	fwOK, err := c.checkFirewall(ctx, p)
	if errors.Is(err, errGone) {
		return nil // gone during this pass: the next one finds it missing
	}
	if err != nil {
		return err
	}
	res, ferr := h.correct(ctx, itemFirewall, !fwOK, func(ctx context.Context) error {
		if err := c.writeFirewall(ctx, p, opHealthFW); err != nil {
			return err
		}
		return c.event(ctx, resources.EvAccessPointReconfigured, p.name, "the access point's VM firewall was written back",
			map[string]any{"vmid": vmid, "what": "firewall"})
	})
	if !fwOK && (ferr != nil || !res.Corrected) {
		h.diff("FirewallRulesChanged", "access point firewall")
	}
	s := p.spec.Sizes
	if d := vmconf.BaselineDiff(cfg, map[string]any{"cores": s.Cores, "memory": s.MemoryMiB}); len(d) > 0 {
		h.diff("SizesChanged", "access point "+strings.Join(d, ","))
	}
	if capacity.DiskGiB(cfg["scsi0"]) < s.DiskGiB {
		h.diff("SizesChanged", "access point disk")
	}
	return nil
}

// services judges AccessPointHealthy from the last `claudam-ap status` of the
// patrol (04 §14.6). uptime is the VM's, from PVE.
func (h *healthEval) services(ctx context.Context, cfg map[string]string, uptime time.Duration) {
	c, p, pat := h.c, h.p, h.pat
	vmid := p.spec.VMID
	if pat.Inc != p.spec.Incarnation || !pat.StatusRead {
		// Not read since (re)configured: the step's own check was the
		// last word.
		h.set(resources.CondAccessPointHealthy, true, "", "", nil)
		return
	}
	if pat.StatusErr != "" {
		h.set(resources.CondAccessPointHealthy, false, pat.StatusErr, pat.StatusMsg, nil)
		return
	}
	// Only the groups to be in effect and written with the current digest
	// count (04 §14.6): one being revoked is the account pass's, and must
	// never be started again here.
	views, err := c.accountViews(ctx, p)
	if err != nil {
		h.keep(resources.CondAccessPointHealthy)
		return
	}
	ids, ports := lookedAfter(views, pat.Accounts)
	down := downOf(pat.Down, ids, ports)
	if len(down) > 0 && uptime < resources.GatewayServicesGrace {
		h.keep(resources.CondAccessPointHealthy)
		c.markStale(ctx, p.name)
		return
	}
	if len(down) > 0 {
		res, err := h.correct(ctx, itemServices, true, func(ctx context.Context) error {
			if _, err := c.apRestart(ctx, p, ids); err != nil {
				return err
			}
			c.resetPatrol(ctx, p.name)
			return c.event(ctx, resources.EvAccessPointRestarted, p.name, "services of the access point were restarted",
				map[string]any{"vmid": vmid, "what": "services", "down": down, "tenants": downTenants(down)})
		})
		if err != nil || !res.Corrected {
			h.set(resources.CondAccessPointHealthy, false, flapReason(res, "ServiceDown"), "not running: "+strings.Join(down, ", "),
				map[string]any{"down": down})
			return
		}
	} else {
		_, _ = h.correct(ctx, itemServices, false, nil)
	}
	want, err := c.applyInput(p, cfg)
	if err != nil {
		h.set(resources.CondAccessPointHealthy, false, "ConfigDrifted", err.Error(), nil)
		return
	}
	drifted := pat.ConfigDigest != want.ConfigDigest
	if !drifted && pat.FilesIntact {
		_, _ = h.correct(ctx, itemConfig, false, nil)
		h.set(resources.CondAccessPointHealthy, true, "", "", nil)
		return
	}
	reason, msg := "FilesModified", "files rendered by claudam-ap were changed"
	if drifted {
		reason, msg = "ConfigDrifted", "the access point's config digest differs from the declared one"
	}
	res, err := h.correct(ctx, itemConfig, true, func(ctx context.Context) error {
		if err := c.configure(ctx, p, opHealthStart, opHealthApply); err != nil {
			return err
		}
		c.resetPatrol(ctx, p.name)
		return c.event(ctx, resources.EvAccessPointReconfigured, p.name, "the access point was configured again",
			map[string]any{"vmid": vmid, "what": "config", "reason": reason})
	})
	h.set(resources.CondAccessPointHealthy, err == nil && res.Corrected, flapReason(res, reason), msg, nil)
}

// lookedAfter are the groups whose sshd the health check looks after (04
// §14.6): to be in effect and written with the current digest, the same
// ones SSHReachable probes; with their ports, for the listeners.
func lookedAfter(views []acctView, written map[string]apapi.AccountState) ([]string, map[string]bool) {
	ids := []string{}
	ports := map[string]bool{}
	for _, v := range views {
		s, ok := written[v.acc.Tenant]
		if !ok || v.inactive != "" || v.digest == "" || s.Digest != v.digest {
			continue
		}
		ids = append(ids, v.acc.Tenant)
		if v.port > 0 {
			ports[strconv.Itoa(v.port)] = true
		}
	}
	sort.Strings(ids)
	return ids, ports
}

// downOf keeps from a reading's down list what the health check acts on:
// nftables, chronyd, and the sshd and listener of the looked-after groups.
func downOf(down, ids []string, ports map[string]bool) []string {
	out := []string{}
	for _, d := range down {
		switch {
		case strings.HasPrefix(d, "sshd."):
			if slices.Contains(ids, strings.TrimPrefix(d, "sshd.")) {
				out = append(out, d)
			}
		case strings.HasPrefix(d, "listener "):
			k := strings.TrimPrefix(d, "listener ")
			if i := strings.LastIndex(k, ":"); i >= 0 {
				k = k[i+1:]
			}
			if ports[k] {
				out = append(out, d)
			}
		default:
			out = append(out, d)
		}
	}
	return out
}

// downTenants lists the groups whose sshd is among the services down.
func downTenants(down []string) []string {
	var out []string
	for _, d := range down {
		if id, ok := strings.CutPrefix(d, "sshd."); ok {
			out = append(out, id)
		}
	}
	return out
}

// redo marks the first three steps for redo: the VM is gone (04 §14.6).
func (c *Controller) redo(ctx context.Context, p *ap) error {
	return c.A.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		for _, s := range []string{resources.CondAccessPointCreated, resources.CondAccessPointFirewalled, resources.CondAccessPointConfigured} {
			st, err := tx.GetStep(kind, p.name, s)
			if err != nil {
				return err
			}
			st.Kind, st.Name, st.Step = kind, p.name, s
			st.Done, st.FailStreak, st.NextAttemptAtMono = false, 0, 0
			st.LastErrorClass, st.LastError = "", ""
			if err := tx.PutStep(st); err != nil {
				return err
			}
		}
		if err := resetPatrolTx(tx, p.name, true); err != nil {
			return err
		}
		return reconcile.AppendEvent(tx, resources.EvAccessPointRecreated, kind, p.name,
			"the access point is gone and is rebuilt", map[string]any{"vmid": p.spec.VMID})
	})
}

// apRestart runs `claudam-ap restart-services` through the queue for the
// looked-after groups (04 §14.6): it changes the access point, so it is a
// mutation with fault points.
func (c *Controller) apRestart(ctx context.Context, p *ap, tenants []string) (*apapi.RestartOutput, error) {
	vmid := p.spec.VMID
	stdin, err := apapi.MarshalInput(apapi.RestartInput{Schema: apapi.Schema, Tenants: tenants})
	if err != nil {
		return nil, err
	}
	var res guestexec.Result
	var out apapi.RestartOutput
	err = c.A.Engine.Do(ctx, reconcile.Op{Name: opHealthRestart, Owner: p.owner, ObjectType: "vm", ObjectID: strconv.Itoa(vmid), NoIntent: true,
		Send: func(ctx context.Context) (string, error) {
			var err error
			res, err = c.apTool(ctx, p, resources.GuestCallAPRestartServices, []string{"restart-services"}, stdin, &out)
			return "", err
		}})
	if err != nil {
		return nil, err
	}
	if res.Truncated || out.Schema != apapi.Schema {
		return nil, fmt.Errorf("claudam-ap restart-services output unparseable (exit %d)", res.ExitCode)
	}
	if !out.OK || res.ExitCode != 0 {
		return nil, fmt.Errorf("claudam-ap restart-services exited %d: %s", res.ExitCode, firstLine(out.Error))
	}
	return &out, nil
}

// ---------- the port forward ----------

func (h *healthEval) forward(ctx context.Context) error {
	c, p := h.c, h.p
	ok, fs, err := c.forwardInSync(ctx, p)
	if err != nil {
		return err
	}
	st, diff := fs.own, fs.diff
	if ok {
		_, _ = h.correct(ctx, itemForward, false, nil)
		h.set(resources.CondPortForwardInSync, true, "", "", nil)
		return nil
	}
	reason := "Modified"
	if !st.Present() || st.Chain == nil || st.Hooks == 0 {
		reason = "Missing"
	}
	if vals, on := host.Forwarding(c.A.Paths(), p.id.WANBridge, p.names); !on {
		// Not written while a forwarding switch is off (04 §14.4).
		h.set(resources.CondPortForwardInSync, false, reason,
			"port forward "+strings.Join(diff, "; ")+"; not written back: forwarding switches are not 1",
			map[string]any{"diff": diff, "forwarding": vals})
		return nil
	}
	res, err := h.correct(ctx, itemForward, true, func(ctx context.Context) error {
		if err := c.writeForward(ctx, p, opHealthDNAT); err != nil {
			return err
		}
		return c.event(ctx, resources.EvAccessForwardRestored, p.name, "the access point's port forward was written back",
			map[string]any{"diff": diff})
	})
	h.set(resources.CondPortForwardInSync, err == nil && res.Corrected, flapReason(res, reason),
		"port forward "+strings.Join(diff, "; "), map[string]any{"diff": diff})
	return nil
}

// ---------- SSHReachable ----------

// reachable reports the host-side probes of the patrol (04 §14.6).
func (h *healthEval) reachable() {
	pat := h.pat
	fails := map[string]int{}
	reason := ""
	ids := make([]string, 0, len(pat.Probes))
	for id := range pat.Probes {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		pr := pat.Probes[id]
		if pr.Fails < resources.AccessProbeFailsToFalse {
			continue
		}
		fails[id] = pr.Fails
		if pr.Reason == "HostKeyMismatch" {
			reason = "HostKeyMismatch"
		} else if reason == "" {
			reason = "Unreachable"
		}
	}
	if len(fails) == 0 {
		h.set(resources.CondSSHReachable, true, "", "", nil)
		return
	}
	bad := make([]string, 0, len(fails))
	for id := range fails {
		bad = append(bad, id)
	}
	slices.Sort(bad)
	h.set(resources.CondSSHReachable, false, reason, "sshd not reachable from the host for "+strings.Join(bad, ", "),
		map[string]any{"tenants": fails})
}

// ---------- ConfigInSync ----------

func (h *healthEval) configInSync() {
	ok := len(h.syncDiff) == 0
	var details any
	if !ok {
		details = map[string]any{"diff": h.syncDiff}
	}
	h.set(resources.CondConfigInSync, ok, h.syncReason, "differs from the declaration: "+strings.Join(h.syncDiff, "; "), details)
}

// insertAccounts puts AccountsInSync before ConfigInSync (02 §10.4); with
// no evaluation this pass the previous one is kept.
func insertAccounts(health []resources.Condition, acc *resources.Condition, prev *resources.AccessPointStatus, gen int64, now string) []resources.Condition {
	var cd resources.Condition
	switch {
	case acc != nil:
		cd = *acc
	default:
		cd = resources.Condition{Type: resources.CondAccountsInSync, Class: resources.ClassHealth, Status: resources.CondTrue,
			Reason: resources.ReasonHealthy, ObservedGeneration: gen}
		for _, p := range prev.Conditions {
			if p.Type == resources.CondAccountsInSync {
				cd = p
			}
		}
		cd.ObservedGeneration = gen
		cd = withTransition(cd, prev.Conditions, now)
	}
	out := make([]resources.Condition, 0, len(health)+1)
	for _, c := range health {
		if c.Type == resources.CondConfigInSync {
			out = append(out, cd)
		}
		out = append(out, c)
	}
	if len(out) == len(health) {
		out = append(out, cd)
	}
	return out
}
