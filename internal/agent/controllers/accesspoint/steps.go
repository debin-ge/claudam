package accesspoint

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	guestexec "claudam/internal/agent/executors/guest"
	"claudam/internal/agent/executors/host"
	"claudam/internal/agent/executors/pve"
	"claudam/internal/agent/invariants"
	"claudam/internal/agent/vmconf"
	"claudam/internal/agent/vmfw"
	"claudam/internal/core"
	"claudam/internal/guest/apapi"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
)

// steps are the four step conditions of 04 §14.3, in order.
func (c *Controller) steps(p *ap) []reconcile.Step {
	return []reconcile.Step{
		{Type: resources.CondAccessPointCreated, InputsDigest: p.digests[resources.CondAccessPointCreated],
			Check: func(ctx context.Context) (bool, error) { return c.checkCreated(ctx, p) },
			Apply: func(ctx context.Context) error { return c.applyCreated(ctx, p) }},
		{Type: resources.CondAccessPointFirewalled, InputsDigest: p.digests[resources.CondAccessPointFirewalled],
			Check: func(ctx context.Context) (bool, error) { return c.checkFirewall(ctx, p) },
			Apply: func(ctx context.Context) error { return c.writeFirewall(ctx, p, opFW) }},
		{Type: resources.CondAccessPointConfigured, InputsDigest: p.digests[resources.CondAccessPointConfigured],
			Check: func(ctx context.Context) (bool, error) { return c.checkConfigured(ctx, p) },
			Apply: func(ctx context.Context) error {
				if err := c.configure(ctx, p, opStart, opApply); err != nil {
					return err
				}
				// What the patrol read belongs to the old config (04 §14.6).
				c.resetPatrol(ctx, p.name)
				return nil
			}},
		{Type: resources.CondAccessPointForwarded, InputsDigest: p.digests[resources.CondAccessPointForwarded],
			Check: func(ctx context.Context) (bool, error) { return c.checkForward(ctx, p) },
			Apply: func(ctx context.Context) error { return c.writeForward(ctx, p, opDNAT) }},
	}
}

// ---------- the VM (04 §14.1, §14.3 AccessPointCreated) ----------

// ownership is what sits on the access point's VMID.
type ownership int

const (
	vmAbsent ownership = iota
	vmOurs             // ours, current incarnation
	vmOlder            // ours, older incarnation: delete and rebuild
)

// apMarker reads the access point marker of a VM config.
func apMarker(cfg map[string]string) (core.Marker, bool) {
	m, ok := core.ParseMarker(cfg["description"])
	if !ok || !m.Platform || m.Role != core.MarkerRoleAccess || m.Tenant != "" || m.Template != "" {
		return core.Marker{}, false
	}
	return m, true
}

// classify reads the VM on the access point's VMID (04 §14.3 with 04
// §4.5): a locked or busy VM is in progress; one without the access point
// marker or with a newer incarnation is an ownership conflict and is never
// touched.
func (c *Controller) classify(ctx context.Context, p *ap) (map[string]string, ownership, core.Marker, error) {
	pc := c.A.PVE
	vmid := p.spec.VMID
	cfg, exists, err := pc.VMConfig(ctx, vmid)
	if err != nil || !exists {
		return nil, vmAbsent, core.Marker{}, err
	}
	if b, err := pc.Busy(ctx, vmid, cfg); err != nil {
		return nil, vmAbsent, core.Marker{}, err
	} else if b != nil {
		return nil, vmAbsent, core.Marker{}, pve.BusyError(b)
	}
	m, ok := apMarker(cfg)
	if !ok {
		e := reconcile.Blocked(resources.BlockedOwnershipConflict, "VM %d is not the platform access point", vmid)
		e.Details = map[string]any{"vmid": vmid}
		return nil, vmAbsent, m, e
	}
	switch {
	case m.Incarnation > p.spec.Incarnation:
		e := reconcile.Blocked(resources.BlockedOwnershipConflict, "VM %d has incarnation %d, newer than the declared %d", vmid, m.Incarnation, p.spec.Incarnation)
		e.Details = map[string]any{"vmid": vmid, "incarnation": m.Incarnation}
		return nil, vmAbsent, m, e
	case m.Incarnation < p.spec.Incarnation:
		return cfg, vmOlder, m, nil
	}
	return cfg, vmOurs, m, nil
}

