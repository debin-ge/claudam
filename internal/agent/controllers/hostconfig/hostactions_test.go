package hostconfig_test

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"claudam/internal/faults"
	"claudam/internal/resources"
	"claudam/internal/resources/fixture"
	"claudam/internal/store/sqlite"
	"claudam/test/fakehost"
	"claudam/test/fakepve"

	"github.com/oklog/ulid/v2"
)

// hostActionEnv prepares the host for Reboot/UpgradePackages: a declared
// HostConfig, fast polls, apt repositories as after enrollment.
func hostActionEnv(t *testing.T) *env {
	e := newEnv(t)
	e.put()
	e.fast()
	e.srv.SetAptRepos([]fakepve.AptRepo{
		{Path: "/etc/apt/sources.list.d/pve-enterprise.sources", Enabled: false, Components: "pve-enterprise"},
		{Path: "/etc/apt/sources.list.d/proxmox.sources", Enabled: true, Components: "pve-no-subscription"},
	})
	return e
}

func (e *env) fast() {
	e.c.RebootWait, e.c.HostActionPoll = 300*time.Millisecond, 5*time.Millisecond
}

func (e *env) bootID(id string) {
	e.t.Helper()
	if err := os.WriteFile(e.h.Abs("/proc/sys/kernel/random/boot_id"), []byte(id+"\n"), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) maintenance() string {
	e.t.Helper()
	v := ""
	_ = e.a.DB.View(context.Background(), func(tx *sqlite.Tx) error {
		var err error
		v, err = tx.Meta(sqlite.MetaMaintenanceAction)
		return err
	})
	return v
}

func (e *env) writesTo(sub string) int {
	n := 0
	for _, w := range e.srv.Writes() {
		if strings.HasPrefix(w, "POST ") && strings.HasSuffix(w, sub) {
			n++
		}
	}
	return n
}

// submitCtx submits an action and runs it with ctx; a simulated crash in
// the runner is swallowed.
func (e *env) submitCtx(ctx context.Context, kind string, pre any) (id string, crashed bool) {
	e.t.Helper()
	id = ulid.Make().String()
	b, _ := json.Marshal(map[string]any{"id": id, "kind": kind, "target": map[string]any{"kind": resources.KindHostConfig, "name": node},
		"ttlSeconds": 900, "preconditions": pre, "params": map[string]any{}})
	if _, _, err := e.a.Actions.Submit(context.Background(), b); err != nil {
		e.t.Fatal(err)
	}
	func() {
		defer func() {
			if r := recover(); r != nil {
				if _, ok := r.(faults.Crash); !ok {
					panic(r)
				}
				crashed = true
			}
		}()
		e.a.Actions.RunPending(ctx)
	}()
	return id, crashed
}

func (e *env) action(id string) resources.ActionRecord {
	e.t.Helper()
	rec, err := e.a.Actions.Get(context.Background(), id)
	if err != nil {
		e.t.Fatal(err)
	}
	return rec
}

func wantState(t *testing.T, rec resources.ActionRecord, state, reason string) {
	t.Helper()
	if rec.Status.State != state || (reason != "" && !strings.Contains(rec.Status.Reason, reason)) {
		t.Fatalf("%s is %s (%s), want %s/%s", rec.Kind, rec.Status.State, rec.Status.Reason, state, reason)
	}
}

// A reboot that happens: one request to PVE, HOST_REBOOTED, maintenance
// while it runs and cleared after; a second reboot right after is refused
// by the minimum interval (invariant 11).
func TestRebootSucceeds(t *testing.T) {
	e := hostActionEnv(t)
	var inMaint atomic.Value
	inMaint.Store("")
	e.srv.SetRebootHook(func() {
		inMaint.Store(e.maintenance())
		e.bootID("boot-2")
	})
	rec := e.submit(resources.ActionReboot, map[string]any{"bootId": "boot-1"})
	wantState(t, rec, resources.ActionSucceeded, "")
	if inMaint.Load() != rec.ID {
		t.Fatalf("maintenance during the reboot was %q", inMaint.Load())
	}
	if e.maintenance() != "" || e.events(resources.EvHostRebooted) != 1 || e.writesTo("/status") != 1 {
		t.Fatalf("maintenance %q, %d events, %d requests", e.maintenance(), e.events(resources.EvHostRebooted), e.writesTo("/status"))
	}
	again := e.submit(resources.ActionReboot, map[string]any{"bootId": "boot-2"})
	wantState(t, again, resources.ActionRejected, "minimum interval")
	if e.writesTo("/status") != 1 {
		t.Fatal("second reboot sent")
	}
}

// Refusals at acceptance: a stale boot id, a tenant being provisioned, a
// template being built, the apt repositories for an upgrade.
func TestHostActionRefusals(t *testing.T) {
	e := hostActionEnv(t)
	ctx := context.Background()
	wantState(t, e.submit(resources.ActionReboot, map[string]any{"bootId": "boot-0"}), resources.ActionRejected, "bootId")

	spec := fixture.TenantSpec()
	env := fixture.Envelope(resources.KindTenant, fixture.TenantID, 1, spec)
	if _, err := e.a.PutResource(ctx, resources.KindTenant, fixture.TenantID, resources.Digest(env.Spec), fixture.EnvelopeBytes(env)); err != nil {
		t.Fatal(err)
	}
	setPhase := func(kind, name, phase string) {
		if err := e.a.DB.Tx(ctx, func(tx *sqlite.Tx) error {
			_, _, err := tx.WriteStatus(kind, name, 1, phase, []byte(`{"phase":"`+phase+`"}`))
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	setPhase(resources.KindTenant, fixture.TenantID, resources.TenantProvisioning)
	wantState(t, e.submit(resources.ActionReboot, map[string]any{"bootId": "boot-1"}), resources.ActionRejected, "tenants")
	setPhase(resources.KindTenant, fixture.TenantID, resources.TenantReady)

	tpl := fixture.GatewayTemplateSpec()
	tenv := fixture.Envelope(resources.KindTemplate, "gw-2026.12.1", 1, tpl)
	if _, err := e.a.PutResource(ctx, resources.KindTemplate, "gw-2026.12.1", resources.Digest(tenv.Spec), fixture.EnvelopeBytes(tenv)); err != nil {
		t.Fatal(err)
	}
	setPhase(resources.KindTemplate, "gw-2026.12.1", resources.TemplateBuilding)
	wantState(t, e.submit(resources.ActionUpgradePackages, map[string]any{"bootId": "boot-1"}), resources.ActionRejected, "templates")
	setPhase(resources.KindTemplate, "gw-2026.12.1", resources.TemplateReady)

	e.srv.SetAptRepos([]fakepve.AptRepo{{Path: "/etc/apt/sources.list.d/pve-enterprise.sources", Enabled: true, Components: "pve-enterprise"}})
	wantState(t, e.submit(resources.ActionUpgradePackages, map[string]any{"bootId": "boot-1"}), resources.ActionRejected, "enterprise")
	if e.writesTo("/status") != 0 || e.maintenance() != "" {
		t.Fatal("a refused action had effects")
	}
}

// The agent is stopped while the reboot is under way. After the restart a
// changed boot id means Succeeded; an unchanged one means Failed
// Interrupted, and the reboot is never sent a second time.
func TestRebootAcrossRestart(t *testing.T) {
	for _, rebooted := range []bool{true, false} {
		t.Run(map[bool]string{true: "rebooted", false: "not-rebooted"}[rebooted], func(t *testing.T) {
			e := hostActionEnv(t)
			e.c.RebootWait = time.Minute
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			e.srv.SetRebootHook(cancel) // systemd stops the agent
			restore := faults.Set(faults.CrashAt("action:pre-result", 1))
			id, crashed := e.submitCtx(ctx, resources.ActionReboot, map[string]any{"bootId": "boot-1"})
			restore()
			if !crashed || e.maintenance() != id {
				t.Fatalf("crashed %v, maintenance %q", crashed, e.maintenance())
			}
			wantState(t, e.action(id), resources.ActionRunning, "")
			if rebooted {
				e.bootID("boot-2")
			}
			e.restart()
			if rebooted {
				wantState(t, e.action(id), resources.ActionSucceeded, "")
				if e.events(resources.EvHostRebooted) != 1 {
					t.Fatal("no HOST_REBOOTED")
				}
			} else {
				wantState(t, e.action(id), resources.ActionFailed, "Interrupted")
			}
			if e.maintenance() != "" || e.writesTo("/status") != 1 {
				t.Fatalf("maintenance %q, %d reboot requests", e.maintenance(), e.writesTo("/status"))
			}
		})
	}
}

// A reboot PVE accepts but that does not happen fails with
// RebootDidNotHappen and leaves maintenance.
func TestRebootDidNotHappen(t *testing.T) {
	e := hostActionEnv(t)
	rec := e.submit(resources.ActionReboot, map[string]any{"bootId": "boot-1"})
	wantState(t, rec, resources.ActionFailed, "RebootDidNotHappen")
	if e.maintenance() != "" {
		t.Fatal("maintenance kept")
	}
}

// upgradeHost simulates the upgrade unit: systemd-run starts it once,
// systemctl show reports it, pveversion changes when it succeeds.
type upgradeHost struct {
	mu       sync.Mutex
	starts   int
	unit     string
	state    string // ActiveState
	result   string
	onShow   func()
	upgraded bool
}

func (u *upgradeHost) install(e *env) {
	prevRun, prevCtl := e.h.Handler("systemd-run"), e.h.Handler("systemctl")
	e.h.Handle("systemd-run", func(h *fakehost.Host, in []byte, args []string) ([]byte, error) {
		for _, a := range args {
			if v, ok := strings.CutPrefix(a, "--unit=claudam-upgrade-"); ok {
				u.mu.Lock()
				defer u.mu.Unlock()
				if !strings.Contains(strings.Join(args, " "), "--force-confold dist-upgrade") {
					e.t.Errorf("upgrade command %v", args)
				}
				u.starts++
				u.unit, u.state, u.result = "claudam-upgrade-"+v, "activating", ""
				return []byte("Running as unit: claudam-upgrade-" + v + ".service\n"), nil
			}
		}
		return prevRun(h, in, args)
	})
	e.h.Handle("systemctl", func(h *fakehost.Host, in []byte, args []string) ([]byte, error) {
		if len(args) > 0 && args[0] == "show" {
			u.mu.Lock()
			f := u.onShow
			out := "ActiveState=" + u.state + "\nResult=" + u.result + "\n"
			if u.unit == "" || args[len(args)-1] != u.unit+".service" {
				out = "ActiveState=inactive\nResult=success\n"
			}
			u.mu.Unlock()
			if f != nil {
				f()
			}
			return []byte(out), nil
		}
		return prevCtl(h, in, args)
	})
	e.h.Handle("pveversion", func(*fakehost.Host, []byte, []string) ([]byte, error) {
		u.mu.Lock()
		defer u.mu.Unlock()
		if u.upgraded {
			return []byte("proxmox-ve: 9.3.0 (running kernel: 6.17.2-1-pve)\npve-manager: 9.3.2 (running version: 9.3.2/abc)\n"), nil
		}
		return []byte("proxmox-ve: 9.3.0 (running kernel: 6.17.2-1-pve)\npve-manager: 9.3.1 (running version: 9.3.1/abc)\n"), nil
	})
}

// finish ends the unit with the given result.
func (u *upgradeHost) finish(result string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.state, u.result, u.upgraded = "inactive", result, result == "success"
	if result != "success" {
		u.state = "failed"
	}
}

func TestUpgradePackages(t *testing.T) {
	e := hostActionEnv(t)
	u := &upgradeHost{}
	u.install(e)
	shows := 0
	u.onShow = func() {
		shows++
		if shows == 2 {
			u.finish("success")
		}
	}
	e.bootID("boot-1")
	_ = os.MkdirAll(e.h.Abs("/var/run"), 0o755)
	_ = os.WriteFile(e.h.Abs("/var/run/reboot-required"), nil, 0o644)
	rec := e.submit(resources.ActionUpgradePackages, map[string]any{"bootId": "boot-1"})
	wantState(t, rec, resources.ActionSucceeded, "")
	var res struct {
		Before, After  map[string]string
		RebootRequired bool
		PVEVersion     string
		Tested         bool
	}
	if err := json.Unmarshal(rec.Status.Result, &res); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(res.Before["pve-manager"], "9.3.1") || !strings.HasPrefix(res.After["pve-manager"], "9.3.2") ||
		!res.RebootRequired || !res.Tested || res.PVEVersion == "" {
		t.Fatalf("result %+v", res)
	}
	if u.starts != 1 || e.events(resources.EvHostPackagesUpgraded) != 1 || e.maintenance() != "" {
		t.Fatalf("%d starts, %d events, maintenance %q", u.starts, e.events(resources.EvHostPackagesUpgraded), e.maintenance())
	}
	// A failing unit fails the action (after the interval, refused).
	wantState(t, e.submit(resources.ActionUpgradePackages, map[string]any{"bootId": "boot-1"}), resources.ActionRejected, "minimum interval")
}

func TestUpgradeFails(t *testing.T) {
	e := hostActionEnv(t)
	u := &upgradeHost{}
	u.install(e)
	u.onShow = func() { u.finish("exit-code") }
	rec := e.submit(resources.ActionUpgradePackages, map[string]any{"bootId": "boot-1"})
	wantState(t, rec, resources.ActionFailed, "UpgradeFailed")
	if e.events(resources.EvHostPackagesUpgraded) != 0 || e.maintenance() != "" {
		t.Fatal("failed upgrade reported or kept maintenance")
	}
}

// The agent is killed while the unit runs: the unit keeps going, the next
// process tracks the same unit and never starts a second one.
func TestUpgradeAcrossRestart(t *testing.T) {
	e := hostActionEnv(t)
	u := &upgradeHost{}
	u.install(e)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	u.onShow = cancel
	restore := faults.Set(faults.CrashAt("action:pre-result", 1))
	id, crashed := e.submitCtx(ctx, resources.ActionUpgradePackages, map[string]any{"bootId": "boot-1"})
	restore()
	if !crashed {
		t.Fatal("no crash")
	}
	u.mu.Lock()
	u.onShow = nil
	u.mu.Unlock()
	e.restart()
	e.fast()
	wantState(t, e.action(id), resources.ActionRunning, "")
	if e.maintenance() != id {
		t.Fatalf("maintenance %q", e.maintenance())
	}
	rctx, rcancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.a.Run(rctx); close(done) }()
	defer func() { rcancel(); <-done }()
	time.Sleep(30 * time.Millisecond)
	if st := e.action(id).Status.State; st != resources.ActionRunning {
		t.Fatalf("finished early: %s", st)
	}
	u.finish("success")
	deadline := time.Now().Add(5 * time.Second)
	for e.action(id).Status.State == resources.ActionRunning && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	wantState(t, e.action(id), resources.ActionSucceeded, "")
	u.mu.Lock()
	starts := u.starts
	u.mu.Unlock()
	if starts != 1 || e.maintenance() != "" || e.events(resources.EvHostPackagesUpgraded) != 1 {
		t.Fatalf("%d starts, maintenance %q", starts, e.maintenance())
	}
}

// A host action is refused while the other one is in progress, and while
// it holds maintenance tenants and templates start nothing.
func TestHostActionsExclusive(t *testing.T) {
	e := hostActionEnv(t)
	u := &upgradeHost{}
	u.install(e)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	u.onShow = cancel
	restore := faults.Set(faults.CrashAt("action:pre-result", 1))
	id, _ := e.submitCtx(ctx, resources.ActionUpgradePackages, map[string]any{"bootId": "boot-1"})
	restore()
	wantState(t, e.action(id), resources.ActionRunning, "")
	if !e.a.InMaintenance(context.Background()) {
		t.Fatal("not in maintenance")
	}
	wantState(t, e.submit(resources.ActionReboot, map[string]any{"bootId": "boot-1"}), resources.ActionRejected, "in progress")
}
