package accesspoint_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"claudam/internal/agent/config"
	"claudam/internal/guest/apapi"
	"claudam/internal/resources"
	"claudam/internal/resources/fixture"
	"claudam/internal/store/sqlite"
)

// ready provisions the fixture access point.
func ready(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	e.declare()
	e.converge(60)
	e.wantPhase(resources.TenantReady)
	return e
}

// ---------- health (04 §14.6) ----------

func TestHealthStopped(t *testing.T) {
	e := ready(t)
	e.srv.SetVMStatus(apVMID, "stopped")
	e.converge(20)
	if vm, _ := e.vm(apVMID); vm.Status != "running" {
		t.Fatalf("status %s", vm.Status)
	}
	e.wantCond(resources.CondAccessPointRunning, resources.CondTrue, resources.ReasonHealthy)
	if n := e.events(resources.EvAccessPointRestarted); n != 1 {
		t.Fatalf("%d RESTARTED", n)
	}
	if d := e.eventDetails(resources.EvAccessPointRestarted); d["what"] != "vm" {
		t.Fatalf("details %v", d)
	}
	e.patrol()
	e.wantPhase(resources.TenantReady)
}

// The access point did not start because its NIC is on a bridge that is
// not in the kernel: a host rebooted after the SDN apply of the move to
// the new family, before ObjectsMigrated moved the NIC to plat (04
// §15.4.3). The failed starts are not corrections and do not make it
// flap; once the NIC is on plat (as ObjectsMigrated does it, cold), the
// next pass starts it.
func TestHealthStartsOnceTheBridgeIsThere(t *testing.T) {
	e := ready(t)
	vm, _ := e.vm(apVMID)
	net0 := vm.Config["net0"]
	gone := strings.Replace(net0, "bridge=plat", "bridge=ccplat", 1)
	if gone == net0 {
		t.Fatalf("net0 %q is not on plat", net0)
	}
	e.srv.SetVMStatus(apVMID, "stopped")
	e.srv.SetVMConfig(apVMID, "net0", gone)
	writes := len(e.srv.Writes())
	for i := 0; i < 8; i++ {
		_, _ = e.reconcile()
		e.srv.WaitIdle(2 * time.Second)
	}
	if vm, _ := e.vm(apVMID); vm.Status != "stopped" {
		t.Fatalf("status %s with its NIC on a missing bridge", vm.Status)
	}
	starts := 0
	for _, w := range e.srv.Writes()[writes:] {
		if strings.HasSuffix(w, fmt.Sprintf("/qemu/%d/status/start", apVMID)) {
			starts++
		}
	}
	if starts < 2 {
		t.Fatalf("%d start attempts", starts)
	}
	if c := e.cond(resources.CondAccessPointRunning); c.Status != resources.CondFalse || c.Reason != "Stopped" {
		t.Fatalf("AccessPointRunning %+v", c)
	}
	if n := e.events(resources.EvDriftFlapping); n != 0 {
		t.Fatalf("%d flapping events for failed starts", n)
	}
	e.srv.SetVMConfig(apVMID, "net0", net0)
	e.until(20, func() bool {
		vm, _ := e.vm(apVMID)
		return vm.Status == "running" && e.cond(resources.CondAccessPointRunning).Status == resources.CondTrue
	})
	if n := e.events(resources.EvAccessPointRestarted); n != 1 {
		t.Fatalf("%d RESTARTED", n)
	}
}

// The VM is gone: the first three steps are redone (RECREATED); READY is
// not recorded again for the same incarnation.
func TestHealthMissing(t *testing.T) {
	e := ready(t)
	e.srv.RemoveVM(apVMID)
	e.g.set(func(f *apFake, _ *apState) { f.vms = map[string]*apState{} }) // a new disk
	e.converge(60)
	e.wantPhase(resources.TenantReady)
	if n := e.events(resources.EvAccessPointRecreated); n != 1 {
		t.Fatalf("%d RECREATED", n)
	}
	if n := e.events(resources.EvAccessPointReady); n != 1 {
		t.Fatalf("%d READY", n)
	}
	if n := strings.Count(strings.Join(e.srv.Writes(), "\n"), "/clone"); n != 2 {
		t.Fatalf("%d clones", n)
	}
	e.wantAccount(resources.AccountActive, "")
	e.wantForward()
}

