package tenant_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"claudam/internal/agent/config"
	guestexec "claudam/internal/agent/executors/guest"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/internal/resources/fixture"
	"claudam/internal/store/sqlite"
	"claudam/test/fakepve"
)

// The two items of the first trial (02 §4.3): what they do does not
// matter here, the simulated VM only looks at the name and revision.
var (
	itemNode     = resources.SoftwareItem{Name: "nodejs", Revision: 1, Script: "echo node\n", Verify: "node --version", TimeoutSeconds: 600}
	itemMeridian = resources.SoftwareItem{Name: "meridian", Revision: 1, Script: "echo meridian\n", Verify: "meridian --version", TimeoutSeconds: 900}
)

// withSoftware is a fresh environment whose tenant declares the two items.
func withSoftware(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	e.spec.Work.Software = []resources.SoftwareItem{itemNode, itemMeridian}
	return e
}

// until reconciles until ok holds for the status (at most n passes).
func (e *env) until(n int, what string, ok func(st resources.TenantStatus) bool) resources.TenantStatus {
	e.t.Helper()
	for i := 0; i < n; i++ {
		if _, err := e.reconcile(); err != nil {
			e.t.Fatalf("pass %d: %v", i, err)
		}
		e.srv.WaitIdle(2 * time.Second)
		if st := e.status(); ok(st) {
			return st
		}
		time.Sleep(5 * time.Millisecond)
	}
	e.t.Fatalf("not %s after %d passes: %s", what, n, e.statusJSON())
	return resources.TenantStatus{}
}

// skipBackoff lets the next pass retry a failed step at once.
func (e *env) skipBackoff() {
	e.t.Helper()
	if err := e.a.DB.Tx(context.Background(), func(tx *sqlite.Tx) error {
		st, err := tx.GetStep(resources.KindTenant, id, resources.CondWorkSoftwareInstalled)
		if err != nil {
			return err
		}
		st.NextAttemptAtMono = 0
		return tx.PutStep(st)
	}); err != nil {
		e.t.Fatal(err)
	}
}

func softwareCond(st resources.TenantStatus) resources.Condition {
	for _, c := range st.Conditions {
		if c.Type == resources.CondWorkSoftwareInstalled {
			return c
		}
	}
	return resources.Condition{}
}

func condDetails(c resources.Condition) map[string]any {
	var d map[string]any
	_ = json.Unmarshal(c.Details, &d)
	return d
}

func itemState(st resources.TenantStatus, name string) string {
	if st.Work == nil {
		return ""
	}
	for _, p := range st.Work.Software {
		if p.Name == name {
			return p.State
		}
	}
	return ""
}

func reasonIs(reason string) func(resources.TenantStatus) bool {
	return func(st resources.TenantStatus) bool { return softwareCond(st).Reason == reason }
}

// 06 M10 "正常装完": both items in order, the probe again, Ready; every
// item Done in the status; ten TENANT_STEP_DONE; nothing started twice.
func TestSoftwareInstalled(t *testing.T) {
	e := withSoftware(t)
	e.g.inst.Set("meridian", 1, fakepve.InstallOutcome{Hang: true, Seconds: 140})
	e.declare()
	st := e.until(200, "installing meridian", func(st resources.TenantStatus) bool {
		return itemState(st, "meridian") == resources.SoftwareRunning
	})
	c := softwareCond(st)
	if c.Status != resources.CondFalse || c.Reason != resources.ReasonInProgress || !strings.HasPrefix(c.Message, "installing meridian (2 of 2)") {
		t.Fatalf("while installing %+v", c)
	}
	if itemState(st, "nodejs") != resources.SoftwareDone || st.Phase != resources.TenantProvisioning {
		t.Fatalf("status while installing: %s", e.statusJSON())
	}
	e.g.inst.Release(workID)
	e.converge(100)
	e.wantPhase(resources.TenantReady)
	st = e.status()
	if len(st.Work.Software) != 2 || st.Work.Software[0].Name != "nodejs" || st.Work.Software[1].Name != "meridian" {
		t.Fatalf("software %+v", st.Work.Software)
	}
	for _, p := range st.Work.Software {
		if p.State != resources.SoftwareDone || p.Seconds == nil {
			t.Fatalf("item %+v", p)
		}
	}
	if *st.Work.Software[1].Seconds != 140 {
		t.Fatalf("meridian took %d s", *st.Work.Software[1].Seconds)
	}
	if n := e.events(resources.EvTenantStepDone); n != 10 {
		t.Fatalf("%d TENANT_STEP_DONE, want 10", n)
	}
	for _, it := range []resources.SoftwareItem{itemNode, itemMeridian} {
		if n := e.g.inst.Starts(workID, it.Name, it.Revision); n != 1 {
			t.Fatalf("%s started %d times", it.Name, n)
		}
	}
	// The probe ran twice: WorkVerified, and again after the install.
	if e.g.probeN != 2 {
		t.Fatalf("%d probes", e.g.probeN)
	}
	// Scripts are not logged; names, revisions and digests are.
	logs := e.logs.String()
	if strings.Contains(logs, "echo meridian") || !strings.Contains(logs, resources.SoftwareScriptSHA256(itemMeridian.Script)) {
		t.Fatal("the log has the script, or not its digest")
	}
	for _, secret := range []string{"proxy-pass-2", "fixturehash"} {
		if strings.Contains(logs, secret) || strings.Contains(e.allEvents(), secret) || strings.Contains(e.statusJSON(), secret) {
			t.Fatalf("%s leaked", secret)
		}
	}
	// Delivered: no more calls into the VM, whatever the passes.
	calls := e.srv.GuestAgentCalls(workID)
	e.converge(10)
	if n := e.srv.GuestAgentCalls(workID) - calls; n != 0 {
		t.Fatalf("%d Guest Agent calls after delivery", n)
	}
}

