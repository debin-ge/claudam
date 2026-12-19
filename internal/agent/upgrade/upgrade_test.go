package upgrade

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"claudam/internal/agent/config"
	"claudam/internal/agent/executors/host"
	"claudam/internal/faults"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
)

// fakeSystemd keeps the state of the transient trial timer.
type fakeSystemd struct {
	mu          sync.Mutex
	calls       []string
	timerActive bool
	runFails    bool
	stopIgnored bool
}

func (f *fakeSystemd) Run(_ context.Context, _ []byte, name string, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	line := strings.Join(append([]string{name}, args...), " ")
	f.calls = append(f.calls, line)
	switch {
	case name == "systemd-run":
		if f.runFails {
			return nil, &host.ExitError{Cmd: name, Code: 1, Stderr: "Unit claudam-agent-trial.timer already exists"}
		}
		f.timerActive = true
	case line == "systemctl is-active "+config.Paths{}.TrialUnit()+".timer":
		if f.timerActive {
			return []byte("active\n"), nil
		}
		return []byte("inactive\n"), &host.ExitError{Cmd: name, Code: 3}
	case line == "systemctl stop "+config.Paths{}.TrialUnit()+".timer":
		if !f.stopIgnored {
			f.timerActive = false
		}
	}
	return nil, nil
}

func (f *fakeSystemd) called(prefix string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			return true
		}
	}
	return false
}

type fixture struct {
	p   config.Paths
	sys *fakeSystemd
	u   *Upgrader
	clk *reconcile.FakeClock
	sha string
}

func setup(t *testing.T, running string) *fixture {
	t.Helper()
	p := config.Paths{Root: t.TempDir()}
	for _, v := range []string{"1.0.0", "1.1.0", "0.9.0"} {
		d := filepath.Join(p.Releases(), v)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "claudam-agent"), []byte("binary "+v), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.Symlink(filepath.Join(p.Releases(), "1.0.0"), p.Current())
	_ = os.Symlink(filepath.Join(p.Releases(), "1.0.0"), p.LastConfirmed())
	sum := sha256.Sum256([]byte("binary 1.1.0"))
	clk := reconcile.NewFakeClock(time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC))
	sys := &fakeSystemd{}
	eng := &reconcile.Engine{Clock: clk}
	u := &Upgrader{Paths: p, Run: sys, Engine: eng, Clock: clk, Version: running,
		BootID: func() (string, error) { return "boot-a", nil }}
	return &fixture{p: p, sys: sys, u: u, clk: clk, sha: hex.EncodeToString(sum[:])}
}

func (f *fixture) rel() resources.AgentRelease {
	return resources.AgentRelease{Version: "1.1.0", SHA256: f.sha}
}

func link(t *testing.T, l string) string {
	t.Helper()
	v, err := os.Readlink(l)
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Base(v)
}

func TestStartSwitchesUnderTrialTimer(t *testing.T) {
	f := setup(t, "1.0.0")
	if err := f.u.Start(context.Background(), f.rel()); err != nil {
		t.Fatal(err)
	}
	if link(t, f.p.Current()) != "1.1.0" || link(t, f.p.LastConfirmed()) != "1.0.0" {
		t.Fatal("links not switched as expected")
	}
	b, err := os.ReadFile(filepath.Join(f.p.Upgrade(), "trial.json"))
	if err != nil {
		t.Fatal(err)
	}
	tr, _ := parseTrial(b)
	if tr.Version != "1.1.0" || tr.Previous != "1.0.0" || tr.BootID != "boot-a" || tr.TimeoutSeconds != 600 {
		t.Fatalf("trial: %+v", tr)
	}
	// One key per line, readable by the rollback script's sed.
	if !strings.Contains(string(b), "\n  \"bootId\": \"boot-a\",\n") {
		t.Fatalf("trial.json layout: %s", b)
	}
	if !f.sys.called("systemd-run --unit=claudam-agent-trial --on-active=600") || !f.sys.called("systemctl restart --no-block claudam-agent") {
		t.Fatalf("calls: %v", f.sys.calls)
	}
	if !f.u.Engine.Holding() {
		t.Fatal("mutations not held while switching")
	}
}

func TestStartRefusesWithoutRunningTimer(t *testing.T) {
	f := setup(t, "1.0.0")
	f.sys.runFails = true
	if err := f.u.Start(context.Background(), f.rel()); err == nil {
		t.Fatal("started without a trial timer")
	}
	if link(t, f.p.Current()) != "1.0.0" {
		t.Fatal("current switched without a trial timer")
	}
	if _, err := os.Stat(filepath.Join(f.p.Upgrade(), "trial.json")); !os.IsNotExist(err) {
		t.Fatal("trial.json left behind")
	}
	if f.u.Engine.Holding() {
		t.Fatal("mutations still held after a refused start")
	}
	if f.sys.called("systemctl restart") {
		t.Fatal("restarted")
	}
}