// A group's sshd down: `claudam-ap restart-services` after the boot grace; the
// event lists the group. Within the grace nothing is restarted.
func TestHealthServices(t *testing.T) {
	e := ready(t)
	e.srv.SetVMUptime(apVMID, 30)
	e.g.set(func(_ *apFake, s *apState) { s.services["sshd."+tid] = "stopped" })
	e.patrol()
	if n := e.g.count("restart-services"); n != 0 {
		t.Fatalf("restarted within the grace")
	}
	e.srv.SetVMUptime(apVMID, 600)
	e.patrol()
	if n := e.g.count("restart-services"); n != 1 {
		t.Fatalf("%d restarts", n)
	}
	d := e.eventDetails(resources.EvAccessPointRestarted)
	if d["what"] != "services" || fmt.Sprint(d["tenants"]) != "["+tid+"]" {
		t.Fatalf("details %v", d)
	}
	e.patrol()
	e.wantPhase(resources.TenantReady)
	e.wantAccount(resources.AccountActive, "")
}

// Files changed or a different config digest: `claudam-ap apply` again.
func TestHealthConfigDrift(t *testing.T) {
	e := ready(t)
	applies := e.g.count(" apply")
	e.g.set(func(_ *apFake, s *apState) { s.intact = false })
	e.patrol()
	if n := e.g.count(" apply"); n != applies+1 {
		t.Fatalf("%d applies", n-applies)
	}
	if d := e.eventDetails(resources.EvAccessPointReconfigured); d["what"] != "config" || d["reason"] != "FilesModified" {
		t.Fatalf("details %v", d)
	}
	e.patrol()
	e.wantPhase(resources.TenantReady)
}

// The VM firewall changed by hand: written back.
func TestHealthFirewallDrift(t *testing.T) {
	e := ready(t)
	key := fmt.Sprintf("vm:%d", apVMID)
	e.srv.SetFirewallRule(key, 0, "dport", "22")
	e.converge(20)
	if _, rules, _ := e.srv.FirewallScope(key); len(rules) != 2 || rules[0]["dport"] != "20001:20240" {
		t.Fatalf("rules %v", rules)
	}
	if d := e.eventDetails(resources.EvAccessPointReconfigured); d["what"] != "firewall" {
		t.Fatalf("details %v", d)
	}
	e.wantPhase(resources.TenantReady)
}

// SSHReachable: false after two failed probes, with the group and the run
// of failures; back once a probe passes. A key that is not the group's is
// HostKeyMismatch.
func TestSSHReachable(t *testing.T) {
	e := ready(t)
	e.patrol() // the first round after a start only schedules the probes
	e.g.set(func(f *apFake, _ *apState) { f.unreachable[tenantPort] = true })
	e.patrol()
	e.wantCond(resources.CondSSHReachable, resources.CondTrue, resources.ReasonHealthy)
	e.patrol()
	c := e.wantCond(resources.CondSSHReachable, resources.CondFalse, "Unreachable")
	var d map[string]map[string]float64
	_ = json.Unmarshal(c.Details, &d)
	if d["tenants"][tid] != 2 {
		t.Fatalf("details %s", c.Details)
	}
	e.wantPhase(resources.TenantDegraded)
	if n := e.events(resources.EvAccessUnreachable); n != 1 {
		t.Fatalf("%d UNREACHABLE", n)
	}
	e.patrol()
	if n := e.events(resources.EvAccessUnreachable); n != 1 {
		t.Fatalf("%d UNREACHABLE after a third failure", n)
	}
	e.g.set(func(f *apFake, _ *apState) { delete(f.unreachable, tenantPort) })
	e.patrol()
	e.wantCond(resources.CondSSHReachable, resources.CondTrue, resources.ReasonHealthy)
	if n := e.events(resources.EvAccessReachable); n != 1 {
		t.Fatalf("%d REACHABLE", n)
	}
	e.wantPhase(resources.TenantReady)
	e.g.set(func(f *apFake, _ *apState) { f.wrongKey[tenantPort] = true })
	e.patrol()
	e.patrol()
	e.wantCond(resources.CondSSHReachable, resources.CondFalse, "HostKeyMismatch")
}

// ---------- accounts (02 §10.1, 04 §14.7) ----------

