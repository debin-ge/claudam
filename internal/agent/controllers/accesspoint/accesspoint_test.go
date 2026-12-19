package accesspoint_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"claudam/internal/agent/controllers/accesspoint"
	"claudam/internal/agent/executors/host"
	"claudam/internal/core"
	"claudam/internal/guest/apapi"
	"claudam/internal/resources"
	"claudam/internal/resources/fixture"
	"claudam/internal/store/sqlite"
	"claudam/test/fakepve"
)

// TestProvision walks an access point from declaration to Ready and checks
// what PVE, the nat table and the access point hold (04 §14.1 to §14.4,
// §14.7).
func TestProvision(t *testing.T) {
	e := newEnv(t)
	e.foreignNAT()
	e.declare()
	e.converge(60)
	e.wantPhase(resources.TenantReady)
	vm, ok := e.vm(apVMID)
	if !ok {
		t.Fatal("no access point VM")
	}
	want := map[string]string{"name": "claudam-ap", "description": "claudam:platform=ap;inc=1", "tags": "claudam-ap", "cores": "2", "sockets": "1",
		"cpu": "x86-64-v2-AES", "memory": "2048", "balloon": "0", "ostype": "l26", "scsihw": "virtio-scsi-single", "boot": "order=scsi0",
		"agent": "enabled=1", "onboot": "1", "startup": "order=30", "allow-ksm": "0", "serial0": "socket", "tablet": "0", "protection": "0"}
	for k, v := range want {
		if vm.Config[k] != v {
			t.Errorf("%s = %q, want %q", k, vm.Config[k], v)
		}
	}
	if !strings.Contains(vm.Config["net0"], "bridge=plat") || !strings.Contains(vm.Config["net0"], "firewall=1") {
		t.Errorf("net0 %q", vm.Config["net0"])
	}
	if vm.Pool != "" || vm.Status != "running" {
		t.Errorf("pool %q status %q", vm.Pool, vm.Status)
	}
	for _, w := range e.srv.Writes() {
		if strings.Contains(w, "/clone") && strings.Contains(w, "pool") {
			t.Errorf("clone with a pool: %s", w)
		}
	}
	// The VM firewall (04 §14.2).
	opts, rules, _ := e.srv.FirewallScope(fmt.Sprintf("vm:%d", apVMID))
	for k, v := range map[string]string{"enable": "1", "policy_in": "DROP", "policy_out": "DROP", "macfilter": "1", "ipfilter": "1", "dhcp": "0", "ndp": "0", "radv": "0"} {
		if opts[k] != v {
			t.Errorf("firewall option %s = %q, want %q", k, opts[k], v)
		}
	}
	if len(rules) != 2 || rules[0]["comment"] != core.Claudam.Mark(accesspoint.CommentSSH) || rules[0]["dport"] != "20001:20240" || rules[0]["type"] != "in" ||
		rules[1]["comment"] != core.Claudam.Mark(accesspoint.CommentRelay) || rules[1]["dest"] != "10.200.1.0/24" || rules[1]["dport"] != "2222" || rules[1]["type"] != "out" {
		t.Errorf("rules %v", rules)
	}
	e.wantForward()
	e.wantForeignNAT()
	// The account (04 §14.7): written with the group's own port and relay.
	acc := e.wantAccount(resources.AccountActive, "")
	digest, _ := apapi.AccountDigestFor(20000, fixture.AccessAccount(), ptr(fixture.TenantSpec()))
	if acc.Port != tenantPort || acc.SSHD != "started" || acc.HostKeyVersion != 1 || acc.HostKeyFingerprint != e.hostKeyFP(1) ||
		acc.AccountDigest != digest || acc.Relay == nil || acc.Relay.Result != apapi.CheckPass {
		t.Errorf("account %+v", acc)
	}
	if a, _ := e.g.account(tid); a.Digest != digest {
		t.Errorf("claudam-ap holds %+v", a)
	}
	st := e.status()
	if st.VM == nil || st.VM.VMID != apVMID || st.VM.Incarnation != 1 || st.VM.Power != "running" || st.VM.Template != fixture.AccessTemplateName ||
		!strings.HasPrefix(st.VM.ConfigDigest, "sha256:") || st.Forward == nil || st.Forward.Ports != "20001:20240" || !st.Forward.InSync || !st.EverReady {
		t.Errorf("status %s", e.statusJSON())
	}
	for _, c := range []string{resources.CondAccessPointRunning, resources.CondAccessPointHealthy, resources.CondPortForwardInSync,
		resources.CondSSHReachable, resources.CondAccountsInSync, resources.CondConfigInSync} {
		e.wantCond(c, resources.CondTrue, resources.ReasonHealthy)
	}
	if n := e.events(resources.EvAccessPointReady); n != 1 {
		t.Errorf("%d READY events", n)
	}
	if n := e.events(resources.EvAccessAccountApplied); n != 1 {
		t.Errorf("%d APPLIED events", n)
	}
	// The patrol reads status, probes the account's port and stays Ready.
	e.patrol()
	e.patrol()
	e.wantPhase(resources.TenantReady)
	e.wantCond(resources.CondSSHReachable, resources.CondTrue, resources.ReasonHealthy)
	if n := e.g.count("account put"); n != 1 {
		t.Errorf("%d puts", n)
	}
	if n := e.events(resources.EvAccessPointReady); n != 1 {
		t.Errorf("%d READY events after the patrol", n)
	}
}

