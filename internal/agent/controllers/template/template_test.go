package template_test

import (
	"bytes"
	"claudam/test/reasons"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"claudam/internal/agent"
	"claudam/internal/agent/config"
	"claudam/internal/agent/controllers/template"
	"claudam/internal/agent/executors/pve"
	"claudam/internal/core"
	"claudam/internal/faults"
	"claudam/internal/guest/gwapi"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/internal/resources/fixture"
	"claudam/internal/store/sqlite"
	"claudam/test/fakepve"
)

const node = fixture.Node

// guestVM answers the recipe scripts the way a healthy build VM does;
// fail maps a script substring to the result to return instead.
type guestVM struct {
	mu      sync.Mutex
	fail    map[string]fakepve.GuestResult
	scripts []string
	// srv and isos: the build ISO as the files step finds it mounted.
	srv  *fakepve.Server
	isos [][]byte
}

// apStub stands in for the embedded claudam-ap binary.
var apStub = append([]byte("\x7fELF"), bytes.Repeat([]byte{2}, 2048)...)

const accessInventory = "musl-1.2.5-r10\nqemu-guest-agent-11.0.5-r0\nopenssh-server-10.3_p1-r2\nopenssh-server-common-10.3_p1-r2\n" +
	"openssh-client-default-10.3_p1-r2\nopenssh-keygen-10.3_p1-r2\nnftables-1.1.6-r1\nchrony-4.8-r7\nlogrotate-3.22.0-r0\n#claudam-ap 0.5.0\n"

func (g *guestVM) handle(vmid int, cmd []string, input []byte) fakepve.GuestResult {
	g.mu.Lock()
	defer g.mu.Unlock()
	s := string(input)
	g.scripts = append(g.scripts, s)
	if strings.Contains(s, "mount -t iso9660") && g.srv != nil {
		iso, _ := g.srv.VolumeData(fmt.Sprintf("local:iso/claudam-tpl-%d.iso", vmid))
		g.isos = append(g.isos, iso)
	}
	for k, r := range g.fail {
		if strings.Contains(s, k) {
			return r
		}
	}
	switch {
	case strings.Contains(s, "#claudam-ap"):
		return fakepve.GuestResult{Stdout: accessInventory}
	case strings.Contains(s, "apk list -I"):
		return fakepve.GuestResult{Stdout: "musl-1.2.5-r10\nnftables-1.1.6-r0\nqemu-guest-agent-10.1.0-r1\nchrony-4.8-r0\nlogrotate-3.22.0-r0\nca-certificates-20250911-r0\n#sing-box 1.14.8\n#claudam-gw 0.4.0\n"}
	case strings.Contains(s, "dpkg-query"):
		return fakepve.GuestResult{Stdout: "qemu-guest-agent-1:8.2.2+ds-0ubuntu1.4\n"}
	}
	return fakepve.GuestResult{}
}

func (g *guestVM) count(sub string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	for _, s := range g.scripts {
		if strings.Contains(s, sub) {
			n++
		}
	}
	return n
}

func (g *guestVM) setFail(k string, r *fakepve.GuestResult) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if r == nil {
		delete(g.fail, k)
		return
	}
	g.fail[k] = *r
}

type env struct {
	t     *testing.T
	root  string
	srv   *fakepve.Server
	pc    *pve.Client
	a     *agent.Agent
	c     *template.Controller
	guest *guestVM
	name  string
	spec  resources.TemplateSpec
	gen   int64
	// hc is the host's HostConfig; its naming family names the template
	// (08 rule 3.5).
	hc resources.HostConfigSpec
}

func newEnv(t *testing.T, name string, spec resources.TemplateSpec) *env {
	return newEnvIn(t, core.Claudam, name, spec)
}