func TestStartRefusesDigestMismatch(t *testing.T) {
	f := setup(t, "1.0.0")
	r := f.rel()
	r.SHA256 = strings.Repeat("0", 64)
	if err := f.u.Start(context.Background(), r); err == nil || link(t, f.p.Current()) != "1.0.0" {
		t.Fatal("switched to a release with the wrong digest")
	}
}

func TestTrialRecoverAndConfirm(t *testing.T) {
	f := setup(t, "1.0.0")
	if err := f.u.Start(context.Background(), f.rel()); err != nil {
		t.Fatal(err)
	}
	// The new version starts.
	n := setup(t, "1.1.0")
	n.p, n.sys = f.p, f.sys
	n.u.Paths, n.u.Run = f.p, f.sys
	if err := n.u.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	target, rem, ok := n.u.Trial()
	if !ok || target != "1.1.0" || rem != 600*time.Second {
		t.Fatalf("trial: %s %v %v", target, rem, ok)
	}
	n.clk.Advance(100 * time.Second)
	if _, rem, _ := n.u.Trial(); rem != 500*time.Second {
		t.Fatalf("remaining %v", rem)
	}
	if !n.u.Engine.Holding() {
		t.Fatal("trial mode must not change anything")
	}
	if err := n.u.Confirm(context.Background(), "1.1.0", strings.Repeat("0", 64)); err == nil {
		t.Fatal("confirm with a wrong digest accepted")
	}
	f.sys.stopIgnored = true
	if err := n.u.Confirm(context.Background(), "1.1.0", f.sha); err == nil {
		t.Fatal("confirmed while the trial timer still runs")
	}
	f.sys.stopIgnored = false
	if err := n.u.Confirm(context.Background(), "1.1.0", f.sha); err != nil {
		t.Fatal(err)
	}
	if link(t, f.p.LastConfirmed()) != "1.1.0" {
		t.Fatal("last-confirmed not moved")
	}
	if _, _, ok := n.u.Trial(); ok || n.u.Engine.Holding() {
		t.Fatal("still in trial after confirm")
	}
	if _, err := os.Stat(filepath.Join(f.p.Releases(), "0.9.0")); !os.IsNotExist(err) {
		t.Fatal("older release not pruned")
	}
	for _, v := range []string{"1.0.0", "1.1.0"} {
		if _, err := os.Stat(filepath.Join(f.p.Releases(), v)); err != nil {
			t.Fatalf("release %s pruned", v)
		}
	}
}

func TestRecoverIgnoresOtherVersionsTrial(t *testing.T) {
	f := setup(t, "1.0.0")
	if err := f.u.Start(context.Background(), f.rel()); err != nil {
		t.Fatal(err)
	}
	old := setup(t, "1.0.0")
	old.u.Paths, old.u.Run = f.p, f.sys
	if err := old.u.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := old.u.Trial(); ok {
		t.Fatal("the old version took over a trial that is not its own")
	}
}

func TestSelfCheckFailureStartsRollback(t *testing.T) {
	f := setup(t, "1.0.0")
	_ = f.u.Start(context.Background(), f.rel())
	n := setup(t, "1.1.0")
	n.u.Paths, n.u.Run = f.p, f.sys
	_ = n.u.Recover(context.Background())
	n.u.SelfCheckFailed(context.Background())
	if !f.sys.called("systemctl start --no-block " + config.Paths{}.RollbackUnit()) {
		t.Fatal("rollback unit not started")
	}
}

// The trial.json the upgrader writes is what agent-rollback.sh reads.
func TestTrialReadableByRollbackScript(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	f := setup(t, "1.0.0")
	if err := f.u.Start(context.Background(), f.rel()); err != nil {
		t.Fatal(err)
	}
	// The same sed expression as agent-rollback.sh's field().
	for k, want := range map[string]string{"bootId": "boot-a", "sha256": f.sha, "version": "1.1.0"} {
		out, err := exec.Command(sh, "-c", `sed -n "s/^[[:space:]]*\"$1\":[[:space:]]*\"\\([^\"]*\\)\".*/\\1/p" "$2" | head -n 1`,
			"sh", k, filepath.Join(f.p.Upgrade(), "trial.json")).Output()
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(string(out)) != want {
			t.Errorf("%s read as %q, want %q", k, out, want)
		}
	}
}

func TestReadFailed(t *testing.T) {
	p := filepath.Join(t.TempDir(), "failed.json")
	_ = os.WriteFile(p, []byte(`{"version":"1.1.0","sha256":"abc","at":"x"}`+"\n\n"+`{"version":"1.2.0","sha256":"def","at":"y"}`+"\n"), 0o600)
	l, err := ReadFailed(p)
	if err != nil || len(l) != 2 || l[1]["sha256"] != "def" {
		t.Fatalf("%v %v", l, err)
	}
}