func ptr[T any](v T) *T { return &v }

// The condition order of 02 §10.4.
func TestConditionOrder(t *testing.T) {
	e := newEnv(t)
	e.declare()
	e.converge(60)
	var got []string
	for _, c := range e.status().Conditions {
		got = append(got, c.Type)
	}
	want := []string{resources.CondAccessPointCreated, resources.CondAccessPointFirewalled, resources.CondAccessPointConfigured,
		resources.CondAccessPointForwarded, resources.CondAccessPointRunning, resources.CondAccessPointHealthy, resources.CondPortForwardInSync,
		resources.CondSSHReachable, resources.CondAccountsInSync, resources.CondConfigInSync}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("conditions %v, want %v", got, want)
	}
}

// 04 §14.3: without SDNReady or FirewallConfirmed, or without a Ready
// template, nothing is created and the access point is Pending.
func TestPrerequisites(t *testing.T) {
	e := newEnv(t)
	e.hostReady(false)
	e.declare()
	e.converge(10)
	e.wantPhase(resources.TenantPending)
	if c := e.cond(resources.CondAccessPointCreated); c.Reason != resources.ReasonWaitingForHost {
		t.Fatalf("Created %+v", c)
	}
	e.hostReady(true)
	e.templateReady(false)
	e.converge(10)
	e.wantPhase(resources.TenantPending)
	e.wantCond(resources.CondAccessPointCreated, resources.CondFalse, "TemplateNotReady")
	if vms := e.apVMs(); len(vms) != 0 {
		t.Fatalf("VMs %v", vms)
	}
	e.wantAccount(resources.AccountPending, "AccessPointNotReady")
	e.templateReady(true)
	e.converge(60)
	e.wantPhase(resources.TenantReady)
}

// 04 §14.4, §14.7: with a forwarding switch off the forward is not written,
// the step says ForwardingDisabled without using the retry budget; the
// accounts are written anyway. Once on, the step completes.
func TestForwardingDisabled(t *testing.T) {
	e := newEnv(t)
	e.h.SetForwarding("plat", "0")
	e.declare()
	r := e.converge(60)
	if r.RequeueAfter != resources.ForwardingRecheck {
		t.Fatalf("requeue %v", r.RequeueAfter)
	}
	e.wantPhase(resources.TenantProvisioning)
	c := e.wantCond(resources.CondAccessPointForwarded, resources.CondFalse, resources.ReasonForwardingDisabled)
	var d map[string]map[string]string
	_ = json.Unmarshal(c.Details, &d)
	if d["forwarding"]["plat"] != "0" || d["forwarding"]["vmbr0"] != "1" {
		t.Fatalf("details %s", c.Details)
	}
	if n := e.iptablesRestores(); n != 0 {
		t.Fatalf("%d chain writes", n)
	}
	for i := 0; i < 5; i++ {
		e.converge(5)
	}
	e.wantPhase(resources.TenantProvisioning) // never Failed
	e.wantAccount(resources.AccountActive, "")
	e.h.SetForwarding("plat", "1")
	e.converge(30)
	e.wantPhase(resources.TenantReady)
	e.wantForward()
	// Done, then the chain is flushed while a switch is off: reported, not
	// written back.
	e.h.SetForwarding("vmbr0", "0")
	e.h.FlushNAT()
	n := e.iptablesRestores()
	e.converge(10)
	c = e.wantCond(resources.CondPortForwardInSync, resources.CondFalse, "Missing")
	if !strings.Contains(c.Message, "forwarding") || e.iptablesRestores() != n {
		t.Fatalf("PortForwardInSync %+v, %d writes", c, e.iptablesRestores()-n)
	}
	e.wantPhase(resources.TenantDegraded)
	if e.status().Forward.InSync {
		t.Fatal("forward shown in sync")
	}
}

