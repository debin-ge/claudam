package hostconfig_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"claudam/internal/agent/executors/pve"
	"claudam/internal/agent/sdntx"
	"claudam/internal/core"
	"claudam/internal/faults"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/internal/resources/fixture"
	"claudam/internal/store/sqlite"
	"claudam/test/fakepve"
)

// The old-family host of the migration tests (04 §15.4): tenant A
// delivered (gateway and work VM), tenant B with its gateway only (not
// delivered yet), a gateway template, the access point on ccplat, and
// someone else's VM in cc-work.
const (
	tenantA, tenantB = "A1b2C3", "B4d5E6"
	vmGwA, vmWorkA   = 1101, 1102
	vmGwB            = 1201
	vmTpl            = 19001
	vmAP             = 9001
	vmForeign        = 1301
	tplName          = "gw-2026.12"
	apNet0           = "virtio=BC:24:11:00:00:AA,bridge=ccplat,firewall=1"
)

var (
	gwRules = []map[string]string{
		{"type": "out", "action": "ACCEPT", "iface": "net0", "proto": "tcp", "dest": "1.2.3.4", "dport": "17843", "comment": "proxy-tcp"},
		{"type": "out", "action": "ACCEPT", "iface": "net0", "proto": "udp", "dest": "1.2.3.4", "comment": "proxy-udp"},
		{"type": "in", "action": "ACCEPT", "iface": "net0", "proto": "tcp", "source": "10.221.1.10", "dport": "7000", "comment": "relay"},
	}
	apRules = []map[string]string{
		{"type": "in", "action": "ACCEPT", "iface": "net0", "proto": "tcp", "dport": "30000:30099", "comment": "ap-ssh"},
		{"type": "out", "action": "ACCEPT", "iface": "net0", "proto": "tcp", "dest": "10.200.1.0/24", "dport": "7000", "comment": "ap-relay"},
	}
)

// putLegacy declares the old-family HostConfig, as a control plane before
// the rename sent it.
func (e *env) putLegacy() {
	e.t.Helper()
	e.spec = fixture.LegacyHostConfigSpec()
	e.gen++
	env := fixture.Envelope(resources.KindHostConfig, node, e.gen, e.spec)
	env.APIVersion = resources.LegacyAPIVersion
	if _, err := e.a.PutResource(context.Background(), resources.KindHostConfig, node, resources.Digest(env.Spec), fixture.EnvelopeBytes(env)); err != nil {
		e.t.Fatal(err)
	}
}