// Only accounts of delivered groups of the declared work incarnation are
// written; one that stops qualifying is removed.
func TestAccountEligibility(t *testing.T) {
	e := newEnv(t)
	e.tenant(fixture.TenantSpec(), false, "")
	e.declare()
	e.converge(60)
	e.wantPhase(resources.TenantReady)
	e.wantAccount(resources.AccountInactive, "TenantNotDelivered")
	if n := e.g.count("account put"); n != 0 {
		t.Fatalf("%d puts", n)
	}
	e.tenant(fixture.TenantSpec(), true, "running")
	e.converge(10)
	e.wantAccount(resources.AccountActive, "")
	// Reinstalled work VM, new host key not yet declared.
	s := fixture.TenantSpec()
	s.Work.Incarnation = 2
	e.tenant(s, true, "running")
	e.converge(10)
	e.wantAccount(resources.AccountInactive, "WorkIncarnationMismatch")
	if _, ok := e.g.account(tid); ok {
		t.Fatal("account still on the access point")
	}
	if n := e.events(resources.EvAccessAccountRemoved); n != 1 {
		t.Fatalf("%d REMOVED", n)
	}
	// The group is being deleted.
	s.State = resources.StateAbsent
	e.tenant(s, true, "running")
	e.converge(10)
	e.wantAccount(resources.AccountInactive, "TenantDeleting")
	e.wantCond(resources.CondAccountsInSync, resources.CondTrue, resources.ReasonHealthy)
	e.wantPhase(resources.TenantReady)
}

// A key not received yet: Pending WaitingForSecret, written once it comes.
func TestAccountWaitingForSecret(t *testing.T) {
	e := newEnv(t)
	e.spec.Accounts[0].HostKey.Version = 2
	e.declare()
	e.converge(60)
	e.wantPhase(resources.TenantReady)
	e.wantAccount(resources.AccountPending, "WaitingForSecret")
	e.keySecret("aphost-"+tid, 2)
	e.converge(10)
	a := e.wantAccount(resources.AccountActive, "")
	if a.HostKeyVersion != 2 || a.HostKeyFingerprint != e.hostKeyFP(2) {
		t.Fatalf("account %+v", a)
	}
}

// A failed put: Failed ApplyFailed, AccountsInSync false naming the group,
// no retry before the backoff, no retry budget used; a restart retries at
// once.
func TestAccountPutFails(t *testing.T) {
	e := newEnv(t)
	e.g.set(func(f *apFake, _ *apState) { f.putExit[tid] = apapi.ExitSSHD })
	e.declare()
	e.until(60, func() bool { return e.g.count("account put") == 1 })
	// The put comes once the first three steps are done; the pass for the
	// last step still asks to come back at once (08 §7.22).
	r, err := e.reconcile()
	for i := 0; err == nil && r.Requeue && i < 5; i++ {
		r, err = e.reconcile()
	}
	if err != nil || r.RequeueAfter > resources.AccountBackoffInitial || r.RequeueAfter <= 0 {
		t.Fatalf("requeue %v %v", r.RequeueAfter, err)
	}
	e.wantAccount(resources.AccountFailed, "ApplyFailed")
	c := e.wantCond(resources.CondAccountsInSync, resources.CondFalse, "ApplyFailed")
	var d map[string][]string
	_ = json.Unmarshal(c.Details, &d)
	if len(d["tenants"]) != 1 || d["tenants"][0] != tid {
		t.Fatalf("details %s", c.Details)
	}
	e.wantPhase(resources.TenantDegraded)
	if n := e.g.count("account put"); n != 1 {
		t.Fatalf("%d puts", n)
	}
	if _, err := e.reconcile(); err != nil {
		t.Fatal(err)
	}
	if n := e.g.count("account put"); n != 1 {
		t.Fatalf("retried within the backoff: %d puts", n)
	}
	e.restart()
	e.converge(10)
	e.wantAccount(resources.AccountActive, "")
	e.wantCond(resources.CondAccountsInSync, resources.CondTrue, resources.ReasonHealthy)
	e.wantPhase(resources.TenantReady)
}

