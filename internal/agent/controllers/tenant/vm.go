package tenant

import (
	"claudam/internal/agent/capacity"
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"strconv"
	"strings"

	"claudam/internal/agent/executors/pve"
	"claudam/internal/agent/invariants"
	"claudam/internal/agent/vmconf"
	"claudam/internal/core"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
)

// parseOwner reads the ownership marker of a VM config (04 §5.4).
func parseOwner(cfg map[string]string) (core.Marker, bool) {
	return core.ParseMarker(cfg["description"])
}

// ownership is what sits on a tenant's VMID (04 §4.5, the order of the
// checks when the VMID is taken).
type ownership int

const (
	vmAbsent ownership = iota
	vmOurs             // ours, current incarnation
	vmOlder            // ours, older incarnation: delete and rebuild
)

// classify reads the VM on vmid. A locked or busy VM is in progress; a
// VM without our marker, with another role or with a newer incarnation is
// an ownership conflict and is never touched.
func (c *Controller) classify(ctx context.Context, t *tn, vmid int, role string, inc int64) (map[string]string, ownership, core.Marker, error) {
	pc := c.A.PVE
	cfg, exists, err := pc.VMConfig(ctx, vmid)
	if err != nil || !exists {
		return nil, vmAbsent, core.Marker{}, err
	}
	if b, err := pc.Busy(ctx, vmid, cfg); err != nil {
		return nil, vmAbsent, core.Marker{}, err
	} else if b != nil {
		return nil, vmAbsent, core.Marker{}, pve.BusyError(b)
	}
	m, ok := parseOwner(cfg)
	if !ok || m.Tenant != t.name || m.Role != role {
		e := reconcile.Blocked(resources.BlockedOwnershipConflict, "VM %d is not owned by tenant %s (%s)", vmid, t.name, role)
		e.Details = map[string]any{"vmid": vmid}
		return nil, vmAbsent, m, e
	}
	switch {
	case m.Incarnation > inc:
		e := reconcile.Blocked(resources.BlockedOwnershipConflict, "VM %d has incarnation %d, newer than the declared %d", vmid, m.Incarnation, inc)
		e.Details = map[string]any{"vmid": vmid, "incarnation": m.Incarnation}
		return nil, vmAbsent, m, e
	case m.Incarnation < inc:
		return cfg, vmOlder, m, nil
	}
	return cfg, vmOurs, m, nil
}

// destroy stops and deletes one of our VMs after checking invariant 8
// (04 §4.6 steps 2–4 for one VM), then removes its firewall file (step 6).
func (c *Controller) destroy(ctx context.Context, t *tn, vmid int, m core.Marker, specInc int64, absent bool, delOp string) error {
	a := c.A
	if err := invariants.Inv8Delete(invariants.DeleteTarget{What: fmt.Sprintf("VM %d", vmid), Evidence: m.Tenant == t.name,
		Absent: absent, ObjectIncarnation: m.Incarnation, SpecIncarnation: specInc}); err != nil {
		return err
	}
	st, err := a.PVE.VMStatus(ctx, vmid)
	if err != nil {
		return err
	}
	id := strconv.Itoa(vmid)
	if st.Exists && st.Status != "stopped" {
		if err := a.Engine.Do(ctx, reconcile.Op{Name: opDelStop, Owner: t.owner, ObjectType: "vm", ObjectID: id, NoIntent: true,
			Send: func(ctx context.Context) (string, error) { return a.PVE.Shutdown(ctx, vmid, c.StopTimeout) }}); err != nil {
			return err
		}
	}
	if st.Exists {
		if err := a.Engine.Do(ctx, reconcile.Op{Name: delOp, Owner: t.owner, ObjectType: "vm", ObjectID: id, NoIntent: true,
			Send: func(ctx context.Context) (string, error) { return a.PVE.Destroy(ctx, vmid) }}); err != nil {
			return err
		}
	}
	return c.removeFWFile(ctx, t, vmid)
}

// ---------- config values ----------

// The VM config helpers are shared with the access point (vmconf).

