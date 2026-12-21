package tenant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	guestexec "claudam/internal/agent/executors/guest"
	"claudam/internal/agent/executors/pve"
	"claudam/internal/core"
	"claudam/internal/faults"
	"claudam/internal/guest"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
)

// ---------- WorkCreated (04 §4.5, §5.2) ----------

// workLimits are the disk limit keys of scsi0 (key names verified).
func workLimits(l resources.DiskLimitsSpec) map[string]string {
	i := strconv.Itoa
	return map[string]string{
		"iops_rd": i(l.IOPSRead), "iops_wr": i(l.IOPSWrite), "mbps_rd": i(l.MBpsRead), "mbps_wr": i(l.MBpsWrite),
		"iops_rd_max": i(l.BurstIOPSRead), "iops_wr_max": i(l.BurstIOPSWrite),
		"mbps_rd_max": i(l.BurstMBpsRead), "mbps_wr_max": i(l.BurstMBpsWrite),
		"iops_rd_max_length": i(l.BurstSeconds), "iops_wr_max_length": i(l.BurstSeconds),
		"bps_rd_max_length": i(l.BurstSeconds), "bps_wr_max_length": i(l.BurstSeconds),
	}
}

// workBaseline is the work VM config without cipassword (write-only).
func (c *Controller) workBaseline(t *tn, cfg map[string]string) pve.Params {
	w := t.spec.Work
	inner := hostIP(t.spec.Gateway.InnerAddress)
	onboot := 1
	if w.Power == resources.PowerStopped {
		onboot = 0
	}
	// The delivered marker (04 §7.4) matches the baseline too.
	desc := t.workMarker()
	if m, ok := core.ParseMarker(cfg["description"]); ok && m.Delivered == w.Incarnation &&
		cfg["description"] == m.Family.DeliveredWorkMarker(t.name, w.Incarnation) {
		desc = t.names.DeliveredWorkMarker(t.name, w.Incarnation)
	}
	// The name is the VM's hostname in cloud-init, and the instance id
	// depends on it: a work VM is never renamed, so either family's name
	// and tag match (08 rule 3.5). Created VMs get the host's family.
	name, tags := t.names.WorkVMName(t.name), t.names.PoolWork()
	for _, f := range t.names.Families() {
		if cfg["name"] == f.WorkVMName(t.name) && cfg["tags"] == f.PoolWork() {
			name, tags = cfg["name"], cfg["tags"]
		}
	}
	return pve.Params{
		"name": name, "description": desc, "tags": tags,
		"cores": w.Sizes.Cores, "sockets": 1, "cpu": "x86-64-v3", "memory": w.Sizes.MemoryMiB, "balloon": 0,
		"ostype": "l26", "scsihw": "virtio-scsi-single", "scsi0": diskValue(cfg["scsi0"], workLimits(w.DiskLimits)),
		"boot": "order=scsi0", "net0": netValue(cfg["net0"], t.spec.Network.VNet, false), "agent": "enabled=1",
		"onboot": onboot, "startup": "order=20", "allow-ksm": 0, "serial0": "socket", "vga": "serial0",
		"ciuser": "root", "sshkeys": cloudInitEscape(w.PlatformPublicKey),
		"ipconfig0": "ip=" + w.Address + ",gw=" + inner, "nameserver": inner, "ciupgrade": 0,
	}
}

func (c *Controller) checkWorkCreated(ctx context.Context, t *tn) (bool, error) {
	w := t.spec.Work
	cfg, own, _, err := c.classify(ctx, t, w.VMID, core.MarkerRoleWork, w.Incarnation)
	if err != nil || own != vmOurs {
		return false, err
	}
	if diskGiB(cfg["scsi0"]) < w.Sizes.DiskGiB {
		return false, nil
	}
	if !c.passwordSet(ctx, t) {
		return false, nil
	}
	return len(baselineDiff(cfg, c.workBaseline(t, cfg))) == 0, nil
}