// legacyEnv converges an old-family host and puts the platform's objects
// on it the way the old agent left them.
func legacyEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	// SNAT hooks name vmbr0: ccplat's stanza takes them along (04 §4.2
	// step 5, second exception).
	e.srv.SNATSource = e.spec.Identity.PublicAddress
	e.srv.SetSNATHooks(fakepve.SNATHooksPlain)
	e.putLegacy()
	e.converge(20)
	for _, c := range stepConds {
		e.wantCond(c, resources.CondTrue, resources.ReasonDone)
	}
	e.confirmFirewall()
	ctx := context.Background()
	cc := core.CC
	var writes []sdntx.Write
	for _, id := range []string{tenantA, tenantB} {
		writes = append(writes, sdntx.Write{Method: http.MethodPost, Path: "vnets",
			Params: pve.Params{"vnet": core.TenantVNet(id), "zone": cc.Zone(), "alias": cc.TenantVNetMarker(id)}})
	}
	if err := e.c.SDN.Commit(ctx, sdntx.Change{Owner: reconcile.Owner{Kind: "Tenant", Name: "seed"},
		VNets: []string{core.TenantVNet(tenantA), core.TenantVNet(tenantB)}, Writes: writes,
		Present: []string{core.TenantVNet(tenantA), core.TenantVNet(tenantB)}}); err != nil {
		t.Fatal(err)
	}
	vm := func(id int, name, tags, pool, marker, status string, extra map[string]string) {
		cfg := map[string]string{"description": marker, "cores": "1", "memory": "512"}
		if tags != "" {
			cfg["tags"] = tags
		}
		maps.Copy(cfg, extra)
		e.srv.AddVM(fakepve.VM{VMID: id, Name: name, Pool: pool, Status: status, Config: cfg})
	}
	vm(vmGwA, cc.GatewayVMName(tenantA), cc.PoolGateway(), cc.PoolGateway(), cc.TenantVMMarker(tenantA, core.MarkerRoleGateway, 1), "running",
		map[string]string{"net0": "virtio=BC:24:11:00:01:01,bridge=gwout,firewall=1", "net1": "virtio=BC:24:11:00:01:02,bridge=" + core.TenantVNet(tenantA)})
	vm(vmWorkA, cc.WorkVMName(tenantA), cc.PoolWork(), cc.PoolWork(), cc.DeliveredWorkMarker(tenantA, 1), "running",
		map[string]string{"net0": "virtio=BC:24:11:00:01:03,bridge=" + core.TenantVNet(tenantA), "ipconfig0": "ip=10.210.0.2/30,gw=10.210.0.1"})
	vm(vmGwB, cc.GatewayVMName(tenantB), cc.PoolGateway(), cc.PoolGateway(), cc.TenantVMMarker(tenantB, core.MarkerRoleGateway, 1), "running",
		map[string]string{"net0": "virtio=BC:24:11:00:02:01,bridge=gwout,firewall=1"})
	vm(vmTpl, cc.TemplateVMName(tplName), cc.PoolTemplate(), cc.PoolTemplate(), cc.TemplateVMMarker(tplName, core.MarkerRoleGateway), "stopped", nil)
	vm(vmAP, cc.AccessVMName(), cc.AccessVMName(), "", cc.AccessPointVMMarker(1), "running", map[string]string{"net0": apNet0})
	vm(vmForeign, "someones-vm", "", cc.PoolWork(), "not ours", "stopped", nil)
	for _, f := range []struct {
		vmid  int
		rules []map[string]string
	}{{vmGwA, gwRules}, {vmGwB, gwRules}, {vmAP, apRules}} {
		scope := e.pc.VMFirewallScope(f.vmid)
		for i := len(f.rules) - 1; i >= 0; i-- {
			p := pve.Params{"enable": 1}
			for k, v := range f.rules[i] {
				p[k] = v
			}
			p["comment"] = cc.Mark(f.rules[i]["comment"])
			if err := e.pc.AddFirewallRule(ctx, scope, p); err != nil {
				t.Fatal(err)
			}
		}
	}
	e.converge(5)
	for _, c := range stepConds {
		e.wantCond(c, resources.CondTrue, resources.ReasonDone)
	}
	return e
}

// migrate declares the next generation in the new family, as
// migrate-objects does (HostConfigSpec.InFamily).
func (e *env) migrate() {
	e.t.Helper()
	e.spec = fixture.LegacyHostConfigSpec().InFamily(core.Claudam)
	e.put()
}

type snapshot map[int]fakepve.VM

func (e *env) vms() snapshot {
	out := snapshot{}
	for _, id := range e.srv.VMIDs() {
		vm, _ := e.srv.GetVM(id)
		out[id] = vm
	}
	return out
}