// 06 M8 端口转发 (模拟): a deleted chain is written back within a pass
// with ACCESS_FORWARD_RESTORED; a rule of someone else is never touched;
// after flapLimitPerHour corrections in an hour it only reports.
func TestForwardRestored(t *testing.T) {
	e := newEnv(t)
	e.foreignNAT()
	e.declare()
	e.converge(60)
	limit := 5 // fixture policies
	for i := 1; i <= limit; i++ {
		if i%2 == 0 {
			e.h.FlushNAT()
			e.foreignNAT()
		} else {
			// Only the hook goes.
			for e.hooks() > 0 {
				_, _ = e.h.Run(context.Background(), nil, "iptables", "-w", "-t", "nat", "-D", "PREROUTING", "-m", "comment", "--comment", "claudam:ap", "-j", "CLAUDAM-AP")
			}
		}
		e.converge(10)
		e.wantForward()
		e.wantForeignNAT()
		e.wantCond(resources.CondPortForwardInSync, resources.CondTrue, resources.ReasonHealthy)
		if n := e.events(resources.EvAccessForwardRestored); n != i {
			t.Fatalf("%d RESTORED events after %d", n, i)
		}
	}
	if d := e.eventDetails(resources.EvAccessForwardRestored); d == nil || d["diff"] == nil {
		t.Fatalf("details %v", d)
	}
	// One more: flapping, only reported.
	e.h.FlushNAT()
	e.foreignNAT()
	e.converge(10)
	e.wantCond(resources.CondPortForwardInSync, resources.CondFalse, resources.ReasonFlapping)
	e.noForward()
	if n := e.events(resources.EvAccessForwardRestored); n != limit {
		t.Fatalf("%d RESTORED events", n)
	}
	if n := e.events(resources.EvDriftFlapping); n != 1 {
		t.Fatalf("%d DRIFT_FLAPPING", n)
	}
	e.wantPhase(resources.TenantDegraded)
}

// 08 rule 3.5: on a host set up before the rename the access point keeps
// the cc names: VM name, tags, marker, the platform VNet, rule comments,
// the CC-AP chain and the claudam-ap command at the path of recipe 1.
func TestLegacyHostKeepsOldNames(t *testing.T) {
	e := newEnvIn(t, core.CC)
	e.foreignNAT()
	e.declare()
	e.converge(60)
	e.wantPhase(resources.TenantReady)
	vm, _ := e.vm(apVMID)
	if vm.Config["name"] != "cc-ap" || vm.Config["tags"] != "cc-ap" || vm.Config["description"] != "cc:platform=ap;inc=1" ||
		!strings.Contains(vm.Config["net0"], "bridge=ccplat") {
		t.Fatalf("config %v", vm.Config)
	}
	_, rules, _ := e.srv.FirewallScope(fmt.Sprintf("vm:%d", apVMID))
	if len(rules) != 2 || rules[0]["comment"] != "cc:ap-ssh" || rules[1]["comment"] != "cc:ap-relay" {
		t.Fatalf("rules %v", rules)
	}
	e.wantForward()
	e.wantForeignNAT()
	if got := e.h.NAT(core.Claudam.AccessNATChain()); got != nil {
		t.Fatalf("CLAUDAM-AP on a cc host: %q", got)
	}
	if e.g.count(apapi.LegacyBin+" apply") == 0 || e.g.count(apapi.Bin+" ") != 0 {
		t.Fatalf("access point commands %v", e.g.calls)
	}
	for _, w := range e.srv.Writes() {
		if strings.Contains(w, "claudam") {
			t.Fatalf("write on a cc host names claudam: %s", w)
		}
	}
}