// netMAC returns the MAC of a netX value "virtio=<MAC>,bridge=...".
func netMAC(v string) string { return vmconf.NetMAC(v) }

// netValue is a NIC value keeping an existing MAC.
func netValue(old, bridge string, firewall bool) string { return vmconf.NetValue(old, bridge, firewall) }

// diskValue rebuilds a disk value from the existing one.
func diskValue(old string, extra map[string]string) string { return vmconf.DiskValue(old, extra) }

// diskGiB parses the size of a disk value ("size=40G").
func diskGiB(v string) int64 { return capacity.DiskGiB(v) }

// normValue makes two config values comparable.
func normValue(key, v string) string { return vmconf.NormValue(key, v) }

// baselineDiff lists the keys whose value differs from want.
func baselineDiff(cfg map[string]string, want pve.Params, skip ...string) []string {
	return vmconf.BaselineDiff(cfg, want, skip...)
}

// hostIP is the address of a prefix ("10.210.0.2/30" → "10.210.0.2").
func hostIP(prefix string) string {
	if p, err := netip.ParsePrefix(prefix); err == nil {
		return p.Addr().String()
	}
	return prefix
}

// cloudInitEscape URL-encodes sshkeys as the PVE API requires: every byte
// outside the unreserved set as %XX (spaces as %20, never "+").
func cloudInitEscape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch >= 'A' && ch <= 'Z' || ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || ch == '-' || ch == '_' || ch == '.' || ch == '~' {
			b.WriteByte(ch)
			continue
		}
		fmt.Fprintf(&b, "%%%02X", ch)
	}
	return b.String()
}

// ---------- admission (01 §6.7) ----------

// admit evaluates request against every non-template VM on the node but
// the tenant's own VMs in skip, with the capacity policy of HostConfig.
// Only the storages of the request take part in the disk dimension.
func (c *Controller) admit(ctx context.Context, t *tn, skip map[int]bool, request []core.VM) (core.Result, error) {
	hs, err := c.hostSpec(ctx)
	if err != nil {
		return core.Result{}, err
	}
	var storages []string
	for _, r := range request {
		for s := range r.DiskGiB {
			storages = append(storages, s)
		}
	}
	in, err := capacity.Gather(ctx, c.A.PVE, c.A.Threads, hs, t.host, storages, skip)
	if err != nil {
		return core.Result{}, err
	}
	return in.Admit(request), nil
}

// admissionError turns a refused admission into Blocked with the first
// failing dimension's reason (02 §7.2) and the numbers as details.
func admissionError(r core.Result) error {
	sf := r.Shortfalls()
	if len(sf) == 0 {
		return nil
	}
	reason := "InsufficientDisk"
	switch sf[0] {
	case "cpu":
		reason = "InsufficientCPU"
	case "memory":
		reason = "InsufficientMemory"
	}
	e := reconcile.Blocked(reason, "not enough capacity: %s", strings.Join(sf, ", "))
	e.Details = map[string]any{"shortfalls": sf, "cpu": r.CPU, "memory": r.Memory, "storage": r.Storage}
	return e
}

func (t *tn) gwRequest() core.VM {
	s := t.spec.Gateway.Sizes
	return core.VM{Name: "gateway", Cores: s.Cores, MemoryMiB: s.MemoryMiB, DiskGiB: map[string]int64{t.spec.Storage: s.DiskGiB}}
}

func (t *tn) workRequest() core.VM {
	s := t.spec.Work.Sizes
	return core.VM{Name: "work", Cores: s.Cores, MemoryMiB: s.MemoryMiB, DiskGiB: map[string]int64{t.spec.Storage: s.DiskGiB}}
}

// hostSpec reads this node's HostConfig spec.
func (c *Controller) hostSpec(ctx context.Context) (*resources.HostConfigSpec, error) {
	r, err := c.A.DB.GetResource(ctx, resources.KindHostConfig, c.A.Identity().Node)
	if err != nil {
		return nil, fmt.Errorf("host config: %w", err)
	}
	var s resources.HostConfigSpec
	if err := json.Unmarshal(r.SpecBytes, &s); err != nil {
		return nil, err
	}
	return &s, nil
}