// wantMigrated checks the end state of 04 §15.4 against the VMs before.
func (e *env) wantMigrated(before snapshot) {
	e.t.Helper()
	t := e.t
	ctx := context.Background()
	for _, c := range stepConds {
		e.wantCond(c, resources.CondTrue, resources.ReasonDone)
	}
	// SDN: one zone, every VNet in it, subnets recreated, ccplat gone.
	zones, err := e.pc.SDNObjects(ctx, "zones", false)
	if err != nil || len(zones) != 1 || zones[0]["zone"] != core.SDNZone || zones[0]["type"] != "simple" {
		t.Fatalf("zones %v %v", zones, err)
	}
	vnets, err := e.pc.SDNObjects(ctx, "vnets", false)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]map[string]string{}
	for _, v := range vnets {
		got[v["vnet"]] = v
		if v["zone"] != core.SDNZone {
			t.Fatalf("VNet %s in zone %s", v["vnet"], v["zone"])
		}
	}
	want := []string{core.VNetGwout, core.VNetPlat, core.TenantVNet(tenantA), core.TenantVNet(tenantB)}
	if keys := slices.Sorted(maps.Keys(got)); !slices.Equal(keys, slices.Sorted(slices.Values(want))) {
		t.Fatalf("VNets %v", keys)
	}
	for _, id := range []string{tenantA, tenantB} {
		if a := got[core.TenantVNet(id)]["alias"]; a != core.Claudam.TenantVNetMarker(id) {
			t.Fatalf("alias of %s: %q", id, a)
		}
	}
	if got[core.VNetGwout]["isolate-ports"] != "1" || got[core.VNetPlat]["isolate-ports"] == "1" {
		t.Fatalf("isolate-ports: gwout %q plat %q", got[core.VNetGwout]["isolate-ports"], got[core.VNetPlat]["isolate-ports"])
	}
	for vnet, cidr := range map[string]string{core.VNetGwout: "10.200.1.0/24", core.VNetPlat: "10.221.1.0/24"} {
		subs, err := e.pc.Subnets(ctx, vnet)
		if err != nil || len(subs) != 1 || subs[0]["cidr"] != cidr || subs[0]["snat"] != "1" ||
			subs[0]["subnet"] != core.SDNZone+"-"+strings.ReplaceAll(cidr, "/", "-") {
			t.Fatalf("subnets of %s: %v %v", vnet, subs, err)
		}
	}
	br := e.srv.Bridges()
	if slices.Contains(br, core.LegacyVNetPlat) || !slices.Contains(br, core.VNetPlat) || !slices.Contains(br, core.VNetGwout) {
		t.Fatalf("bridges %v", br)
	}
	if e.srv.SDNHasPending() || e.srv.SDNLocked() {
		t.Fatal("SDN left pending or locked")
	}
	// Pools: the new three, every VM moved, the access point in none.
	if ids := e.srv.PoolIDs(); !slices.Equal(ids, []string{"claudam-gw", "claudam-tpl", "claudam-work"}) {
		t.Fatalf("pools %v", ids)
	}
	for id, pool := range map[int]string{vmGwA: "claudam-gw", vmGwB: "claudam-gw", vmWorkA: "claudam-work", vmForeign: "claudam-work", vmTpl: "claudam-tpl", vmAP: ""} {
		if p := e.srv.PoolOf(id); p != pool {
			t.Fatalf("VM %d in pool %q, want %q", id, p, pool)
		}
	}
	// VMs.
	cl := core.Claudam
	for id, w := range map[int]map[string]string{
		vmGwA:   {"name": cl.GatewayVMName(tenantA), "tags": "claudam-gw", "description": cl.TenantVMMarker(tenantA, core.MarkerRoleGateway, 1)},
		vmGwB:   {"name": cl.GatewayVMName(tenantB), "tags": "claudam-gw", "description": cl.TenantVMMarker(tenantB, core.MarkerRoleGateway, 1)},
		vmTpl:   {"name": cl.TemplateVMName(tplName), "tags": "claudam-tpl", "description": cl.TemplateVMMarker(tplName, core.MarkerRoleGateway)},
		vmAP:    {"name": "claudam-ap", "tags": "claudam-ap", "description": cl.AccessPointVMMarker(1), "net0": strings.Replace(apNet0, "bridge=ccplat", "bridge=plat", 1)},
		vmWorkA: {"description": cl.DeliveredWorkMarker(tenantA, 1)},
	} {
		vm, _ := e.srv.GetVM(id)
		changed := maps.Clone(before[id].Config)
		maps.Copy(changed, w)
		if !maps.Equal(vm.Config, changed) {
			t.Fatalf("VM %d config\n%v\nwant\n%v", id, vm.Config, changed)
		}
	}
	// The delivered work VM keeps its name and tags (the guest's
	// hostname, 07 §2.28); someone else's VM is not touched.
	if vm, _ := e.srv.GetVM(vmWorkA); vm.Name != core.CC.WorkVMName(tenantA) || vm.Config["tags"] != "cc-work" {
		t.Fatalf("work VM renamed: %s %q", vm.Name, vm.Config["tags"])
	}
	if vm, _ := e.srv.GetVM(vmForeign); !maps.Equal(vm.Config, before[vmForeign].Config) {
		t.Fatalf("foreign VM changed: %v", vm.Config)
	}
	// VM firewalls: the same rules with the new prefix, none twice.
	for id, rules := range map[int][]map[string]string{vmGwA: gwRules, vmGwB: gwRules, vmAP: apRules} {
		_, have, _ := e.srv.FirewallScope("vm:" + fmt.Sprint(id))
		if len(have) != len(rules) {
			t.Fatalf("VM %d: %d rules, want %d: %v", id, len(have), len(rules), have)
		}
		for i, r := range rules {
			for k, v := range r {
				if k == "comment" {
					v = cl.Mark(v)
				}
				if have[i][k] != v {
					t.Fatalf("VM %d rule %d %s = %q, want %q", id, i, k, have[i][k], v)
				}
			}
		}
	}
}