// 06 M10 "一项失败": InstallFailed with item, stage and the filtered log
// tail; the third failure of the same item puts the tenant in Failed;
// after Retry the item already installed is not installed again.
func TestSoftwareItemFails(t *testing.T) {
	e := withSoftware(t)
	tail := "npm ERR! code E404\n\x1b[31mred\x1b[0m\n"
	bad := fakepve.InstallOutcome{State: "failed", Exit: 7, Tail: tail, Seconds: 3}
	e.g.inst.Set("meridian", 1, bad)
	e.declare()
	st := e.until(200, "InstallFailed", reasonIs(resources.ReasonInstallFailed))
	c := softwareCond(st)
	d := condDetails(c)
	if d["item"] != "meridian" || d["revision"] != float64(1) || d["stage"] != "script" || d["exit"] != float64(7) {
		t.Fatalf("details %s", c.Details)
	}
	if lt, _ := d["logTail"].(string); lt != "npm ERR! code E404\n?[31mred?[0m\n" {
		t.Fatalf("log tail %q", lt)
	}
	if strings.Contains(c.Message, "E404") || itemState(st, "meridian") != resources.SoftwareFailed {
		t.Fatalf("condition %+v, status %s", c, e.statusJSON())
	}
	// During the backoff the details stay.
	e.pass()
	if d := condDetails(softwareCond(e.status())); d["item"] != "meridian" {
		t.Fatalf("details gone during the backoff: %s", e.statusJSON())
	}
	for i := 2; i <= 3; i++ {
		e.skipBackoff()
		e.until(20, "failed again", func(st resources.TenantStatus) bool {
			return e.g.inst.Starts(workID, "meridian", 1) == i && itemState(st, "meridian") == resources.SoftwareFailed
		})
	}
	e.wantPhase(resources.TenantFailed)
	c = softwareCond(e.status())
	if c.Reason != resources.ReasonRetryBudgetExhausted || condDetails(c)["item"] != "meridian" {
		t.Fatalf("after three failures %+v %s", c, c.Details)
	}
	ev := e.eventDetails(resources.EvTenantStepFailed)
	if ev["step"] != resources.CondWorkSoftwareInstalled || ev["item"] != "meridian" || ev["revision"] != float64(1) || ev["logTail"] != nil {
		t.Fatalf("TENANT_STEP_FAILED details %v", ev)
	}
	if all := e.allEvents(); strings.Contains(all, "E404") {
		t.Fatalf("the log tail is in an event: %s", all)
	}
	if strings.Contains(e.logs.String(), "E404") {
		t.Fatal("the log tail is in the agent's log")
	}
	// No retry while Failed.
	e.converge(5)
	if n := e.g.inst.Starts(workID, "meridian", 1); n != 3 {
		t.Fatalf("meridian started %d times while Failed", n)
	}
	// Retry (scope Steps): meridian now works; nodejs is not installed
	// again.
	e.g.inst.Set("meridian", 1, fakepve.InstallOutcome{})
	if rec := e.action(resources.ActionRetry, resources.GenerationPre{Generation: e.gen},
		resources.RetryParams{Scope: resources.RetryScopeSteps}); rec.Status.State != resources.ActionSucceeded {
		t.Fatalf("Retry %+v", rec.Status)
	}
	e.converge(100)
	e.wantPhase(resources.TenantReady)
	if n := e.g.inst.Starts(workID, "nodejs", 1); n != 1 {
		t.Fatalf("nodejs started %d times", n)
	}
	if d := softwareCond(e.status()); len(d.Details) != 0 {
		t.Fatalf("details kept once done: %s", d.Details)
	}
}