// baseline is the VM configuration of 04 §14.1.
func (c *Controller) baseline(p *ap, cfg map[string]string) pve.Params {
	s := p.spec.Sizes
	return pve.Params{
		"name": p.names.AccessVMName(), "description": p.marker(), "tags": p.names.AccessVMName(),
		"cores": s.Cores, "sockets": 1, "cpu": "x86-64-v2-AES", "memory": s.MemoryMiB, "balloon": 0,
		"ostype": "l26", "scsihw": "virtio-scsi-single", "scsi0": vmconf.DiskValue(cfg["scsi0"], nil), "boot": "order=scsi0",
		"net0":  vmconf.NetValue(cfg["net0"], p.names.PlatVNet(), true),
		"agent": "enabled=1", "onboot": 1, "startup": "order=30", "allow-ksm": 0, "serial0": "socket", "tablet": 0, "protection": 0,
	}
}

func (c *Controller) checkCreated(ctx context.Context, p *ap) (bool, error) {
	cfg, own, _, err := c.classify(ctx, p)
	if err != nil || own != vmOurs {
		return false, err
	}
	return len(vmconf.BaselineDiff(cfg, c.baseline(p, cfg))) == 0, nil
}

func (c *Controller) applyCreated(ctx context.Context, p *ap) error {
	cfg, own, m, err := c.classify(ctx, p)
	if err != nil {
		return err
	}
	if own == vmOlder {
		// Rebuild (04 §14.5): steps 2–5 for the old incarnation; the port
		// forward stays, its target does not change.
		c.A.Log().Info("rebuilding access point", "name", p.name, "from", m.Incarnation, "to", p.spec.Incarnation)
		if err := c.destroy(ctx, p, m, false); err != nil {
			return err
		}
		c.resetPatrol(ctx, p.name)
		own = vmAbsent
	}
	if own == vmAbsent {
		if cfg, err = c.clone(ctx, p); err != nil {
			return err
		}
		if err := c.updateInfo(ctx, p.name, func(inf *info) { inf.Template = p.spec.Template }); err != nil {
			return err
		}
	}
	want := c.baseline(p, cfg)
	if len(vmconf.BaselineDiff(cfg, want)) == 0 {
		return nil
	}
	return c.setConfig(ctx, p, opConfig, want)
}

// clone creates the VM from its template without a pool (04 §14.3).
func (c *Controller) clone(ctx context.Context, p *ap) (map[string]string, error) {
	a := c.A
	tpl, phase, err := c.template(ctx, p.spec.Template)
	if err != nil {
		return nil, err
	}
	if tpl == nil || phase != resources.TemplateReady || tpl.Role != resources.RoleAccess || tpl.State != resources.StatePresent {
		return nil, reconcile.Transient("TemplateNotReady", "template %s is not ready", p.spec.Template)
	}
	vmid, inc := p.spec.VMID, p.spec.Incarnation
	err = a.Engine.Do(ctx, reconcile.Op{Name: opClone, Owner: p.owner, ObjectType: "vm", ObjectID: strconv.Itoa(vmid), Incarnation: &inc,
		Send: func(ctx context.Context) (string, error) {
			return a.PVE.Clone(ctx, tpl.VMID, vmid, p.names.AccessVMName(), p.marker(), "", p.spec.Storage)
		}})
	if errors.Is(err, reconcile.ErrTaskFailed) {
		return nil, reconcile.Wrap(reconcile.ClassTransient, "CloneFailed", err)
	}
	if err != nil {
		return nil, err
	}
	cfg, ok, err := a.PVE.VMConfig(ctx, vmid)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, reconcile.Transient("CloneFailed", "VM %d is not there after the clone", vmid)
	}
	return cfg, nil
}

// setConfig writes a baseline (PUT config, synchronous).
func (c *Controller) setConfig(ctx context.Context, p *ap, op string, params pve.Params) error {
	a := c.A
	vmid := p.spec.VMID
	return a.Engine.Do(ctx, reconcile.Op{Name: op, Owner: p.owner, ObjectType: "vm", ObjectID: strconv.Itoa(vmid), NoIntent: true,
		Send: func(ctx context.Context) (string, error) { return "", a.PVE.SetConfig(ctx, vmid, params) }})
}