// The relay check: HostKeyMismatch fails the account but not
// AccountsInSync (02 §10.4); ACCESS_RELAY_CHECK_FAILED on a change from
// Pass; not checked while the work VM is off.
func TestRelayCheck(t *testing.T) {
	e := newEnv(t)
	e.g.set(func(f *apFake, _ *apState) { f.checks[tid] = apapi.CheckHostKeyMismatch })
	e.declare()
	e.converge(60)
	e.wantAccount(resources.AccountFailed, apapi.CheckHostKeyMismatch)
	e.wantCond(resources.CondAccountsInSync, resources.CondTrue, resources.ReasonHealthy)
	if n := e.events(resources.EvAccessRelayCheckFailed); n != 0 {
		t.Fatalf("%d RELAY_CHECK_FAILED without a Pass before", n)
	}
	e.c.RelayInterval = time.Nanosecond
	e.g.set(func(f *apFake, _ *apState) { f.checks[tid] = apapi.CheckPass })
	e.restart() // the patrol timing is per process
	e.c.RelayInterval = time.Nanosecond
	e.patrol()
	e.patrol()
	e.wantAccount(resources.AccountActive, "")
	e.g.set(func(f *apFake, _ *apState) { f.checks[tid] = apapi.CheckRelayUnreachable })
	e.patrol()
	e.wantAccount(resources.AccountFailed, apapi.CheckRelayUnreachable)
	if n := e.events(resources.EvAccessRelayCheckFailed); n != 1 {
		t.Fatalf("%d RELAY_CHECK_FAILED", n)
	}
	// Work VM off: no check, the last result stays.
	e.tenant(fixture.TenantSpec(), true, "stopped")
	checks := e.g.count(" check")
	e.patrol()
	e.patrol()
	if n := e.g.count(" check"); n != checks {
		t.Fatalf("%d checks while the work VM is off", n-checks)
	}
	e.wantAccount(resources.AccountFailed, apapi.CheckRelayUnreachable)
}

// 06 M8 账号不受中断影响: the agent dies in the middle of `claudam-ap account
// put`; the next run rewrites it and the digest matches.
func TestAccountPutInterrupted(t *testing.T) {
	e := newEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	e.g.set(func(f *apFake, _ *apState) { f.partial, f.onPartial = true, cancel })
	e.declare()
	for i := 0; i < 60 && ctx.Err() == nil; i++ {
		_, _ = e.c.Reconcile(ctx, apName)
		e.srv.WaitIdle(2 * time.Second)
	}
	if ctx.Err() == nil {
		t.Fatal("the put was never reached")
	}
	if a, ok := e.g.account(tid); !ok || a.Digest != "" {
		t.Fatalf("claudam-ap holds %+v %v", a, ok)
	}
	e.restart()
	e.converge(60)
	e.wantPhase(resources.TenantReady)
	acc := e.wantAccount(resources.AccountActive, "")
	if a, _ := e.g.account(tid); a.Digest != acc.AccountDigest || a.Digest == "" {
		t.Fatalf("claudam-ap holds %+v, status %+v", a, acc)
	}
	if n := e.g.count("account put"); n != 2 {
		t.Fatalf("%d puts", n)
	}
}

