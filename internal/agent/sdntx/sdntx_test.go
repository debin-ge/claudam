package sdntx_test

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"claudam/internal/agent/executors/pve"
	"claudam/internal/agent/invariants"
	"claudam/internal/agent/sdntx"
	"claudam/internal/faults"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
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
	eng    *reconcile.Engine
	m      *sdntx.Manager
}

func newEnv(t *testing.T) *env {
	t.Helper()
	srv := fakepve.New(node, "claudam-agent@pve!agent=s3cret")
	srv.TaskDuration = 10 * time.Millisecond
	url, fp := srv.Start()
	t.Cleanup(srv.Close)
	pc := pve.New(pve.Config{Endpoint: url, Node: node, TokenID: "claudam-agent@pve!agent", TokenSecret: "s3cret",
		CertFingerprint: fp, RequestTimeout: 5 * time.Second, Poll: 5 * time.Millisecond})
	h := fakehost.New(t, srv)
	e := &env{t: t, srv: srv, pc: pc, h: h, dbPath: filepath.Join(t.TempDir(), "agent.db")}
	e.foreignApplied()
	e.open()
	t.Cleanup(func() { e.db.Close() })
	return e
}

// foreignApplied puts someone else's applied zone and VNet on the cluster:
// no transaction may touch them.
func (e *env) foreignApplied() {
	ctx := context.Background()
	tok, err := e.pc.SDNLock(ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	if err := e.pc.SDNCreate(ctx, "zones", pve.Params{"zone": "other", "type": "simple"}, tok); err != nil {
		e.t.Fatal(err)
	}
	if err := e.pc.SDNCreate(ctx, "vnets", pve.Params{"vnet": "oth1", "zone": "other"}, tok); err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.pc.SDNApply(ctx, tok); err != nil {
		e.t.Fatal(err)
	}
	e.srv.WaitIdle(2 * time.Second)
}

func (e *env) open() {
	e.t.Helper()
	db, err := sqlite.Open(e.dbPath, sqlite.Options{})
	if err != nil {
		e.t.Fatal(err)
	}
	e.db = db
	clock := reconcile.NewRealClock()
	e.eng = &reconcile.Engine{DB: db, Clock: clock, Tasks: e.pc, TaskPoll: 5 * time.Millisecond}
	e.m = &sdntx.Manager{Root: e.h.Root, Node: node, PVE: e.pc, Run: e.h, DB: db, Engine: e.eng, Clock: clock,
		Identity: invariants.Identity{WANBridge: "vmbr0", PublicAddress: "203.0.113.121"},
		Poll:     5 * time.Millisecond, ReloadWait: 2 * time.Second}
}

// restart simulates the agent dying and starting again; recovery runs
// until nothing is in progress.
func (e *env) restart() {
	e.t.Helper()
	e.db.Close()
	e.open()
	deadline := time.Now().Add(5 * time.Second)
	for {
		err := e.m.Recover(context.Background())
		if err == nil {
			return
		}
		if reconcile.ClassOf(err) != reconcile.ClassInProgress || time.Now().After(deadline) {
			e.t.Fatalf("recover: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// plan builds the SDNReady change from observation, like the controller:
// only what is missing.
func (e *env) plan() sdntx.Change {
	e.t.Helper()
	ctx := context.Background()
	ch := sdntx.Change{Owner: reconcile.Owner{Kind: "HostConfig", Name: node}, VNets: []string{"gwout"}, Present: []string{"gwout"}}
	has := func(kind, key, id string) bool {
		objs, err := e.pc.SDNObjects(ctx, kind, true)
		if err != nil {
			e.t.Fatal(err)
		}
		for _, o := range objs {
			if o[key] == id && o["state"] != "deleted" {
				return true
			}
		}
		return false
	}
	if !has("zones", "zone", "claudam") {
		ch.Writes = append(ch.Writes, sdntx.Write{Method: http.MethodPost, Path: "zones", Params: pve.Params{"zone": "claudam", "type": "simple"}})
	}
	if !has("vnets", "vnet", "gwout") {
		ch.Writes = append(ch.Writes, sdntx.Write{Method: http.MethodPost, Path: "vnets", Params: pve.Params{"vnet": "gwout", "zone": "claudam", "isolate-ports": 1}})
	}
	if len(ch.Writes) == 0 || !has("vnets", "vnet", "gwout") {
		return ch
	}
	if subs, _ := e.pc.Subnets(ctx, "gwout"); len(subs) == 0 {
		ch.Writes = append(ch.Writes, sdntx.Write{Method: http.MethodPost, Path: "vnets/gwout/subnets",
			Params: pve.Params{"subnet": "10.255.0.0/24", "type": "subnet", "gateway": "10.255.0.1", "snat": 1}})
	}
	return ch
}

// converge runs the controller's loop until SDNReady holds.
func (e *env) converge() {
	e.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		ch := e.plan()
		var err error
		if len(ch.Writes) > 0 || !slices.Contains(e.srv.Bridges(), "gwout") {
			err = e.m.Commit(context.Background(), ch)
		}
		if err == nil && slices.Contains(e.srv.SDNVNets(), "gwout") && slices.Contains(e.srv.Bridges(), "gwout") {
			return
		}
		if time.Now().After(deadline) {
			e.t.Fatalf("did not converge: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// clean: the transaction left nothing behind and touched nothing foreign.
func (e *env) clean() {
	e.t.Helper()
	if e.srv.SDNLocked() {
		e.t.Fatal("SDN lock left held")
	}
	if e.srv.SDNHasPending() {
		e.t.Fatal("unapplied SDN changes left")
	}
	if _, err := os.Stat(e.h.Abs(sdntx.LockFile)); err == nil {
		e.t.Fatal("lock file left")
	}
	_ = e.db.View(context.Background(), func(tx *sqlite.Tx) error {
		tok, _ := tx.Meta(sqlite.MetaSDNLockToken)
		st, _ := tx.Meta(sdntx.MetaTx)
		if tok != "" || st != "" {
			e.t.Fatalf("meta left: token=%q tx=%q", tok, st)
		}
		return nil
	})
	if !slices.Contains(e.srv.SDNVNets(), "oth1") || !slices.Contains(e.srv.Bridges(), "oth1") {
		e.t.Fatal("foreign VNet touched")
	}
	if e.srv.UplinkReplaced() {
		e.t.Fatal("uplink replaced")
	}
}

func TestCommit(t *testing.T) {
	e := newEnv(t)
	if err := e.m.Commit(context.Background(), e.plan()); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(e.srv.SDNVNets(), "gwout") || !slices.Contains(e.srv.Bridges(), "gwout") {
		t.Fatalf("vnets %v bridges %v", e.srv.SDNVNets(), e.srv.Bridges())
	}
	e.clean()
	calls := e.h.Calls()
	if !slices.Contains(calls, "ip -j addr show dev vmbr0") || !slices.Contains(calls, "ip -j route show default") {
		t.Fatalf("uplink not verified: %v", calls)
	}
	// Deleting goes through the same transaction.
	ch := sdntx.Change{Owner: reconcile.Owner{Kind: "Tenant", Name: "x"}, VNets: []string{"tnaB3x"}, Present: []string{"tnaB3x"},
		Writes: []sdntx.Write{{Method: http.MethodPost, Path: "vnets", Params: pve.Params{"vnet": "tnaB3x", "zone": "claudam", "alias": "claudam:tenant=aB3x"}}}}
	if err := e.m.Commit(context.Background(), ch); err != nil {
		t.Fatal(err)
	}
	ch = sdntx.Change{Owner: reconcile.Owner{Kind: "Tenant", Name: "x"}, VNets: []string{"tnaB3x"}, Absent: []string{"tnaB3x"},
		Writes: []sdntx.Write{{Method: http.MethodDelete, Path: "vnets/tnaB3x"}}}
	if err := e.m.Commit(context.Background(), ch); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(e.srv.Bridges(), "tnaB3x") {
		t.Fatal("bridge still there")
	}
	e.clean()
}

// 06 M3 "SDN 保护" (simulated): a pending interfaces.new blocks the apply
// without counting a failure; removing it lets the next pass continue.
func TestPendingInterfacesNewBlocks(t *testing.T) {
	e := newEnv(t)
	e.srv.SetInterfacesNew(true)
	for i := 0; i < 3; i++ {
		err := e.m.Commit(context.Background(), e.plan())
		if reconcile.ClassOf(err) != reconcile.ClassBlocked || reconcile.ReasonOf(err) != sdntx.ReasonPendingNetworkChanges {
			t.Fatalf("got %v", err)
		}
	}
	if e.srv.SDNLocked() || e.srv.SDNHasPending() {
		t.Fatal("SDN touched while blocked")
	}
	if n := countEvents(t, e.db, resources.EvHostPendingNetworkChanges); n != 1 {
		t.Fatalf("%d HOST_PENDING_NETWORK_CHANGES events, want 1", n)
	}
	if _, err := os.Stat(e.h.Abs(sdntx.InterfacesNew)); err != nil {
		t.Fatal("interfaces.new must be left alone")
	}
	e.srv.SetInterfacesNew(false)
	e.converge()
	e.clean()
}

func TestForeignPendingBlocks(t *testing.T) {
	e := newEnv(t)
	e.srv.AddForeignPendingVNet("theirs")
	err := e.m.Commit(context.Background(), e.plan())
	if reconcile.ClassOf(err) != reconcile.ClassBlocked || reconcile.ReasonOf(err) != sdntx.ReasonForeignPending {
		t.Fatalf("got %v", err)
	}
	if e.srv.SDNLocked() || !e.srv.SDNHasPending() {
		t.Fatal("someone else's pending change was touched")
	}
}

func TestForeignLockBlocks(t *testing.T) {
	e := newEnv(t)
	tok, err := e.pc.SDNLock(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	err = e.m.Commit(context.Background(), e.plan())
	if reconcile.ClassOf(err) != reconcile.ClassBlocked || reconcile.ReasonOf(err) != sdntx.ReasonForeignPending {
		t.Fatalf("got %v", err)
	}
	if e.srv.SDNLockToken() != tok {
		t.Fatal("someone else's lock was released")
	}
	// A crash recovery must not take it either.
	e.restart()
	if e.srv.SDNLockToken() != tok {
		t.Fatal("recovery released someone else's lock")
	}
}

// A bad write rolls back: nothing of the change stays pending.
func TestWriteFailureRollsBack(t *testing.T) {
	e := newEnv(t)
	ch := e.plan()
	ch.Writes = append(ch.Writes, sdntx.Write{Method: http.MethodPost, Path: "vnets", Params: pve.Params{"vnet": "1bad", "zone": "claudam"}})
	err := e.m.Commit(context.Background(), ch)
	if reconcile.ReasonOf(err) != sdntx.ReasonApplyFailed {
		t.Fatalf("got %v", err)
	}
	if slices.Contains(e.srv.SDNVNets(), "gwout") {
		t.Fatal("applied despite the failure")
	}
	e.clean()
	e.converge()
	e.clean()
}

func TestReloadFailureReported(t *testing.T) {
	e := newEnv(t)
	e.srv.SetSDNReloadFails(true)
	err := e.m.Commit(context.Background(), e.plan())
	if reconcile.ReasonOf(err) != sdntx.ReasonApplyFailed {
		t.Fatalf("got %v", err)
	}
	e.srv.SetSDNReloadFails(false)
	e.converge()
	e.clean()
}

// If the reload put a foreign interfaces.new into effect anyway (it
// appeared between step 1 and the reload), step 9 stops every change.
func TestUplinkChangedHaltsEverything(t *testing.T) {
	e := newEnv(t)
	e.srv.HoldTasks("srvreload")
	done := make(chan error, 1)
	go func() { done <- e.m.Commit(context.Background(), e.plan()) }()
	deadline := time.Now().Add(2 * time.Second)
	for !e.srv.SDNHeldTask("srvreload") {
		if time.Now().After(deadline) {
			t.Fatal("reload task never started")
		}
		time.Sleep(5 * time.Millisecond)
	}
	e.srv.SetInterfacesNew(true)
	e.srv.ReleaseTasks("srvreload")
	err := <-done
	if reconcile.ClassOf(err) != reconcile.ClassBlocked || reconcile.ReasonOf(err) != sdntx.ReasonUplinkChanged {
		t.Fatalf("got %v", err)
	}
	if countEvents(t, e.db, resources.EvHostUplinkChanged) != 1 {
		t.Fatal("no HOST_UPLINK_CHANGED")
	}
	// Every mutation is refused now, not only SDN.
	err = e.eng.Do(context.Background(), reconcile.Op{Name: "x", ObjectType: "vm", ObjectID: "1", NoIntent: true,
		Send: func(context.Context) (string, error) { t.Fatal("mutation ran"); return "", nil }})
	if reconcile.ReasonOf(err) != sdntx.ReasonUplinkChanged {
		t.Fatalf("mutation not halted: %v", err)
	}
	// The periodic check keeps it halted (no second event) and lifts it
	// once the uplink is right again.
	_ = e.m.CheckUplink(context.Background())
	if countEvents(t, e.db, resources.EvHostUplinkChanged) != 1 {
		t.Fatal("event repeated")
	}
	e.srv.RestoreUplink()
	if err := e.m.CheckUplink(context.Background()); err != nil {
		t.Fatal(err)
	}
	if e.eng.Halted() != nil {
		t.Fatal("still halted")
	}
}

// Kill the agent at every injection point of the four SDN operations; after
// a restart it converges with nothing duplicated and nothing foreign
// touched (04 §4.1, 06 M3).
func TestCrashAtEveryPoint(t *testing.T) {
	type tc struct {
		point string
		fail  bool // make a write fail so the rollback path runs
	}
	var cases []tc
	for _, op := range []string{"sdn.lock", "sdn.write", "sdn.apply", "sdn.rollback"} {
		for _, at := range []string{"pre", "sent", "tracked", "done"} {
			cases = append(cases, tc{op + ":" + at, op == "sdn.rollback"})
		}
	}
	for _, c := range cases {
		t.Run(c.point, func(t *testing.T) {
			e := newEnv(t)
			ch := e.plan()
			if c.fail {
				ch.Writes = append(ch.Writes, sdntx.Write{Method: http.MethodPost, Path: "vnets", Params: pve.Params{"vnet": "1bad", "zone": "claudam"}})
			}
			restore := faults.Set(faults.CrashAt(c.point, 1))
			crashed := func() (cr bool) {
				defer func() {
					if r := recover(); r != nil {
						if _, ok := r.(faults.Crash); !ok {
							panic(r)
						}
						cr = true
					}
				}()
				_ = e.m.Commit(context.Background(), ch)
				return false
			}()
			restore()
			if !crashed {
				// Synchronous requests have no task: :tracked is never hit.
				if c.point != "sdn.apply:tracked" && hasSuffix(c.point, ":tracked") {
					t.Skip("synchronous request: no task to track")
				}
				t.Fatalf("point %s not reached", c.point)
			}
			e.restart()
			if e.srv.SDNLocked() {
				t.Fatal("lock still held after recovery")
			}
			if e.srv.SDNHasPending() {
				t.Fatal("pending changes after recovery")
			}
			e.converge()
			e.clean()
			if n := len(e.srv.SDNVNets()); n != 2 {
				t.Fatalf("vnets %v", e.srv.SDNVNets())
			}
		})
	}
}

func hasSuffix(s, suf string) bool { return len(s) >= len(suf) && s[len(s)-len(suf):] == suf }

func countEvents(t *testing.T, db *sqlite.DB, code string) int {
	t.Helper()
	n := 0
	_ = db.View(context.Background(), func(tx *sqlite.Tx) error {
		evs, _, err := tx.EventsAfter(0, 1000)
		for _, ev := range evs {
			if ev.Code == code {
				n++
			}
		}
		return err
	})
	return n
}

// tenantVNet commits adding (or deleting) a tenant VNet the way the Tenant
// controller does.
func (e *env) tenantVNet(name string, del bool) error {
	ch := sdntx.Change{Owner: reconcile.Owner{Kind: "Tenant", Name: name}, VNets: []string{name}}
	if del {
		ch.Absent, ch.Writes = []string{name}, []sdntx.Write{{Method: http.MethodDelete, Path: "vnets/" + name}}
	} else {
		ch.Present, ch.Writes = []string{name}, []sdntx.Write{{Method: http.MethodPost, Path: "vnets",
			Params: pve.Params{"vnet": name, "zone": "claudam", "alias": "claudam:tenant=" + name[2:]}}}
	}
	return e.m.Commit(context.Background(), ch)
}

// 04 §4.2 step 5 (R7, 07 §2.12): a tenant VNet sorted before an applied
// one gets that one's stanza head as diff context; context is not a change.
// Adding it and deleting it again both go through.
func TestCommitNextToAnotherTenant(t *testing.T) {
	e := newEnv(t)
	e.converge()
	if err := e.tenantVNet("tnigamNE", false); err != nil {
		t.Fatal(err)
	}
	var diffs []string
	e.srv.InterfacesDiffHook = func(d string) string { diffs = append(diffs, d); return d }
	if err := e.tenantVNet("tnC8Jn8F", false); err != nil {
		t.Fatal(err)
	}
	if len(diffs) != 1 || !strings.Contains(diffs[0], "\n auto tnigamNE\n") || !strings.Contains(diffs[0], "\n+auto tnC8Jn8F\n") {
		t.Fatalf("the diff does not show the R7 case: %q", diffs)
	}
	if err := e.tenantVNet("tnC8Jn8F", true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(diffs[1], "\n-auto tnC8Jn8F\n") || !strings.Contains(diffs[1], "\n auto tnigamNE\n") {
		t.Fatalf("delete diff %q", diffs[1])
	}
	if !slices.Contains(e.srv.Bridges(), "tnigamNE") || slices.Contains(e.srv.Bridges(), "tnC8Jn8F") {
		t.Fatalf("bridges %v", e.srv.Bridges())
	}
	e.clean()
}

// 07 §2.20: after the libpve-network-perl 1.6.16 upgrade the SDN file
// on the host still has the SNAT hooks as 1.6.15 wrote them ('<cidr>'),
// and every dry-run renders them unquoted. Deleting a tenant VNet goes
// through, and the apply leaves the file in the new style; a real change
// to the hook is still refused.
func TestCommitAfterSNATRequote(t *testing.T) {
	e := newEnv(t)
	e.converge()
	// gwout with its SNAT subnet and a tenant VNet, applied before the
	// upgrade; the file on the host is the 1.6.15 rendering.
	if subs, err := e.pc.Subnets(context.Background(), "gwout"); err != nil || len(subs) != 0 {
		t.Fatalf("subnets %v %v", subs, err)
	}
	if err := e.m.Commit(context.Background(), sdntx.Change{Owner: reconcile.Owner{Kind: "HostConfig", Name: node}, VNets: []string{"gwout"},
		Writes: []sdntx.Write{{Method: http.MethodPost, Path: "vnets/gwout/subnets",
			Params: pve.Params{"subnet": "10.255.0.0/24", "type": "subnet", "gateway": "10.255.0.1", "snat": 1}}},
		Present: []string{"gwout"}}); err != nil {
		t.Fatal(err)
	}
	if err := e.tenantVNet("tnKdcj93", false); err != nil {
		t.Fatal(err)
	}
	e.srv.SNATSource = "203.0.113.121"
	e.srv.SetSNATHooks(fakepve.SNATHooksQuoted)
	e.srv.WriteSDNFile()
	if f := strings.Join(e.srv.SDNFile(), "\n"); !strings.Contains(f, "-s '10.255.0.0/24' -o vmbr0") {
		t.Fatalf("file %s", f)
	}
	e.srv.SetSNATHooks(fakepve.SNATHooksPlain)
	var diffs []string
	e.srv.InterfacesDiffHook = func(d string) string { diffs = append(diffs, d); return d }
	if err := e.tenantVNet("tnKdcj93", true); err != nil {
		t.Fatal(err)
	}
	if len(diffs) != 1 || !strings.Contains(diffs[0], "\n-\tpost-up iptables -t nat -A POSTROUTING -s '10.255.0.0/24' -o vmbr0") ||
		!strings.Contains(diffs[0], "\n+\tpost-up iptables -t nat -A POSTROUTING -s 10.255.0.0/24 -o vmbr0") {
		t.Fatalf("the diff does not show the requote: %q", diffs)
	}
	f := strings.Join(e.srv.SDNFile(), "\n")
	if strings.Contains(f, "'") || !strings.Contains(f, "-s 10.255.0.0/24 -o vmbr0") || strings.Contains(f, "tnKdcj93") {
		t.Fatalf("file after the apply %s", f)
	}
	e.clean()
	// The same pair with a different uplink is a change.
	e.srv.InterfacesDiffHook = func(d string) string {
		return d + "@@ -40 +40 @@\n-\tpost-up iptables -t nat -A POSTROUTING -s '10.9.0.0/24' -o vmbr0 -j SNAT\n" +
			"+\tpost-up iptables -t nat -A POSTROUTING -s 10.9.0.0/24 -o vmbr1 -j SNAT\n"
	}
	if err := e.tenantVNet("tnaB3x", false); reconcile.ReasonOf(err) != sdntx.ReasonApplyFailed {
		t.Fatalf("got %v", err)
	}
	if slices.Contains(e.srv.SDNVNets(), "tnaB3x") {
		t.Fatal("applied despite the refusal")
	}
	e.clean()
}

// PVE's dry-run renders a subnet's lines (gateway address, SNAT and
// conntrack-zone hooks) from the applied subnets only, so a new SNAT
// subnet's vmbr0 line is not in the diff and step 5 cannot see it; it is
// in the file after the apply (07 §2.20, 04 §4.2 step 5; R3).
func TestDryRunOmitsPendingSubnet(t *testing.T) {
	e := newEnv(t)
	e.converge()
	e.srv.SNATSource = "203.0.113.121"
	e.srv.SetSNATHooks(fakepve.SNATHooksPlain)
	var diffs []string
	e.srv.InterfacesDiffHook = func(d string) string { diffs = append(diffs, d); return d }
	if err := e.m.Commit(context.Background(), sdntx.Change{Owner: reconcile.Owner{Kind: "HostConfig", Name: node}, VNets: []string{"gwout"},
		Writes: []sdntx.Write{{Method: http.MethodPost, Path: "vnets/gwout/subnets",
			Params: pve.Params{"subnet": "10.255.0.0/24", "type": "subnet", "gateway": "10.255.0.1", "snat": 1}}},
		Present: []string{"gwout"}}); err != nil {
		t.Fatalf("refused: %v (diffs %q)", err, diffs)
	}
	for _, d := range diffs {
		if strings.Contains(d, "vmbr0") || strings.Contains(d, "address 10.255.0.1") {
			t.Fatalf("the dry-run shows the pending subnet's lines: %q", d)
		}
	}
	f := strings.Join(e.srv.SDNFile(), "\n")
	if !strings.Contains(f, "\taddress 10.255.0.1/24") || !strings.Contains(f, "-s 10.255.0.0/24 -o vmbr0 -j SNAT") {
		t.Fatalf("file after the apply %s", f)
	}
	e.clean()
}

// A line the diff adds or removes that names another VNet or the uplink
// still stops the transaction before the apply; so does a diff that does
// not parse.
func TestDiffChangingOthersRefused(t *testing.T) {
	for name, extra := range map[string]string{
		"foreign VNet": "@@ -40 +40 @@\n-auto oth1\n+auto oth1\n",
		"uplink":       "@@ -40,0 +41 @@\n+\tpost-up iptables -t nat -A POSTROUTING -o vmbr0 -j MASQUERADE\n",
		"no parse":     "@@ -40 +40 @@\n?\n",
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			e.converge()
			e.srv.InterfacesDiffHook = func(d string) string { return d + extra }
			err := e.tenantVNet("tnaB3x", false)
			if reconcile.ReasonOf(err) != sdntx.ReasonApplyFailed {
				t.Fatalf("got %v", err)
			}
			if slices.Contains(e.srv.SDNVNets(), "tnaB3x") {
				t.Fatal("applied despite the refusal")
			}
			e.clean()
		})
	}
}

// A deleted VNet whose bridge still has a port stays in the kernel while
// PVE's network listing (the configuration) no longer has it (07 §2.31).
// Step 9 reads the kernel: Blocked BridgeNotRemoved with the ports, a
// Lingering VNet is not checked. Sweep leaves a bridge with ports alone
// without an apply, does nothing for a bridge that is gone or whose VNet
// is still configured, applies once when nothing is on it, and reports a
// bridge a reload did not remove as a transient failure (04 §4.2).
func TestBridgeLeftInKernel(t *testing.T) {
	e := newEnv(t)
	e.converge()
	ctx := context.Background()
	owner := reconcile.Owner{Kind: "Tenant", Name: "x"}
	for _, v := range []string{"tnaB3x", "tnc4D5"} {
		if err := e.m.Commit(ctx, sdntx.Change{Owner: owner, VNets: []string{v}, Present: []string{v},
			Writes: []sdntx.Write{{Method: http.MethodPost, Path: "vnets", Params: pve.Params{"vnet": v, "zone": "claudam"}}}}); err != nil {
			t.Fatal(err)
		}
	}
	start := len(e.srv.Writes())
	applies := func() int {
		n := 0
		for _, w := range e.srv.Writes()[start:] {
			if w == "PUT /cluster/sdn" {
				n++
			}
		}
		return n
	}
	inKernel := func(b string) bool { return slices.Contains(e.srv.Bridges(), b) }

	e.srv.AddPort("tnaB3x", "veth100i0")
	err := e.m.Commit(ctx, sdntx.Change{Owner: owner, VNets: []string{"tnaB3x"}, Absent: []string{"tnaB3x"},
		Writes: []sdntx.Write{{Method: http.MethodDelete, Path: "vnets/tnaB3x"}}})
	var re *reconcile.Error
	if reconcile.ClassOf(err) != reconcile.ClassBlocked || reconcile.ReasonOf(err) != sdntx.ReasonBridgeNotRemoved ||
		!errors.As(err, &re) || !slices.Equal(re.Details["ports"].([]string), []string{"veth100i0"}) {
		t.Fatalf("got %v", err)
	}
	br, err := e.pc.Bridges(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, listed := br["tnaB3x"]; listed || !inKernel("tnaB3x") {
		t.Fatalf("listed %v, kernel %v", listed, e.srv.Bridges())
	}
	if n := applies(); n != 1 {
		t.Fatalf("%d applies", n)
	}
	// With the port still on it the sweep does not apply.
	if err := e.m.Sweep(ctx, owner, []string{"tnaB3x"}); reconcile.ReasonOf(err) != sdntx.ReasonBridgeNotRemoved || reconcile.ClassOf(err) != reconcile.ClassBlocked {
		t.Fatalf("sweep: %v", err)
	}
	// Not leftovers: a configured VNet's bridge, a bridge that is gone.
	if err := e.m.Sweep(ctx, owner, []string{"tnc4D5", "nosuch"}); err != nil {
		t.Fatal(err)
	}
	if n := applies(); n != 1 {
		t.Fatalf("%d applies after sweeps with nothing to do", n)
	}
	// Lingering: deleted with a NIC on it, not checked.
	e.srv.AddPort("tnc4D5", "tap200i0")
	if err := e.m.Commit(ctx, sdntx.Change{Owner: owner, VNets: []string{"tnc4D5"}, Lingering: []string{"tnc4D5"},
		Writes: []sdntx.Write{{Method: http.MethodDelete, Path: "vnets/tnc4D5"}}}); err != nil {
		t.Fatal(err)
	}
	if !inKernel("tnc4D5") {
		t.Fatal("tnc4D5 removed with a port on it")
	}
	// Ports gone: one apply removes both.
	e.srv.RemovePort("tnaB3x", "veth100i0")
	e.srv.RemovePort("tnc4D5", "tap200i0")
	if err := e.m.Sweep(ctx, owner, []string{"tnaB3x", "tnc4D5"}); err != nil {
		t.Fatal(err)
	}
	if n := applies(); n != 3 || inKernel("tnaB3x") || inKernel("tnc4D5") {
		t.Fatalf("%d applies, kernel %v", n, e.srv.Bridges())
	}
	// tnaB3x was kept by two reloads, tnc4D5 by one.
	if w := e.srv.IfupWarnings(); len(w) != 3 {
		t.Fatalf("ifupdown2 warnings %q", w)
	}
	// A bridge no reload removes (configured outside SDN): transient.
	e.srv.AddBridge("vmbr9")
	if err := e.m.Sweep(ctx, owner, []string{"vmbr9"}); reconcile.ReasonOf(err) != sdntx.ReasonBridgeNotRemoved || reconcile.ClassOf(err) != reconcile.ClassTransient {
		t.Fatalf("sweep: %v", err)
	}
	if n := applies(); n != 4 {
		t.Fatalf("%d applies", n)
	}
	e.clean()
}