// newEnvIn builds an env on a host of naming family names (08 rule 3.5).
func newEnvIn(t *testing.T, names core.Names, name string, spec resources.TemplateSpec) *env {
	t.Helper()
	srv := fakepve.New(node, "claudam-agent@pve!agent=s3cret")
	srv.TaskDuration = 5 * time.Millisecond
	srv.GuestReadyDelay = 5 * time.Millisecond
	url, fp := srv.Start()
	t.Cleanup(srv.Close)
	srv.AddBridge("gwout")
	pc := pve.New(pve.Config{Endpoint: url, Node: node, TokenID: "claudam-agent@pve!agent", TokenSecret: "s3cret",
		CertFingerprint: fp, RequestTimeout: 5 * time.Second, Poll: 2 * time.Millisecond})
	if err := pc.CreatePool(context.Background(), names.PoolTemplate()); err != nil {
		t.Fatal(err)
	}
	g := &guestVM{fail: map[string]fakepve.GuestResult{}, srv: srv}
	srv.Guest = g.handle
	root := t.TempDir()
	if err := config.WriteController(config.Paths{Root: root}.ControllerJSON(), config.Controller{ControllerID: "ctl-test", Epoch: 1, Pins: []string{"sha256:" + strings.Repeat("ab", 32)}}); err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, root: root, srv: srv, pc: pc, guest: g, name: name, spec: spec, hc: fixture.HostConfigSpec().InFamily(names)}
	e.start()
	t.Cleanup(func() { _ = e.a.Close() })
	e.hostReady(true)
	return e
}

// start builds the agent as a process start would (in-memory state lost).
func (e *env) start() {
	e.t.Helper()
	ctx := context.Background()
	hc := fixture.HostConfigSpec()
	y := &config.AgentYAML{Schema: 1, Node: node, HostNumber: 1, PublicAddress: hc.Identity.PublicAddress, WANBridge: "vmbr0", CanaryPort: 9444}
	a, err := agent.New(ctx, agent.Options{Paths: config.Paths{Root: e.root}, Identity: y, PVE: e.pc, TaskPoll: 2 * time.Millisecond})
	if err != nil {
		e.t.Fatal(err)
	}
	e.a = a
	e.c = template.Register(a, &template.Controller{Budget: 3, ShutdownTimeout: 5,
		GWBin: func() ([]byte, error) { return append([]byte("\x7fELF"), bytes.Repeat([]byte{1}, 2048)...), nil },
		APBin: func() ([]byte, error) { return apStub, nil }})
	if err := a.Recover(ctx); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) restart() {
	e.t.Helper()
	_ = e.a.Close()
	e.start()
}

