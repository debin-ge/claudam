package fwtx_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"claudam/internal/agent/actions"
	"claudam/internal/agent/config"
	"claudam/internal/agent/executors/pve"
	"claudam/internal/agent/fwtx"
	"claudam/internal/faults"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/internal/resources/fixture"
	"claudam/internal/store/sqlite"
	"claudam/test/fakehost"
	"claudam/test/fakepve"
)

const node = "pve01"

type env struct {
	t      *testing.T
	srv    *fakepve.Server
	pc     *pve.Client
	h      *fakehost.Host
	dbPath string
	db     *sqlite.DB
	m      *fwtx.Manager
	spec   resources.HostConfigSpec
	orig   string // digest of the host's rules before any transaction
}

// A host as found at enrollment: firewall off, one foreign host rule.
const initialHostFW = "[RULES]\n\nIN ACCEPT -i vmbr0 -p tcp -dport 3389 # someone's rdp\n"
const initialClusterFW = "[OPTIONS]\n\nenable: 0\n"

func newEnv(t *testing.T) *env {
	t.Helper()
	srv := fakepve.New(node, "claudam-agent@pve!agent=s3cret")
	url, fp := srv.Start()
	t.Cleanup(srv.Close)
	pc := pve.New(pve.Config{Endpoint: url, Node: node, TokenID: "claudam-agent@pve!agent", TokenSecret: "s3cret",
		CertFingerprint: fp, RequestTimeout: 5 * time.Second, Poll: 5 * time.Millisecond})
	h := fakehost.New(t, srv)
	_ = os.WriteFile(h.Abs("/etc/pve/firewall/cluster.fw"), []byte(initialClusterFW), 0o640)
	_ = os.WriteFile(h.Abs("/etc/pve/nodes/"+node+"/host.fw"), []byte(initialHostFW), 0o640)
	e := &env{t: t, srv: srv, pc: pc, h: h, dbPath: filepath.Join(t.TempDir(), "agent.db"), spec: fixture.HostConfigSpec()}
	e.open()
	e.orig = e.liveDigest()
	t.Cleanup(func() { e.m.Close(); e.db.Close() })
	return e
}

// open (re)creates the agent's view: store, engine and manager, as after a
// process start, and runs recovery.
func (e *env) open() {
	e.t.Helper()
	db, err := sqlite.Open(e.dbPath, sqlite.Options{})
	if err != nil {
		e.t.Fatal(err)
	}
	e.db = db
	clock := reconcile.NewRealClock()
	eng := &reconcile.Engine{DB: db, Clock: clock, Tasks: e.pc, TaskPoll: 5 * time.Millisecond}
	e.m = &fwtx.Manager{Paths: config.Paths{Root: e.h.Root}, Node: node, WAN: "vmbr0", PVE: e.pc, Run: e.h, DB: db, Engine: eng,
		Clock: clock, CanaryAddr: "127.0.0.1:0", CanaryPort: 9444, Poll: 5 * time.Millisecond, EffectWait: time.Second, WriteBudget: 2 * time.Second}
	if err := e.m.Recover(context.Background(), &e.spec); err != nil {
		e.t.Fatal(err)
	}
}

// restart simulates the agent process dying and starting again.
func (e *env) restart() {
	e.m.Close()
	e.db.Close()
	e.open()
}