// passwordSet reports whether the declared password hash was written to
// this incarnation (cipassword cannot be read back).
func (c *Controller) passwordSet(ctx context.Context, t *tn) bool {
	inf, err := c.loadInfo(ctx, t.name)
	return err == nil && inf.PasswordInc == t.spec.Work.Incarnation && inf.PasswordVersion == t.spec.Work.RootPasswordHash.Version
}

func (c *Controller) applyWorkCreated(ctx context.Context, t *tn) error {
	a := c.A
	w := t.spec.Work
	cfg, own, m, err := c.classify(ctx, t, w.VMID, core.MarkerRoleWork, w.Incarnation)
	if err != nil {
		return err
	}
	if own == vmOlder {
		// Reinstall: tenant data is wiped, so it passes the delete quota
		// first (04 §4.6).
		if err := c.takeQuota(ctx, t, quotaReset); err != nil {
			return err
		}
		a.Log().Info("reinstalling work VM", "tenant", t.name, "from", m.Incarnation, "to", w.Incarnation)
		if err := c.destroy(ctx, t, w.VMID, m, w.Incarnation, false, opDelWork); err != nil {
			return err
		}
		own = vmAbsent
	}
	if own == vmAbsent {
		if cfg, err = c.clone(ctx, t, w.VMID, t.spec.Templates.Work, resources.RoleWork, opWorkClone,
			t.names.WorkVMName(t.name), t.workMarker(), t.names.PoolWork(), w.Incarnation, t.workRequest()); err != nil {
			return err
		}
		if err := c.updateInfo(ctx, t.name, func(inf *info) { inf.WorkTemplate = t.spec.Templates.Work }); err != nil {
			return err
		}
	}
	if diskGiB(cfg["scsi0"]) < w.Sizes.DiskGiB {
		size := strconv.FormatInt(w.Sizes.DiskGiB, 10) + "G"
		if err := a.Engine.Do(ctx, reconcile.Op{Name: opWorkResize, Owner: t.owner, ObjectType: "vm", ObjectID: strconv.Itoa(w.VMID), NoIntent: true,
			Send: func(ctx context.Context) (string, error) { return a.PVE.Resize(ctx, w.VMID, "scsi0", size) }}); err != nil {
			if errors.Is(err, reconcile.ErrTaskFailed) {
				return reconcile.Wrap(reconcile.ClassTransient, "CloneFailed", err)
			}
			return err
		}
		if cfg, _, err = a.PVE.VMConfig(ctx, w.VMID); err != nil {
			return err
		}
	}
	want := c.workBaseline(t, cfg)
	if len(baselineDiff(cfg, want)) == 0 && c.passwordSet(ctx, t) {
		return nil
	}
	var hash resources.PasswordHashData
	if err := a.SecretData(ctx, w.RootPasswordHash, &hash); err != nil {
		return reconcile.Transient("WaitingForSecret", "root password hash %s: %v", secretLabel(w.RootPasswordHash), err)
	}
	if !strings.HasPrefix(hash.Hash, "$6$") {
		return reconcile.Final("WaitingForSecret", "root password secret %s is not a SHA-512 crypt hash", secretLabel(w.RootPasswordHash))
	}
	// A $6$ hash is stored as is, not hashed again (verified, 04 §4.5).
	want["cipassword"] = hash.Hash
	if err := c.setConfig(ctx, t, opWorkConfig, w.VMID, want); err != nil {
		return err
	}
	return c.updateInfo(ctx, t.name, func(inf *info) {
		inf.PasswordInc, inf.PasswordVersion = w.Incarnation, w.RootPasswordHash.Version
	})
}

// ---------- WorkBooted (04 §7.2) ----------

// delivered reports whether the current work incarnation was delivered:
// from then on the agent does not call its Guest Agent (01 §5.5).
func (c *Controller) delivered(ctx context.Context, t *tn) bool {
	inf, err := c.loadInfo(ctx, t.name)
	return err == nil && inf.WorkDeliveredInc >= t.spec.Work.Incarnation
}

