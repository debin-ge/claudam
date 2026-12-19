package hostconfig_test

import (
	"claudam/test/reasons"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"claudam/internal/agent"
	"claudam/internal/agent/config"
	"claudam/internal/agent/controllers/hostconfig"
	"claudam/internal/agent/executors/host"
	"claudam/internal/agent/executors/pve"
	"claudam/internal/agent/fwtx"
	"claudam/internal/agent/sdntx"
	"claudam/internal/faults"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/internal/resources/fixture"
	"claudam/internal/store/sqlite"
	"claudam/test/fakehost"
	"claudam/test/fakepve"

	"github.com/oklog/ulid/v2"
)

const node = fixture.Node

// The fixture's data disk as the host shows it.
var dataDisk = fakepve.Disk{DevPath: "/dev/sdb", ByID: "scsi-3600605b00000000000000000000000", Size: 479559942144, Model: "PERC H730P"}

type env struct {
	t     *testing.T
	srv   *fakepve.Server
	pc    *pve.Client
	h     *fakehost.Host
	probe string
	a     *agent.Agent
	c     *hostconfig.Controller
	spec  resources.HostConfigSpec
	gen   int64
}

func newEnv(t *testing.T) *env {
	t.Helper()
	srv := fakepve.New(node, "claudam-agent@pve!agent=s3cret")
	srv.TaskDuration = 5 * time.Millisecond
	url, fp := srv.Start()
	t.Cleanup(srv.Close)
	pc := pve.New(pve.Config{Endpoint: url, Node: node, TokenID: "claudam-agent@pve!agent", TokenSecret: "s3cret",
		CertFingerprint: fp, RequestTimeout: 5 * time.Second, Poll: 5 * time.Millisecond})
	h := fakehost.New(t, srv)
	h.AddDisk(dataDisk)
	_ = os.WriteFile(h.Abs("/etc/pve/firewall/cluster.fw"), []byte("[OPTIONS]\n\nenable: 0\n"), 0o640)
	_ = os.MkdirAll(h.Abs("/proc/sys/kernel/random"), 0o755)
	_ = os.WriteFile(h.Abs("/proc/sys/kernel/random/boot_id"), []byte("boot-1\n"), 0o644)
	if err := config.WriteController(config.Paths{Root: h.Root}.ControllerJSON(), config.Controller{ControllerID: "ctl-test", Epoch: 1, Pins: []string{"sha256:" + strings.Repeat("ab", 32)}}); err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, srv: srv, pc: pc, h: h, probe: h.StartSSHD(t), spec: fixture.HostConfigSpec()}
	e.start()
	t.Cleanup(func() { _ = e.a.Close() })
	return e
}

// start builds the agent as a process start would and runs recovery.
func (e *env) start() {
	e.t.Helper()
	ctx := context.Background()
	y := &config.AgentYAML{Schema: 1, Node: node, HostNumber: 1, PublicAddress: e.spec.Identity.PublicAddress, WANBridge: "vmbr0", CanaryPort: 9444}
	paths := config.Paths{Root: e.h.Root}
	a, err := agent.New(ctx, agent.Options{Paths: paths, Identity: y, PVE: e.pc, Host: &host.Host{Paths: paths, Run: e.h}, TaskPoll: 5 * time.Millisecond})
	if err != nil {
		e.t.Fatal(err)
	}
	e.a = a
	e.c = hostconfig.Setup(a, hostconfig.Options{Run: e.h, SSHProbeAddr: e.probe, CanaryAddr: "127.0.0.1:0", UplinkEvery: time.Hour,
		FW: func(m *fwtx.Manager) {
			m.Poll, m.EffectWait, m.WriteBudget = 5*time.Millisecond, time.Second, 2*time.Second
		},
		SDN: func(m *sdntx.Manager) { m.Poll = 5 * time.Millisecond }})
	if err := a.Recover(ctx); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) restart() {
	e.t.Helper()
	_ = e.a.Close()
	e.start()
}

func (e *env) put() {
	e.t.Helper()
	e.gen++
	env := fixture.Envelope(resources.KindHostConfig, node, e.gen, e.spec)
	if _, err := e.a.PutResource(context.Background(), resources.KindHostConfig, node, resources.Digest(env.Spec), fixture.EnvelopeBytes(env)); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) reconcile() (reconcile.Result, error) {
	return e.c.Reconcile(context.Background(), node)
}

// converge reconciles until nothing more happens (or n passes).
func (e *env) converge(n int) {
	e.t.Helper()
	for i := 0; i < n; i++ {
		r, err := e.reconcile()
		if err != nil {
			e.t.Fatalf("pass %d: %v", i, err)
		}
		if !r.Requeue {
			e.srv.WaitIdle(2 * time.Second)
			if r.RequeueAfter >= resources.ResyncHostConfig || r.RequeueAfter == 30*time.Second {
				return
			}
		}
	}
}

