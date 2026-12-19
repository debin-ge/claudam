package tenant_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"claudam/internal/agent/config"
	"claudam/internal/guest/gwapi"
	"claudam/internal/resources"
	"claudam/internal/resources/fixture"
)

// ready provisions the tenant to Ready.
func ready(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	e.declare()
	e.converge(60)
	e.wantPhase(resources.TenantReady)
	return e
}

func (e *env) pass() {
	e.t.Helper()
	if _, err := e.reconcile(); err != nil {
		e.t.Fatal(err)
	}
	e.srv.WaitIdle(2 * 1e9)
}

func (e *env) wantCond(typ, status, reason string) {
	e.t.Helper()
	c := e.cond(typ)
	if c.Status != status || (reason != "" && c.Reason != reason) {
		e.t.Fatalf("%s is %s/%s, want %s/%s: %s", typ, c.Status, c.Reason, status, reason, e.statusJSON())
	}
}

func (e *env) pause(on bool) {
	e.t.Helper()
	p := config.Paths{Root: e.h.Root}.Pause()
	if on {
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte("paused\n"), 0o600); err != nil {
			e.t.Fatal(err)
		}
	} else {
		_ = os.Remove(p)
	}
	e.a.InvalidatePauseCache()
}

// The access point's patrol runs in this loop, after the tenants (04
// §14.6).
func TestAfterPatrol(t *testing.T) {
	e := newEnv(t)
	e.declare()
	e.converge(60)
	n := 0
	e.c.AfterPatrol = []func(context.Context){func(context.Context) { n++ }}
	e.c.PatrolOnce(context.Background())
	if n != 1 {
		t.Fatalf("AfterPatrol ran %d times", n)
	}
}

// A settled tenant reports the five health conditions, all true, and is
// resynced every 30 seconds.
func TestHealthSettled(t *testing.T) {
	e := ready(t)
	for _, typ := range []string{resources.CondGatewayRunning, resources.CondGatewayHealthy, resources.CondProxyHealthy,
		resources.CondWorkPower, resources.CondConfigInSync} {
		c := e.cond(typ)
		if c.Class != resources.ClassHealth || !c.IsTrue() {
			t.Fatalf("%s: %+v", typ, c)
		}
	}
	if r := e.converge(3); r.RequeueAfter != resources.ResyncTenantSettled {
		t.Fatalf("requeue %v", r)
	}
	// The patrol reads a healthy gateway and changes nothing.
	before := pveWrites(e)
	e.c.PatrolOnce(context.Background())
	e.c.PatrolOnce(context.Background())
	e.pass()
	if after := pveWrites(e); len(after) != len(before) {
		t.Fatalf("writes: %v", after[len(before):])
	}
	e.wantPhase(resources.TenantReady)
}

// A stopped gateway is started within one pass (06 M6).
func TestHealthGatewayStopped(t *testing.T) {
	e := ready(t)
	e.srv.SetVMStatus(gwID, "stopped")
	e.pass()
	if vm, _ := e.vm(gwID); vm.Status != "running" {
		t.Fatalf("gateway %s", vm.Status)
	}
	e.wantCond(resources.CondGatewayRunning, resources.CondTrue, "")
	e.wantPhase(resources.TenantReady)
	if e.events(resources.EvTenantGatewayRestarted) != 1 {
		t.Fatal("no event")
	}
	// The next patrol reads claudam-gw status again at once.
	e.c.PatrolOnce(context.Background())
	if n := e.g.count("claudam-gw status"); n == 0 {
		t.Fatal("status not re-read")
	}
}