// A full migration on an old-family host (M11-07): the platform's objects
// end in the new family, delivered work VMs keep name and tags, nothing
// of anyone else's changes; the host firewall's comments follow with the
// next FirewallApply.
func TestMigrateObjects(t *testing.T) {
	e := legacyEnv(t)
	before := e.vms()
	writes := len(e.srv.Writes())
	e.migrate()
	e.converge(30)
	e.wantMigrated(before)
	// The migration's apply left ccplat in the kernel with the access
	// point's NIC on it; the sweep right after the NIC moved removed it
	// (04 §15.4.3, 07 §2.31).
	if w := e.srv.IfupWarnings(); len(w) != 1 || w[0] != "cant remove bridge ccplat, port fwpr9001p0 is present" {
		t.Fatalf("ifupdown2 warnings %q", w)
	}
	var applies []int
	apMove := -1
	ws := e.srv.Writes()[writes:]
	for i, w := range ws {
		switch w {
		case "PUT /cluster/sdn":
			applies = append(applies, i)
		case fmt.Sprintf("PUT /nodes/%s/qemu/%d/config", node, vmAP):
			apMove = i
		}
	}
	if len(applies) != 2 || apMove < applies[0] || ws[apMove+1] != "POST /cluster/sdn/lock" || apMove+2 != applies[1] {
		t.Fatalf("SDN applies at %v, the access point's config at %d: %q", applies, apMove, ws)
	}
	if !e.status().Firewall.PendingChange {
		t.Fatal("pendingChange false while the host rules still carry cc: comments")
	}
	for _, w := range e.srv.Writes()[writes:] {
		if strings.Contains(w, "/firewall/rules") && strings.Contains(w, "/nodes/"+node+"/firewall") {
			t.Fatalf("host firewall written outside a transaction: %s", w)
		}
	}
	// Later passes write nothing.
	n := len(e.srv.Writes())
	e.converge(5)
	if w := e.srv.Writes()[n:]; len(w) != 0 {
		t.Fatalf("writes after convergence: %v", w)
	}
	e.confirmFirewall()
	_, rules, _ := e.srv.FirewallScope("node")
	if len(rules) == 0 {
		t.Fatal("no host rules")
	}
	for _, r := range rules {
		if !strings.HasPrefix(r["comment"], "claudam:") {
			t.Fatalf("host rule comment %q after FirewallApply", r["comment"])
		}
	}
	if e.status().Firewall.PendingChange {
		t.Fatal("pendingChange still true")
	}
}

// Killed at every fault point of every segment (04 §15.4.1–15.4.3): after
// a restart the migration converges to the same end state.
func TestMigrateObjectsCrash(t *testing.T) {
	type point struct {
		name string
		n    int64
	}
	var points []point
	add := func(op string, ns ...int64) {
		for _, n := range ns {
			for _, s := range []string{":pre", ":sent", ":done"} {
				points = append(points, point{op + s, n})
			}
		}
	}
	add("sdn.lock", 1)
	add("sdn.write", 1, 6, 11) // the first, a middle and the last of the eleven writes
	add("sdn.apply", 1)
	points = append(points, point{"sdn.apply:tracked", 1})
	// The sweep of ccplat after the access point's NIC moved: the second
	// SDN transaction (04 §15.4.3).
	add("sdn.lock", 2)
	add("sdn.apply", 2)
	points = append(points, point{"sdn.apply:tracked", 2})
	add("host.pools", 1, 3)
	add("host.pools.move", 1, 5) // five VMs in the old pools
	add("host.pools.delete", 1, 3)
	add("host.migrate.vm", 1, 4, 5)    // the fifth is the access point's, last
	add("host.migrate.fw", 1, 2, 4, 6) // the gateway: adding, deleting, the last delete
	for _, p := range points {
		t.Run(fmt.Sprintf("%s#%d", p.name, p.n), func(t *testing.T) {
			e := legacyEnv(t)
			before := e.vms()
			e.migrate()
			crashed := false
			restore := faults.Set(faults.CrashAt(p.name, p.n))
			func() {
				defer func() {
					if r := recover(); r != nil {
						if _, ok := r.(faults.Crash); !ok {
							panic(r)
						}
						crashed = true
					}
				}()
				e.converge(30)
			}()
			restore()
			if !crashed {
				t.Fatalf("%s#%d never reached", p.name, p.n)
			}
			e.restart()
			e.converge(30)
			e.wantMigrated(before)
		})
	}
}