func (c *Controller) checkBooted(ctx context.Context, t *tn) (bool, error) {
	if c.delivered(ctx, t) {
		return true, nil
	}
	c.mu.Lock()
	ok := c.booted[t.name] == t.spec.Work.Incarnation
	c.mu.Unlock()
	return ok, nil
}

func (c *Controller) applyBooted(ctx context.Context, t *tn) error {
	vmid := t.spec.Work.VMID
	if _, own, _, err := c.classify(ctx, t, vmid, core.MarkerRoleWork, t.spec.Work.Incarnation); err != nil {
		return err
	} else if own != vmOurs {
		return reconcile.InProgress("work VM %d is not there yet", vmid)
	}
	if err := c.start(ctx, t, opWorkStart, vmid); err != nil {
		if errors.Is(err, reconcile.ErrTaskFailed) {
			return reconcile.Wrap(reconcile.ClassTransient, "StartFailed", err)
		}
		return err
	}
	if err := c.G.WaitReady(ctx, vmid, c.GuestWaitWork); err != nil {
		return guestTimeout(err)
	}
	// cloud-init's first boot: a read-only wait, not in the queue.
	res, err := c.G.Run(ctx, guestexec.Call{VMID: vmid, Kind: resources.GuestCallCloudInitWait,
		Argv: CloudInitWaitArgv})
	if err != nil {
		return guestTimeout(err)
	}
	if err := cloudInitDone(res.ExitCode, res.Stdout); err != nil {
		return err
	}
	c.mu.Lock()
	c.booted[t.name] = t.spec.Work.Incarnation
	c.mu.Unlock()
	return nil
}

// CloudInitWaitArgv waits for cloud-init's first boot (04 §7.2).
var CloudInitWaitArgv = []string{"cloud-init", "status", "--wait", "--long", "--format", "json"}

// cloudInitDone judges `cloud-init status` (04 §7.2): exit 0 passes; exit
// 2 ("recoverable errors") passes only when cloud-init is done with no
// errors and every recoverable error is a deprecation. PVE's user-data
// writes ciuser as the deprecated string form of "user:", so Ubuntu's
// cloud-init always exits 2 on our clones (07 §2.1). The message names
// the exit code and categories only, not the entries.
func cloudInitDone(exit int, stdout []byte) error {
	if exit == 0 {
		return nil
	}
	fail := func(what string) error {
		return reconcile.Transient("StartFailed", "cloud-init status exited %d: %s", exit, what)
	}
	if exit != 2 {
		return fail(firstLine(string(stdout)))
	}
	// --wait prints progress dots before the JSON.
	i := bytes.IndexByte(stdout, '{')
	if i < 0 {
		return fail("no JSON status")
	}
	type stage struct {
		Errors            []any               `json:"errors"`
		RecoverableErrors map[string][]string `json:"recoverable_errors"`
	}
	var st struct {
		Status string `json:"status"`
		stage
	}
	var all map[string]json.RawMessage
	if json.Unmarshal(stdout[i:], &st) != nil || json.Unmarshal(stdout[i:], &all) != nil {
		return fail("unreadable JSON status")
	}
	if st.Status != "done" {
		return fail("status " + st.Status)
	}
	stages := []stage{st.stage}
	for _, name := range []string{"init-local", "init", "modules-config", "modules-final"} {
		var sg stage
		if raw, ok := all[name]; ok && json.Unmarshal(raw, &sg) != nil {
			return fail("unreadable JSON status")
		}
		stages = append(stages, sg)
	}
	var bad []string
	for _, sg := range stages {
		if len(sg.Errors) > 0 {
			return fail("errors reported")
		}
		for cat, list := range sg.RecoverableErrors {
			if cat != "DEPRECATED" && len(list) > 0 && !slices.Contains(bad, cat) {
				bad = append(bad, cat)
			}
		}
	}
	if len(bad) > 0 {
		slices.Sort(bad)
		return fail("recoverable errors " + strings.Join(bad, ", "))
	}
	return nil
}

// ---------- WorkVerified (04 §7.3) ----------