// start powers the VM on unless it already runs.
func (c *Controller) start(ctx context.Context, p *ap, op string) error {
	a := c.A
	vmid := p.spec.VMID
	st, err := a.PVE.VMStatus(ctx, vmid)
	if err != nil {
		return err
	}
	if st.Status == "running" {
		return nil
	}
	return a.Engine.Do(ctx, reconcile.Op{Name: op, Owner: p.owner, ObjectType: "vm", ObjectID: strconv.Itoa(vmid), NoIntent: true,
		Send: func(ctx context.Context) (string, error) { return a.PVE.Start(ctx, vmid) }})
}

// ours reads the config of the access point of this incarnation (nil when
// it is not on its VMID).
func (c *Controller) ours(ctx context.Context, p *ap) (map[string]string, error) {
	cfg, ok, err := c.A.PVE.VMConfig(ctx, p.spec.VMID)
	if err != nil || !ok {
		return nil, err
	}
	if m, mine := apMarker(cfg); !mine || m.Incarnation != p.spec.Incarnation {
		return nil, nil
	}
	return cfg, nil
}

// destroy stops and deletes an access point VM after checking invariant 8
// (04 §14.5 steps 2–5). absent: the declaration is Absent, any
// incarnation of ours goes.
func (c *Controller) destroy(ctx context.Context, p *ap, m core.Marker, absent bool) error {
	a := c.A
	vmid := p.spec.VMID
	if err := invariants.Inv8Delete(invariants.DeleteTarget{What: fmt.Sprintf("VM %d", vmid), Evidence: m.Platform && m.Role == core.MarkerRoleAccess,
		Absent: absent, ObjectIncarnation: m.Incarnation, SpecIncarnation: p.spec.Incarnation}); err != nil {
		return err
	}
	st, err := a.PVE.VMStatus(ctx, vmid)
	if err != nil {
		return err
	}
	id := strconv.Itoa(vmid)
	if st.Exists && st.Status != "stopped" {
		if err := a.Engine.Do(ctx, reconcile.Op{Name: opDelStop, Owner: p.owner, ObjectType: "vm", ObjectID: id, NoIntent: true,
			Send: func(ctx context.Context) (string, error) { return a.PVE.Shutdown(ctx, vmid, c.StopTimeout) }}); err != nil {
			return err
		}
	}
	if st.Exists {
		if err := a.Engine.Do(ctx, reconcile.Op{Name: opDelVM, Owner: p.owner, ObjectType: "vm", ObjectID: id, NoIntent: true,
			Send: func(ctx context.Context) (string, error) { return a.PVE.Destroy(ctx, vmid) }}); err != nil {
			return err
		}
	}
	if err := c.noVolumes(ctx, p); err != nil {
		return err
	}
	return c.removeFWFile(ctx, p)
}

// noVolumes is 04 §14.5 step 4: nothing of the VMID left on its storage.
func (c *Controller) noVolumes(ctx context.Context, p *ap) error {
	vols, err := c.A.PVE.StorageContent(ctx, p.spec.Storage, p.spec.VMID, "")
	if err != nil {
		return err
	}
	for _, v := range vols {
		if v.VMID == p.spec.VMID {
			return reconcile.InProgress("volume %s of VM %d is still on %s", v.VolID, p.spec.VMID, p.spec.Storage)
		}
	}
	return nil
}

// removeFWFile deletes the VM firewall file left after the VM is gone
// (04 §14.5 step 5).
func (c *Controller) removeFWFile(ctx context.Context, p *ap) error {
	a := c.A
	vmid := p.spec.VMID
	if _, ok, err := a.PVE.VMConfig(ctx, vmid); err != nil || ok {
		return err // never the file of a VM that is still there
	}
	path := filepath.Join(a.Paths().Root, "/etc/pve/firewall", strconv.Itoa(vmid)+".fw")
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	return a.Engine.Do(ctx, reconcile.Op{Name: opDelFWFile, Owner: p.owner, ObjectType: "vm", ObjectID: strconv.Itoa(vmid), NoIntent: true,
		Send: func(ctx context.Context) (string, error) {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				return "", err
			}
			return "", nil
		}})
}