// Failures of different items do not add up: each installed item resets
// the step's own count (04 §7.3a).
func TestSoftwareFailuresDoNotAddUp(t *testing.T) {
	e := withSoftware(t)
	once := fakepve.InstallOutcome{State: "failed", Exit: 1}
	e.g.inst.Set("nodejs", 1, once, once, fakepve.InstallOutcome{})
	e.g.inst.Set("meridian", 1, once, once, fakepve.InstallOutcome{})
	e.declare()
	for i := 0; i < 300 && e.status().Phase != resources.TenantReady; i++ {
		if _, err := e.reconcile(); err != nil {
			t.Fatal(err)
		}
		e.srv.WaitIdle(2 * time.Second)
		if e.status().Phase == resources.TenantFailed {
			t.Fatalf("failed after %d nodejs and %d meridian starts: %s", e.g.inst.Starts(workID, "nodejs", 1),
				e.g.inst.Starts(workID, "meridian", 1), e.statusJSON())
		}
		e.skipBackoff()
	}
	e.wantPhase(resources.TenantReady)
}

// shiftClock is the real clock with offsets: the wall clock and the
// monotonic clock move separately.
type shiftClock struct {
	*reconcile.RealClock
	wall, mono atomic.Int64
}

func (c *shiftClock) Now() time.Time      { return c.RealClock.Now().Add(time.Duration(c.wall.Load())) }
func (c *shiftClock) Mono() time.Duration { return c.RealClock.Mono() + time.Duration(c.mono.Load()) }

// 06 M10 "超时": InstallTimeout from the VM; the agent's own deadline
// when the item stays running, on the monotonic clock only.
func TestSoftwareTimeout(t *testing.T) {
	e := withSoftware(t)
	e.g.inst.Set("nodejs", 1, fakepve.InstallOutcome{State: "timeout", Seconds: 600, Tail: "still downloading\n"},
		fakepve.InstallOutcome{Hang: true})
	clk := &shiftClock{RealClock: reconcile.NewRealClock()}
	e.clock = clk
	e.restart()
	e.c.InstallDeadline = time.Hour
	e.declare()
	st := e.until(200, "InstallTimeout", reasonIs(resources.ReasonInstallTimeout))
	d := condDetails(softwareCond(st))
	if d["item"] != "nodejs" || d["seconds"] != float64(600) || d["logTail"] != "still downloading\n" {
		t.Fatalf("details %v", d)
	}
	e.skipBackoff()
	e.until(20, "running again", func(st resources.TenantStatus) bool {
		return itemState(st, "nodejs") == resources.SoftwareRunning
	})
	// The wall clock jumps a day: nothing happens.
	clk.wall.Store(int64(24 * time.Hour))
	for i := 0; i < 3; i++ {
		e.pass()
	}
	if c := softwareCond(e.status()); c.Reason != resources.ReasonInProgress {
		t.Fatalf("after a wall clock jump %+v", c)
	}
	// The monotonic clock passes the deadline: InstallTimeout, while the
	// VM still says running.
	clk.mono.Store(int64(2 * time.Hour))
	e.until(5, "timed out by the agent", reasonIs(resources.ReasonInstallTimeout))
	if !e.g.inst.Running(workID) {
		t.Fatal("the run in the VM ended")
	}
	if n := e.g.inst.Starts(workID, "nodejs", 1); n != 2 {
		t.Fatalf("nodejs started %d times", n)
	}
}

// 06 M10 "中途杀 agent": a crash at either point, then a restart: the
// item is not started a second time and the tenant gets to Ready.
func TestSoftwareCrashPoints(t *testing.T) {
	for _, pt := range []string{"tenant.work.install:started", "tenant.work.install:done-read",
		"tenant.work.reprobe:pre", "tenant.work.reprobe:done"} {
		t.Run(pt, func(t *testing.T) {
			e := withSoftware(t)
			e.declare()
			if !e.crashDuring(pt, 300) {
				t.Fatalf("%s not reached", pt)
			}
			e.restart()
			e.converge(150)
			e.wantPhase(resources.TenantReady)
			for _, it := range []resources.SoftwareItem{itemNode, itemMeridian} {
				if n := e.g.inst.Starts(workID, it.Name, it.Revision); n != 1 {
					t.Fatalf("%s started %d times", it.Name, n)
				}
			}
			if n := e.events(resources.EvTenantStepDone); n != 10 {
				t.Fatalf("%d TENANT_STEP_DONE", n)
			}
		})
	}
}