// Paused: nothing is written, accounts wait; the patrol still reads.
func TestPaused(t *testing.T) {
	e := newEnv(t)
	e.declare()
	e.converge(60)
	pause := config.Paths{Root: e.h.Root}.Pause()
	if err := os.WriteFile(pause, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	e.a.InvalidatePauseCache()
	e.spec.Accounts = []resources.AccessAccount{}
	e.declare()
	e.converge(10)
	if _, ok := e.g.account(tid); !ok {
		t.Fatal("account removed while paused")
	}
	statuses := e.g.count(" status")
	e.c.PatrolOnce(context.Background())
	if e.g.count(" status") == statuses {
		t.Fatal("the patrol did not read while paused")
	}
	if err := os.Remove(pause); err != nil {
		t.Fatal(err)
	}
	e.a.InvalidatePauseCache()
	e.converge(10)
	if _, ok := e.g.account(tid); ok {
		t.Fatal("account still there after resume")
	}
}

// ---------- revocation (06 M8 撤销) ----------

// An account dropped from the declaration (the control plane after DELETE
// …/access-key) goes from the access point in the pass that reads the new
// declaration, and leaves the status; the forward and the VM stay.
func TestAccountRevoked(t *testing.T) {
	e := newEnv(t)
	e.declare()
	e.converge(60)
	e.wantAccount(resources.AccountActive, "")
	e.spec.Accounts = []resources.AccessAccount{}
	e.declare()
	if _, err := e.reconcile(); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.g.account(tid); ok {
		t.Fatal("account still on the access point after one pass")
	}
	if n := e.g.count("account delete"); n != 1 {
		t.Fatalf("%d deletes", n)
	}
	e.converge(10)
	if a := e.status().Accounts; len(a) != 0 {
		t.Fatalf("accounts in status %s", e.statusJSON())
	}
	e.wantPhase(resources.TenantReady)
	e.wantForward()
	if n := e.g.count("account delete"); n != 1 {
		t.Fatalf("%d deletes", n)
	}
}

// A revoke whose first delete fails part-way leaves the group's sshd
// stopped and its record listed. The health check must not start that sshd
// again: the group is no longer to be in effect, the account pass removes
// it (04 §14.6; R13 step 5, 07 §6.5).
func TestRevokeHalfDoneNotRestarted(t *testing.T) {
	e := ready(t)
	e.wantAccount(resources.AccountActive, "")
	e.srv.SetVMUptime(apVMID, 600)
	e.g.set(func(f *apFake, _ *apState) { f.deleteHalf[tid] = true })
	e.spec.Accounts = []resources.AccessAccount{}
	e.declare()
	for range 4 {
		if _, err := e.reconcile(); err != nil {
			t.Fatal(err)
		}
	}
	if n := e.g.count("account delete"); n != 1 {
		t.Fatalf("%d deletes", n)
	}
	var sshd string
	e.g.set(func(_ *apFake, s *apState) { sshd = s.services["sshd."+tid] })
	if n := e.g.count("restart-services"); n != 0 || sshd != "stopped" {
		t.Fatalf("the revoked group's sshd was started again: %d restarts, %q", n, sshd)
	}
	if n := e.events(resources.EvAccessPointRestarted); n != 0 {
		t.Fatalf("%d ACCESS_POINT_RESTARTED", n)
	}
	e.wantCond(resources.CondAccessPointHealthy, resources.CondTrue, resources.ReasonHealthy)
	e.wantCond(resources.CondAccountsInSync, resources.CondFalse, "ApplyFailed")

	// The next delete (after the backoff; a restart drops it) goes through.
	e.restart()
	e.converge(10)
	if _, ok := e.g.account(tid); ok {
		t.Fatal("still on the access point")
	}
	if n := e.g.count("restart-services"); n != 0 {
		t.Fatalf("%d restarts", n)
	}
	e.wantCond(resources.CondAccountsInSync, resources.CondTrue, resources.ReasonHealthy)
	e.wantPhase(resources.TenantReady)
}

// The restart names the groups looked after; nftables and chronyd count
// without any group.
func TestHealthServicesNamesGroups(t *testing.T) {
	e := ready(t)
	e.srv.SetVMUptime(apVMID, 600)
	e.g.set(func(_ *apFake, s *apState) { s.services["sshd."+tid] = "stopped" })
	e.patrol()
	if n := e.g.count("restart-services"); n != 1 {
		t.Fatalf("%d restarts", n)
	}
	in := e.g.lastInput("restart-services")
	var ri apapi.RestartInput
	if err := json.Unmarshal(in, &ri); err != nil || ri.Schema != 1 || len(ri.Tenants) != 1 || ri.Tenants[0] != tid {
		t.Fatalf("input %s", in)
	}
	e.spec.Accounts = []resources.AccessAccount{}
	e.declare()
	e.converge(10)
	e.g.set(func(_ *apFake, s *apState) { s.services["nftables"] = "stopped" })
	e.patrol()
	if n := e.g.count("restart-services"); n != 2 {
		t.Fatalf("%d restarts", n)
	}
	in = e.g.lastInput("restart-services")
	if err := json.Unmarshal(in, &ri); err != nil || ri.Tenants == nil || len(ri.Tenants) != 0 {
		t.Fatalf("input %s", in)
	}
}

// ---------- secrets never land (06 M8 密钥不落地) ----------

func TestKeysNeverLeak(t *testing.T) {
	e := newEnv(t)
	e.g.set(func(f *apFake, _ *apState) { f.putExit[tid] = apapi.ExitSSHD })
	e.declare()
	e.until(60, func() bool { return e.g.count("account put") == 1 })
	e.restart()
	e.converge(10)
	e.patrol()
	e.wantAccount(resources.AccountActive, "")
	// Every 24-byte piece of every key body.
	var pieces []string
	for _, k := range e.keys {
		lines := strings.Split(strings.TrimSpace(k), "\n")
		body := strings.Join(lines[1:len(lines)-1], "")
		for i := 0; i+24 <= len(body); i += 24 {
			pieces = append(pieces, body[i:i+24])
		}
	}
	if len(pieces) == 0 {
		t.Fatal("no keys")
	}
	check := func(what string, b []byte) {
		t.Helper()
		for _, p := range pieces {
			if bytes.Contains(b, []byte(p)) {
				t.Fatalf("private key material in %s", what)
			}
		}
	}
	check("the agent log", []byte(e.logs.String()))
	_ = e.a.Close()
	dir := filepath.Dir(config.Paths{Root: e.h.Root}.DB())
	files, _ := filepath.Glob(filepath.Join(dir, "*"))
	for _, f := range files {
		if b, err := os.ReadFile(f); err == nil {
			check(f, b)
		}
	}
	check("guest commands", []byte(strings.Join(e.g.calls, "\n")))
	check("host commands", []byte(strings.Join(e.h.Calls(), "\n")))
	e.start()
}

// ---------- the local store rebuilt (06 M8 本地库重建) ----------

func TestLocalStoreRebuild(t *testing.T) {
	e := ready(t)
	e.patrol()
	fp := e.account().HostKeyFingerprint
	_ = e.a.Close()
	db := config.Paths{Root: e.h.Root}.DB()
	for _, f := range []string{db, db + "-wal", db + "-shm"} {
		_ = os.Remove(f)
	}
	e.start()
	e.seedDeclarations()
	e.gen = 0
	e.declare()
	e.converge(60)
	e.c.RelayInterval = time.Nanosecond
	e.patrol()
	e.wantPhase(resources.TenantReady)
	a := e.wantAccount(resources.AccountActive, "")
	if a.HostKeyFingerprint != fp || a.Relay == nil || a.Relay.Result != apapi.CheckPass {
		t.Fatalf("account %+v", a)
	}
	if n := e.g.count("account put"); n != 1 {
		t.Fatalf("%d puts", n)
	}
	if n := strings.Count(strings.Join(e.srv.Writes(), "\n"), "/clone"); n != 1 {
		t.Fatalf("%d clones", n)
	}
	e.wantForward()
}

// ---------- the groups are not affected (06 M8 不影响一组) ----------

func TestGroupsUnaffected(t *testing.T) {
	e := newEnv(t)
	snapshot := func() (string, int) {
		st, err := e.a.DB.GetStatus(context.Background(), resources.KindTenant, tid)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		_ = e.a.DB.View(context.Background(), func(tx *sqlite.Tx) error {
			evs, _, err := tx.EventsAfter(0, 1000)
			for _, ev := range evs {
				if ev.ResourceKind == resources.KindTenant {
					n++
				}
			}
			return err
		})
		return string(st.Body), n
	}
	body, events := snapshot()
	same := func(when string) {
		t.Helper()
		if b, n := snapshot(); b != body || n != events {
			t.Fatalf("%s: tenant status or events changed", when)
		}
	}
	// Failed.
	e.g.set(func(f *apFake, _ *apState) { f.applyExit = apapi.ExitInvalid })
	e.declare()
	e.converge(30)
	e.wantPhase(resources.TenantFailed)
	same("Failed")
	// Degraded, then rebuilt (in construction), then gone.
	e.spec.Incarnation = 2
	e.declare()
	e.converge(60)
	e.g.set(func(f *apFake, _ *apState) { f.unreachable[tenantPort] = true })
	e.patrol()
	e.patrol()
	e.patrol()
	e.wantPhase(resources.TenantDegraded)
	same("Degraded")
	e.spec.State = resources.StateAbsent
	e.declare()
	e.converge(30)
	e.wantPhase(resources.TenantDeleted)
	same("Deleted")
}

// ---------- intake (M8-05 收下声明一侧) ----------

func TestIntake(t *testing.T) {
	e := ready(t)
	// Invariant 14: one access point per host.
	if err := e.tryPut(resources.KindAccessPoint, "ap-2", 1, e.spec); resources.CodeOf(err) != resources.CodeUniquenessConflict {
		t.Fatalf("second access point: %v", err)
	}
	// A key referenced by an account cannot be deleted (02 §6.1).
	err := e.a.DeleteSecret(context.Background(), "aphost-"+tid, 1)
	if resources.CodeOf(err) != resources.CodeSecretInUse {
		t.Fatalf("delete: %v", err)
	}
	var re *resources.Error
	if !errors.As(err, &re) || fmt.Sprint(re.Details["accessPoints"]) != "["+apName+"]" {
		t.Fatalf("details of %v", err)
	}
	info, err := e.a.Info(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if c := info.(map[string]any)["counts"].(map[string]int); c[resources.KindAccessPoint] != 1 {
		t.Fatalf("counts %v", c)
	}
}