// apBin is the path of the access point command in the current VM: it
// follows the recipe version of the template the VM was cloned from
// (claudam-ap from recipe 2, ccap before; 08 rule 3.5). That is the
// recorded template, or the declared one when nothing is recorded (a
// crash right after the clone, a rebuilt local store). A template that is
// not declared any more predates recipe 2: templates in use cannot be
// removed.
func (c *Controller) apBin(ctx context.Context, p *ap) string {
	name := p.spec.Template
	if inf, err := c.loadInfo(ctx, p.name); err == nil && inf.Template != "" {
		name = inf.Template
	}
	v := apapi.LegacyRecipeVersion
	if spec, _, err := c.template(ctx, name); err == nil && spec != nil {
		v = spec.Recipe.Version
	}
	return apapi.BinFor(v)
}

// ---------- the VM firewall (04 §14.2) ----------

// Rule comments (04 §5.4), after the naming family's prefix (08 rule
// 3.5); not part of the digest.
const (
	CommentSSH   = "ap-ssh"
	CommentRelay = "ap-relay"
)

// options are the VM firewall options, as for the gateway (04 §14.2).
var options = map[string]string{
	"enable": "1", "policy_in": "DROP", "policy_out": "DROP", "macfilter": "1", "ipfilter": "1",
	"dhcp": "0", "ndp": "0", "radv": "0",
}

// DesiredFirewall computes the access point's VM firewall: the external
// range in, the gateways' relay port out (04 §14.2).
func DesiredFirewall(host int, s *resources.AccessPointSpec, n core.Names) vmfw.Firewall {
	opts := map[string]string{}
	for k, v := range options {
		opts[k] = v
	}
	addr := s.Address
	if i := strings.IndexByte(addr, '/'); i > 0 {
		addr = addr[:i]
	}
	return vmfw.Firewall{
		Options: opts,
		IPSet:   []string{addr},
		Rules: []vmfw.Rule{
			{Type: "in", Action: "ACCEPT", Iface: "net0", Proto: "tcp", DPort: core.AccessPortSpan(s.Exposure.BasePort), Enable: true, Comment: n.Mark(CommentSSH)},
			{Type: "out", Action: "ACCEPT", Iface: "net0", Proto: "tcp", Dest: core.GwoutSubnet(host), DPort: strconv.Itoa(core.RelayPort), Enable: true, Comment: n.Mark(CommentRelay)},
		},
	}
}

// inv14Firewall is invariant 14 on a firewall about to be written.
func inv14Firewall(id invariants.Identity, f vmfw.Firewall) error {
	rules := make([]invariants.APFirewallRule, 0, len(f.Rules))
	for _, r := range f.Rules {
		rules = append(rules, invariants.APFirewallRule{Type: r.Type, Action: r.Action, Proto: r.Proto, Dest: r.Dest, DPort: r.DPort, Enable: r.Enable})
	}
	return invariants.Inv14APFirewall(id, f.Options["policy_out"], rules)
}

// errGone: the access point of this incarnation is not on its VMID.
var errGone = errors.New("the access point VM is not there")

// there makes sure the access point of this incarnation is on its VMID
// before its firewall is compared or written (as for the gateway, 04 §4.7).
func (c *Controller) there(ctx context.Context, p *ap) error {
	cfg, err := c.ours(ctx, p)
	if err != nil {
		return err
	}
	if cfg == nil {
		return reconcile.Wrap(reconcile.ClassTransient, "ApplyFailed", errGone)
	}
	return nil
}

func (c *Controller) checkFirewall(ctx context.Context, p *ap) (bool, error) {
	if err := c.there(ctx, p); err != nil {
		return false, err
	}
	have, err := vmfw.Observe(ctx, c.A.PVE, p.spec.VMID, options)
	if err != nil {
		return false, err
	}
	return have.Digest() == DesiredFirewall(p.id.HostNumber, &p.spec, p.names).Digest(), nil
}

func (c *Controller) writeFirewall(ctx context.Context, p *ap, op string) error {
	w := vmfw.Writer{Engine: c.A.Engine, PVE: c.A.PVE, Op: op, Owner: p.owner, VMID: p.spec.VMID,
		There: func(ctx context.Context) error { return c.there(ctx, p) },
		Check: func(want vmfw.Firewall) error { return inv14Firewall(p.id, want) }}
	return w.Write(ctx, DesiredFirewall(p.id.HostNumber, &p.spec, p.names))
}