func (e *env) status() resources.HostConfigStatus {
	e.t.Helper()
	st, err := e.a.DB.GetStatus(context.Background(), resources.KindHostConfig, node)
	if err != nil {
		e.t.Fatal(err)
	}
	var s resources.HostConfigStatus
	if err := json.Unmarshal(st.Body, &s); err != nil {
		e.t.Fatal(err)
	}
	return s
}

func (e *env) cond(typ string) resources.Condition {
	e.t.Helper()
	for _, c := range e.status().Conditions {
		if c.Type == typ {
			return c
		}
	}
	e.t.Fatalf("no condition %s", typ)
	return resources.Condition{}
}

func (e *env) wantCond(typ, status, reason string) {
	e.t.Helper()
	c := e.cond(typ)
	if c.Status != status || (reason != "" && c.Reason != reason) {
		e.t.Fatalf("%s = %s/%s (%s), want %s/%s", typ, c.Status, c.Reason, c.Message, status, reason)
	}
}

var stepConds = []string{resources.CondSSHHardened, resources.CondKernelConfigured, resources.CondServicesConfigured,
	resources.CondLocalStorageReady, resources.CondDataDiskReady, resources.CondSDNReady, resources.CondPoolsReady,
	resources.CondObjectsMigrated}

func (e *env) events(code string) int {
	e.t.Helper()
	n := 0
	_ = e.a.DB.View(context.Background(), func(tx *sqlite.Tx) error {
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

// submit sends an action and runs it to completion.
func (e *env) submit(kind string, pre any) resources.ActionRecord {
	e.t.Helper()
	id := ulid.Make().String()
	b, _ := json.Marshal(map[string]any{"id": id, "kind": kind, "target": map[string]any{"kind": resources.KindHostConfig, "name": node},
		"ttlSeconds": 300, "preconditions": pre, "params": map[string]any{}})
	ctx := context.Background()
	if _, _, err := e.a.Actions.Submit(ctx, b); err != nil {
		e.t.Fatal(err)
	}
	e.a.Actions.RunPending(ctx)
	rec, err := e.a.Actions.Get(ctx, id)
	if err != nil {
		e.t.Fatal(err)
	}
	return rec
}

// ---------- tests ----------

// Every section converges from an enrollment-state host; the firewall
// stays untouched until FirewallApply/FirewallConfirm.
func TestConvergeAndFirewallActions(t *testing.T) {
	e := newEnv(t)
	e.put()
	e.converge(20)
	for _, c := range stepConds {
		e.wantCond(c, resources.CondTrue, resources.ReasonDone)
	}
	e.wantCond(resources.CondFirewallConfirmed, resources.CondFalse, "NotApplied")
	if !strings.Contains(strings.Join(e.srv.PoolIDs(), ","), "claudam-work") {
		t.Fatalf("pools %v", e.srv.PoolIDs())
	}
	if e.srv.StorageContent("data2") != "images" {
		t.Fatalf("data2 content %q", e.srv.StorageContent("data2"))
	}
	// Facts list the declared data disk (03 §2.1; R3 found it missing).
	facts, err := e.a.CollectFacts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, st := range facts["storage"].([]map[string]any) {
		names = append(names, st["name"].(string))
	}
	if !slices.Contains(names, "data2") {
		t.Fatalf("facts storage %v", names)
	}
	if got := strings.Join(e.srv.Bridges(), ","); !strings.Contains(got, "gwout") || !strings.Contains(got, "plat") {
		t.Fatalf("bridges %s", got)
	}
	if e.h.SSHDRunning("passwordauthentication") != "no" || e.h.UnitActive("rpcbind.service") {
		t.Fatal("host settings not in effect")
	}
	if e.h.PasswordsSeen() != 0 {
		t.Fatal("a password was sent")
	}
	if s := e.status(); s.ObservedGeneration != e.gen || s.Phase == "" {
		t.Fatalf("status %+v", s)
	}

	// Stale rules digest: rejected, nothing written.
	rec := e.submit(resources.ActionFirewallApply, map[string]any{"generation": e.gen, "rulesDigest": "sha256:00"})
	if rec.Status.State != resources.ActionRejected {
		t.Fatalf("stale apply: %+v", rec.Status)
	}
	rec = e.submit(resources.ActionFirewallApply, map[string]any{"generation": e.gen, "rulesDigest": resources.FirewallDigest(&e.spec)})
	if rec.Status.State != resources.ActionSucceeded {
		t.Fatalf("apply: %+v", rec.Status)
	}
	e.converge(3)
	e.wantCond(resources.CondFirewallConfirmed, resources.CondFalse, "TransactionPending")
	row, err := e.c.FW.State(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// A second apply while one is open is rejected.
	if rec := e.submit(resources.ActionFirewallApply, map[string]any{"generation": e.gen, "rulesDigest": resources.FirewallDigest(&e.spec)}); rec.Status.State != resources.ActionRejected {
		t.Fatalf("second apply: %+v", rec.Status)
	}
	rec = e.submit(resources.ActionFirewallConfirm, map[string]any{"transactionId": row.TxID, "nonce": row.TxNonce})
	if rec.Status.State != resources.ActionSucceeded {
		t.Fatalf("confirm: %+v", rec.Status)
	}
	e.converge(3)
	e.wantCond(resources.CondFirewallConfirmed, resources.CondTrue, resources.ReasonDone)
	e.wantCond(resources.CondFirewallEnforced, resources.CondTrue, "")
	e.wantCond(resources.CondHostSettingsInSync, resources.CondTrue, "")
	if s := e.status(); s.Phase != resources.HostReady {
		t.Fatalf("phase %s", s.Phase)
	}
}

// 08 rule 3.5: a host set up before the rename keeps its cc objects. The
// control plane in front of an old agent sends cc/v1; the agent takes it
// and writes the zone cczone, the VNet ccplat, the cc-* pools and the
// cc: comments of the host firewall, and nothing named claudam.
func TestLegacyHostKeepsOldNames(t *testing.T) {
	e := newEnv(t)
	e.spec = fixture.LegacyHostConfigSpec()
	e.gen++
	env := fixture.Envelope(resources.KindHostConfig, node, e.gen, e.spec)
	env.APIVersion = resources.LegacyAPIVersion
	if _, err := e.a.PutResource(context.Background(), resources.KindHostConfig, node, resources.Digest(env.Spec), fixture.EnvelopeBytes(env)); err != nil {
		t.Fatal(err)
	}
	e.converge(20)
	for _, c := range stepConds {
		e.wantCond(c, resources.CondTrue, resources.ReasonDone)
	}
	if got := e.srv.PoolIDs(); !slices.Equal(got, []string{"cc-gw", "cc-tpl", "cc-work"}) {
		t.Fatalf("pools %v", got)
	}
	if got := e.srv.Bridges(); !slices.Contains(got, "ccplat") || slices.Contains(got, "plat") {
		t.Fatalf("bridges %v", got)
	}
	zones, err := e.a.PVE.SDNObjects(context.Background(), "zones", false)
	if err != nil || len(zones) != 1 || zones[0]["zone"] != "cczone" {
		t.Fatalf("zones %v %v", zones, err)
	}
	rec := e.submit(resources.ActionFirewallApply, map[string]any{"generation": e.gen, "rulesDigest": resources.FirewallDigest(&e.spec)})
	if rec.Status.State != resources.ActionSucceeded {
		t.Fatalf("apply: %+v", rec.Status)
	}
	e.converge(3)
	_, rules, _ := e.srv.FirewallScope("node")
	if len(rules) == 0 {
		t.Fatal("no host rules")
	}
	for _, r := range rules {
		if !strings.HasPrefix(r["comment"], "cc:") {
			t.Fatalf("rule comment %q", r["comment"])
		}
	}
	for _, w := range e.srv.Writes() {
		if strings.Contains(w, "claudam") {
			t.Fatalf("write on a cc host names claudam: %s", w)
		}
	}
}

// An interfaces.new on the host blocks only SDN; the other sections still
// converge, and SDN continues once the file is gone.
func TestPendingNetworkChangesBlocksOnlySDN(t *testing.T) {
	e := newEnv(t)
	e.srv.SetInterfacesNew(true)
	e.put()
	e.converge(20)
	e.wantCond(resources.CondSDNReady, resources.CondFalse, sdntx.ReasonPendingNetworkChanges)
	for _, c := range stepConds {
		if c != resources.CondSDNReady {
			e.wantCond(c, resources.CondTrue, resources.ReasonDone)
		}
	}
	if len(e.srv.Bridges()) != 1 {
		t.Fatalf("bridges %v", e.srv.Bridges())
	}
	e.srv.SetInterfacesNew(false)
	e.converge(20)
	e.wantCond(resources.CondSDNReady, resources.CondTrue, resources.ReasonDone)
}

// R3 (07 §2.7): SDN applied without error but the bridge never shows its
// gateway address. The step re-applies a bounded number of times, then
// backs off instead of reloading the network every few seconds; once the
// address is there the step is done without another reload.
func TestSDNAppliedButGatewayMissing(t *testing.T) {
	e := newEnv(t)
	orig := e.h.Handler("ip")
	e.h.Handle("ip", func(h *fakehost.Host, in []byte, args []string) ([]byte, error) {
		a := strings.Join(args, " ")
		if dev, ok := strings.CutPrefix(a, "-j addr show dev "); ok && dev != "vmbr0" {
			return []byte(`[{"ifname":"` + dev + `","addr_info":[]}]`), nil
		}
		return orig(h, in, args)
	})
	e.put()
	for i := 0; i < 10; i++ {
		if _, err := e.reconcile(); err != nil {
			t.Fatal(err)
		}
		e.srv.WaitIdle(2 * time.Second)
	}
	if n := e.srv.TaskCount("reloadnetworkall"); n == 0 || n > 4 {
		t.Fatalf("%d network reloads in 10 passes", n)
	}
	if c := e.cond(resources.CondSDNReady); c.Status == resources.CondTrue {
		t.Fatalf("SDNReady %+v without the gateway address", c)
	}
	reloads := e.srv.TaskCount("reloadnetworkall")
	e.h.Handle("ip", orig)
	e.converge(5)
	e.wantCond(resources.CondSDNReady, resources.CondTrue, resources.ReasonDone)
	if n := e.srv.TaskCount("reloadnetworkall"); n != reloads {
		t.Fatalf("reloaded again (%d -> %d) although only the observation was missing", reloads, n)
	}
}

// R3 (07 §2.7): PVE's cpuinfo.cpus stays at the count its processes started
// with after SMT is turned off; the capacity view counts the CPUs the
// kernel has online instead.
func TestCapacityCountsOnlineThreads(t *testing.T) {
	e := newEnv(t)
	if err := os.WriteFile(e.h.Abs("/sys/devices/system/cpu/online"), []byte("0-15\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.put()
	e.converge(20)
	var rep resources.CapacityReport
	if err := json.Unmarshal(e.status().Capacity, &rep); err != nil {
		t.Fatal(err)
	}
	// fakepve still reports 32 threads; 16 online × 150 %.
	if rep.CPU.LimitCores != 24 {
		t.Fatalf("CPU limit %d, want 24 (16 online threads)", rep.CPU.LimitCores)
	}
	facts, err := e.a.CollectFacts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if cpu := facts["cpu"].(map[string]any); cpu["threads"] != 16 {
		t.Fatalf("facts cpu %v", cpu)
	}
}

// 04 §12.1: a declaration that allows password login leaves sshd alone
// (PasswordAuthAllowed) while every other section converges; switching it
// to false hardens SSH as usual.
func TestPasswordLoginAllowed(t *testing.T) {
	e := newEnv(t)
	e.spec.SSH.PasswordAuthentication = true
	e.put()
	e.converge(20)
	e.wantCond(resources.CondSSHHardened, resources.CondFalse, "PasswordAuthAllowed")
	for _, c := range stepConds {
		if c != resources.CondSSHHardened {
			e.wantCond(c, resources.CondTrue, resources.ReasonDone)
		}
	}
	if _, err := os.Stat(e.h.Abs(host.SSHDropIn)); !os.IsNotExist(err) {
		t.Fatalf("hardening drop-in written: %v", err)
	}
	if e.h.SSHDRunning("passwordauthentication") != "yes" {
		t.Fatal("sshd changed")
	}
	if c := e.cond(resources.CondHostSettingsInSync); c.Reason == "PasswordAuthEnabled" {
		t.Fatalf("password login watched as drift: %+v", c)
	}
	if s := e.status(); s.Phase == resources.HostReady {
		t.Fatal("host Ready while password login is allowed")
	}

	e.spec.SSH.PasswordAuthentication = false
	e.put()
	e.converge(20)
	e.wantCond(resources.CondSSHHardened, resources.CondTrue, resources.ReasonDone)
	if e.h.SSHDRunning("passwordauthentication") != "no" {
		t.Fatal("password login still on after the switch")
	}
}

// A data disk carrying a signature is never formatted.
func TestDataDiskNotBlank(t *testing.T) {
	e := newEnv(t)
	d := dataDisk
	d.DevPath, d.ByID, d.Signature = "/dev/sdc", "scsi-dirty", "dos"
	e.h.AddDisk(d)
	e.spec.Storage.DataDisks[0].DeviceByID = "scsi-dirty"
	e.put()
	e.converge(20)
	e.wantCond(resources.CondDataDiskReady, resources.CondFalse, "DiskNotBlank")
	if e.srv.StorageContent("data2") != "" {
		t.Fatal("dirty disk formatted")
	}
	for _, c := range e.h.Calls() {
		if strings.Contains(c, "mkfs") {
			t.Fatal(c)
		}
	}
}

// The system disk is rejected at declaration time (invariant 7).
func TestSystemDiskRejected(t *testing.T) {
	e := newEnv(t)
	e.spec.Storage.DataDisks[0].DeviceByID = "scsi-36d0946606d7a8c002f2f4ddc1a2b3c4d"
	e.gen++
	env := fixture.Envelope(resources.KindHostConfig, node, e.gen, e.spec)
	_, err := e.a.PutResource(context.Background(), resources.KindHostConfig, node, resources.Digest(env.Spec), fixture.EnvelopeBytes(env))
	if re, ok := resources.AsError(err); !ok || re.Code != resources.CodeInvariantViolation {
		t.Fatalf("got %v", err)
	}
	// Recorded as a rejection and as a violation (02 §8).
	if r, v := e.events(resources.EvResourceRejected), e.events(resources.EvInvariantViolation); r != 1 || v != 1 {
		t.Fatalf("%d RESOURCE_REJECTED, %d INVARIANT_VIOLATION", r, v)
	}
}

// Killed around the format call: the intent is resolved on restart and the
// disk is formatted exactly once.
func TestDataDiskCrash(t *testing.T) {
	for _, pt := range []string{"host.storage.datadisk:pre", "host.storage.datadisk:sent", "host.storage.datadisk:tracked", "host.storage.datadisk:done"} {
		t.Run(pt, func(t *testing.T) {
			e := newEnv(t)
			e.put()
			restore := faults.Set(faults.CrashAt(pt, 1))
			func() {
				defer func() {
					if r := recover(); r != nil {
						if _, ok := r.(faults.Crash); !ok {
							panic(r)
						}
					}
				}()
				e.converge(20)
			}()
			restore()
			e.restart()
			e.converge(20)
			e.wantCond(resources.CondDataDiskReady, resources.CondTrue, resources.ReasonDone)
			n := 0
			for _, w := range e.srv.Writes() {
				if strings.Contains(w, "disks/directory") {
					n++
				}
			}
			if n != 1 {
				t.Fatalf("%d format calls", n)
			}
		})
	}
}

// Drift in a converged section is corrected and reported; repeated drift
// stops correction (Flapping) until it stays quiet.
func TestDriftCorrectionAndFlapping(t *testing.T) {
	e := newEnv(t)
	e.put()
	e.converge(20)
	e.wantCond(resources.CondHostSettingsInSync, resources.CondTrue, "")
	for i := 0; i < resources.FlapLimitDefault; i++ {
		e.h.EnableUnit("rpcbind.service")
		e.converge(3)
		if e.h.UnitActive("rpcbind.service") {
			t.Fatalf("round %d: not corrected", i)
		}
		e.wantCond(resources.CondHostSettingsInSync, resources.CondTrue, "")
	}
	if n := e.events(resources.EvHostDriftCorrected); n != resources.FlapLimitDefault {
		t.Fatalf("%d corrections reported", n)
	}
	e.h.EnableUnit("rpcbind.service")
	e.converge(3)
	if !e.h.UnitActive("rpcbind.service") {
		t.Fatal("corrected while flapping")
	}
	e.wantCond(resources.CondHostSettingsInSync, resources.CondFalse, resources.ReasonFlapping)
	if e.events(resources.EvDriftFlapping) != 1 {
		t.Fatal("no flapping event")
	}
}

// A changed uplink halts every mutation (no corrections either) until the
// uplink is right again.
func TestUplinkChangedHalts(t *testing.T) {
	e := newEnv(t)
	e.put()
	e.converge(20)
	orig := e.h.Handler("ip")
	e.h.Handle("ip", func(_ *fakehost.Host, _ []byte, args []string) ([]byte, error) {
		if strings.Contains(strings.Join(args, " "), "route") {
			return []byte(`[{"dst":"default","gateway":"10.99.0.1","dev":"eno1"}]`), nil
		}
		return []byte(`[{"ifname":"vmbr0","addr_info":[{"family":"inet","local":"10.99.0.2","prefixlen":24}]}]`), nil
	})
	if err := e.c.SDN.CheckUplink(context.Background()); err == nil {
		t.Fatal("uplink change not detected")
	}
	if reconcile.ReasonOf(e.a.Engine.Halted()) != sdntx.ReasonUplinkChanged {
		t.Fatalf("not halted: %v", e.a.Engine.Halted())
	}
	e.h.EnableUnit("rpcbind.service")
	e.converge(3)
	if !e.h.UnitActive("rpcbind.service") {
		t.Fatal("corrected while halted")
	}
	if e.events(resources.EvHostUplinkChanged) != 1 {
		t.Fatal("uplink event")
	}
	e.h.Handle("ip", orig)
	if err := e.c.SDN.CheckUplink(context.Background()); err != nil {
		t.Fatal(err)
	}
	e.converge(3)
	if e.h.UnitActive("rpcbind.service") {
		t.Fatal("not corrected after the halt lifted")
	}
}

// R4 (07 §2.9): nobody confirms, the timer rolls back. The next reconcile
// pass of the running agent reports it, without an agent restart or the
// control plane.
func TestTimerRevertSeenWithoutRestart(t *testing.T) {
	e := newEnv(t)
	e.put()
	e.converge(20)
	rec := e.submit(resources.ActionFirewallApply, map[string]any{"generation": e.gen, "rulesDigest": resources.FirewallDigest(&e.spec)})
	if rec.Status.State != resources.ActionSucceeded {
		t.Fatalf("apply: %+v", rec.Status)
	}
	row, err := e.c.FW.State(context.Background())
	if err != nil || row.State != resources.FirewallPendingConfirm {
		t.Fatalf("after apply: %+v %v", row, err)
	}
	if _, err := e.h.Fire("claudam-fw-rollback-" + row.TxID + ".timer"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.reconcile(); err != nil {
		t.Fatal(err)
	}
	row, _ = e.c.FW.State(context.Background())
	if row.State != resources.FirewallDisabled || row.TxID != "" || row.LastTxResult != resources.TxReverted || row.LastTxReason != "timer" {
		t.Fatalf("after the timer: %+v", row)
	}
	if e.events(resources.EvHostFirewallReverted) != 1 {
		t.Fatal("no HOST_FIREWALL_REVERTED")
	}
	if s := e.status(); s.Firewall.State != resources.FirewallDisabled || s.Firewall.Transaction != nil {
		t.Fatalf("status firewall %+v", s.Firewall)
	}
}

// HOST_STEP_DONE once per section as it converges, none on later passes;
// HOST_STEP_FAILED once when a section uses up its retries (02 §8).
func TestHostStepEvents(t *testing.T) {
	e := newEnv(t)
	e.put()
	e.converge(20)
	if n := e.events(resources.EvHostStepDone); n != len(stepConds) {
		t.Fatalf("%d HOST_STEP_DONE for %d sections", n, len(stepConds))
	}
	e.converge(5)
	if n := e.events(resources.EvHostStepDone); n != len(stepConds) || e.events(resources.EvHostStepFailed) != 0 {
		t.Fatalf("later passes: %d done, %d failed", n, e.events(resources.EvHostStepFailed))
	}

	f := newEnv(t)
	f.c.Budget = 1
	f.h.FailNext("sshd", 1)
	f.put()
	f.converge(20)
	f.wantCond(resources.CondSSHHardened, resources.CondFalse, resources.ReasonRetryBudgetExhausted)
	f.converge(3)
	if n := f.events(resources.EvHostStepFailed); n != 1 {
		t.Fatalf("%d HOST_STEP_FAILED", n)
	}
	if n := f.events(resources.EvHostStepDone); n != len(stepConds)-1 {
		t.Fatalf("%d HOST_STEP_DONE with one section failed", n)
	}
}

// The pause switch turned on or off on the host itself (the file created
// or removed, as in an emergency repair) records HOST_PAUSED and
// HOST_RESUMED once each, like the Pause and Resume actions (02 §8; R8
// step 2 found only the actions did).
func TestPauseFileEvents(t *testing.T) {
	e := newEnv(t)
	e.put()
	e.converge(20)
	p := config.Paths{Root: e.h.Root}.Pause()
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	e.a.InvalidatePauseCache()
	e.converge(3)
	e.converge(3)
	if n := e.events(resources.EvHostPaused); n != 1 {
		t.Fatalf("%d HOST_PAUSED after the file appeared", n)
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	e.a.InvalidatePauseCache()
	e.converge(3)
	e.converge(3)
	if n := e.events(resources.EvHostResumed); n != 1 {
		t.Fatalf("%d HOST_RESUMED after the file was removed", n)
	}
	if n := e.events(resources.EvHostPaused); n != 1 {
		t.Fatalf("HOST_PAUSED repeated: %d", n)
	}
}

// A lost store starts without the HostConfig, which the control plane
// resends only after the agent is up. The live firewall is adopted as the
// baseline once the declaration arrives (04 §9.5), not left Disabled with
// every tenant waiting for the host.
func TestStoreLossAdoptsFirewallWhenDeclared(t *testing.T) {
	e := newEnv(t)
	e.put()
	e.converge(20)
	rec := e.submit(resources.ActionFirewallApply, map[string]any{"generation": e.gen, "rulesDigest": resources.FirewallDigest(&e.spec)})
	if rec.Status.State != resources.ActionSucceeded {
		t.Fatalf("apply: %+v", rec.Status)
	}
	e.converge(3)
	row, err := e.c.FW.State(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if rec := e.submit(resources.ActionFirewallConfirm, map[string]any{"transactionId": row.TxID, "nonce": row.TxNonce}); rec.Status.State != resources.ActionSucceeded {
		t.Fatalf("confirm: %+v", rec.Status)
	}
	e.converge(3)
	e.wantCond(resources.CondFirewallConfirmed, resources.CondTrue, resources.ReasonDone)
	baseline := resources.FirewallDigest(&e.spec)

	_ = e.a.Close()
	db := config.Paths{Root: e.h.Root}.DB()
	for _, f := range []string{db, db + "-wal", db + "-shm"} {
		if err := os.Remove(f); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	e.start()
	writes := len(e.srv.Writes())
	e.gen = 0
	e.put()
	e.converge(20)
	e.wantCond(resources.CondFirewallConfirmed, resources.CondTrue, resources.ReasonDone)
	if s := e.status(); s.Firewall.State != resources.FirewallConfirmed || s.Firewall.BaselineDigest != baseline || s.Phase != resources.HostReady {
		t.Fatalf("after the store was lost: phase %s, firewall %+v", s.Phase, s.Firewall)
	}
	for _, w := range e.srv.Writes()[writes:] {
		if strings.Contains(w, "firewall") {
			t.Fatalf("firewall written while adopting: %s", w)
		}
	}
	if r, err := e.c.FW.State(context.Background()); err != nil || r.TxID != "" || r.LastTxID != "" {
		t.Fatalf("a transaction ran while adopting: %+v, %v", r, err)
	}
}

// Killed around starting a stopped pve-firewall (01 §6.5): the next pass
// after the restart starts it or finds it running, and PVEHealthy is True.
func TestFirewallServiceStartCrash(t *testing.T) {
	for _, pt := range []string{"health.host.fwservice:pre", "health.host.fwservice:sent", "health.host.fwservice:done"} {
		t.Run(pt, func(t *testing.T) {
			e := newEnv(t)
			e.put()
			e.converge(20)
			e.wantCond(resources.CondPVEHealthy, resources.CondTrue, resources.ReasonHealthy)
			if _, err := e.h.Run(context.Background(), nil, "systemctl", "stop", "pve-firewall.service"); err != nil {
				t.Fatal(err)
			}
			restore := faults.Set(faults.CrashAt(pt, 1))
			crashed := false
			func() {
				defer func() {
					if r := recover(); r != nil {
						if _, ok := r.(faults.Crash); !ok {
							panic(r)
						}
						crashed = true
					}
				}()
				_, _ = e.reconcile()
			}()
			restore()
			if !crashed {
				t.Fatalf("point %s not reached", pt)
			}
			e.restart()
			e.converge(20)
			if !e.h.UnitActive("pve-firewall.service") {
				t.Fatal("pve-firewall not running after the restart")
			}
			e.wantCond(resources.CondPVEHealthy, resources.CondTrue, resources.ReasonHealthy)
		})
	}
}

// The local PVE API cannot be used (02 §7.1, §8): the last status is
// published again with PVEHealthy False and nothing else changed, one
// HOST_PVE_UNREACHABLE is recorded, and one HOST_PVE_RECOVERED when it is
// back; the global backoff is cleared at once.
func TestPVEDownReported(t *testing.T) {
	for _, tc := range []struct {
		reason string
		set    func(*fakepve.Server, bool)
	}{
		{"APIUnreachable", (*fakepve.Server).SetUnreachable},
		{"TokenInvalid", (*fakepve.Server).SetTokenRevoked},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			e := newEnv(t)
			e.put()
			e.converge(20)
			e.wantCond(resources.CondPVEHealthy, resources.CondTrue, resources.ReasonHealthy)
			before := e.status()

			tc.set(e.srv, true)
			for i := 0; i < 3; i++ {
				r, err := e.reconcile()
				if err != nil {
					t.Fatalf("pass %d while PVE is down: %v", i, err)
				}
				if r.RequeueAfter < 5*time.Second {
					t.Fatalf("pass %d: requeue after %s", i, r.RequeueAfter)
				}
			}
			e.wantCond(resources.CondPVEHealthy, resources.CondFalse, tc.reason)
			st := e.status()
			if st.ObservedGeneration != before.ObservedGeneration {
				t.Fatalf("observedGeneration %d, was %d", st.ObservedGeneration, before.ObservedGeneration)
			}
			for _, c := range before.Conditions {
				if c.Type == resources.CondPVEHealthy {
					continue
				}
				if got, _ := st.Cond(c.Type); got.Status != c.Status || got.Reason != c.Reason {
					t.Fatalf("%s changed while PVE was down: %s/%s, was %s/%s", c.Type, got.Status, got.Reason, c.Status, c.Reason)
				}
			}
			if st.Phase == resources.HostReady {
				t.Fatal("Ready while PVE is down")
			}
			if n := e.events(resources.EvHostPVEUnreachable); n != 1 {
				t.Fatalf("%d HOST_PVE_UNREACHABLE events", n)
			}

			tc.set(e.srv, false)
			e.converge(20)
			e.wantCond(resources.CondPVEHealthy, resources.CondTrue, resources.ReasonHealthy)
			if n := e.events(resources.EvHostPVERecovered); n != 1 {
				t.Fatalf("%d HOST_PVE_RECOVERED events", n)
			}
			if d, err := e.a.Engine.GlobalHold(); err != nil {
				t.Fatalf("global backoff kept after recovery: %s %v", d, err)
			}
			if n := e.events(resources.EvHostPVEUnreachable); n != 1 {
				t.Fatalf("%d HOST_PVE_UNREACHABLE events after recovery", n)
			}
		})
	}
}

// A write met a read-only /etc/pve: PVEHealthy says so until a write
// succeeds again (02 §7.1). It is not the API being down: no
// HOST_PVE_UNREACHABLE.
func TestConfigFSReadOnlyReported(t *testing.T) {
	e := newEnv(t)
	e.srv.SetReadOnlyFS(true)
	e.put()
	e.converge(5)
	e.wantCond(resources.CondPVEHealthy, resources.CondFalse, "ConfigFSReadOnly")
	e.srv.SetReadOnlyFS(false)
	if d, _ := e.a.Engine.GlobalHold(); d > 0 {
		time.Sleep(d)
	}
	e.converge(20)
	e.wantCond(resources.CondPVEHealthy, resources.CondTrue, resources.ReasonHealthy)
	if n := e.events(resources.EvHostPVEUnreachable) + e.events(resources.EvHostPVERecovered); n != 0 {
		t.Fatalf("%d PVE reachability events for a read-only /etc/pve", n)
	}
}

// The firewall switched off from outside is recorded once per switch-off
// (02 §8): corrected at once, each switch-off is one DISABLED_EXTERNALLY
// and one REENABLED; left off (paused), it is not recorded again.
func TestFirewallDisabledExternallyEvent(t *testing.T) {
	e := newEnv(t)
	e.put()
	e.converge(20)
	e.confirmFirewall()
	e.wantCond(resources.CondFirewallEnforced, resources.CondTrue, resources.ReasonHealthy)

	e.srv.SetFirewallOption("cluster", "enable", "0")
	e.converge(3)
	e.wantCond(resources.CondFirewallEnforced, resources.CondTrue, resources.ReasonHealthy)
	if d, r := e.events(resources.EvHostFirewallDisabledExt), e.events(resources.EvHostFirewallReenabled); d != 1 || r != 1 {
		t.Fatalf("after one corrected switch-off: %d DISABLED_EXTERNALLY, %d REENABLED", d, r)
	}

	p := config.Paths{Root: e.h.Root}.Pause()
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	e.a.InvalidatePauseCache()
	e.srv.SetFirewallOption("cluster", "enable", "0")
	for i := 0; i < 3; i++ {
		if _, err := e.reconcile(); err != nil {
			t.Fatal(err)
		}
	}
	e.wantCond(resources.CondFirewallEnforced, resources.CondFalse, "DisabledExternally")
	if d := e.events(resources.EvHostFirewallDisabledExt); d != 2 {
		t.Fatalf("left switched off for three passes: %d DISABLED_EXTERNALLY in all, want 2", d)
	}
}

// confirmFirewall runs the firewall transaction to Confirmed through the
// two actions, as the control plane does.
func (e *env) confirmFirewall() {
	e.t.Helper()
	rec := e.submit(resources.ActionFirewallApply, map[string]any{"generation": e.gen, "rulesDigest": resources.FirewallDigest(&e.spec)})
	if rec.Status.State != resources.ActionSucceeded {
		e.t.Fatalf("apply: %+v", rec.Status)
	}
	row, err := e.c.FW.State(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	rec = e.submit(resources.ActionFirewallConfirm, map[string]any{"transactionId": row.TxID, "nonce": row.TxNonce})
	if rec.Status.State != resources.ActionSucceeded {
		e.t.Fatalf("confirm: %+v", rec.Status)
	}
	e.converge(3)
	e.wantCond(resources.CondFirewallConfirmed, resources.CondTrue, resources.ReasonDone)
}

func TestMain(m *testing.M) { os.Exit(reasons.Main(m)) }