// hostReady writes a HostConfig status with the template prerequisites.
func (e *env) hostReady(ok bool) {
	e.t.Helper()
	status, reason := resources.CondTrue, resources.ReasonDone
	if !ok {
		status, reason = resources.CondFalse, resources.ReasonInProgress
	}
	var st resources.HostConfigStatus
	st.ObservedGeneration, st.Phase = 1, "Ready"
	for _, c := range []string{resources.CondSDNReady, resources.CondLocalStorageReady, resources.CondPoolsReady} {
		st.Conditions = append(st.Conditions, resources.Condition{Type: c, Class: resources.ClassStep, Status: status, Reason: reason, ObservedGeneration: 1})
	}
	b, err := resources.EncodeSpec(e.hc)
	if err != nil {
		e.t.Fatal(err)
	}
	if err := e.a.DB.Tx(context.Background(), func(tx *sqlite.Tx) error {
		if err := tx.PutResource(sqlite.Resource{Kind: resources.KindHostConfig, Name: node, Generation: 1, SpecBytes: b,
			SpecDigest: resources.Digest(b)}); err != nil {
			return err
		}
		_, err := reconcile.Publish(tx, resources.KindHostConfig, node, 1, st.Phase, st)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) put() error {
	e.t.Helper()
	e.gen++
	env := fixture.Envelope(resources.KindTemplate, e.name, e.gen, e.spec)
	_, err := e.a.PutResource(context.Background(), resources.KindTemplate, e.name, resources.Digest(env.Spec), fixture.EnvelopeBytes(env))
	if err != nil {
		e.gen--
	}
	return err
}

func (e *env) mustPut() {
	e.t.Helper()
	if err := e.put(); err != nil {
		e.t.Fatal(err)
	}
}

// converge reconciles until the controller stops asking to come back soon.
func (e *env) converge(n int) reconcile.Result {
	e.t.Helper()
	var r reconcile.Result
	for i := 0; i < n; i++ {
		var err error
		r, err = e.c.Reconcile(context.Background(), e.name)
		if err != nil {
			e.t.Fatalf("pass %d: %v", i, err)
		}
		if r.Requeue {
			continue
		}
		if r.RequeueAfter == 0 || r.RequeueAfter >= resources.ResyncTemplateNotReady {
			return r
		}
		e.srv.WaitIdle(2 * time.Second)
		time.Sleep(10 * time.Millisecond)
	}
	e.t.Fatalf("did not settle in %d passes: %+v", n, e.status())
	return r
}

func (e *env) status() resources.TemplateStatus {
	e.t.Helper()
	st, err := e.a.DB.GetStatus(context.Background(), resources.KindTemplate, e.name)
	if err != nil {
		e.t.Fatal(err)
	}
	var s resources.TemplateStatus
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

func (e *env) events(code string) int {
	e.t.Helper()
	n := 0
	_ = e.a.DB.View(context.Background(), func(tx *sqlite.Tx) error {
		evs, _, err := tx.EventsAfter(0, 1000)
		for _, ev := range evs {
			if ev.Code == code && ev.ResourceName == e.name {
				n++
			}
		}
		return err
	})
	return n
}

func (e *env) writes(method, suffix string) int {
	n := 0
	for _, w := range e.srv.Writes() {
		if strings.HasPrefix(w, method+" ") && strings.HasSuffix(w, suffix) {
			n++
		}
	}
	return n
}

// wantReady checks the finished template and that nothing was left over.
func (e *env) wantReady() {
	e.t.Helper()
	st := e.status()
	if st.Phase != resources.TemplateReady {
		e.t.Fatalf("phase %s: %+v", st.Phase, st.Conditions)
	}
	if st.Manifest == nil || st.Manifest.RecipeVersion != e.spec.Recipe.Version || st.Manifest.ImageChecksum != e.spec.Image.Checksum || len(st.Manifest.Packages) == 0 {
		e.t.Fatalf("manifest %+v", st.Manifest)
	}
	if ids := e.srv.VMIDs(); len(ids) != 1 || ids[0] != e.spec.VMID {
		e.t.Fatalf("VMs %v", ids)
	}
	vm, _ := e.srv.GetVM(e.spec.VMID)
	if !vm.Template || vm.Config["net0"] != "" || vm.Status != "stopped" {
		e.t.Fatalf("template VM %+v", vm)
	}
	n := e.hc.Names()
	if want := n.Mark("template=" + e.name + ";role="); !strings.HasPrefix(vm.Config["description"], want) {
		e.t.Fatalf("marker %q", vm.Config["description"])
	}
	if vm.Name != n.TemplateVMName(e.name) || vm.Pool != n.PoolTemplate() || vm.Config["balloon"] != "0" || vm.Config["agent"] != "enabled=1" {
		e.t.Fatalf("baseline %+v", vm.Config)
	}
	for _, v := range e.srv.Volumes("local") {
		if strings.Contains(v, ":iso/") || strings.Contains(v, ":import/") {
			e.e2(v)
		}
	}
	if n := e.events(resources.EvTemplateReady); n != 1 {
		e.t.Fatalf("%d ready events", n)
	}
}

func (e *env) e2(v string) { e.t.Helper(); e.t.Fatalf("leftover volume %s", v) }

// ---------- tests ----------

func TestGatewayTemplate(t *testing.T) {
	e := newEnv(t, "gw-2026.12.1", gatewaySpec())
	e.mustPut()
	e.converge(40)
	e.wantReady()
	st := e.status()
	m := st.Manifest
	if m.SingBox == nil || m.SingBox.Version != "1.14.8" || m.SingBox.Checksum != e.spec.Recipe.SingBox.Checksum || m.GWVersion != "0.4.0" {
		t.Fatalf("manifest %+v", m)
	}
	if strings.Join(m.Packages, ",") != "nftables-1.1.6-r0,qemu-guest-agent-10.1.0-r1,chrony-4.8-r0,logrotate-3.22.0-r0,ca-certificates-20250911-r0" {
		t.Fatalf("packages %v", m.Packages)
	}
	vm, _ := e.srv.GetVM(19001)
	if vm.Name != "claudam-tpl-gw-2026-12-1" || vm.Config["ide2"] != "" || vm.Config["tablet"] != "0" || !strings.Contains(vm.Config["scsi0"], "size=2G") {
		t.Fatalf("VM %s %+v", vm.Name, vm.Config)
	}
	// Each install command ran once, the secrets-free scripts on stdin.
	if len(e.guest.scripts) != 6 { // 4 install, packages list, cleanup
		t.Fatalf("%d guest scripts", len(e.guest.scripts))
	}
	// Ready is final: another pass does nothing.
	before := len(e.srv.Writes())
	if r := e.converge(3); r != (reconcile.Result{}) {
		t.Fatalf("result %+v", r)
	}
	if len(e.srv.Writes()) != before {
		t.Fatal("a Ready template was touched")
	}
}

func TestWorkTemplate(t *testing.T) {
	e := newEnv(t, "work-2026.12.1", fixture.WorkTemplateSpec())
	e.mustPut()
	e.converge(40)
	e.wantReady()
	vm, _ := e.srv.GetVM(19002)
	if !strings.Contains(vm.Config["ide2"], "cloudinit") || strings.Contains(vm.Config["scsi0"], "size=40G") {
		t.Fatalf("VM %+v", vm.Config)
	}
	if m := e.status().Manifest; m.SingBox != nil || m.GWVersion != "" || len(m.Packages) != 1 {
		t.Fatalf("manifest %+v", m)
	}
	if e.writes("PUT", "/resize") != 0 {
		t.Fatal("work template disk was resized")
	}
}

// 04 §14.9: the access point template is built like the gateway's, from
// the Alpine image, with claudam-ap on the ISO and its version in the manifest.
func TestAccessTemplate(t *testing.T) {
	e := newEnv(t, "ap-2026.12.1", fixture.AccessTemplateSpec())
	e.mustPut()
	e.converge(40)
	e.wantReady()
	m := e.status().Manifest
	if m.APVersion != "0.5.0" || m.SingBox != nil || m.GWVersion != "" {
		t.Fatalf("manifest %+v", m)
	}
	want := "qemu-guest-agent-11.0.5-r0,openssh-server-10.3_p1-r2,openssh-client-default-10.3_p1-r2,nftables-1.1.6-r1,chrony-4.8-r7,logrotate-3.22.0-r0"
	if strings.Join(m.Packages, ",") != want {
		t.Fatalf("packages %v", m.Packages)
	}
	vm, _ := e.srv.GetVM(19003)
	if vm.Name != "claudam-tpl-ap-2026-12-1" || vm.Config["description"] != "claudam:template=ap-2026.12.1;role=ap" ||
		vm.Config["tablet"] != "0" || vm.Config["ide2"] != "" || !strings.Contains(vm.Config["scsi0"], "size=4G") ||
		vm.Config["cores"] != "1" || vm.Config["memory"] != "512" {
		t.Fatalf("VM %s %+v", vm.Name, vm.Config)
	}
	if e.writes("PUT", "/resize") != 1 {
		t.Fatal("disk not resized to 4 GiB")
	}
	// resize, packages, files, selftest; packages list; cleanup.
	if len(e.guest.scripts) != 6 || e.guest.count("sing-box") != 0 {
		t.Fatalf("%d guest scripts", len(e.guest.scripts))
	}
	e.guest.mu.Lock()
	isos := e.guest.isos
	e.guest.mu.Unlock()
	if len(isos) != 1 || !bytes.Contains(isos[0], apStub) || !bytes.Contains(isos[0], []byte(`SYSLOGD_OPTS="-t -s 0"`)) {
		t.Fatalf("the build ISO does not carry claudam-ap and the access files (%d ISOs seen)", len(isos))
	}
}

// A package list without the claudam-ap version fails the build step like a
// failed self-test.
func TestAccessTemplateWithoutCcapVersion(t *testing.T) {
	e := newEnv(t, "ap-2026.12.1", fixture.AccessTemplateSpec())
	e.guest.setFail("#claudam-ap", &fakepve.GuestResult{Stdout: strings.Replace(accessInventory, "#claudam-ap 0.5.0", "#claudam-ap ", 1)})
	e.mustPut()
	for i := 0; i < 30 && e.guest.count("#claudam-ap") == 0; i++ {
		if _, err := e.c.Reconcile(context.Background(), e.name); err != nil {
			t.Fatal(err)
		}
		e.srv.WaitIdle(time.Second)
	}
	if _, err := e.c.Reconcile(context.Background(), e.name); err != nil {
		t.Fatal(err)
	}
	if c := e.cond(resources.CondInstalled); c.Reason != "SelfTestFailed" || !strings.Contains(c.Message, "claudam-ap version") {
		t.Fatalf("%+v", c)
	}
	if st := e.status(); st.Phase == resources.TemplateReady || st.Manifest != nil {
		t.Fatalf("phase %s with manifest %+v without a claudam-ap version", st.Phase, st.Manifest)
	}
}

// Nothing is built before the host has SDN, storage and pools.
func TestWaitsForHost(t *testing.T) {
	e := newEnv(t, "gw-2026.12.1", gatewaySpec())
	e.hostReady(false)
	e.mustPut()
	r := e.converge(3)
	if r.RequeueAfter != resources.ResyncTemplateNotReady || e.status().Phase != resources.TemplatePending {
		t.Fatalf("%+v %s", r, e.status().Phase)
	}
	if len(e.srv.Writes()) != 1 { // the pool created in setup
		t.Fatalf("writes %v", e.srv.Writes())
	}
	e.hostReady(true)
	e.converge(40)
	e.wantReady()
}

// 06 M4 "校验值": a wrong image checksum stops in Failed at once.
func TestImageChecksumMismatch(t *testing.T) {
	spec := gatewaySpec()
	spec.Image.Checksum = "sha512:bad" + strings.Repeat("0", 125)
	e := newEnv(t, "gw-2026.12.1", spec)
	e.mustPut()
	e.converge(10)
	if st := e.status(); st.Phase != resources.TemplateFailed {
		t.Fatalf("phase %s", st.Phase)
	}
	if c := e.cond(resources.CondImageDownloaded); c.Reason != "ChecksumMismatch" {
		t.Fatalf("reason %+v", c)
	}
	if n := e.writes("POST", "/download-url"); n != 1 {
		t.Fatalf("%d downloads", n)
	}
	if e.events(resources.EvTemplateFailed) != 1 {
		t.Fatal("no failed event")
	}
	// Still Failed after a restart, and nothing is retried.
	e.restart()
	e.converge(3)
	if e.status().Phase != resources.TemplateFailed || e.writes("POST", "/download-url") != 1 {
		t.Fatal("retried without Retry")
	}
}

// 06 M4 "校验值": a wrong sing-box checksum fails the install at once; Retry
// removes everything and builds again from the download.
func TestSingBoxChecksumMismatchAndRetry(t *testing.T) {
	e := newEnv(t, "gw-2026.12.1", gatewaySpec())
	e.guest.setFail("sing-box.tgz", &fakepve.GuestResult{Exit: 42, Stdout: "sing-box checksum mismatch\n"})
	e.mustPut()
	e.converge(40)
	if st := e.status(); st.Phase != resources.TemplateFailed {
		t.Fatalf("phase %s %+v", st.Phase, st.Conditions)
	}
	if c := e.cond(resources.CondInstalled); c.Reason != "ArtifactChecksumMismatch" {
		t.Fatalf("reason %+v", c)
	}
	// The half-built VM stays for inspection until Retry.
	if _, ok := e.srv.GetVM(19001); !ok {
		t.Fatal("build VM removed before Retry")
	}
	e.guest.setFail("sing-box.tgz", nil)
	if err := e.a.DB.Tx(context.Background(), func(tx *sqlite.Tx) error {
		return e.a.Engine.ClearFailures(context.Background(), tx, resources.KindTemplate, e.name)
	}); err != nil {
		t.Fatal(err)
	}
	e.converge(60)
	e.wantReady()
	if n := e.writes("POST", "/download-url"); n != 2 {
		t.Fatalf("%d downloads: Retry must start from scratch", n)
	}
	if n := e.writes("DELETE", "/qemu/19001"); n != 1 {
		t.Fatalf("%d destroys", n)
	}
}

// A self-test failure counts against the budget like any other failure.
func TestSelfTestFailureUsesBudget(t *testing.T) {
	e := newEnv(t, "gw-2026.12.1", gatewaySpec())
	e.guest.setFail("self-test", &fakepve.GuestResult{Exit: 43, Stdout: "self-test: sing-box does not run\n"})
	e.mustPut()
	for i := 0; i < 20 && e.guest.count("self-test") == 0; i++ {
		if _, err := e.c.Reconcile(context.Background(), e.name); err != nil {
			t.Fatal(err)
		}
		e.srv.WaitIdle(time.Second)
	}
	// Waiting out the backoff keeps reporting the reason.
	if _, err := e.c.Reconcile(context.Background(), e.name); err != nil {
		t.Fatal(err)
	}
	c := e.cond(resources.CondInstalled)
	if c.Reason != "SelfTestFailed" || !strings.Contains(c.Message, "sing-box does not run") {
		t.Fatalf("%+v", c)
	}
	if e.status().Phase == resources.TemplateFailed {
		t.Fatal("failed on the first self-test failure")
	}
}

// 06 M4 "中途崩溃", against the simulator: killed at any point of the
// build, the agent removes the half-built VM after restarting and ends
// Ready with no leftover VM or ISO and nothing created twice that exists.
func TestCrashMidBuild(t *testing.T) {
	points := []string{
		"tpl.download:sent", "tpl.download:tracked",
		"tpl.iso:sent", "tpl.iso:done",
		"tpl.create:pre", "tpl.create:sent", "tpl.create:tracked", "tpl.create:done",
		"tpl.resize:sent", "tpl.start:tracked",
		"tpl.install.1:pre", "tpl.install.2:done", "tpl.install.4:done",
		"tpl.seal.clean:done", "tpl.seal.shutdown:tracked", "tpl.seal.detach:pre",
		"tpl.seal.convert:sent", "tpl.seal.convert:done", "tpl.seal.cleanup:sent",
	}
	for _, pt := range points {
		t.Run(pt, func(t *testing.T) {
			e := newEnv(t, "gw-2026.12.1", gatewaySpec())
			e.mustPut()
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
				e.converge(40)
			}()
			restore()
			if !crashed {
				t.Fatalf("point %s never reached", pt)
			}
			e.restart()
			e.converge(60)
			e.wantReady()
			if n := e.writes("POST", "/download-url"); n != 1 {
				t.Fatalf("%d downloads", n)
			}
		})
	}
}

// A VM with someone else's marker on the template VMID is never touched.
func TestOwnershipConflict(t *testing.T) {
	e := newEnv(t, "gw-2026.12.1", gatewaySpec())
	e.srv.AddVM(fakepve.VM{VMID: 19001, Name: "someone", Config: map[string]string{"description": "not ours"}})
	e.mustPut()
	e.converge(10)
	c := e.cond(resources.CondBuildVMCreated)
	if c.Reason != resources.BlockedOwnershipConflict {
		t.Fatalf("%+v", c)
	}
	vm, ok := e.srv.GetVM(19001)
	if !ok || vm.Config["description"] != "not ours" || e.writes("DELETE", "/qemu/19001") != 0 {
		t.Fatal("foreign VM touched")
	}
}

// Absent retires the template; a template still used by a tenant cannot
// be set Absent (02 §3.1).
func TestRetire(t *testing.T) {
	e := newEnv(t, "gw-2026.12.1", gatewaySpec())
	e.mustPut()
	e.converge(40)
	e.wantReady()
	e.spec.State = resources.StateAbsent
	e.mustPut()
	e.converge(5)
	if st := e.status(); st.Phase != resources.TemplateRetired {
		t.Fatalf("phase %s", st.Phase)
	}
	if _, ok := e.srv.GetVM(19001); ok {
		t.Fatal("template not removed")
	}
}

// 08 rule 3.5: on a host set up before the rename a new template gets the
// cc name, pool and marker, and nothing named claudam is written.
func TestLegacyHostTemplate(t *testing.T) {
	e := newEnvIn(t, core.CC, "work-2026.12.1", fixture.WorkTemplateSpec())
	e.mustPut()
	e.converge(40)
	e.wantReady()
	vm, _ := e.srv.GetVM(e.spec.VMID)
	if vm.Name != "cc-tpl-work-2026-12-1" || vm.Pool != "cc-tpl" {
		t.Fatalf("VM %s pool %s", vm.Name, vm.Pool)
	}
	for _, w := range e.srv.Writes() {
		if strings.Contains(w, "claudam") {
			t.Fatalf("write on a cc host names claudam: %s", w)
		}
	}
}

// A template of a retired recipe (gateway and access point recipe 1,
// built before the rename) is accepted, but not built: Failed with
// RecipeRetired before anything is downloaded or created (02 §7.3).
func TestRetiredRecipeNotBuilt(t *testing.T) {
	for _, c := range []struct {
		name string
		spec resources.TemplateSpec
		v    int
	}{{"gw-2026.12.1", gatewaySpec(), 1}, {"ap-2026.12.1", fixture.AccessTemplateSpec(), 1},
		// The gateway's recipe 2 is retired by recipe 3 (08 rule 5.19).
		{"gw-2026.12.2", gatewaySpec(), 2}} {
		name, spec := c.name, c.spec
		spec.Recipe.Version = c.v
		e := newEnv(t, name, spec)
		before := len(e.srv.Writes()) // the pool the env made
		e.mustPut()
		e.converge(10)
		st := e.status()
		if st.Phase != resources.TemplateFailed || e.cond(resources.CondImageDownloaded).Reason != resources.ReasonRecipeRetired {
			t.Fatalf("%s: phase %s %+v", spec.Role, st.Phase, st.Conditions)
		}
		if len(e.srv.Writes()) != before || len(e.srv.VMIDs()) != 0 {
			t.Fatalf("%s: writes %v", spec.Role, e.srv.Writes()[before:])
		}
	}
}

// A retired-recipe template already built is left as it is: Ready, no
// writes, as the gateway templates the old agent built on a host set up
// before the rename (08 rule 3.5). The store holds the spec the old agent
// took (recipe 1).
func TestRetiredRecipeBuiltStaysReady(t *testing.T) {
	e := newEnvIn(t, core.CC, "gw-2026.12.1", gatewaySpec())
	e.mustPut()
	e.converge(40)
	e.wantReady()
	e.storeRecipe(1)
	e.restart()
	before := len(e.srv.Writes())
	e.converge(3)
	if st := e.status(); st.Phase != resources.TemplateReady || len(e.srv.Writes()) != before {
		t.Fatalf("phase %s, writes %v", st.Phase, e.srv.Writes()[before:])
	}
}

// storeRecipe rewrites the stored spec with another recipe version, as
// the old agent took it before an upgrade.
func (e *env) storeRecipe(v int) {
	e.t.Helper()
	e.spec.Recipe.Version = v
	b, err := resources.EncodeSpec(e.spec)
	if err != nil {
		e.t.Fatal(err)
	}
	if err := e.a.DB.Tx(context.Background(), func(tx *sqlite.Tx) error {
		return tx.PutResource(sqlite.Resource{Kind: resources.KindTemplate, Name: e.name, Generation: e.gen, SpecBytes: b, SpecDigest: resources.Digest(b)})
	}); err != nil {
		e.t.Fatal(err)
	}
}

// A retired-recipe template the old agent left half built (image there,
// install not finished) is not finished by the new agent: the restart
// clears the half-built VM as for any recipe, then BuildVMCreated fails
// with RecipeRetired; no VM is built again and nothing more runs.
func TestRetiredRecipeHalfBuilt(t *testing.T) {
	e := newEnvIn(t, core.CC, "gw-2026.12.1", gatewaySpec())
	e.mustPut()
	restore := faults.Set(faults.CrashAt("tpl.install.2:done", 1))
	func() {
		defer func() {
			if r := recover(); r != nil {
				if _, ok := r.(faults.Crash); !ok {
					panic(r)
				}
			}
		}()
		e.converge(40)
	}()
	restore()
	e.storeRecipe(1)
	e.restart()
	scripts, writes := len(e.guest.scripts), len(e.srv.Writes())
	e.converge(10)
	st := e.status()
	if st.Phase != resources.TemplateFailed || e.cond(resources.CondBuildVMCreated).Reason != resources.ReasonRecipeRetired {
		t.Fatalf("phase %s %+v", st.Phase, st.Conditions)
	}
	if len(e.guest.scripts) != scripts {
		t.Fatalf("%d scripts ran after the upgrade", len(e.guest.scripts)-scripts)
	}
	for _, w := range e.srv.Writes()[writes:] {
		if strings.HasPrefix(w, "POST ") && !strings.Contains(w, "/status/") || strings.Contains(w, "/upload") {
			t.Fatalf("built again after the upgrade: %v", e.srv.Writes()[writes:])
		}
	}
	if len(e.srv.VMIDs()) != 0 {
		t.Fatalf("VMs left: %v", e.srv.VMIDs())
	}
}

// A recipe version the agent does not carry is refused (02 §3.1).
func TestUnknownRecipeRefused(t *testing.T) {
	spec := gatewaySpec()
	spec.Recipe.Version = gwapi.RecipeVersion + 1
	e := newEnv(t, "gw-2026.12.1", spec)
	err := e.put()
	re, ok := resources.AsError(err)
	if !ok || re.Code != resources.CodeSchemaInvalidValue {
		t.Fatalf("got %v", err)
	}
}

// Each role numbers its recipes on its own (04 §14.9).
func TestUnknownAccessRecipeRefused(t *testing.T) {
	spec := fixture.AccessTemplateSpec()
	spec.Recipe.Version = 3
	e := newEnv(t, "ap-2026.12.1", spec)
	err := e.put()
	if re, ok := resources.AsError(err); !ok || re.Code != resources.CodeSchemaInvalidValue {
		t.Fatalf("got %v", err)
	}
}

func TestMain(m *testing.M) { os.Exit(reasons.Main(m)) }

// 02 §3.1: a manifest stored by the agent before the rename to claudam
// keeps its program versions; the new keys win when both are there.
func TestStoredManifestOldKeys(t *testing.T) {
	for raw, want := range map[string][2]string{
		`{"imageChecksum":"sha512:x","recipeVersion":1,"ccgwVersion":"cbc79ee","packages":[]}`:                    {"cbc79ee", ""},
		`{"imageChecksum":"sha512:x","recipeVersion":1,"ccapVersion":"49d32c1","packages":[]}`:                    {"", "49d32c1"},
		`{"imageChecksum":"sha512:x","recipeVersion":2,"gwVersion":"a755e5d","packages":[]}`:                      {"a755e5d", ""},
		`{"imageChecksum":"sha512:x","recipeVersion":2,"gwVersion":"new","ccgwVersion":"old","packages":["p-1"]}`: {"new", ""},
	} {
		m, err := template.DecodeManifest(raw)
		if err != nil {
			t.Fatal(err)
		}
		if m.GWVersion != want[0] || m.APVersion != want[1] || m.ImageChecksum != "sha512:x" {
			t.Fatalf("%s: %+v", raw, m)
		}
		b, _ := json.Marshal(m)
		if strings.Contains(string(b), `"cc`) {
			t.Fatalf("old key reported: %s", b)
		}
	}
}

// Templates share image files by name: with the image already on the
// storage, ImageDownloaded holds at once, and a retired recipe is still
// not built. No build VM, no ISO (02 §7.3).
func TestRetiredRecipeImagePresent(t *testing.T) {
	spec := gatewaySpec()
	spec.Recipe.Version = 1
	e := newEnv(t, "gw-2026.12.1", spec)
	e.srv.AddVolume(spec.Storage, fakepve.Volume{VolID: spec.Storage + ":import/" + spec.Image.Filename, Content: "import", Format: "qcow2", Size: 1 << 20})
	before := len(e.srv.Writes())
	e.mustPut()
	e.converge(10)
	st := e.status()
	if st.Phase != resources.TemplateFailed || e.cond(resources.CondBuildVMCreated).Reason != resources.ReasonRecipeRetired {
		t.Fatalf("phase %s %+v", st.Phase, st.Conditions)
	}
	if len(e.srv.Writes()) != before || len(e.srv.VMIDs()) != 0 {
		t.Fatalf("writes %v", e.srv.Writes()[before:])
	}
}

// gatewaySpec is the fixture gateway template at the recipe this agent
// builds (3, 08 rule 5.19); the fixture itself stays at recipe 2, the
// templates built before, so its fixed digests do not move.
func gatewaySpec() resources.TemplateSpec {
	s := fixture.GatewayTemplateSpec()
	s.Recipe.Version = gwapi.RecipeVersion
	return s
}