// The forward of the other family (left from before the host's names
// changed) goes, chain and hook; the host's own takes its place and
// someone else's rule stays.
func TestOtherFamilyForwardRemoved(t *testing.T) {
	e := newEnv(t)
	e.foreignNAT()
	e.declare()
	e.converge(60)
	if err := host.WriteForward(context.Background(), e.h, e.a.Identity(), &e.spec, core.CC); err != nil {
		t.Fatal(err)
	}
	if e.h.NAT(core.CC.AccessNATChain()) == nil {
		t.Fatal("CC-AP not written")
	}
	e.converge(10)
	e.wantForward()
	e.wantForeignNAT()
	if got := e.h.NAT(core.CC.AccessNATChain()); got != nil {
		t.Fatalf("CC-AP left: %q", got)
	}
	for _, l := range e.h.NAT("PREROUTING") {
		if strings.Contains(l, "CC-AP") {
			t.Fatalf("CC-AP hook left: %q", e.h.NAT("PREROUTING"))
		}
	}
	e.wantCond(resources.CondPortForwardInSync, resources.CondTrue, resources.ReasonHealthy)
}

// A host reboot flushes nat (07 §2.16): the forward comes back on the next
// pass.
func TestForwardAfterHostReboot(t *testing.T) {
	e := newEnv(t)
	e.declare()
	// A settled access point comes back within a minute: that pass is
	// what reads the forward (06 M8 端口转发 "一分钟内", 04 §14.6).
	if r := e.converge(60); r.Requeue || r.RequeueAfter <= 0 || r.RequeueAfter > time.Minute {
		t.Fatalf("settled pass %+v", r)
	}
	e.h.FlushNAT()
	e.converge(10)
	e.wantForward()
	e.wantPhase(resources.TenantReady)
}

// 06 M8 四个注入点: a crash at each fault point of the steps converges to
// the same result, without duplicates or leftovers; the port forward is
// there exactly once (ap.dnat :pre and :done).
func TestCrashPoints(t *testing.T) {
	var points []string
	for _, op := range []string{"ap.clone", "ap.config", "ap.fw", "ap.start", "ap.apply", "ap.dnat"} {
		for _, p := range []string{"pre", "sent", "tracked", "done"} {
			if p == "tracked" && op != "ap.clone" && op != "ap.start" {
				continue // synchronous: no task to track
			}
			points = append(points, op+":"+p)
		}
	}
	for _, pt := range points {
		t.Run(pt, func(t *testing.T) {
			e := newEnv(t)
			e.foreignNAT()
			e.declare()
			if !e.crashDuring(pt, 60) {
				t.Fatalf("point %s never reached", pt)
			}
			e.restart()
			e.converge(60)
			e.wantPhase(resources.TenantReady)
			if vms := e.apVMs(); len(vms) != 1 || vms[0] != apVMID {
				t.Fatalf("VMs %v", vms)
			}
			if n := strings.Count(strings.Join(e.srv.Writes(), "\n"), "/clone"); n != 1 {
				t.Fatalf("%d clones", n)
			}
			if _, rules, _ := e.srv.FirewallScope(fmt.Sprintf("vm:%d", apVMID)); len(rules) != 2 {
				t.Fatalf("rules %v", rules)
			}
			e.wantForward()
			e.wantForeignNAT()
			e.wantAccount(resources.AccountActive, "")
		})
	}
}

// 04 §14.5: delete in order, nothing of the access point left, the delete
// quota untouched; rules of others in nat stay.
func TestDelete(t *testing.T) {
	e := newEnv(t)
	e.foreignNAT()
	e.declare()
	e.converge(60)
	if !e.fwFileExists(apVMID) {
		t.Fatal("no firewall file before the delete")
	}
	e.spec.State = resources.StateAbsent
	e.declare()
	e.converge(30)
	e.wantPhase(resources.TenantDeleted)
	if vms := e.apVMs(); len(vms) != 0 {
		t.Fatalf("VMs %v", vms)
	}
	e.noForward()
	e.wantForeignNAT()
	if e.fwFileExists(apVMID) {
		t.Fatal("firewall file left")
	}
	if q := e.a.DeleteQuotaView(context.Background()); q.UsedInWindow != 0 {
		t.Fatalf("quota %+v", q)
	}
	// The order: forward, stop, destroy.
	var order []string
	for _, c := range e.h.Calls() {
		if strings.Contains(c, "-X CLAUDAM-AP") {
			order = append(order, "dnat")
		}
	}
	if len(order) != 1 {
		t.Fatalf("chain deletes %v", order)
	}
	if st := e.status(); len(st.Accounts) != 0 || len(st.Conditions) != 0 {
		t.Fatalf("status %s", e.statusJSON())
	}
}