func (c *Controller) checkProbe(ctx context.Context, t *tn) (bool, error) {
	inf, err := c.loadInfo(ctx, t.name)
	if err != nil {
		return false, err
	}
	return inf.WorkDeliveredInc >= t.spec.Work.Incarnation || inf.ProbeInc == t.spec.Work.Incarnation, nil
}

func (c *Controller) applyProbe(ctx context.Context, t *tn) error {
	inf, err := c.loadInfo(ctx, t.name)
	if err != nil {
		return err
	}
	if inf.EgressIP == "" {
		return reconcile.Transient("ProbeFailed", "the gateway's egress IP is not known yet")
	}
	r, ok, err := c.probeWork(ctx, t, inf, opWorkProbe, inf.WorkDeliveredInc >= t.spec.Work.Incarnation)
	if errors.Is(err, errProbeOutput) {
		return reconcile.Transient("ProbeFailed", "%v", err)
	}
	if err != nil {
		if reconcile.ReasonOf(err) == "GuestTimeout" {
			return reconcile.Transient("ProbeTimeout", "%v", err)
		}
		return err
	}
	if !ok {
		failed := probeFailures(r)
		if hb := r.Checks["httpsByName"]; !hb.OK && len(hb.IPs) > 0 {
			for _, ip := range hb.IPs {
				if ip != inf.EgressIP {
					return reconcile.Transient("EgressMismatch", "the work VM leaves as %s, not %s", ip, inf.EgressIP)
				}
			}
		}
		e := reconcile.Transient("ProbeFailed", "probe checks failed: %s", strings.Join(failed, ", "))
		e.Details = map[string]any{"failed": failed}
		return e
	}
	keys := make([]string, 0, len(r.SSHHostKeys))
	for _, k := range r.SSHHostKeys {
		keys = append(keys, k.Type+" "+k.Key)
	}
	probe := rawJSON(r.Checks)
	return c.updateInfo(ctx, t.name, func(inf *info) {
		inf.SSHHostKeys, inf.Probe, inf.ProbeInc = keys, probe, t.spec.Work.Incarnation
	})
}

// errProbeOutput: the probe answered something it does not print.
var errProbeOutput = errors.New("probe output")

// probeWork runs the acceptance probe (04 §7.3) in the work VM, for
// WorkVerified and again after the install (op names the fault points).
// A failed call is returned as is; an unreadable answer is errProbeOutput.
func (c *Controller) probeWork(ctx context.Context, t *tn, inf *info, op string, delivered bool) (guest.WorkProbeResult, bool, error) {
	pingAllowed := c.icmpEgress(ctx, t)
	script, err := guest.WorkProbe(guest.WorkProbeParams{ExpectIP: inf.EgressIP, GwoutGW: core.GwoutGateway(t.host),
		PlatGW: core.PlatGateway(t.host), RelayPort: t.spec.Gateway.Relay.Port, PingAllowed: pingAllowed})
	if err != nil {
		return guest.WorkProbeResult{}, false, reconcile.Final("ProbeFailed", "%v", err)
	}
	faults.Point(op + ":pre")
	res, err := c.G.Run(ctx, guestexec.Call{VMID: t.spec.Work.VMID, Kind: resources.GuestCallWorkProbe, Argv: []string{"/bin/sh", "-s"},
		Stdin: script, DeliveredWork: delivered})
	faults.Point(op + ":done")
	if err != nil {
		return guest.WorkProbeResult{}, false, err
	}
	if res.Truncated {
		return guest.WorkProbeResult{}, false, fmt.Errorf("%w over the limit", errProbeOutput)
	}
	r, ok, perr := guest.ParseWorkProbe(res.Stdout, pingAllowed)
	if perr != nil {
		return r, false, fmt.Errorf("%w: %v", errProbeOutput, perr)
	}
	return r, ok, nil
}

// probeFailures names the probe checks that did not pass.
func probeFailures(r guest.WorkProbeResult) []string {
	var failed []string
	for _, ch := range r.Required {
		if !r.Checks[ch].OK {
			failed = append(failed, ch)
		}
	}
	return failed
}
