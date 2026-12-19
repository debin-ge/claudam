package tenant_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"claudam/internal/agent/controllers/hostconfig"
	"claudam/internal/agent/executors/pve"
	"claudam/internal/agent/vmfw"
	"claudam/internal/core"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/internal/resources/fixture"
)

// migrateHost moves the host's PVE objects to the new family the way the
// HostConfig steps leave them (04 §15.4; the steps themselves are tested in
// the hostconfig package): the SDN transaction of SDNReady, the pools of
// PoolsReady, the markers, names and rule comments of ObjectsMigrated; then
// the HostConfig generation in the new family.
func (e *env) migrateHost() {
	e.t.Helper()
	t := e.t
	ctx := context.Background()
	ch, err := hostconfig.SDNMigration(ctx, e.pc, reconcile.Owner{Kind: resources.KindHostConfig, Name: node})
	if err != nil || ch == nil {
		t.Fatalf("SDN migration plan %v %v", ch, err)
	}
	if err := e.sdn.Commit(ctx, *ch); err != nil {
		t.Fatal(err)
	}
	cc, cl := core.CC, core.Claudam
	for i, old := range cc.Pools() {
		nw := cl.Pools()[i]
		if err := e.pc.CreatePool(ctx, nw); err != nil {
			t.Fatal(err)
		}
		members, err := e.pc.PoolMembers(ctx, old)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range members {
			var vmid int
			fmt.Sscan(m["vmid"], &vmid)
			if err := e.pc.MoveToPool(ctx, nw, vmid); err != nil {
				t.Fatal(err)
			}
		}
		if err := e.pc.DeletePool(ctx, old); err != nil {
			t.Fatal(err)
		}
	}
	for _, vmid := range e.srv.VMIDs() {
		vm, _ := e.srv.GetVM(vmid)
		desc := vm.Config["description"]
		m, ok := core.ParseMarker(desc)
		if !ok || !m.Family.Legacy {
			continue
		}
		p := pve.Params{"description": cl.Mark(strings.TrimPrefix(desc, cc.Mark("")))}
		switch {
		case m.Template != "":
			p["name"], p["tags"] = cl.TemplateVMName(m.Template), cl.PoolTemplate()
		case m.Role == core.MarkerRoleGateway:
			p["name"], p["tags"] = cl.GatewayVMName(m.Tenant), cl.PoolGateway()
		}
		if err := e.pc.SetConfig(ctx, vmid, p); err != nil {
			t.Fatal(err)
		}
		if m.Role != core.MarkerRoleGateway || m.Template != "" {
			continue
		}
		have, err := vmfw.Observe(ctx, e.pc, vmid, nil)
		if err != nil {
			t.Fatal(err)
		}
		for i := range have.Rules {
			have.Rules[i].Comment = cl.Mark(strings.TrimPrefix(have.Rules[i].Comment, cc.Mark("")))
		}
		w := vmfw.Writer{Engine: e.a.Engine, PVE: e.pc, Op: "host.migrate.fw", Owner: reconcile.Owner{Kind: resources.KindHostConfig, Name: node}, VMID: vmid,
			There: func(context.Context) error { return nil }}
		if err := w.WriteRules(ctx, have.Rules); err != nil {
			t.Fatal(err)
		}
	}
	e.names = cl
	e.put(resources.KindHostConfig, node, 2, fixture.HostConfigSpec())
}

// A tenant delivered on an old-family host goes through the migration as it
// is: Ready, no drift, its work VM keeps the name and tags the guest took
// its hostname from (07 §2.28). A work VM built after the migration (a
// reinstall) is created with the new family's names (04 §15.2, §15.4.3).
func TestFamilyMigration(t *testing.T) {
	e := newEnvIn(t, core.CC)
	e.declare()
	e.converge(60)
	e.wantPhase(resources.TenantReady)
	e.migrateHost()
	writes := len(e.srv.Writes())
	e.converge(20)
	e.wantPhase(resources.TenantReady)
	if n := e.events(resources.EvTenantConfigDrift); n != 0 {
		t.Fatalf("%d drift events after the migration", n)
	}
	for _, w := range e.srv.Writes()[writes:] {
		if strings.Contains(w, fmt.Sprintf("/qemu/%d/", workID)) || strings.Contains(w, fmt.Sprintf("/qemu/%d/config", gwID)) {
			t.Fatalf("a delivered VM written after the migration: %s", w)
		}
	}
	work, _ := e.vm(workID)
	if work.Name != core.CC.WorkVMName(id) || work.Config["tags"] != core.CC.PoolWork() || work.Pool != core.Claudam.PoolWork() ||
		work.Config["description"] != core.Claudam.DeliveredWorkMarker(id, 1) {
		t.Fatalf("work VM %s pool %s %v", work.Name, work.Pool, work.Config)
	}

	e.workSecret(2)
	e.spec.Work.Incarnation, e.spec.Work.RootPasswordHash.Version = 2, 2
	e.declare()
	e.converge(60)
	e.wantPhase(resources.TenantReady)
	work, _ = e.vm(workID)
	if work.Name != core.Claudam.WorkVMName(id) || work.Config["tags"] != core.Claudam.PoolWork() || work.Pool != core.Claudam.PoolWork() ||
		work.Config["description"] != core.Claudam.DeliveredWorkMarker(id, 2) {
		t.Fatalf("rebuilt work VM %s pool %s %v", work.Name, work.Pool, work.Config)
	}
	gw, _ := e.vm(gwID)
	if gw.Name != core.Claudam.GatewayVMName(id) || gw.Pool != core.Claudam.PoolGateway() {
		t.Fatalf("gateway %s pool %s", gw.Name, gw.Pool)
	}
	for _, w := range e.srv.Writes()[writes:] {
		if strings.Contains(w, "cczone") || strings.Contains(w, "ccplat") || strings.Contains(w, "cc-") {
			t.Fatalf("a write after the migration names the old family: %s", w)
		}
	}
}
