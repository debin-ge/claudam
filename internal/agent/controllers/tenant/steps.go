package tenant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"claudam/internal/agent/executors/pve"
	"claudam/internal/agent/sdntx"
	"claudam/internal/core"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
)

// steps is the Tenant step table (02 §5; 04 §4.5) in execution order.
func (c *Controller) steps(ctx context.Context, t *tn) []reconcile.Step {
	d := t.digests
	step := func(typ string, check func(context.Context) (bool, error), apply func(context.Context) error) reconcile.Step {
		return reconcile.Step{Type: typ, InputsDigest: d[typ], Check: check, Apply: apply}
	}
	verified := step(resources.CondProxyVerified, func(ctx context.Context) (bool, error) { return c.checkVerified(ctx, t) },
		func(ctx context.Context) error { return c.applyVerified(ctx, t) })
	// The control plane records the pass from these details (01 §4.2;
	// 02 §7.2): the egress IP, the breaker reset, the global duplicate check.
	verified.Details = func() json.RawMessage { return c.passDetails(ctx, t) }
	return []reconcile.Step{
		step(resources.CondAdmitted, func(ctx context.Context) (bool, error) { return c.checkAdmitted(ctx, t) },
			func(ctx context.Context) error { return nil }),
		step(resources.CondNetworkReady, func(ctx context.Context) (bool, error) { return c.checkNetwork(ctx, t) },
			func(ctx context.Context) error { return c.applyNetwork(ctx, t) }),
		step(resources.CondGatewayCreated, func(ctx context.Context) (bool, error) { return c.checkGatewayCreated(ctx, t) },
			func(ctx context.Context) error { return c.applyGatewayCreated(ctx, t) }),
		step(resources.CondGatewayFirewalled, func(ctx context.Context) (bool, error) { return c.checkFirewall(ctx, t) },
			func(ctx context.Context) error { return c.applyFirewall(ctx, t) }),
		step(resources.CondGatewayConfigured, func(ctx context.Context) (bool, error) { return c.checkConfigured(ctx, t) },
			func(ctx context.Context) error { return c.applyConfigured(ctx, t) }),
		verified,
		step(resources.CondWorkCreated, func(ctx context.Context) (bool, error) { return c.checkWorkCreated(ctx, t) },
			func(ctx context.Context) error { return c.applyWorkCreated(ctx, t) }),
		step(resources.CondWorkBooted, func(ctx context.Context) (bool, error) { return c.checkBooted(ctx, t) },
			func(ctx context.Context) error { return c.applyBooted(ctx, t) }),
		step(resources.CondWorkVerified, func(ctx context.Context) (bool, error) { return c.checkProbe(ctx, t) },
			func(ctx context.Context) error { return c.applyProbe(ctx, t) }),
		step(resources.CondWorkSoftwareInstalled, func(ctx context.Context) (bool, error) { return c.checkSoftware(ctx, t) },
			func(ctx context.Context) error { return c.applySoftware(ctx, t) }),
	}
}

// ---------- Admitted ----------

// checkAdmitted runs the admission function for both VMs (01 §6.7). A
// refusal is Blocked (InsufficientCapacity), re-evaluated every 5 minutes.
// Once done the step is locked: later passes do not re-admit.
func (c *Controller) checkAdmitted(ctx context.Context, t *tn) (bool, error) {
	skip := map[int]bool{t.spec.Gateway.VMID: true, t.spec.Work.VMID: true}
	r, err := c.admit(ctx, t, skip, []core.VM{t.gwRequest(), t.workRequest()})
	if err != nil {
		return false, err
	}
	if err := admissionError(r); err != nil {
		return false, err
	}
	return true, nil
}

// admitOne admits one VM about to be created (a rebuild after an
// incarnation change: 01 §10.6, the delta is the new VM's footprint).
func (c *Controller) admitOne(ctx context.Context, t *tn, vmid int, req core.VM) error {
	r, err := c.admit(ctx, t, map[int]bool{vmid: true}, []core.VM{req})
	if err != nil {
		return err
	}
	return admissionError(r)
}

// ---------- NetworkReady ----------

// vnet reads the tenant's VNet from the pending SDN view. A VNet of that
// name without our marker is an ownership conflict.
func (c *Controller) vnet(ctx context.Context, t *tn) (map[string]string, error) {
	objs, err := c.A.PVE.SDNObjects(ctx, "vnets", true)
	if err != nil {
		return nil, err
	}
	for _, o := range objs {
		if o["vnet"] != t.spec.Network.VNet {
			continue
		}
		if o["state"] == "deleted" {
			return o, nil
		}
		if m, ok := core.ParseMarker(o["alias"]); !ok || m.Tenant != t.name {
			e := reconcile.Blocked(resources.BlockedOwnershipConflict, "VNet %s is not owned by tenant %s", t.spec.Network.VNet, t.name)
			e.Details = map[string]any{"vnet": t.spec.Network.VNet}
			return nil, e
		}
		return o, nil
	}
	return nil, nil
}

func (c *Controller) checkNetwork(ctx context.Context, t *tn) (bool, error) {
	v, err := c.vnet(ctx, t)
	if err != nil || v == nil || v["state"] != "" {
		return false, err
	}
	br, err := c.A.PVE.Bridges(ctx)
	if err != nil {
		return false, err
	}
	_, ok := br[t.spec.Network.VNet]
	return ok, nil
}