// ---------- AccessPointConfigured (04 §14.3, §14.8) ----------

// applyInput is the `claudam-ap apply` input; it holds no secret.
func (c *Controller) applyInput(p *ap, cfg map[string]string) (apapi.ApplyInput, error) {
	in, err := apapi.NewApplyInput(p.id.HostNumber, vmconf.NetMAC(cfg["net0"]), p.spec.Exposure.BasePort)
	if err != nil {
		return in, reconcile.Final("ApplyRejected", "claudam-ap apply input: %v", err)
	}
	return in, nil
}

// apTool runs one access point command and decodes its one line of JSON
// output.
func (c *Controller) apTool(ctx context.Context, p *ap, callKind string, args []string, stdin []byte, out any) (guestexec.Result, error) {
	res, err := c.G.Run(ctx, guestexec.Call{VMID: p.spec.VMID, Kind: callKind, Argv: append([]string{c.apBin(ctx, p)}, args...), Stdin: stdin})
	if err != nil {
		return res, err
	}
	if out != nil && !res.Truncated {
		_ = json.Unmarshal(res.Stdout, out)
	}
	return res, nil
}

// apStatus runs `claudam-ap status` (15 s).
func (c *Controller) apStatus(ctx context.Context, p *ap) (*apapi.StatusOutput, error) {
	var st apapi.StatusOutput
	res, err := c.apTool(ctx, p, resources.GuestCallAPStatus, []string{"status"}, nil, &st)
	if err != nil {
		return nil, err
	}
	if res.ExitCode != 0 || res.Truncated || st.Schema != apapi.Schema {
		return nil, fmt.Errorf("claudam-ap status exited %d", res.ExitCode)
	}
	return &st, nil
}

func (c *Controller) checkConfigured(ctx context.Context, p *ap) (bool, error) {
	cfg, err := c.ours(ctx, p)
	if err != nil || cfg == nil {
		return false, err
	}
	vmid := p.spec.VMID
	if st, err := c.A.PVE.VMStatus(ctx, vmid); err != nil || st.Status != "running" {
		return false, err
	}
	if c.A.PVE.GuestPing(ctx, vmid) != nil {
		return false, nil
	}
	want, err := c.applyInput(p, cfg)
	if err != nil {
		return false, err
	}
	st, err := c.apStatus(ctx, p)
	if err != nil {
		return false, nil // Apply waits for the Guest Agent and reports
	}
	if st.ConfigDigest == nil || *st.ConfigDigest != want.ConfigDigest || !st.FilesIntact {
		return false, nil
	}
	return true, c.updateInfo(ctx, p.name, func(inf *info) { inf.ConfigDigest = want.ConfigDigest })
}

// configure starts the access point and runs `claudam-ap apply` unless the
// digest already matches, under the caller's operation names.
func (c *Controller) configure(ctx context.Context, p *ap, startOp, applyOp string) error {
	a := c.A
	vmid := p.spec.VMID
	cfg, err := c.ours(ctx, p)
	if err != nil {
		return err
	}
	if cfg == nil {
		return reconcile.InProgress("access point VM %d is not there yet", vmid)
	}
	if err := c.start(ctx, p, startOp); err != nil {
		return err
	}
	// Waiting for the Guest Agent only reads: not in the queue.
	if err := c.G.WaitReady(ctx, vmid, c.GuestWait); err != nil {
		return guestTimeout(err)
	}
	in, err := c.applyInput(p, cfg)
	if err != nil {
		return err
	}
	if st, err := c.apStatus(ctx, p); err == nil && st.ConfigDigest != nil && *st.ConfigDigest == in.ConfigDigest && st.FilesIntact {
		return nil
	}
	stdin, err := apapi.MarshalInput(in)
	if err != nil {
		return err
	}
	var res guestexec.Result
	var out apapi.ApplyOutput
	err = a.Engine.Do(ctx, reconcile.Op{Name: applyOp, Owner: p.owner, ObjectType: "vm", ObjectID: strconv.Itoa(vmid), NoIntent: true,
		Send: func(ctx context.Context) (string, error) {
			var err error
			res, err = c.apTool(ctx, p, resources.GuestCallAPApply, []string{"apply"}, stdin, &out)
			return "", err
		}})
	if err != nil {
		return guestTimeout(err)
	}
	msg := firstLine(out.Error)
	details := map[string]any{"exitCode": res.ExitCode, "stage": out.Stage}
	var e *reconcile.Error
	switch res.ExitCode {
	case apapi.ExitOK:
		return nil
	case apapi.ExitInvalid, apapi.ExitSchema, apapi.ExitUsage:
		e = reconcile.Final("ApplyRejected", "claudam-ap apply rejected the input (exit %d, stage %s): %s", res.ExitCode, out.Stage, msg)
	case apapi.ExitPrecheck:
		e = reconcile.Transient("ApplyRejected", "claudam-ap apply precheck failed: %s", msg)
	case apapi.ExitNetwork, apapi.ExitNftables, apapi.ExitSSHD:
		e = reconcile.Transient("ServiceFailed", "claudam-ap apply: %s did not start (restored): %s", out.Stage, msg)
	default:
		e = reconcile.Transient("ServiceFailed", "claudam-ap apply exited %d: %s", res.ExitCode, msg)
	}
	e.Details = details
	return e
}