// 06 M10 "安装进程没了": the VM restarts mid-item, status says absent: one
// failure (stage interrupted), then the item runs again from the start.
func TestSoftwareInterrupted(t *testing.T) {
	e := withSoftware(t)
	e.g.inst.Set("meridian", 1, fakepve.InstallOutcome{Hang: true}, fakepve.InstallOutcome{})
	e.declare()
	e.until(200, "installing meridian", func(st resources.TenantStatus) bool {
		return itemState(st, "meridian") == resources.SoftwareRunning
	})
	e.g.inst.Reboot(workID)
	st := e.until(5, "InstallFailed", reasonIs(resources.ReasonInstallFailed))
	if d := condDetails(softwareCond(st)); d["stage"] != "interrupted" || d["item"] != "meridian" {
		t.Fatalf("details %v", d)
	}
	e.skipBackoff()
	e.converge(100)
	e.wantPhase(resources.TenantReady)
	if n := e.g.inst.Starts(workID, "meridian", 1); n != 2 {
		t.Fatalf("meridian started %d times", n)
	}
}

// 06 M10 "输出不可信": answers the shell does not give are failures with
// stage output; the agent goes on.
func TestSoftwareUntrustedOutput(t *testing.T) {
	for name, out := range map[string]string{
		"not JSON":      "done, trust me",
		"extra field":   `{"schema": 1, "state": "done", "stage": "verify", "exit": 0, "pwned": true}`,
		"unknown state": `{"schema": 1, "state": "installed"}`,
		"started":       `{"schema": 1, "state": "started"}`,
		"tail on done":  `{"schema": 1, "state": "done", "tail": "x"}`,
		"too large":     `{"schema": 1, "state": "failed", "stage": "script", "exit": 1, "tail": "` + strings.Repeat("A", 70*1024) + `"}`,
		"capital key":   `{"Schema": 1, "state": "done"}`,
	} {
		t.Run(name, func(t *testing.T) {
			e := withSoftware(t)
			e.g.inst.Set("nodejs", 1, fakepve.InstallOutcome{Garbage: out}, fakepve.InstallOutcome{})
			e.declare()
			st := e.until(200, "InstallFailed", reasonIs(resources.ReasonInstallFailed))
			if d := condDetails(softwareCond(st)); d["stage"] != "output" || d["item"] != "nodejs" {
				t.Fatalf("details %v", d)
			}
			e.skipBackoff()
			e.converge(100)
			e.wantPhase(resources.TenantReady)
		})
	}
}

// 06 M10 "装完后的验收": a probe check failing after the install, or a new
// host key: PostInstallCheckFailed, not delivered; three in a row: Failed.
func TestSoftwarePostInstallCheck(t *testing.T) {
	for name, mut := range map[string]func(out map[string]any){
		"sshd": func(out map[string]any) {
			out["ok"] = false
			out["checks"].(map[string]any)["sshd"] = map[string]any{"ok": false}
		},
		"hostKeyChanged": func(out map[string]any) {
			out["sshHostKeys"] = []map[string]string{{"type": "ssh-ed25519", "key": "AAAAC3NzaC1lZDI1NTE5AAAAINewKey", "fingerprint": "SHA256:y"}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := withSoftware(t)
			e.g.set(func(g *guests) {
				g.probeMut = func(n int, out map[string]any) {
					if n >= 2 {
						mut(out)
					}
				}
			})
			e.declare()
			st := e.until(200, "PostInstallCheckFailed", reasonIs(resources.ReasonPostInstallCheckFailed))
			if f, _ := condDetails(softwareCond(st))["failed"].([]any); len(f) != 1 || f[0] != name {
				t.Fatalf("details %s", softwareCond(st).Details)
			}
			if st.Phase == resources.TenantReady || e.events(resources.EvTenantReady) != 0 {
				t.Fatal("delivered")
			}
			for i := 0; i < 2; i++ {
				e.skipBackoff()
				e.pass()
			}
			e.wantPhase(resources.TenantFailed)
			if c := softwareCond(e.status()); c.Reason != resources.ReasonRetryBudgetExhausted {
				t.Fatalf("after three checks %+v", c)
			}
			for _, it := range []resources.SoftwareItem{itemNode, itemMeridian} {
				if n := e.g.inst.Starts(workID, it.Name, it.Revision); n != 1 {
					t.Fatalf("%s started %d times", it.Name, n)
				}
			}
		})
	}
}