func (c *Controller) applyNetwork(ctx context.Context, t *tn) error {
	v, err := c.vnet(ctx, t)
	if err != nil {
		return err
	}
	hs, err := c.hostSpec(ctx)
	if err != nil {
		return err
	}
	var writes []sdntx.Write
	if v == nil {
		writes = append(writes, sdntx.Write{Method: http.MethodPost, Path: "vnets",
			Params: pve.Params{"vnet": t.spec.Network.VNet, "zone": hs.SDN.Zone, "alias": t.names.TenantVNetMarker(t.name)}})
	}
	// No subnet: the host has no address on a tenant network (04 §4.5).
	return c.SDN.Commit(ctx, sdntx.Change{Owner: t.owner, VNets: []string{t.spec.Network.VNet}, Writes: writes,
		Present: []string{t.spec.Network.VNet}})
}

// ---------- GatewayCreated ----------

func (c *Controller) gwBaseline(t *tn, cfg map[string]string) pve.Params {
	g := t.spec.Gateway
	return pve.Params{
		"name": t.names.GatewayVMName(t.name), "description": t.gwMarker(), "tags": t.names.PoolGateway(),
		"cores": g.Sizes.Cores, "sockets": 1, "cpu": "x86-64-v2-AES", "memory": g.Sizes.MemoryMiB, "balloon": 0,
		"ostype": "l26", "scsihw": "virtio-scsi-single", "scsi0": diskValue(cfg["scsi0"], nil), "boot": "order=scsi0",
		"net0": netValue(cfg["net0"], core.VNetGwout, true), "net1": netValue(cfg["net1"], t.spec.Network.VNet, false),
		"agent": "enabled=1", "onboot": 1, "startup": "order=10", "allow-ksm": 0, "serial0": "socket", "tablet": 0, "protection": 0,
	}
}

func (c *Controller) checkGatewayCreated(ctx context.Context, t *tn) (bool, error) {
	g := t.spec.Gateway
	cfg, own, _, err := c.classify(ctx, t, g.VMID, core.MarkerRoleGateway, g.Incarnation)
	if err != nil || own != vmOurs {
		return false, err
	}
	return len(baselineDiff(cfg, c.gwBaseline(t, cfg))) == 0, nil
}

func (c *Controller) applyGatewayCreated(ctx context.Context, t *tn) error {
	g := t.spec.Gateway
	cfg, own, m, err := c.classify(ctx, t, g.VMID, core.MarkerRoleGateway, g.Incarnation)
	if err != nil {
		return err
	}
	if own == vmOlder {
		// Rebuild: delete the old incarnation (04 §4.6 steps 2–6 for this
		// VM; not counted against the delete quota).
		c.A.Log().Info("rebuilding gateway", "tenant", t.name, "from", m.Incarnation, "to", g.Incarnation)
		if err := c.destroy(ctx, t, g.VMID, m, g.Incarnation, false, opDelGw); err != nil {
			return err
		}
		own = vmAbsent
	}
	if own == vmAbsent {
		if cfg, err = c.clone(ctx, t, g.VMID, t.spec.Templates.Gateway, resources.RoleGateway, opGwClone,
			t.names.GatewayVMName(t.name), t.gwMarker(), t.names.PoolGateway(), g.Incarnation, t.gwRequest()); err != nil {
			return err
		}
		if err := c.updateInfo(ctx, t.name, func(inf *info) { inf.GatewayTemplate = t.spec.Templates.Gateway }); err != nil {
			return err
		}
	}
	want := c.gwBaseline(t, cfg)
	if len(baselineDiff(cfg, want)) == 0 {
		return nil
	}
	return c.setConfig(ctx, t, opGwConfig, g.VMID, want)
}

// clone admits and creates one VM from its template (04 §4.5): the clone
// request carries name, marker and pool, so the VM is ours from its first
// moment. It returns the new VM's config.
func (c *Controller) clone(ctx context.Context, t *tn, vmid int, tplName, role, op, name, marker, pool string, inc int64, req core.VM) (map[string]string, error) {
	a := c.A
	tpl, phase, err := c.template(ctx, tplName)
	if err != nil {
		return nil, err
	}
	if tpl == nil || phase != resources.TemplateReady || tpl.Role != role {
		return nil, reconcile.Transient("TemplateNotReady", "template %s is not ready", tplName)
	}
	if err := c.admitOne(ctx, t, vmid, req); err != nil {
		return nil, err
	}
	err = a.Engine.Do(ctx, reconcile.Op{Name: op, Owner: t.owner, ObjectType: "vm", ObjectID: strconv.Itoa(vmid), Incarnation: &inc,
		Send: func(ctx context.Context) (string, error) {
			return a.PVE.Clone(ctx, tpl.VMID, vmid, name, marker, pool, t.spec.Storage)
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
func (c *Controller) setConfig(ctx context.Context, t *tn, op string, vmid int, p pve.Params) error {
	a := c.A
	return a.Engine.Do(ctx, reconcile.Op{Name: op, Owner: t.owner, ObjectType: "vm", ObjectID: strconv.Itoa(vmid), NoIntent: true,
		Send: func(ctx context.Context) (string, error) { return "", a.PVE.SetConfig(ctx, vmid, p) }})
}

// start powers a VM on unless it already runs.
func (c *Controller) start(ctx context.Context, t *tn, op string, vmid int) error {
	a := c.A
	st, err := a.PVE.VMStatus(ctx, vmid)
	if err != nil {
		return err
	}
	if st.Status == "running" {
		return nil
	}
	return a.Engine.Do(ctx, reconcile.Op{Name: op, Owner: t.owner, ObjectType: "vm", ObjectID: strconv.Itoa(vmid), NoIntent: true,
		Send: func(ctx context.Context) (string, error) { return a.PVE.Start(ctx, vmid) }})
}