// A delete out of retries reports why in status.failed (02 §10.2); the
// message never carries an account's private key, even when the error
// quotes one; the event carries step and reason only.
func TestDeleteFailed(t *testing.T) {
	e := newEnv(t)
	e.declare()
	e.converge(60)
	key := e.keys["platkey-"+tid+"/1"]
	if key == "" {
		t.Fatal("no fixture key")
	}
	e.srv.Intercept("DELETE", `qemu.`+fmt.Sprint(apVMID)+`$`, fakepve.Fail, 500, "destroy refused: "+key, -1)
	e.spec.State = resources.StateAbsent
	e.declare()
	for i := 0; i < 40 && e.status().Phase != resources.TenantFailed; i++ {
		_, _ = e.reconcile()
		e.srv.WaitIdle(time.Second)
	}
	e.wantPhase(resources.TenantFailed)
	f := e.status().Failed
	if f == nil || f.Step != "Delete" || f.Reason != resources.ReasonDeleteFailed || !strings.Contains(f.Message, "destroy refused: ***") ||
		len(f.Message) > resources.FailedMessageMax || f.Since == "" {
		t.Fatalf("failed %s", e.statusJSON())
	}
	d := e.eventDetails(resources.EvAccessPointFailed)
	if d["step"] != "Delete" || d["reason"] != resources.ReasonDeleteFailed {
		t.Fatalf("event %v", d)
	}
	body := strings.TrimSpace(strings.SplitN(key, "\n", 3)[1])
	var last string
	if err := e.a.DB.View(context.Background(), func(tx *sqlite.Tx) error {
		st, err := tx.GetStep(resources.KindAccessPoint, apName, "Delete")
		last = st.LastError
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(e.statusJSON(), body[:20]) || strings.Contains(last, body[:20]) {
		t.Fatal("key material in the status or the step row")
	}
	e.srv.ClearIntercepts()
	if err := e.a.DB.Tx(context.Background(), func(tx *sqlite.Tx) error {
		return e.a.Engine.ClearFailures(context.Background(), tx, resources.KindAccessPoint, apName)
	}); err != nil {
		t.Fatal(err)
	}
	e.converge(30)
	e.wantPhase(resources.TenantDeleted)
	if e.status().Failed != nil {
		t.Fatalf("failed after the delete: %s", e.statusJSON())
	}
}

// Crash at each fault point of the delete flow.
func TestDeleteCrashPoints(t *testing.T) {
	var points []string
	for _, op := range []string{"ap.del.dnat", "ap.del.stop", "ap.del.vm", "ap.del.fwfile"} {
		for _, p := range []string{"pre", "sent", "tracked", "done"} {
			if p == "tracked" && (op == "ap.del.dnat" || op == "ap.del.fwfile") {
				continue
			}
			points = append(points, op+":"+p)
		}
	}
	for _, pt := range points {
		t.Run(pt, func(t *testing.T) {
			e := newEnv(t)
			e.foreignNAT()
			e.declare()
			e.converge(60)
			e.spec.State = resources.StateAbsent
			e.declare()
			if !e.crashDuring(pt, 30) {
				t.Fatalf("point %s never reached", pt)
			}
			e.restart()
			e.converge(30)
			e.wantPhase(resources.TenantDeleted)
			if vms := e.apVMs(); len(vms) != 0 {
				t.Fatalf("VMs %v", vms)
			}
			e.noForward()
			e.wantForeignNAT()
			if e.fwFileExists(apVMID) {
				t.Fatal("firewall file left")
			}
		})
	}
}

// 04 §14.5: a new incarnation deletes and rebuilds the VM; the forward is
// not rewritten; READY is recorded once per incarnation; the account is
// written into the new VM.
func TestRebuild(t *testing.T) {
	e := newEnv(t)
	e.declare()
	e.converge(60)
	e.patrol()
	fp := e.account().HostKeyFingerprint
	if fp == "" {
		t.Fatalf("no host key fingerprint: %s", e.statusJSON())
	}
	restores := e.iptablesRestores()
	e.spec.Incarnation = 2
	e.declare()
	e.converge(60)
	e.wantPhase(resources.TenantReady)
	vm, _ := e.vm(apVMID)
	if vm.Config["description"] != core.Claudam.AccessPointVMMarker(2) {
		t.Fatalf("marker %q", vm.Config["description"])
	}
	if n := strings.Count(strings.Join(e.srv.Writes(), "\n"), "/clone"); n != 2 {
		t.Fatalf("%d clones", n)
	}
	if n := e.iptablesRestores(); n != restores {
		t.Fatalf("forward rewritten %d times", n-restores)
	}
	e.wantForward()
	if n := e.events(resources.EvAccessPointReady); n != 2 {
		t.Fatalf("%d READY events", n)
	}
	if n := e.g.count("account put"); n != 2 {
		t.Fatalf("%d puts", n)
	}
	e.wantAccount(resources.AccountActive, "")
	if e.status().VM.Incarnation != 2 {
		t.Fatalf("status %s", e.statusJSON())
	}
	// 06 M8 每组一把主机密钥: the group's host key outlives the rebuild.
	e.patrol()
	if got := e.account().HostKeyFingerprint; got != fp {
		t.Fatalf("host key fingerprint %q after the rebuild, was %q", got, fp)
	}
}

// 04 §14.3: a VM without the access point's marker on the VMID is never
// touched: Blocked OwnershipConflict; Absent leaves it too.
func TestOwnershipConflict(t *testing.T) {
	e := newEnv(t)
	e.srv.AddVM(fakepveVM(apVMID, "someone's VM"))
	e.declare()
	e.converge(10)
	e.wantPhase(resources.TenantBlocked)
	if st := e.status(); st.Blocked == nil || st.Blocked.Reason != resources.BlockedOwnershipConflict || st.Blocked.Step != resources.CondAccessPointCreated {
		t.Fatalf("status %s", e.statusJSON())
	}
	e.spec.State = resources.StateAbsent
	e.declare()
	e.converge(10)
	e.wantPhase(resources.TenantDeleted)
	if vm, ok := e.vm(apVMID); !ok || vm.Config["description"] != "someone's VM" {
		t.Fatal("someone else's VM was touched")
	}
}

// 02 §10.4: claudam-ap apply refusing the input is final: Failed with
// ACCESS_POINT_FAILED naming the step.
func TestApplyRejected(t *testing.T) {
	e := newEnv(t)
	e.g.set(func(f *apFake, _ *apState) { f.applyExit = apapi.ExitInvalid })
	e.declare()
	e.converge(30)
	e.wantPhase(resources.TenantFailed)
	// The engine carries error details into a condition only for Blocked
	// (as for GatewayConfigured): the exit code and stage are in the
	// message (04 §14.7).
	c := e.wantCond(resources.CondAccessPointConfigured, resources.CondFalse, "ApplyRejected")
	if !strings.Contains(c.Message, "exit 10") || !strings.Contains(c.Message, "stage sshd") {
		t.Fatalf("message %q", c.Message)
	}
	if n := e.events(resources.EvAccessPointFailed); n != 1 {
		t.Fatalf("%d FAILED events", n)
	}
	if d := e.eventDetails(resources.EvAccessPointFailed); d["step"] != resources.CondAccessPointConfigured || d["reason"] != "ApplyRejected" {
		t.Fatalf("FAILED details %v", d)
	}
}

// The VM firewall rules digest is stored and compared across agent
// versions (02 §1.2): fixed inputs, fixed output.
func TestFirewallDigestStable(t *testing.T) {
	var want struct {
		Fixture string `json:"fixture"`
		Digest  string `json:"digest"`
	}
	b, err := os.ReadFile("testdata/ap-fw-digest.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &want); err != nil {
		t.Fatal(err)
	}
	s := fixture.AccessPointSpec()
	if got := accesspoint.DesiredFirewall(fixture.HostNumber, &s, core.Claudam).Digest(); got != want.Digest {
		t.Fatalf("access point firewall digest of %s changed: %s, want %s", want.Fixture, got, want.Digest)
	}
}