// 06 M10 "交付后不进 VM": changing the items of a delivered tenant does
// nothing in the VM; the status keeps the list it was delivered with.
func TestSoftwareAfterDelivery(t *testing.T) {
	e := withSoftware(t)
	e.declare()
	e.converge(200)
	e.wantPhase(resources.TenantReady)
	calls := e.srv.GuestAgentCalls(workID)
	e.spec.Work.Software = []resources.SoftwareItem{itemNode, {Name: "extra", Revision: 1, Script: "true", Verify: "true", TimeoutSeconds: 60}}
	e.declare()
	e.converge(20)
	e.wantPhase(resources.TenantReady)
	if n := e.srv.GuestAgentCalls(workID) - calls; n != 0 {
		t.Fatalf("%d Guest Agent calls after the change", n)
	}
	st := e.status()
	if len(st.Work.Software) != 2 || st.Work.Software[1].Name != "meridian" {
		t.Fatalf("status changed with the declaration: %+v", st.Work.Software)
	}
	// Invariant 12 refuses both install calls to the delivered VM, before
	// anything reaches PVE.
	for _, k := range []string{resources.GuestCallWorkInstallStart, resources.GuestCallWorkInstallStatus} {
		_, err := e.c.G.Run(context.Background(), guestexec.Call{VMID: workID, Kind: k, Argv: []string{"/bin/sh", "-s"},
			Stdin: []byte("NAME=nodejs\nREV=1\n"), DeliveredWork: true, Explicit: true})
		if re, ok := resources.AsError(err); !ok || re.Details["invariant"] != 12 {
			t.Fatalf("%s to a delivered work VM: %v", k, err)
		}
	}
	if n := e.srv.GuestAgentCalls(workID) - calls; n != 0 {
		t.Fatalf("%d Guest Agent calls", n)
	}
}

// A new generation is a way out of Failed (01 §6.4): it clears the
// items' counts too.
func TestSoftwareNewGenerationClearsFailures(t *testing.T) {
	e := withSoftware(t)
	e.g.inst.Set("meridian", 1, fakepve.InstallOutcome{State: "failed", Exit: 2})
	e.declare()
	for i := 0; i < 300 && e.status().Phase != resources.TenantFailed; i++ {
		e.pass()
		e.skipBackoff()
	}
	e.wantPhase(resources.TenantFailed)
	e.g.inst.Set("meridian", 1, fakepve.InstallOutcome{})
	e.declare()
	e.converge(100)
	e.wantPhase(resources.TenantReady)
	if n := e.g.inst.Starts(workID, "meridian", 1); n != 4 {
		t.Fatalf("meridian started %d times", n)
	}
}

// A short call that times out is GuestAgentTimeout and does not count
// towards the 3 of an item; the step's retryBudget still applies (02 §7.2).
func TestSoftwareCallTimeoutNotCounted(t *testing.T) {
	e := withSoftware(t)
	e.c.Budget = 8
	e.c.G.Timeout = func(k string) time.Duration {
		if k == resources.GuestCallWorkInstallStart || k == resources.GuestCallWorkInstallStatus {
			return 50 * time.Millisecond
		}
		return 0
	}
	fail := fakepve.InstallOutcome{State: "failed", Exit: 1}
	e.g.inst.Set("meridian", 1, fail, fail, fakepve.InstallOutcome{})
	var hang atomic.Int32
	handle := e.srv.Guest
	e.srv.Guest = func(vmid int, cmd []string, in []byte) fakepve.GuestResult {
		if strings.HasPrefix(string(in), "NAME=meridian") && hang.Load() > 0 {
			hang.Add(-1)
			return fakepve.GuestResult{Hang: true}
		}
		return handle(vmid, cmd, in)
	}
	e.declare()
	// The first failure backs off 5 s of real time; skip it so the count
	// of passes does not decide the test.
	e.until(200, "meridian failed once", func(st resources.TenantStatus) bool {
		return e.g.inst.Starts(workID, "meridian", 1) == 1 && itemState(st, "meridian") == resources.SoftwareFailed
	})
	e.skipBackoff()
	e.until(200, "meridian failed twice", func(st resources.TenantStatus) bool {
		return e.g.inst.Starts(workID, "meridian", 1) == 2 && itemState(st, "meridian") == resources.SoftwareFailed
	})
	hang.Store(3)
	sawTimeout := false
	for i := 0; i < 100 && e.status().Phase != resources.TenantReady; i++ {
		e.skipBackoff()
		e.pass()
		sawTimeout = sawTimeout || softwareCond(e.status()).Reason == "GuestAgentTimeout"
		if e.status().Phase == resources.TenantFailed {
			t.Fatalf("Failed: %s", e.statusJSON())
		}
	}
	e.wantPhase(resources.TenantReady)
	if !sawTimeout || hang.Load() != 0 {
		t.Fatalf("timeouts seen %v, left %d", sawTimeout, hang.Load())
	}
}