// While PVE starts or stops all guests itself, power is not corrected:
// right after a boot until this boot's startall has been seen (at most
// GuestsBootWait), and while a startall or stopall runs (04 §4.7, R10).
func TestHealthWaitsForBulkStart(t *testing.T) {
	e := ready(t)
	uptime := func(sec int) {
		t.Helper()
		p := filepath.Join(e.h.Root, "proc", "uptime")
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(fmt.Sprintf("%d.00 %d.00\n", sec, sec)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	notStarted := func(when string) {
		t.Helper()
		e.pass()
		if vm, _ := e.vm(gwID); vm.Status != "stopped" {
			t.Fatalf("%s: gateway started by the agent", when)
		}
		if e.events(resources.EvTenantGatewayRestarted) != 0 {
			t.Fatalf("%s: restart event", when)
		}
		e.wantCond(resources.CondGatewayRunning, resources.CondTrue, "")
		e.wantPhase(resources.TenantReady)
	}
	// Just booted, pve-guests has not run startall yet.
	uptime(60)
	e.srv.SetVMStatus(gwID, "stopped")
	notStarted("before startall")
	// startall runs.
	e.srv.HoldTasks("startall:")
	e.srv.StartNodeTask("startall")
	notStarted("during startall")
	// startall is done (and skipped this VM): corrected as usual.
	e.srv.ReleaseTasks("startall:")
	e.pass()
	if vm, _ := e.vm(gwID); vm.Status != "running" || e.events(resources.EvTenantGatewayRestarted) != 1 {
		t.Fatalf("not started after startall: %s", vm.Status)
	}
	// A stopall in progress: not corrected either, whatever the uptime.
	uptime(3600)
	e.srv.HoldTasks("stopall:")
	e.srv.StartNodeTask("stopall")
	e.srv.SetVMStatus(gwID, "stopped")
	e.pass()
	if vm, _ := e.vm(gwID); vm.Status != "stopped" {
		t.Fatal("gateway started during stopall")
	}
	e.srv.ReleaseTasks("stopall:")
	e.pass()
	if vm, _ := e.vm(gwID); vm.Status != "running" {
		t.Fatal("not started after stopall")
	}
}

// Ten minutes after a boot without any startall (pve-guests disabled),
// power is corrected as usual (04 §4.7).
func TestHealthBootWaitBounded(t *testing.T) {
	e := ready(t)
	p := filepath.Join(e.h.Root, "proc", "uptime")
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(fmt.Sprintf("%d.00 0.00\n", int(resources.GuestsBootWait.Seconds())+1)), 0o644); err != nil {
		t.Fatal(err)
	}
	e.srv.SetVMStatus(gwID, "stopped")
	e.pass()
	if vm, _ := e.vm(gwID); vm.Status != "running" {
		t.Fatalf("gateway %s", vm.Status)
	}
}

// A deleted gateway is rebuilt by the steps; the tenant goes Updating and
// back to Ready.
func TestHealthGatewayDeleted(t *testing.T) {
	e := ready(t)
	e.srv.RemoveVM(gwID)
	e.pass()
	if e.events(resources.EvTenantGatewayRecreated) != 1 {
		t.Fatal("no event")
	}
	e.pass()
	if st := e.status(); st.Phase != resources.TenantUpdating && st.Phase != resources.TenantReady {
		t.Fatalf("phase %s", st.Phase)
	}
	e.converge(60)
	e.wantPhase(resources.TenantReady)
	if n := strings.Count(strings.Join(e.srv.Writes(), "\n"), "/clone"); n != 3 {
		t.Fatalf("%d clones", n)
	}
	if n := e.g.count("selfcheck"); n != 2 {
		t.Fatalf("selfcheck ran %d times", n)
	}
	e.wantCond(resources.CondGatewayRunning, resources.CondTrue, "")
}

// The status says the gateway is being rebuilt as soon as its steps are
// reset, not only after the next pass has run them (04 §4.7, R8).
func TestHealthGatewayDeletedPublishesUpdating(t *testing.T) {
	e := ready(t)
	e.srv.RemoveVM(gwID)
	e.pass()
	if e.events(resources.EvTenantGatewayRecreated) != 1 {
		t.Fatal("no event")
	}
	st := e.status()
	if st.Phase != resources.TenantUpdating {
		t.Fatalf("phase %s: %s", st.Phase, e.statusJSON())
	}
	e.wantCond(resources.CondGatewayCreated, resources.CondFalse, "Rebuilding")
	for _, typ := range []string{resources.CondGatewayFirewalled, resources.CondGatewayConfigured, resources.CondProxyVerified} {
		e.wantCond(typ, resources.CondUnknown, resources.ReasonNotEvaluated)
	}
	e.wantCond(resources.CondWorkCreated, resources.CondTrue, "")
	for _, c := range st.Conditions {
		if c.Class == resources.ClassHealth {
			t.Fatalf("health condition while rebuilding: %+v", c)
		}
	}
	e.converge(60)
	e.wantPhase(resources.TenantReady)
}

// The gateway removed while a pass is correcting it (stopped, then
// destroyed just before the start goes out): the pass does not compare or
// write its firewall, which PVE would accept for a VM that is gone; the
// next pass finds it missing and rebuilds it (04 §4.7, 07 §2.13).
func TestHealthGatewayGoneMidPass(t *testing.T) {
	e := ready(t)
	e.srv.SetVMStatus(gwID, "stopped")
	// Whether destroying a VM removes its firewall file is not verified
	// (07 §2.13); here it does, so an old-style write-back would write.
	e.srv.OnRequest("POST", fmt.Sprintf("/qemu/%d/status/start$", gwID), func() {
		e.srv.RemoveVM(gwID)
		key := fmt.Sprintf("vm:%d", gwID)
		if f := e.srv.FirewallFile(key); f != "" {
			_ = os.Remove(f)
		}
		e.srv.DropFirewallScope(key)
	}, 1)
	before := len(e.srv.Writes())
	e.pass()
	for _, w := range e.srv.Writes()[before:] {
		if strings.Contains(w, fmt.Sprintf("/qemu/%d/firewall", gwID)) {
			t.Fatalf("firewall written to a gateway that is gone: %s", w)
		}
	}
	if n := e.events(resources.EvTenantGatewayReconfigured); n != 0 {
		t.Fatalf("%d reconfigured events", n)
	}
	e.pass()
	if e.events(resources.EvTenantGatewayRecreated) != 1 {
		t.Fatalf("not rebuilt: %s", e.statusJSON())
	}
	e.converge(60)
	e.wantPhase(resources.TenantReady)
}

// A deleted work VM is only reported (Critical event once), never rebuilt.
func TestHealthWorkMissing(t *testing.T) {
	e := ready(t)
	e.srv.RemoveVM(workID)
	e.pass()
	e.pass()
	e.wantCond(resources.CondWorkPower, resources.CondFalse, "Missing")
	e.wantPhase(resources.TenantDegraded)
	if n := e.events(resources.EvTenantWorkMissing); n != 1 {
		t.Fatalf("%d events", n)
	}
	if _, ok := e.vm(workID); ok {
		t.Fatal("work VM rebuilt")
	}
}

// spec.work.power: Stopped shuts the VM down with onboot 0 first; Unmanaged
// leaves it alone; Running starts it with onboot 1. Power is no step input,
// so no step runs again.
func TestHealthWorkPower(t *testing.T) {
	e := ready(t)
	clones := strings.Count(strings.Join(e.srv.Writes(), "\n"), "/clone")
	e.spec.Work.Power = resources.PowerStopped
	e.declare()
	e.converge(10)
	if vm, _ := e.vm(workID); vm.Status != "stopped" || vm.Config["onboot"] != "0" {
		t.Fatalf("work %s onboot %s", vm.Status, vm.Config["onboot"])
	}
	e.wantPhase(resources.TenantReady)
	e.spec.Work.Power = resources.PowerUnmanaged
	e.declare()
	e.converge(10)
	e.srv.SetVMStatus(workID, "running")
	e.converge(10)
	if vm, _ := e.vm(workID); vm.Status != "running" || vm.Config["onboot"] != "0" {
		t.Fatalf("unmanaged touched: %s onboot %s", vm.Status, vm.Config["onboot"])
	}
	e.srv.SetVMStatus(workID, "stopped")
	e.spec.Work.Power = resources.PowerRunning
	e.declare()
	e.converge(10)
	if vm, _ := e.vm(workID); vm.Status != "running" || vm.Config["onboot"] != "1" {
		t.Fatalf("work %s onboot %s", vm.Status, vm.Config["onboot"])
	}
	e.wantPhase(resources.TenantReady)
	if n := strings.Count(strings.Join(e.srv.Writes(), "\n"), "/clone"); n != clones {
		t.Fatal("power change rebuilt a VM")
	}
}

// Disk limits are written back on scsi0, both after a declaration change
// and after an external change.
func TestHealthDiskLimits(t *testing.T) {
	e := ready(t)
	e.spec.Work.DiskLimits.IOPSRead = 12000
	e.declare()
	e.converge(10)
	if vm, _ := e.vm(workID); !strings.Contains(vm.Config["scsi0"], "iops_rd=12000") {
		t.Fatalf("scsi0 %s", vm.Config["scsi0"])
	}
	vm, _ := e.vm(workID)
	e.srv.SetVMConfig(workID, "scsi0", strings.Replace(vm.Config["scsi0"], "iops_rd=12000", "iops_rd=99999", 1))
	e.pass()
	if vm, _ := e.vm(workID); !strings.Contains(vm.Config["scsi0"], "iops_rd=12000") {
		t.Fatalf("scsi0 %s", vm.Config["scsi0"])
	}
	e.wantCond(resources.CondConfigInSync, resources.CondTrue, "")
	// Sizes are only reported.
	e.srv.SetVMConfig(workID, "cores", "8")
	e.pass()
	e.wantCond(resources.CondConfigInSync, resources.CondFalse, "SizesChanged")
	if e.events(resources.EvTenantConfigDrift) != 1 {
		t.Fatal("no drift event")
	}
	if vm, _ := e.vm(workID); vm.Config["cores"] != "8" {
		t.Fatal("sizes corrected")
	}
}

// The gateway firewall is written back.
func TestHealthGatewayFirewall(t *testing.T) {
	e := ready(t)
	ctx := context.Background()
	scope := e.pc.VMFirewallScope(gwID)
	if err := e.pc.DeleteFirewallRule(ctx, scope, 0); err != nil {
		t.Fatal(err)
	}
	e.pass()
	if _, rules, _ := e.srv.FirewallScope(fmt.Sprintf("vm:%d", gwID)); len(rules) != 3 {
		t.Fatalf("rules %v", rules)
	}
	e.wantCond(resources.CondConfigInSync, resources.CondTrue, "")
	if e.events(resources.EvTenantGatewayReconfigured) != 1 {
		t.Fatal("no event")
	}
}

// Services down and a drifted config, seen by the patrol, are corrected.
func TestHealthPatrolCorrections(t *testing.T) {
	e := ready(t)
	ctx := context.Background()
	e.g.set(func(g *guests) { g.down[gwID] = map[string]string{"sing-box": "stopped", "nftables": "started"} })
	e.c.PatrolOnce(ctx)
	e.pass()
	if e.g.count("restart-services") != 1 || e.events(resources.EvTenantGatewayRestarted) != 1 {
		t.Fatalf("calls %v", e.g.calls)
	}
	e.wantCond(resources.CondGatewayHealthy, resources.CondTrue, "")
	applies := e.g.count("claudam-gw apply")
	e.g.set(func(g *guests) {
		in := g.applied[gwID]
		in.ConfigDigest = "sha256:" + strings.Repeat("0", 64)
		g.applied[gwID] = in
	})
	e.c.PatrolOnce(ctx)
	e.pass()
	if e.g.count("claudam-gw apply") != applies+1 || e.events(resources.EvTenantGatewayReconfigured) != 1 {
		t.Fatalf("apply not re-run: %v", e.g.calls)
	}
	e.c.PatrolOnce(ctx)
	e.pass()
	e.wantCond(resources.CondGatewayHealthy, resources.CondTrue, "")
	e.wantPhase(resources.TenantReady)
}

// Services found down while the gateway has run for less than two minutes
// are not corrected: GatewayHealthy keeps its value and the patrol reads
// again on the next tick; after two minutes they are (04 §4.7, R8).
func TestHealthServicesGraceAfterBoot(t *testing.T) {
	e := ready(t)
	ctx := context.Background()
	e.g.set(func(g *guests) { g.down[gwID] = map[string]string{"sing-box": "stopped", "nftables": "started"} })
	e.srv.SetVMUptime(gwID, 30)
	e.c.PatrolOnce(ctx)
	e.pass()
	if e.g.count("restart-services") != 0 || e.events(resources.EvTenantGatewayRestarted) != 0 {
		t.Fatalf("corrected within the grace: %v", e.g.calls)
	}
	e.wantCond(resources.CondGatewayHealthy, resources.CondTrue, "")
	e.wantPhase(resources.TenantReady)
	reads := e.g.count("claudam-gw status")
	e.c.PatrolOnce(ctx)
	if e.g.count("claudam-gw status") != reads+1 {
		t.Fatal("status not re-read on the next tick")
	}
	e.srv.SetVMUptime(gwID, int64(resources.GatewayServicesGrace.Seconds()))
	e.pass()
	if e.g.count("restart-services") != 1 || e.events(resources.EvTenantGatewayRestarted) != 1 {
		t.Fatalf("not corrected after the grace: %v", e.g.calls)
	}
}

// ProxyHealthy goes false after three proxy-side verdicts in a row;
// neutral verdicts neither count nor clear; Pass recovers.
func TestHealthProxy(t *testing.T) {
	e := ready(t)
	ctx := context.Background()
	addr := e.spec.Gateway.Proxy.Address
	verdict := func(v string) {
		e.g.set(func(g *guests) { g.verdicts[addr] = v })
		e.c.PatrolOnce(ctx)
		e.pass()
	}
	e.c.PatrolOnce(ctx) // the first sight schedules the selfcheck
	verdict(gwapi.VerdictProxyUnreachable)
	verdict(gwapi.VerdictInconclusive)
	verdict(gwapi.VerdictProxyUnreachable)
	e.wantCond(resources.CondProxyHealthy, resources.CondTrue, "")
	verdict(gwapi.VerdictProxyUnreachable)
	e.wantCond(resources.CondProxyHealthy, resources.CondFalse, gwapi.VerdictProxyUnreachable)
	e.wantPhase(resources.TenantDegraded)
	if e.events(resources.EvTenantProxyUnhealthy) != 1 {
		t.Fatal("no event")
	}
	// The tenant keeps its proxy: ProxyVerified stays done.
	e.wantCond(resources.CondProxyVerified, resources.CondTrue, "")
	verdict(gwapi.VerdictPass)
	e.wantCond(resources.CondProxyHealthy, resources.CondTrue, "")
	if e.events(resources.EvTenantProxyRecovered) != 1 {
		t.Fatal("no recovery event")
	}
	e.wantPhase(resources.TenantReady)
}

// Paused: drift is reported, nothing is corrected and nothing counts.
func TestHealthPaused(t *testing.T) {
	e := ready(t)
	e.pause(true)
	e.srv.SetVMStatus(gwID, "stopped")
	e.srv.RemoveVM(workID)
	for i := 0; i < 8; i++ {
		e.pass()
	}
	if vm, _ := e.vm(gwID); vm.Status != "stopped" {
		t.Fatal("corrected while paused")
	}
	e.wantCond(resources.CondGatewayRunning, resources.CondFalse, "Stopped")
	if e.events(resources.EvDriftFlapping) != 0 {
		t.Fatal("paused passes counted towards flapping")
	}
	e.pause(false)
	e.pass()
	if vm, _ := e.vm(gwID); vm.Status != "running" {
		t.Fatal("not corrected after resume")
	}
}

// More than five corrections within the hour: the item is flapping and
// only observed.
func TestHealthFlapping(t *testing.T) {
	e := ready(t)
	for i := 0; i < resources.FlapLimitDefault; i++ {
		e.srv.SetVMStatus(gwID, "stopped")
		e.pass()
		if vm, _ := e.vm(gwID); vm.Status != "running" {
			t.Fatalf("correction %d did not run", i+1)
		}
	}
	e.srv.SetVMStatus(gwID, "stopped")
	e.pass()
	if vm, _ := e.vm(gwID); vm.Status != "stopped" {
		t.Fatal("sixth correction ran")
	}
	e.wantCond(resources.CondGatewayRunning, resources.CondFalse, resources.ReasonFlapping)
	if e.events(resources.EvDriftFlapping) != 1 {
		t.Fatal("no flapping event")
	}
}

// The flap limit comes from the accepted HostConfig's policies, not the
// built-in default (02 §1.3: policies.flapLimitPerHour is mutable).
func TestHealthFlapLimitFromHostConfig(t *testing.T) {
	e := ready(t)
	hc := fixture.HostConfigSpec()
	hc.Policies.FlapLimitPerHour = 2
	e.put(resources.KindHostConfig, node, 2, hc)
	for i := 0; i < 2; i++ {
		e.srv.SetVMStatus(gwID, "stopped")
		e.pass()
		if vm, _ := e.vm(gwID); vm.Status != "running" {
			t.Fatalf("correction %d did not run", i+1)
		}
	}
	e.srv.SetVMStatus(gwID, "stopped")
	e.pass()
	if vm, _ := e.vm(gwID); vm.Status != "stopped" {
		t.Fatal("third correction ran with flapLimitPerHour 2")
	}
	e.wantCond(resources.CondGatewayRunning, resources.CondFalse, resources.ReasonFlapping)
}

// Crash at each fault point of the health operations; after the restart
// the next passes converge to a healthy tenant (06 M6).
func TestHealthCrashPoints(t *testing.T) {
	type tc struct {
		op    string
		sync  bool
		drift func(e *env)
	}
	cases := []tc{
		{"health.gw.start", false, func(e *env) { e.srv.SetVMStatus(gwID, "stopped") }},
		{"health.gw.restart", true, func(e *env) {
			e.g.set(func(g *guests) { g.down[gwID] = map[string]string{"sing-box": "stopped"} })
			e.c.PatrolOnce(context.Background())
		}},
		{"health.gw.apply", true, func(e *env) {
			e.g.set(func(g *guests) {
				in := g.applied[gwID]
				in.ConfigDigest = "sha256:" + strings.Repeat("0", 64)
				g.applied[gwID] = in
			})
			e.c.PatrolOnce(context.Background())
		}},
		{"health.gw.fw", true, func(e *env) {
			_ = e.pc.DeleteFirewallRule(context.Background(), e.pc.VMFirewallScope(gwID), 0)
		}},
		{"health.work.power", false, func(e *env) {
			e.spec.Work.Power = resources.PowerRunning
			e.declare()
			e.converge(10)
			e.srv.SetVMStatus(workID, "stopped")
		}},
		{"health.work.limits", true, func(e *env) {
			vm, _ := e.vm(workID)
			e.srv.SetVMConfig(workID, "scsi0", strings.Replace(vm.Config["scsi0"], "iops_rd=30000", "iops_rd=1", 1))
		}},
	}
	for _, c := range cases {
		pts := []string{"pre", "sent", "tracked", "done"}
		if c.sync {
			pts = []string{"pre", "sent", "done"}
		}
		for _, p := range pts {
			pt := c.op + ":" + p
			t.Run(pt, func(t *testing.T) {
				e := ready(t)
				c.drift(e)
				if !e.crashDuring(pt, 5) {
					t.Fatalf("point %s never reached", pt)
				}
				e.restart()
				for i := 0; i < 3; i++ {
					e.c.PatrolOnce(context.Background())
					e.converge(20)
				}
				e.wantPhase(resources.TenantReady)
				for _, typ := range []string{resources.CondGatewayRunning, resources.CondGatewayHealthy, resources.CondWorkPower, resources.CondConfigInSync} {
					e.wantCond(typ, resources.CondTrue, "")
				}
				if gw, _ := e.vm(gwID); gw.Status != "running" {
					t.Fatal("gateway not running")
				}
				if w, _ := e.vm(workID); w.Status != "running" || !strings.Contains(w.Config["scsi0"], "iops_rd=30000") {
					t.Fatalf("work %s %s", w.Status, w.Config["scsi0"])
				}
				if _, rules, _ := e.srv.FirewallScope(fmt.Sprintf("vm:%d", gwID)); len(rules) != 3 {
					t.Fatalf("rules %v", rules)
				}
			})
		}
	}
}

// pveWrites lists the writes that change PVE (Guest Agent calls only
// read the gateway here).
func pveWrites(e *env) []string {
	var out []string
	for _, w := range e.srv.Writes() {
		if !strings.Contains(w, "/agent/") {
			out = append(out, w)
		}
	}
	return out
}

// The tenant shuts its work VM down itself (power Unmanaged): left alone,
// and the status shows it as it is (06 M6 「租户自己关机」).
func TestHealthTenantShutdown(t *testing.T) {
	e := ready(t)
	if e.spec.Work.Power != resources.PowerUnmanaged {
		t.Fatalf("fixture power %s", e.spec.Work.Power)
	}
	before := len(pveWrites(e))
	e.srv.SetVMStatus(workID, "stopped")
	e.converge(10)
	if vm, _ := e.vm(workID); vm.Status != "stopped" {
		t.Fatalf("work VM %s", vm.Status)
	}
	if st := e.status(); st.Work == nil || st.Work.Power != "stopped" {
		t.Fatalf("status %s", e.statusJSON())
	}
	e.wantCond(resources.CondWorkPower, resources.CondTrue, "")
	e.wantPhase(resources.TenantReady)
	if w := pveWrites(e); len(w) != before {
		t.Fatalf("writes %v", w[before:])
	}
}

// A proxy swap on a delivered tenant reconfigures the gateway in place
// (same incarnation). What the patrol read before belongs to the old
// config: it must not be taken for drift, and the old proxy's failures
// must not count against the new one (04 §4.7; R7 step 5, 07 §2.12).
func TestHealthAfterProxySwap(t *testing.T) {
	e := ready(t)
	ctx := context.Background()
	old := e.spec.Gateway.Proxy.Address
	e.c.PatrolOnce(ctx) // reads claudam-gw status, schedules the selfcheck
	for i := 0; i < resources.ProxyHealthFailuresToFalse-1; i++ {
		e.g.set(func(g *guests) { g.verdicts[old] = gwapi.VerdictProxyUnreachable })
		e.c.PatrolOnce(ctx)
		e.pass()
	}
	e.wantCond(resources.CondProxyHealthy, resources.CondTrue, "")
	applies := e.g.count("claudam-gw apply")

	e.secret("proxy-"+id, 3, "proxy-user", "proxy-pass-3")
	e.spec.Gateway.Proxy.Address, e.spec.Gateway.Proxy.Port = "1.2.3.170", 20000
	e.spec.Gateway.Proxy.Credentials.Version = 3
	e.declare()
	e.converge(40)
	e.wantPhase(resources.TenantReady)
	if n := e.g.count("claudam-gw apply"); n != applies+1 {
		t.Fatalf("claudam-gw apply ran %d times for one swap", n-applies)
	}
	if n := e.events(resources.EvTenantGatewayReconfigured); n != 0 {
		t.Fatalf("%d drift corrections after the swap", n)
	}
	var d struct {
		Proxy    string `json:"proxy"`
		EgressIP string `json:"egressIP"`
		Streak   int    `json:"streak"`
	}
	c := e.cond(resources.CondProxyHealthy)
	if err := json.Unmarshal(c.Details, &d); err != nil || d.EgressIP != "1.2.3.170" || d.Streak != 0 {
		t.Fatalf("ProxyHealthy after the swap: %s", c.Details)
	}

	// The patrol reads the new config: still no drift.
	e.c.PatrolOnce(ctx)
	e.pass()
	e.wantCond(resources.CondGatewayHealthy, resources.CondTrue, "")
	if n := e.events(resources.EvTenantGatewayReconfigured); n != 0 || e.g.count("claudam-gw apply") != applies+1 {
		t.Fatalf("drift after the patrol read the new config: %v", e.g.calls)
	}
	// One failure of the new proxy is one, not three.
	e.g.set(func(g *guests) { g.verdicts["1.2.3.170"] = gwapi.VerdictProxyUnreachable })
	e.c.PatrolOnce(ctx)
	e.pass()
	e.wantCond(resources.CondProxyHealthy, resources.CondTrue, "")
	e.wantPhase(resources.TenantReady)
}