// What the migration cannot move without changing more than the platform's
// bridges is refused, and SDN is left as it was (04 §15.4.1).
func TestMigrateSDNRefused(t *testing.T) {
	for _, c := range []struct {
		name   string
		writes []sdntx.Write
		reason string
	}{
		{"zone ipam", []sdntx.Write{{Method: http.MethodPut, Path: "zones/cczone", Params: pve.Params{"ipam": "pve"}}}, resources.ReasonLegacyZoneUnsupported},
		{"zone dhcp", []sdntx.Write{{Method: http.MethodPut, Path: "zones/cczone", Params: pve.Params{"dhcp": "dnsmasq"}}}, resources.ReasonLegacyZoneUnsupported},
		{"subnet dns", []sdntx.Write{{Method: http.MethodDelete, Path: "vnets/gwout/subnets/cczone-10.200.1.0-24"},
			{Method: http.MethodPost, Path: "vnets/gwout/subnets", Params: pve.Params{"subnet": "10.200.1.0/24", "type": "subnet",
				"gateway": "10.200.1.1", "snat": 1, "dnszoneprefix": "x"}}}, resources.ReasonLegacyZoneUnsupported},
		{"ccplat tag", []sdntx.Write{{Method: http.MethodPut, Path: "vnets/ccplat", Params: pve.Params{"tag": "5"}}}, resources.ReasonLegacyZoneUnsupported},
		{"plat taken", []sdntx.Write{{Method: http.MethodPost, Path: "zones", Params: pve.Params{"zone": "other", "type": "simple"}},
			{Method: http.MethodPost, Path: "vnets", Params: pve.Params{"vnet": "plat", "zone": "other"}}}, resources.BlockedOwnershipConflict},
		{"zone taken", []sdntx.Write{{Method: http.MethodPost, Path: "zones", Params: pve.Params{"zone": "claudam", "type": "simple"}}}, resources.BlockedOwnershipConflict},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := legacyEnv(t)
			if err := e.c.SDN.Commit(context.Background(), sdntx.Change{Owner: reconcile.Owner{Kind: "Test", Name: "seed"},
				VNets: []string{"gwout", "ccplat", "plat"}, Writes: c.writes}); err != nil {
				t.Fatal(err)
			}
			e.migrate()
			e.converge(30)
			e.wantCond(resources.CondSDNReady, resources.CondFalse, c.reason)
			zones, _ := e.pc.SDNObjects(context.Background(), "zones", false)
			for _, z := range zones {
				if z["zone"] == core.SDNZone && c.name != "zone taken" {
					t.Fatalf("zone %s created: %v", core.SDNZone, zones)
				}
			}
			if !slices.Contains(e.srv.Bridges(), core.LegacyVNetPlat) {
				t.Fatal("ccplat gone")
			}
			// The VMs wait for SDN; the pools do not.
			e.wantCond(resources.CondObjectsMigrated, resources.CondFalse, resources.ReasonInProgress)
			e.wantCond(resources.CondPoolsReady, resources.CondTrue, resources.ReasonDone)
			if vm, _ := e.srv.GetVM(vmAP); vm.Config["net0"] != apNet0 {
				t.Fatalf("access point NIC moved: %s", vm.Config["net0"])
			}
		})
	}
}