// 06 M10 "暂停": no new item and no call while paused; on after.
func TestSoftwarePaused(t *testing.T) {
	e := withSoftware(t)
	e.g.inst.Set("nodejs", 1, fakepve.InstallOutcome{Hang: true})
	e.declare()
	e.until(200, "installing nodejs", func(st resources.TenantStatus) bool {
		return itemState(st, "nodejs") == resources.SoftwareRunning
	})
	e.pause(true)
	e.g.inst.Release(workID)
	calls := e.srv.GuestAgentCalls(workID)
	for i := 0; i < 3; i++ {
		e.pass()
	}
	if n := e.srv.GuestAgentCalls(workID) - calls; n != 0 {
		t.Fatalf("%d Guest Agent calls while paused", n)
	}
	if c := softwareCond(e.status()); c.Reason != resources.ReasonPaused {
		t.Fatalf("while paused %+v", c)
	}
	if n := e.g.inst.Starts(workID, "meridian", 1); n != 0 {
		t.Fatal("meridian started while paused")
	}
	e.pause(false)
	e.converge(100)
	e.wantPhase(resources.TenantReady)
}

// 06 M10 "本地库重建": a tenant not delivered yet redoes the step and
// reads the items already in from the VM; nothing is installed twice.
func TestSoftwareStoreLostBeforeDelivery(t *testing.T) {
	e := withSoftware(t)
	e.g.inst.Set("meridian", 1, fakepve.InstallOutcome{Hang: true})
	e.declare()
	e.until(200, "installing meridian", func(st resources.TenantStatus) bool {
		return itemState(st, "meridian") == resources.SoftwareRunning
	})
	e.loseStore()
	e.g.inst.Release(workID)
	e.converge(200)
	e.wantPhase(resources.TenantReady)
	for _, it := range []resources.SoftwareItem{itemNode, itemMeridian} {
		if n := e.g.inst.Starts(workID, it.Name, it.Revision); n != 1 {
			t.Fatalf("%s started %d times", it.Name, n)
		}
	}
}

// ... and a delivered one completes the step without a call.
func TestSoftwareStoreLostAfterDelivery(t *testing.T) {
	e := withSoftware(t)
	e.declare()
	e.converge(200)
	e.wantPhase(resources.TenantReady)
	e.loseStore()
	calls := e.srv.GuestAgentCalls(workID)
	e.converge(80)
	e.wantPhase(resources.TenantReady)
	if n := e.srv.GuestAgentCalls(workID) - calls; n != 0 {
		t.Fatalf("%d Guest Agent calls", n)
	}
	if st := e.status(); len(st.Work.Software) != 0 {
		t.Fatalf("software after the store was rebuilt: %+v", st.Work.Software)
	}
}

// loseStore deletes the agent's database and starts again from the
// control plane's declarations (05 §3.5).
func (e *env) loseStore() {
	e.t.Helper()
	_ = e.a.Close()
	e.removeDB()
	e.start()
	e.reseed()
}

func (e *env) removeDB() {
	e.t.Helper()
	db := config.Paths{Root: e.h.Root}.DB()
	for _, f := range []string{db, db + "-wal", db + "-shm"} {
		if err := os.Remove(f); err != nil && !os.IsNotExist(err) {
			e.t.Fatal(err)
		}
	}
}