// guestTimeout maps a Guest Agent wait or call timeout to the step's
// GuestAgentTimeout reason.
func guestTimeout(err error) error {
	if reconcile.ReasonOf(err) == "GuestTimeout" {
		return reconcile.Transient("GuestAgentTimeout", "%v", err)
	}
	return err
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// ---------- AccessPointForwarded (04 §14.4) ----------

func (c *Controller) checkForward(ctx context.Context, p *ap) (bool, error) {
	ok, _, err := c.forwardInSync(ctx, p)
	return ok, err
}

// forwardInSync reads the port forward of the host's naming family and
// the other family's: in sync is the one rule and hook of the host's
// family and nothing of the other's (08 rule 3.5; a host being migrated
// has both until writeForward removes the old). present is whether
// anything of either is there.
func (c *Controller) forwardInSync(ctx context.Context, p *ap) (ok bool, st forwardState, err error) {
	if st.own, err = host.ReadNAT(ctx, c.Run, p.names); err != nil {
		return false, st, err
	}
	if st.other, err = host.ReadNAT(ctx, c.Run, p.names.Families()[1]); err != nil {
		return false, st, err
	}
	ok, st.diff = st.own.InSync(host.Forward(p.id, &p.spec, p.names))
	if st.other.Present() {
		ok = false
		st.diff = append(st.diff, "chain "+p.names.Families()[1].AccessNATChain()+" left over")
	}
	return ok, st, nil
}

type forwardState struct {
	own, other host.NATState
	diff       []string
}

// writeForward writes the chain and the hook through the engine, with an
// intent on the host object (04 §14.4 fault points :pre, :done). The
// executor checks invariant 14 before each write.
func (c *Controller) writeForward(ctx context.Context, p *ap, op string) error {
	if vals, ok := host.Forwarding(c.A.Paths(), p.id.WANBridge, p.names); !ok {
		e := reconcile.Transient(resources.ReasonForwardingDisabled, "forwarding switches %v: not written", vals)
		e.Details = map[string]any{"forwarding": vals}
		return e
	}
	err := c.A.Engine.Do(ctx, reconcile.Op{Name: op, Owner: p.owner, ObjectType: "host", ObjectID: p.natObject(),
		Send: func(ctx context.Context) (string, error) {
			// The host's family first, then the other's is taken out: the
			// forward is never missing in between (08 rule 3.5).
			if err := host.WriteForward(ctx, c.Run, p.id, &p.spec, p.names); err != nil {
				return "", err
			}
			return "", host.RemoveForward(ctx, c.Run, p.names.Families()[1])
		}})
	if err != nil && reconcile.ClassOf(err) == reconcile.ClassTransient && reconcile.ReasonOf(err) == "" {
		var ee *host.ExitError
		if errors.As(err, &ee) {
			e := reconcile.Wrap(reconcile.ClassTransient, "ApplyFailed", err)
			e.Details = map[string]any{"exitCode": ee.Code, "stderr": firstLine(ee.Stderr)}
			return e
		}
		return reconcile.Wrap(reconcile.ClassTransient, "ApplyFailed", err)
	}
	return err
}