// A pool of the old family holding more than VMs is not deleted (04
// §15.4.2); its VMs are moved all the same.
func TestMigrateLegacyPoolNotEmpty(t *testing.T) {
	e := legacyEnv(t)
	e.srv.AddPoolStorage("cc-work", "local")
	e.migrate()
	e.converge(30)
	e.wantCond(resources.CondPoolsReady, resources.CondFalse, resources.ReasonLegacyPoolNotEmpty)
	if c := e.cond(resources.CondPoolsReady); !strings.Contains(c.Message, "storage/") {
		t.Fatalf("message %q", c.Message)
	}
	if ids := e.srv.PoolIDs(); !slices.Equal(ids, []string{"cc-work", "claudam-gw", "claudam-tpl", "claudam-work"}) {
		t.Fatalf("pools %v", ids)
	}
	if p := e.srv.PoolOf(vmWorkA); p != "claudam-work" {
		t.Fatalf("work VM in %q", p)
	}
	e.wantCond(resources.CondSDNReady, resources.CondTrue, resources.ReasonDone)
	e.wantCond(resources.CondObjectsMigrated, resources.CondTrue, resources.ReasonDone)
}

// A locked VM is in progress, not failed: the others are migrated, it
// follows once the lock is gone (04 §4.1).
func TestMigrateBusyVM(t *testing.T) {
	e := legacyEnv(t)
	before := e.vms()
	locked := before[vmGwB]
	locked.Lock = "backup"
	e.srv.AddVM(locked)
	e.migrate()
	e.converge(30)
	c := e.cond(resources.CondObjectsMigrated)
	if c.Status != resources.CondFalse || c.Reason != resources.ReasonInProgress || !strings.Contains(string(c.Details), "backup") {
		t.Fatalf("ObjectsMigrated %+v", c)
	}
	if vm, _ := e.srv.GetVM(vmGwB); vm.Name != core.CC.GatewayVMName(tenantB) {
		t.Fatalf("locked VM renamed to %s", vm.Name)
	}
	if vm, _ := e.srv.GetVM(vmGwA); vm.Name != core.Claudam.GatewayVMName(tenantA) {
		t.Fatalf("gateway A not renamed: %s", vm.Name)
	}
	if e.events(resources.EvHostStepFailed) != 0 {
		t.Fatal("a busy VM counted as a failure")
	}
	vm, _ := e.srv.GetVM(vmGwB)
	vm.Lock = ""
	e.srv.AddVM(vm)
	e.converge(30)
	e.wantMigrated(before)
}

// A VM's config changed between the read and the write: PVE refuses on
// the digest, the next round reads again (07 §2.30).
func TestMigrateConfigChangedMeanwhile(t *testing.T) {
	e := legacyEnv(t)
	before := e.vms()
	e.srv.OnRequest(http.MethodPut, fmt.Sprintf("/qemu/%d/config$", vmTpl), func() {
		e.srv.SetVMConfig(vmTpl, "cores", "2")
	}, 1)
	e.migrate()
	e.converge(30)
	c := e.cond(resources.CondObjectsMigrated)
	if c.Status != resources.CondFalse || !strings.Contains(c.Message, "checksum mismatch") {
		t.Fatalf("ObjectsMigrated %+v", c)
	}
	e.skipBackoff(resources.CondObjectsMigrated)
	e.converge(30)
	b := before[vmTpl]
	b.Config["cores"] = "2"
	before[vmTpl] = b
	e.wantMigrated(before)
}

// skipBackoff ends a step's retry backoff now.
func (e *env) skipBackoff(step string) {
	e.t.Helper()
	if err := e.a.DB.Tx(context.Background(), func(tx *sqlite.Tx) error {
		st, err := tx.GetStep(resources.KindHostConfig, node, step)
		if err != nil {
			return err
		}
		st.NextAttemptAtMono = 0
		return tx.PutStep(st)
	}); err != nil {
		e.t.Fatal(err)
	}
}