// 06 M10 "升级": a tenant delivered by an agent without the tenth step
// gets it done on the first pass after the upgrade: one TENANT_STEP_DONE,
// the phase stays Ready, no call into the work VM.
func TestSoftwareStepAddedByUpgrade(t *testing.T) {
	e := newEnv(t)
	e.declare()
	e.converge(60)
	e.wantPhase(resources.TenantReady)
	// What the store of the earlier agent looks like: no row for the step.
	if err := e.a.DB.Tx(context.Background(), func(tx *sqlite.Tx) error {
		_, err := tx.Exec(`DELETE FROM step_state WHERE kind = ? AND name = ? AND step = ?`, resources.KindTenant, id, resources.CondWorkSoftwareInstalled)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	e.restart()
	done, calls := e.events(resources.EvTenantStepDone), e.srv.GuestAgentCalls(workID)
	e.pass()
	e.wantPhase(resources.TenantReady)
	e.converge(10)
	if n := e.events(resources.EvTenantStepDone) - done; n != 1 {
		t.Fatalf("%d TENANT_STEP_DONE", n)
	}
	if got := e.stepDone(); got[len(got)-1] != resources.CondWorkSoftwareInstalled {
		t.Fatalf("last step done %v", got)
	}
	if n := e.srv.GuestAgentCalls(workID) - calls; n != 0 {
		t.Fatalf("%d Guest Agent calls", n)
	}
	if e.events(resources.EvTenantReady) != 1 {
		t.Fatal("the phase changed")
	}
}

// A new work incarnation (reinstall, 09 §12) installs the list it
// declares in the new VM: four TENANT_STEP_DONE, the old rows gone.
func TestSoftwareReinstall(t *testing.T) {
	e := withSoftware(t)
	e.declare()
	e.converge(200)
	e.wantPhase(resources.TenantReady)
	done := e.events(resources.EvTenantStepDone)
	meridian2 := itemMeridian
	meridian2.Revision, meridian2.Script = 2, "echo meridian 2\n"
	e.spec.Work.Software = []resources.SoftwareItem{meridian2}
	e.workSecret(2)
	e.spec.Work.Incarnation, e.spec.Work.RootPasswordHash.Version = 2, 2
	e.declare()
	e.g.inst.Forget(workID) // a new VM: no state files
	e.converge(200)
	e.wantPhase(resources.TenantReady)
	if n := e.events(resources.EvTenantStepDone) - done; n != 4 {
		t.Fatalf("%d TENANT_STEP_DONE for the reinstall", n)
	}
	st := e.status()
	if st.Work.Incarnation != 2 || len(st.Work.Software) != 1 || st.Work.Software[0].Revision != 2 || st.Work.Software[0].State != resources.SoftwareDone {
		t.Fatalf("software %+v", st.Work.Software)
	}
	if n := e.g.inst.Starts(workID, "meridian", 2); n != 1 {
		t.Fatalf("meridian 2 started %d times", n)
	}
	var rows []sqlite.WorkInstall
	_ = e.a.DB.View(context.Background(), func(tx *sqlite.Tx) error {
		var err error
		rows, err = tx.ListWorkInstall(id)
		return err
	})
	for _, r := range rows {
		if r.Incarnation != 2 {
			t.Fatalf("row of incarnation %d kept: %+v", r.Incarnation, r)
		}
	}
}

// 06 M10 "不带安装项的组不受影响": without work.software the tenth step
// is done on observation alone. The only Guest Agent calls M10 added to
// a work VM are the two install calls and the probe after the items:
// none of them is made, the probe runs once (WorkVerified), and the
// provisioning differs from before only by one TENANT_STEP_DONE.
func TestSoftwareNone(t *testing.T) {
	e := newEnv(t)
	e.declare()
	e.converge(60)
	e.wantPhase(resources.TenantReady)
	if in := e.g.inst.Inputs(); len(in) != 0 {
		t.Fatalf("%d install calls", len(in))
	}
	if e.g.probeN != 1 {
		t.Fatalf("%d probes", e.g.probeN)
	}
	if n := e.g.count(fmt.Sprintf("%d /bin/sh -s", workID)); n != 1 {
		t.Fatalf("%d shell calls into the work VM, want the probe alone", n)
	}
	if n := e.events(resources.EvTenantStepDone); n != len(resources.TenantSteps) || n != 10 {
		t.Fatalf("%d TENANT_STEP_DONE", n)
	}
	st := e.status()
	if c := softwareCond(st); c.Status != resources.CondTrue || len(c.Details) != 0 {
		t.Fatalf("step %+v", c)
	}
	if st.Work != nil && len(st.Work.Software) != 0 {
		t.Fatalf("software %+v", st.Work.Software)
	}
}

// 06 M10 "改列表和重装", the agent's half: the four ways out of an install
// failure in 09 §12.4, each from Failed with the declaration the control
// plane sends for it (the control plane's half: TestPatchSoftware and
// TestResetWorkSoftware in internal/control/tenants). Retry; a fixed
// script, a new revision in a new generation; the item dropped, a new
// generation without it; a reinstall, a new incarnation. The last three
// need no Retry: a new generation is itself a way out of Failed (01 §6.4).
// An item installed in a VM is never started again in it.
func TestSoftwareWaysOutOfFailed(t *testing.T) {
	fixed := itemMeridian
	fixed.Revision, fixed.Script = 2, "echo meridian fixed\n"
	for _, tc := range []struct {
		name string
		out  func(e *env)
		want []resources.SoftwareItem // Done afterwards, in this order
	}{
		{"retry", func(e *env) {
			e.g.inst.Set("meridian", 1, fakepve.InstallOutcome{}) // the proxy is back
			if rec := e.action(resources.ActionRetry, resources.GenerationPre{Generation: e.gen},
				resources.RetryParams{Scope: resources.RetryScopeSteps}); rec.Status.State != resources.ActionSucceeded {
				e.t.Fatalf("Retry %+v", rec.Status)
			}
		}, []resources.SoftwareItem{itemNode, itemMeridian}},
		{"fixed script", func(e *env) {
			e.spec.Work.Software = []resources.SoftwareItem{itemNode, fixed}
			e.declare()
		}, []resources.SoftwareItem{itemNode, fixed}},
		{"item dropped", func(e *env) {
			e.spec.Work.Software = []resources.SoftwareItem{itemNode}
			e.declare()
		}, []resources.SoftwareItem{itemNode}},
		{"reinstall", func(e *env) {
			e.spec.Work.Software = []resources.SoftwareItem{itemNode, fixed}
			e.workSecret(2)
			e.spec.Work.Incarnation, e.spec.Work.RootPasswordHash.Version = 2, 2
			e.declare()
			e.g.inst.Forget(workID) // a new VM: no state files
		}, []resources.SoftwareItem{itemNode, fixed}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := withSoftware(t)
			e.g.inst.Set("meridian", 1, fakepve.InstallOutcome{State: "failed", Exit: 1})
			e.declare()
			for i := 0; i < 300 && e.status().Phase != resources.TenantFailed; i++ {
				e.pass()
				e.skipBackoff()
			}
			e.wantPhase(resources.TenantFailed)
			if n := e.g.inst.Starts(workID, "meridian", 1); n != 3 {
				t.Fatalf("meridian started %d times before Failed", n)
			}
			tc.out(e)
			e.converge(200)
			e.wantPhase(resources.TenantReady)
			st := e.status()
			if len(st.Work.Software) != len(tc.want) {
				t.Fatalf("software %+v", st.Work.Software)
			}
			for i, it := range tc.want {
				p := st.Work.Software[i]
				if p.Name != it.Name || p.Revision != it.Revision || p.State != resources.SoftwareDone {
					t.Fatalf("item %d: %+v, want %s %d Done", i, p, it.Name, it.Revision)
				}
				if n := e.g.inst.Starts(workID, it.Name, it.Revision); n != 1 && !(tc.name == "retry" && it.Name == "meridian") {
					t.Fatalf("%s %d started %d times", it.Name, it.Revision, n)
				}
			}
			if tc.name == "item dropped" {
				// What is left is checked again before delivery.
				if n := e.g.inst.Starts(workID, "meridian", 1); n != 3 || e.g.probeN != 2 {
					t.Fatalf("meridian started %d times, %d probes", n, e.g.probeN)
				}
			}
		})
	}
}

func withManagedMeridian(t *testing.T) *env {
	t.Helper()
	e := withSoftware(t)
	e.spec.Work.Software[1].Script = resources.MeridianInstaller(23456)
	e.spec.Work.Software[1].Verify = resources.MeridianVerify
	e.spec.Work.MeridianPorts = []int{23456}
	ref := resources.SecretRef{Name: "meridian-" + id, Version: 1}
	e.spec.Work.Meridian = &resources.MeridianSpec{Issue: strings.Repeat("a", 32), Port: 23456, Key: ref}
	e.declare()
	return e
}

func TestMeridianWrongIssuance(t *testing.T) {
	e := withManagedMeridian(t)
	ref := e.spec.Work.Meridian.Key
	// Same secret name and version, but an otherwise valid certificate
	// from a different issuance must never be sent to this guest.
	d := fixture.MeridianIdentity()
	body, err := json.Marshal(map[string]any{"type": resources.SecretMeridianKey, "data": d})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.a.PutSecret(context.Background(), ref.Name, ref.Version, body); err != nil {
		t.Fatal(err)
	}
	e.until(200, "rejected mismatched credential", reasonIs("WaitingForSecret"))
	if e.g.inst.Starts(workID, "meridian", 1) != 0 || strings.Contains(e.logs.String()+e.statusJSON()+e.allEvents(), d.Key) {
		t.Fatal("delivered or disclosed a different issuance")
	}
}

func TestMeridianInstallSecret(t *testing.T) {
	e := withManagedMeridian(t)
	ref := e.spec.Work.Meridian.Key
	e.until(200, "waiting for instance key", reasonIs("WaitingForSecret"))
	if e.g.inst.Starts(workID, "meridian", 1) != 0 {
		t.Fatal("started without key")
	}
	d := fixture.MeridianIdentityFor(e.spec.Work.Meridian.OriginName(id, e.spec.Gateway.EgressAddress, e.spec.Work.Incarnation))
	key := d.Key
	put := func(k string) error {
		d.Key = k
		b, _ := json.Marshal(map[string]any{"type": resources.SecretMeridianKey, "data": d})
		_, err := e.a.PutSecret(context.Background(), ref.Name, ref.Version, b)
		return err
	}
	if err := put(key + "\n"); err == nil {
		t.Fatal("malformed credential accepted")
	}
	if err := put(key); err != nil {
		t.Fatal(err)
	}
	e.until(100, "ready", func(st resources.TenantStatus) bool { return st.Phase == resources.TenantReady })
	if e.g.inst.Starts(workID, "meridian", 1) != 1 {
		t.Fatal("expected one install")
	}
	st := e.status()
	c := softwareCond(st)
	if c.Status != resources.CondTrue || c.ObservedGeneration != st.ObservedGeneration || st.Work == nil ||
		st.Work.Incarnation != e.spec.Work.Incarnation || itemState(st, "meridian") != resources.SoftwareDone {
		t.Fatal("Ready lacks installation evidence")
	}
	if strings.Contains(e.logs.String()+e.statusJSON()+e.allEvents(), key) {
		t.Fatal("credential disclosed")
	}
}