// rollbackScript runs the real agent-rollback.sh against the fixture's
// root, with no-op systemctl, logger and flock.
func rollbackScript(t *testing.T, f *fixture, args ...string) {
	t.Helper()
	bin := t.TempDir()
	for _, n := range []string{"systemctl", "logger", "flock"} {
		if err := os.WriteFile(filepath.Join(bin, n), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("sh", append([]string{"../../../deploy/agent/agent-rollback.sh"}, args...)...)
	cmd.Env = append(os.Environ(), "CLAUDAM_ROOT="+f.p.Root, "CLAUDAM_TEST_BIN="+bin)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("rollback script: %v: %s", err, out)
	}
	if len(args) == 0 {
		// The timer's own run, or a rollback that stops it.
		f.sys.mu.Lock()
		f.sys.timerActive = false
		f.sys.mu.Unlock()
	}
}

// safe runs fn and reports whether it crashed at an injected point.
func safe(fn func()) (crashed bool) {
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(faults.Crash); !ok {
				panic(r)
			}
			crashed = true
		}
	}()
	fn()
	return false
}

// boot is systemd starting claudam-agent: ExecStartPre, then the program that
// current points at. It returns nil when startup crashed.
func boot(t *testing.T, f *fixture) *Upgrader {
	t.Helper()
	bootFile := filepath.Join(f.p.Root, "proc/sys/kernel/random/boot_id")
	_ = os.MkdirAll(filepath.Dir(bootFile), 0o755)
	_ = os.WriteFile(bootFile, []byte("boot-a\n"), 0o644)
	rollbackScript(t, f, "--if-trial-interrupted")
	clk := reconcile.NewFakeClock(time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC))
	u := &Upgrader{Paths: f.p, Run: f.sys, Engine: &reconcile.Engine{Clock: clk}, Clock: clk, Version: link(t, f.p.Current()),
		BootID: func() (string, error) { return "boot-a", nil }}
	if safe(func() {
		if err := u.Recover(context.Background()); err != nil {
			t.Fatal(err)
		}
	}) {
		return nil
	}
	return u
}

// 06 §4 agent upgrade: a crash at any upgrade:* point ends with a
// confirmed version running — the old one or the new one — whether the
// control plane confirms or the trial timer runs out.
func TestUpgradeCrashPoints(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	points := []string{"upgrade:staged", "upgrade:timer-started", "upgrade:switched", "upgrade:trial", "upgrade:confirmed"}
	for _, point := range points {
		for _, outcome := range []string{"confirm", "timeout"} {
			t.Run(point+"/"+outcome, func(t *testing.T) {
				f := setup(t, "1.0.0")
				hit := false
				restore := faults.Set(func(p string) {
					if p == point && !hit {
						hit = true
						panic(faults.Crash{Point: p})
					}
				})
				defer restore()
				// The old version starts the upgrade; afterwards (crash or
				// its own restart) systemd starts whatever current is.
				safe(func() { _ = f.u.Start(context.Background(), f.rel()) })
				var u *Upgrader
				for i := 0; i < 6; i++ {
					u = boot(t, f)
					if u == nil {
						continue
					}
					if _, _, ok := u.Trial(); ok {
						if outcome == "confirm" {
							safe(func() { _ = u.Confirm(context.Background(), "1.1.0", f.sha) })
						} else {
							rollbackScript(t, f) // the trial timer runs out
						}
						continue
					}
					if f.sys.timerActive {
						rollbackScript(t, f) // a leftover timer fires
						continue
					}
					break
				}
				wantHit := !(outcome == "timeout" && point == "upgrade:confirmed")
				if hit != wantHit {
					t.Fatalf("fault point hit %v", hit)
				}
				if u == nil {
					t.Fatal("never started")
				}
				cur, conf := link(t, f.p.Current()), link(t, f.p.LastConfirmed())
				if cur != conf || u.Version != cur {
					t.Fatalf("running %s, current %s, last-confirmed %s", u.Version, cur, conf)
				}
				if _, err := os.Stat(filepath.Join(f.p.Upgrade(), "trial.json")); !os.IsNotExist(err) {
					t.Fatal("trial.json left behind")
				}
				if _, _, ok := u.Trial(); ok || u.Engine.Holding() {
					t.Fatal("still in trial")
				}
				want := "1.0.0"
				if outcome == "confirm" && (point == "upgrade:switched" || point == "upgrade:trial" || point == "upgrade:confirmed") {
					want = "1.1.0"
				}
				if cur != want {
					t.Fatalf("running %s, want %s", cur, want)
				}
				failed, _ := ReadFailed(filepath.Join(f.p.Upgrade(), "failed.json"))
				if (want == "1.0.0" && outcome == "timeout" && point != "upgrade:staged" && point != "upgrade:timer-started") != (len(failed) == 1) {
					t.Fatalf("failed list %v", failed)
				}
			})
		}
	}
}