// Something else on ccplat besides the access point (a container's veth):
// the sweep does not reload, ObjectsMigrated is Blocked with the port in
// its details, and no pass loops on it; once it is gone the next pass
// sweeps (04 §4.2, §15.4.3).
func TestMigrateBridgeNotRemoved(t *testing.T) {
	e := legacyEnv(t)
	before := e.vms()
	e.srv.AddPort(core.LegacyVNetPlat, "veth900i0")
	start := len(e.srv.Writes())
	e.migrate()
	e.converge(30)
	c := e.cond(resources.CondObjectsMigrated)
	if c.Status != resources.CondFalse || c.Reason != resources.BlockedBridgeNotRemoved ||
		!strings.Contains(string(c.Details), `"ports":["veth900i0"]`) || !strings.Contains(c.Message, "veth900i0") {
		t.Fatalf("ObjectsMigrated %+v", c)
	}
	if !slices.Contains(e.srv.Bridges(), core.LegacyVNetPlat) {
		t.Fatal("ccplat gone with a port on it")
	}
	if vm, _ := e.srv.GetVM(vmAP); !strings.Contains(vm.Config["net0"], "bridge=plat") {
		t.Fatalf("access point NIC not moved: %s", vm.Config["net0"])
	}
	applies := func() int {
		n := 0
		for _, w := range e.srv.Writes()[start:] {
			if w == "PUT /cluster/sdn" {
				n++
			}
		}
		return n
	}
	if n := applies(); n != 1 {
		t.Fatalf("%d SDN applies, want the migration's only", n)
	}
	e.converge(10)
	if n := applies(); n != 1 {
		t.Fatalf("%d SDN applies after more passes", n)
	}
	if e.events(resources.EvHostStepFailed) != 0 {
		t.Fatal("a port someone else put on ccplat counted as a failure")
	}
	e.srv.RemovePort(core.LegacyVNetPlat, "veth900i0")
	e.converge(30)
	e.wantMigrated(before)
	if n := applies(); n != 2 {
		t.Fatalf("%d SDN applies, want one more for the sweep", n)
	}
}

// The host rebooted after the migration's apply, before the access
// point's NIC moved (04 §15.4.3): ccplat is gone from the kernel, the
// access point did not start at boot; ObjectsMigrated moves its NIC as a
// cold change, needs no sweep and does not start it (the access point
// controller does, internal/agent/controllers/accesspoint).
func TestMigrateRebootBeforeNICMove(t *testing.T) {
	e := legacyEnv(t)
	before := e.vms()
	ap := before[vmAP]
	ap.Config["onboot"] = "1"
	ap.Lock = "backup" // keeps ObjectsMigrated off it until the reboot
	e.srv.AddVM(ap)
	before[vmAP] = ap
	e.migrate()
	e.converge(30)
	e.wantCond(resources.CondSDNReady, resources.CondTrue, resources.ReasonDone)
	e.wantCond(resources.CondObjectsMigrated, resources.CondFalse, resources.ReasonInProgress)
	if !slices.Contains(e.srv.Bridges(), core.LegacyVNetPlat) {
		t.Fatal("ccplat swept while the access point was still on it")
	}
	ap, _ = e.srv.GetVM(vmAP)
	ap.Lock = ""
	e.srv.AddVM(ap)
	e.srv.BootNode()
	if vm, _ := e.srv.GetVM(vmAP); vm.Status != "stopped" || slices.Contains(e.srv.Bridges(), core.LegacyVNetPlat) {
		t.Fatalf("after the reboot: access point %s, bridges %v", vm.Status, e.srv.Bridges())
	}
	writes := len(e.srv.Writes())
	e.converge(30)
	b := before[vmAP]
	b.Lock, b.Status = "", "stopped"
	before[vmAP] = b
	for _, id := range []int{vmGwA, vmGwB, vmWorkA} {
		vm := before[id]
		vm.Status = "stopped"
		before[id] = vm
	}
	e.wantMigrated(before)
	for _, w := range e.srv.Writes()[writes:] {
		if strings.HasPrefix(w, "PUT /cluster/sdn") || strings.Contains(w, "/sdn/lock") {
			t.Fatalf("SDN written after the reboot: %s", w)
		}
		if strings.Contains(w, "/status/start") {
			t.Fatalf("ObjectsMigrated started a VM: %s", w)
		}
	}
	if vm, _ := e.srv.GetVM(vmAP); vm.Status != "stopped" {
		t.Fatalf("access point %s", vm.Status)
	}
}