func (e *env) state() sqlite.FirewallRow {
	e.t.Helper()
	r, err := e.m.State(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	return r
}

func (e *env) liveDigest() string {
	e.t.Helper()
	l, err := e.m.Live(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	return l.Digest()
}

func (e *env) apply() string {
	e.t.Helper()
	id, err := e.m.Apply(context.Background(), "act-1", &e.spec)
	if err != nil {
		e.t.Fatal(err)
	}
	return id
}

func (e *env) confirm(id string) error {
	r := e.state()
	_, err := e.m.Confirm(context.Background(), id, r.TxNonce)
	return err
}

func (e *env) pending() string {
	t, err := os.Readlink(e.h.Abs("/var/lib/claudam-agent/fw-tx/pending"))
	if err != nil {
		return ""
	}
	return filepath.Base(t)
}

// noGap is the safety property of 06 §4.2: whenever the live rules differ
// from what was there before, either a rollback is armed or the change was
// confirmed.
func (e *env) noGap(where string) {
	e.t.Helper()
	if e.liveDigest() == e.orig {
		return
	}
	if p := e.pending(); p != "" && e.h.UnitActive("claudam-fw-rollback-"+p+".timer") {
		return
	}
	r := e.state()
	if r.State == resources.FirewallConfirmed || r.LastTxResult == resources.TxConfirmed {
		return
	}
	res, _ := os.ReadFile(filepath.Join(e.h.Abs("/var/lib/claudam-agent/fw-tx"), r.TxID, "result"))
	if strings.HasPrefix(string(res), "Confirmed") {
		return
	}
	e.t.Fatalf("%s: rules changed with no rollback armed and no confirmation (state %+v)", where, r)
}

func TestNormalPath(t *testing.T) {
	e := newEnv(t)
	if s := e.state().State; s != resources.FirewallDisabled {
		t.Fatalf("initial state %s", s)
	}
	if e.m.CanaryAddrBound() == "" {
		t.Fatal("canary port closed while the firewall is disabled")
	}
	// Step 0: before enabling, the canary is reachable from outside.
	if !e.srv.Reachable("vmbr0", 9444) {
		t.Fatal("canary unreachable before the transaction")
	}
	id := e.apply()
	r := e.state()
	if r.State != resources.FirewallPendingConfirm || r.TxID != id || r.TxNonce == "" || r.TxPrevState != resources.FirewallDisabled {
		t.Fatalf("after apply: %+v", r)
	}
	if !e.h.UnitActive("claudam-fw-rollback-" + id + ".timer") {
		t.Fatal("rollback timer not running while pending")
	}
	view, _ := e.m.Transaction(context.Background())
	if view == nil || view.Nonce != r.TxNonce || !view.FirstEnable || view.RemainingSeconds <= 0 {
		t.Fatalf("transaction view: %+v", view)
	}
	// New connections: the canary is now blocked, the three base ports pass.
	if e.srv.Reachable("vmbr0", 9444) {
		t.Fatal("canary still reachable after enabling")
	}
	for _, p := range []int{9443, 8006, 22} {
		if !e.srv.Reachable("vmbr0", p) {
			t.Fatalf("port %d blocked", p)
		}
	}
	if e.srv.Reachable("vmbr0", 3389) {
		t.Fatal("foreign rule survived the transaction")
	}
	if err := e.confirm(id); err != nil {
		t.Fatal(err)
	}
	r = e.state()
	if r.State != resources.FirewallConfirmed || r.BaselineDigest != resources.FirewallDigest(&e.spec) || r.LastTxResult != resources.TxConfirmed {
		t.Fatalf("after confirm: %+v", r)
	}
	if e.pending() != "" || len(e.h.Timers()) != 0 {
		t.Fatalf("leftovers: pending=%q timers=%v", e.pending(), e.h.Timers())
	}
	if e.m.CanaryAddrBound() != "" {
		t.Fatal("canary port still open after Confirmed")
	}
	// A timer firing late finds the result and changes nothing.
	if _, err := e.h.RunScript(e.h.Abs(config.Paths{}.FwRollbackScript()), id, "timer"); err != nil {
		t.Fatal(err)
	}
	if e.liveDigest() != r.BaselineDigest {
		t.Fatal("a late timer reverted a confirmed transaction")
	}
	st, _ := e.m.Status(context.Background(), &e.spec)
	if st.State != resources.FirewallConfirmed || st.PendingChange || st.Transaction != nil {
		t.Fatalf("status: %+v", st)
	}
}

func TestNoConfirmReverts(t *testing.T) {
	e := newEnv(t)
	id := e.apply()
	if _, err := e.h.Fire("claudam-fw-rollback-" + id + ".timer"); err != nil {
		t.Fatal(err)
	}
	if err := e.m.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	r := e.state()
	if r.State != resources.FirewallDisabled || r.LastTxResult != resources.TxReverted || r.LastTxReason != "timer" {
		t.Fatalf("after timer: %+v", r)
	}
	if e.liveDigest() != e.orig || !e.srv.Reachable("vmbr0", 3389) {
		t.Fatal("files not restored")
	}
	if !hasEvent(t, e.db, resources.EvHostFirewallReverted, "Critical") {
		t.Fatal("no critical revert event")
	}
	if e.m.CanaryAddrBound() == "" {
		t.Fatal("canary closed after reverting to Disabled")
	}
}

func TestConfirmTooLateIsRejected(t *testing.T) {
	e := newEnv(t)
	id := e.apply()
	nonce := e.state().TxNonce
	if _, err := e.h.Fire("claudam-fw-rollback-" + id + ".timer"); err != nil {
		t.Fatal(err)
	}
	_, err := e.m.Confirm(context.Background(), id, nonce)
	var rj *actions.Rejection
	if !errors.As(err, &rj) {
		t.Fatalf("late confirm: %v", err)
	}
	if e.state().State == resources.FirewallConfirmed {
		t.Fatal("late confirm accepted")
	}
	_ = e.m.Refresh(context.Background())
	if e.state().State != resources.FirewallDisabled {
		t.Fatal("state after revert")
	}
}

func TestWrongNonceRejectedTimerKept(t *testing.T) {
	e := newEnv(t)
	id := e.apply()
	_, err := e.m.Confirm(context.Background(), id, "00")
	var rj *actions.Rejection
	if !errors.As(err, &rj) || !strings.Contains(rj.Reason, "transaction") {
		t.Fatalf("got %v", err)
	}
	if !e.h.UnitActive("claudam-fw-rollback-" + id + ".timer") {
		t.Fatal("a rejected confirmation stopped the timer")
	}
	// A second, correct confirmation before the timer works (03 §3.3).
	if err := e.confirm(id); err != nil {
		t.Fatal(err)
	}
}

// The six fw:* points (06 §4.2): a crash anywhere leaves either a rollback
// armed or a confirmed change, and after the restart the host converges.
// crashPoints are the transaction's own points and, for every write of step
// 3, the engine's points around the PVE call (before it, after it, after
// it was recorded); add and move are also hit a second time, between rules.
func crashPoints() []struct {
	name string
	n    int64
} {
	type point = struct {
		name string
		n    int64
	}
	var out []point
	for _, p := range []string{"fw:snapshotted", "fw:armed", "fw:rules-written", "fw:pending", "fw:confirm-checked", "fw:timer-cancelled"} {
		out = append(out, point{p, 1})
	}
	for _, op := range []string{"host.fw.alias", "host.fw.rule.add", "host.fw.rule.move", "host.fw.rule.delete", "host.fw.options", "host.fw.enable"} {
		for _, at := range []string{":pre", ":sent", ":done"} {
			out = append(out, point{op + at, 1})
		}
	}
	for _, op := range []string{"host.fw.rule.add", "host.fw.rule.move"} {
		out = append(out, point{op + ":sent", 2})
	}
	return out
}

func TestCrashAtEveryPoint(t *testing.T) {
	for _, cp := range crashPoints() {
		pt := cp.name
		t.Run(fmt.Sprintf("%s#%d", pt, cp.n), func(t *testing.T) {
			e := newEnv(t)
			restore := faults.Set(faults.CrashAt(pt, cp.n))
			crashed := func(fn func()) (c bool) {
				defer func() {
					if r := recover(); r != nil {
						if _, ok := r.(faults.Crash); !ok {
							panic(r)
						}
						c = true
					}
				}()
				fn()
				return false
			}
			var id string
			c := crashed(func() {
				var err error
				id, err = e.m.Apply(context.Background(), "act-1", &e.spec)
				if err != nil {
					t.Fatal(err)
				}
				_ = e.confirm(id)
			})
			restore()
			if !c {
				t.Fatalf("point %s not reached", pt)
			}
			e.noGap("after the crash")
			e.restart()
			e.noGap("after the restart")
			r := e.state()
			t.Logf("%s: after restart state=%s last=%s/%s", pt, r.State, r.LastTxResult, r.LastTxReason)
			switch r.State {
			case resources.FirewallPendingConfirm:
				// Still waiting: the confirmation can be given now.
				if err := e.confirm(r.TxID); err != nil {
					t.Fatal(err)
				}
			case resources.FirewallDisabled:
				if e.liveDigest() != e.orig {
					t.Fatal("reverted state but rules changed")
				}
				if r.LastTxResult != resources.TxReverted && r.LastTxResult != resources.TxAborted {
					t.Fatalf("outcome %+v", r)
				}
			case resources.FirewallConfirmed:
				if e.liveDigest() != r.BaselineDigest {
					t.Fatal("confirmed state but rules differ")
				}
			default:
				t.Fatalf("unexpected state after restart: %+v", r)
			}
			if p := e.pending(); p != "" {
				t.Fatalf("pending left: %s", p)
			}
			// The host is usable for the next transaction.
			if e.state().State != resources.FirewallConfirmed {
				id := e.apply()
				if err := e.confirm(id); err != nil {
					t.Fatal(err)
				}
			}
			if len(e.h.Timers()) != 0 {
				t.Fatalf("timers left: %v", e.h.Timers())
			}
		})
	}
}

// Reboot while waiting for the confirmation: the boot guard restores the
// files before pve-firewall and the agent start (06 M3 中途重启, simulated;
// the real ordering needs a VM, M3-07).
func TestRebootDuringTransaction(t *testing.T) {
	e := newEnv(t)
	e.apply()
	if _, err := e.h.Reboot(); err != nil {
		t.Fatal(err)
	}
	if e.liveDigest() != e.orig {
		t.Fatal("guard did not restore the files")
	}
	e.restart()
	r := e.state()
	if r.State != resources.FirewallDisabled || r.LastTxReason != "boot" {
		t.Fatalf("after reboot: %+v", r)
	}
}

// A failed rule change keeps the old baseline in force, not an open host.
func TestFailedChangeKeepsBaseline(t *testing.T) {
	e := newEnv(t)
	if err := e.confirm(e.apply()); err != nil {
		t.Fatal(err)
	}
	base := e.state().BaselineDigest
	e.spec.Firewall.ExtraRules = append(e.spec.Firewall.ExtraRules, resources.FirewallRule{Iface: "vmbr0", Proto: "tcp", Dport: 8443, Comment: "new"})
	id := e.apply()
	if e.state().TxPrevState != resources.FirewallConfirmed {
		t.Fatal("previous state not recorded")
	}
	if _, err := e.h.Fire("claudam-fw-rollback-" + id + ".timer"); err != nil {
		t.Fatal(err)
	}
	_ = e.m.Refresh(context.Background())
	r := e.state()
	if r.State != resources.FirewallConfirmed || e.liveDigest() != base {
		t.Fatalf("after a failed change: %+v live=%s", r, e.liveDigest())
	}
	if e.srv.Reachable("vmbr0", 3389) || e.srv.Reachable("vmbr0", 8443) || !e.srv.Reachable("vmbr0", 9443) {
		t.Fatal("old baseline not in force")
	}
	st, _ := e.m.Status(context.Background(), &e.spec)
	if !st.PendingChange {
		t.Fatal("pendingChange false although the spec differs from the baseline")
	}
}

// Confirmation and timer at the same moment: whoever takes the lock first
// counts, and the outcome is consistent either way (10 M3-05).
func TestConfirmRacesTimer(t *testing.T) {
	for i := 0; i < 6; i++ {
		e := newEnv(t)
		id := e.apply()
		nonce := e.state().TxNonce
		var wg sync.WaitGroup
		var cerr error
		wg.Add(2)
		go func() { defer wg.Done(); _, _ = e.h.Fire("claudam-fw-rollback-" + id + ".timer") }()
		go func() { defer wg.Done(); _, cerr = e.m.Confirm(context.Background(), id, nonce) }()
		wg.Wait()
		_ = e.m.Refresh(context.Background())
		res, _ := os.ReadFile(filepath.Join(e.h.Abs("/var/lib/claudam-agent/fw-tx"), id, "result"))
		r := e.state()
		t.Logf("race %d: %s", i, strings.TrimSpace(string(res)))
		switch {
		case strings.HasPrefix(string(res), "Confirmed"):
			if cerr != nil || r.State != resources.FirewallConfirmed || e.liveDigest() != r.BaselineDigest {
				t.Fatalf("confirmed result but state %+v err %v", r, cerr)
			}
		case strings.HasPrefix(string(res), "Reverted"):
			if cerr == nil || r.State != resources.FirewallDisabled || e.liveDigest() != e.orig {
				t.Fatalf("reverted result but state %+v err %v", r, cerr)
			}
		default:
			t.Fatalf("no result: %q", res)
		}
	}
}

func TestArmFailureAborts(t *testing.T) {
	e := newEnv(t)
	e.h.FailNext("systemd-run", 1)
	if _, err := e.m.Apply(context.Background(), "act-1", &e.spec); err == nil {
		t.Fatal("apply succeeded without a rollback timer")
	}
	r := e.state()
	if r.State != resources.FirewallDisabled || r.LastTxResult != resources.TxAborted || e.pending() != "" || e.liveDigest() != e.orig {
		t.Fatalf("after arm failure: %+v", r)
	}
}

func TestNoEffectRollsBackItself(t *testing.T) {
	e := newEnv(t)
	e.srv.SetFirewallService(false) // rules never reach the kernel
	if _, err := e.m.Apply(context.Background(), "act-1", &e.spec); err == nil {
		t.Fatal("apply succeeded without the rules in effect")
	}
	r := e.state()
	if r.State != resources.FirewallDisabled || r.LastTxResult != resources.TxReverted || r.LastTxReason != "agent" || e.liveDigest() != e.orig {
		t.Fatalf("after no effect: %+v", r)
	}
	if len(e.h.Timers()) != 0 {
		t.Fatalf("timer left: %v", e.h.Timers())
	}
}

// 06 M3 「防火墙：等生效」: when rules change, the old ones already pass the
// enabled/running and base-rule checks; PendingConfirm must wait until the
// daemon has applied the new files (no pending changes, 04 §9.3 step 4).
func TestPendingConfirmWaitsForTheDaemon(t *testing.T) {
	e := newEnv(t)
	if err := e.confirm(e.apply()); err != nil {
		t.Fatal(err)
	}
	e.spec.Firewall.ExtraRules = append(e.spec.Firewall.ExtraRules, resources.FirewallRule{Iface: "vmbr0", Proto: "tcp", Dport: 8443, Comment: "new"})
	if e.srv.Reachable("vmbr0", 8443) {
		t.Fatal("8443 open before the change")
	}
	e.srv.SetFirewallLag(400 * time.Millisecond)
	id := e.apply()
	if r := e.state(); r.State != resources.FirewallPendingConfirm || r.TxID != id {
		t.Fatalf("after apply: %+v", r)
	}
	if !e.srv.Reachable("vmbr0", 8443) {
		t.Fatal("PendingConfirm while the kernel still holds the old rules")
	}
	if st := e.srv.FirewallStatus(); strings.Contains(st, "pending changes") {
		t.Fatalf("PendingConfirm with %q", st)
	}
	if err := e.confirm(id); err != nil {
		t.Fatal(err)
	}
}

// 06 M3 「防火墙：写规则超时」, first half: rules that are in effect only after
// the budget of steps 3 and 4 are rolled back by the agent all the same.
func TestOverBudgetRollsBackEvenInEffect(t *testing.T) {
	e := newEnv(t)
	e.m.WriteBudget = 200 * time.Millisecond
	defer faults.Set(func(p string) {
		if p == "fw:rules-written" {
			time.Sleep(300 * time.Millisecond)
		}
	})()
	if _, err := e.m.Apply(context.Background(), "act-1", &e.spec); err == nil || !strings.Contains(err.Error(), "took longer than") {
		t.Fatalf("apply past its budget: %v", err)
	}
	r := e.state()
	if r.State != resources.FirewallDisabled || r.LastTxResult != resources.TxReverted || r.LastTxReason != "agent" || e.liveDigest() != e.orig {
		t.Fatalf("after the budget: %+v", r)
	}
	if e.pending() != "" || len(e.h.Timers()) != 0 {
		t.Fatalf("leftovers: pending=%q timers=%v", e.pending(), e.h.Timers())
	}
}

// 06 M3 「防火墙：写规则超时」, second half: the timer fires while the rules
// are being written. The agent writes nothing more, does not enter
// PendingConfirm, and records the timer's Reverted.
func TestTimerDuringWritesStopsTheWrites(t *testing.T) {
	e := newEnv(t)
	var once sync.Once
	defer faults.Set(func(p string) {
		if p != "host.fw.rule.add:done" {
			return
		}
		once.Do(func() {
			if _, err := e.h.Fire("claudam-fw-rollback-" + e.pending() + ".timer"); err != nil {
				t.Error(err)
			}
		})
	})()
	if _, err := e.m.Apply(context.Background(), "act-1", &e.spec); err == nil {
		t.Fatal("apply succeeded after its timer reverted it")
	}
	r := e.state()
	if r.State != resources.FirewallDisabled || r.LastTxResult != resources.TxReverted || r.LastTxReason != "timer" {
		t.Fatalf("after the timer: %+v", r)
	}
	if got := e.liveDigest(); got != e.orig {
		t.Fatalf("rules written after the timer reverted the transaction: live %s, before %s", got, e.orig)
	}
	if e.pending() != "" {
		t.Fatalf("pending link left: %q", e.pending())
	}
}

func TestSecondApplyWhilePendingRefused(t *testing.T) {
	e := newEnv(t)
	e.apply()
	if _, err := e.m.Apply(context.Background(), "act-2", &e.spec); !errors.Is(err, fwtx.ErrPending) {
		t.Fatalf("got %v", err)
	}
}

// 04 §9.6: switched off in the web UI with baseline rules → re-enabled;
// a rule edited in the web UI → Drifted, not changed back.
func TestObserve(t *testing.T) {
	e := newEnv(t)
	if err := e.confirm(e.apply()); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	e.srv.SetFirewallOption("cluster", "enable", "0")
	o, err := e.m.Observe(ctx, func() bool { return true })
	if err != nil || !o.DisabledExternally || !o.Reenabled {
		t.Fatalf("observe disabled: %+v %v", o, err)
	}
	if l, _ := e.m.Live(ctx); l.Options["enable"] != "1" {
		t.Fatal("not re-enabled")
	}
	// Corrections not allowed (flapping): reported only.
	e.srv.SetFirewallOption("cluster", "enable", "0")
	if o, _ := e.m.Observe(ctx, func() bool { return false }); !o.DisabledExternally || o.Reenabled {
		t.Fatalf("observe without correction: %+v", o)
	}
	e.srv.SetFirewallOption("cluster", "enable", "1")
	e.srv.SetFirewallRule("node", 0, "dport", "9445")
	o, _ = e.m.Observe(ctx, func() bool { return true })
	if !o.Drifted || e.state().State != resources.FirewallDrifted {
		t.Fatalf("observe edited rule: %+v", o)
	}
	if l, _ := e.m.Live(ctx); l.Rules[0].Dport != "9445" {
		t.Fatal("a drifted rule was changed back automatically")
	}
	// Drifted → Armed through a new transaction restores the declaration.
	if err := e.confirm(e.apply()); err != nil {
		t.Fatal(err)
	}
	if e.state().State != resources.FirewallConfirmed {
		t.Fatal("not Confirmed after re-applying")
	}
}

// A recreated store adopts the live rules as the baseline when they equal
// the declaration (04 §9.5).
func TestRecreatedStoreAdoptsBaseline(t *testing.T) {
	e := newEnv(t)
	if err := e.confirm(e.apply()); err != nil {
		t.Fatal(err)
	}
	e.m.Close()
	e.db.Close()
	_ = os.Remove(e.dbPath)
	e.open()
	if r := e.state(); r.State != resources.FirewallConfirmed || r.BaselineDigest != resources.FirewallDigest(&e.spec) {
		t.Fatalf("adopted: %+v", r)
	}
	e.m.Close()
	e.db.Close()
	_ = os.Remove(e.dbPath)
	e.spec.Firewall.ExtraRules = nil
	e.open()
	if r := e.state(); r.State != resources.FirewallDrifted {
		t.Fatalf("differing rules: %+v", r)
	}
}

func hasEvent(t *testing.T, db *sqlite.DB, code, level string) bool {
	t.Helper()
	found := false
	_ = db.View(context.Background(), func(tx *sqlite.Tx) error {
		evs, _, err := tx.EventsAfter(0, 1000)
		for _, ev := range evs {
			if ev.Code == code && ev.Level == level {
				found = true
			}
		}
		return err
	})
	return found
}

// R4 on the real host (07 §2.9): PVE puts every new rule at position 0
// and drops /32 from an alias when it reads it back. The transaction must
// still end with the rules in the declared order and the read-back digest
// equal to the target, on a first enable and on a change that inserts a
// rule in the middle.
func TestRuleOrderAndAliasAsPVEStoresThem(t *testing.T) {
	e := newEnv(t)
	e.spec.Firewall.ExtraRules = []resources.FirewallRule{
		{Iface: "vmbr0", Proto: "tcp", Dport: 8443, Comment: "a"},
		{Iface: "vmbr0", Proto: "udp", Dport: 51820, Source: "198.51.100.7/32", Comment: "b"},
		{Iface: "vmbr0", Proto: "icmp", ICMPType: "echo-request", Comment: "c"},
	}
	check := func(when string) {
		t.Helper()
		want := resources.DesiredHostFirewall(&e.spec)
		_, raw, _ := e.srv.FirewallScope("node")
		if len(raw) != len(want.Rules) {
			t.Fatalf("%s: %d rules, want %d: %v", when, len(raw), len(want.Rules), raw)
		}
		for i, r := range raw {
			if r["comment"] != want.Rules[i].Comment || !resources.SameRule(resources.HostRuleFromPVE(r), want.Rules[i]) {
				t.Fatalf("%s: rule %d is %v, want %+v", when, i, r, want.Rules[i])
			}
		}
		a, err := e.pc.Aliases(context.Background(), "/cluster/firewall")
		if err != nil || a[resources.FirewallAlias] != strings.TrimSuffix(e.spec.Firewall.LocalNetwork, "/32") {
			t.Fatalf("%s: PVE returned alias %q (%v), want it without /32", when, a[resources.FirewallAlias], err)
		}
		if got := e.liveDigest(); got != want.Digest() {
			t.Fatalf("%s: live digest %s, want %s", when, got, want.Digest())
		}
	}
	id := e.apply()
	if s := e.state().State; s != resources.FirewallPendingConfirm {
		t.Fatalf("first enable: state %s (%s)", s, e.state().LastTxResult)
	}
	check("first enable")
	if err := e.confirm(id); err != nil {
		t.Fatal(err)
	}
	// Insert a rule between two existing ones.
	ex := e.spec.Firewall.ExtraRules
	e.spec.Firewall.ExtraRules = []resources.FirewallRule{ex[0], {Iface: "vmbr0", Proto: "tcp", Dport: 2222, Comment: "mid"}, ex[1], ex[2]}
	id = e.apply()
	if s := e.state().State; s != resources.FirewallPendingConfirm {
		t.Fatalf("change: state %s", s)
	}
	check("change")
	if err := e.confirm(id); err != nil {
		t.Fatal(err)
	}
}

// Killed around the re-enable of a firewall switched off from outside
// (04 §9.6): after the restart the next pass re-enables it or finds it
// enabled; the baseline and the confirmed state are untouched.
func TestReenableCrash(t *testing.T) {
	for _, pt := range []string{"host.fw.reenable:pre", "host.fw.reenable:sent", "host.fw.reenable:done"} {
		t.Run(pt, func(t *testing.T) {
			e := newEnv(t)
			if err := e.confirm(e.apply()); err != nil {
				t.Fatal(err)
			}
			base := e.state().BaselineDigest
			ctx := context.Background()
			e.srv.SetFirewallOption("cluster", "enable", "0")
			restore := faults.Set(faults.CrashAt(pt, 1))
			func() {
				defer func() {
					if r := recover(); r != nil {
						if _, ok := r.(faults.Crash); !ok {
							panic(r)
						}
					}
				}()
				_, _ = e.m.Observe(ctx, func() bool { return true })
				t.Fatalf("point %s not reached", pt)
			}()
			restore()
			e.restart()
			if _, err := e.m.Observe(ctx, func() bool { return true }); err != nil {
				t.Fatal(err)
			}
			l, err := e.m.Live(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if l.Options["enable"] != "1" || l.Digest() != base {
				t.Fatalf("after restart: enable=%s digest=%s, want 1 and the baseline", l.Options["enable"], l.Digest())
			}
			if r := e.state(); r.State != resources.FirewallConfirmed || r.TxID != "" || e.pending() != "" {
				t.Fatalf("state after restart: %+v pending=%q", r, e.pending())
			}
			if o, err := e.m.Observe(ctx, func() bool { return true }); err != nil || o.DisabledExternally || o.Drifted {
				t.Fatalf("next pass: %+v %v", o, err)
			}
		})
	}
}
