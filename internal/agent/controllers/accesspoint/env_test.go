package accesspoint_test

import (
	"bytes"
	"claudam/test/reasons"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"claudam/internal/agent"
	"claudam/internal/agent/config"
	"claudam/internal/agent/controllers/accesspoint"
	"claudam/internal/agent/executors/host"
	"claudam/internal/agent/executors/pve"
	"claudam/internal/agent/sdntx"
	"claudam/internal/core"
	"claudam/internal/faults"
	"claudam/internal/guest/apapi"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/internal/resources/fixture"
	"claudam/internal/store/sqlite"
	"claudam/test/fakehost"
	"claudam/test/fakepve"
)

const (
	node    = fixture.Node
	apName  = fixture.AccessPointName
	tid     = fixture.TenantID
	apVMID  = 10100
	tplVMID = 19003
	// port of the fixture tenant (slot 7) on the fixture basePort 20000.
	tenantPort = 20007
)

// ---------- a simulated claudam-ap ----------

// apState is what claudam-ap keeps inside one access point VM.
type apState struct {
	applied  *apapi.ApplyInput
	intact   bool
	accounts map[string]apapi.AccountState
	ports    map[string]int
	services map[string]string
}

// apFake answers claudam-ap the way a healthy access point does (04 §14.8).
// Its state is keyed by VMID and marker, so a rebuilt VM starts empty.
type apFake struct {
	mu        sync.Mutex
	srv       *fakepve.Server
	vms       map[string]*apState
	checks    map[string]string // tenant → claudam-ap check result (default Pass)
	applyExit int               // exit code of the next apply
	putExit   map[string]int    // tenant → exit code of the next put
	// deleteHalf: the next delete of the tenant stops its sshd and fails
	// before the record goes, as an old claudam-ap did on the real host when a
	// killed process lingered (R13 step 5, 07 §6.5): still listed with
	// its digest, sshd stopped.
	deleteHalf map[string]bool
	// partial: the next put leaves a record without digest and never
	// answers; onPartial runs then (the test kills the agent).
	partial   bool
	onPartial func()
	// unreachable ports for the host-side probe.
	unreachable map[int]bool
	// wrongKey: the probe reads another host key on these ports.
	wrongKey map[int]bool
	calls    []string
	inputs   []string // stdin of each call, by index of calls
}

func newCcap(srv *fakepve.Server) *apFake {
	return &apFake{srv: srv, vms: map[string]*apState{}, checks: map[string]string{}, putExit: map[string]int{}, deleteHalf: map[string]bool{},
		unreachable: map[int]bool{}, wrongKey: map[int]bool{}}
}

func (f *apFake) stateLocked(vmid int) *apState {
	vm, _ := f.srv.GetVM(vmid)
	key := fmt.Sprintf("%d/%s", vmid, vm.Config["description"])
	s := f.vms[key]
	if s == nil {
		s = &apState{accounts: map[string]apapi.AccountState{}, ports: map[string]int{}, services: map[string]string{}}
		f.vms[key] = s
	}
	return s
}

func (f *apFake) set(fn func(f *apFake, s *apState)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f, f.stateLocked(apVMID))
}

func (f *apFake) count(sub string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if strings.Contains(c, sub) {
			n++
		}
	}
	return n
}

// lastInput is the stdin of the last call containing sub.
func (f *apFake) lastInput(sub string) []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.calls) - 1; i >= 0; i-- {
		if strings.Contains(f.calls[i], sub) {
			return []byte(f.inputs[i])
		}
	}
	return nil
}

func (f *apFake) account(id string) (apapi.AccountState, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	a, ok := f.stateLocked(apVMID).accounts[id]
	return a, ok
}

func (f *apFake) handle(vmid int, cmd []string, input []byte) fakepve.GuestResult {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fmt.Sprintf("%d %s", vmid, strings.Join(cmd, " ")))
	f.inputs = append(f.inputs, string(input))
	j := func(code int, v any) fakepve.GuestResult {
		b, _ := json.Marshal(v)
		return fakepve.GuestResult{Exit: code, Stdout: string(b)}
	}
	if len(cmd) < 2 || (cmd[0] != apapi.Bin && cmd[0] != apapi.LegacyBin) {
		return fakepve.GuestResult{Exit: 127, Stderr: "not found"}
	}
	s := f.stateLocked(vmid)
	switch strings.Join(cmd[1:], " ") {
	case "apply":
		if code := f.applyExit; code != 0 {
			f.applyExit = 0
			return j(code, apapi.ApplyOutput{Schema: 1, Stage: "sshd", Error: "sshd did not start"})
		}
		var in apapi.ApplyInput
		if err := json.Unmarshal(input, &in); err != nil || apapi.ValidateApply(&in) != nil {
			return j(apapi.ExitInvalid, apapi.ApplyOutput{Schema: 1, Stage: "validate", Error: "bad input"})
		}
		if d, _ := apapi.ConfigDigest(in); d != in.ConfigDigest {
			return j(apapi.ExitInvalid, apapi.ApplyOutput{Schema: 1, Stage: "validate", Error: "configDigest"})
		}
		s.applied, s.intact = &in, true
		s.services["nftables"], s.services["chronyd"] = "started", "started"
		return j(0, apapi.ApplyOutput{Schema: 1, OK: true, ConfigDigest: in.ConfigDigest})
	case "status":
		st := apapi.StatusOutput{Schema: 1, FilesIntact: s.intact, Services: map[string]string{}, Listeners: map[string]bool{},
			Accounts: map[string]apapi.AccountState{}}
		if s.applied != nil {
			d := s.applied.ConfigDigest
			st.ConfigDigest = &d
		}
		for k, v := range s.services {
			st.Services[k] = v
		}
		for id, a := range s.accounts {
			st.Accounts[id] = a
			if p := s.ports[id]; p != 0 {
				st.Listeners[strconv.Itoa(p)] = s.services["sshd."+id] == "started"
			}
		}
		return j(0, st)
	case "account put":
		var in apapi.AccountPutInput
		if err := json.Unmarshal(input, &in); err != nil || apapi.ValidateAccountPut(&in) != nil {
			return j(apapi.ExitInvalid, apapi.AccountPutOutput{Schema: 1, Stage: "validate", Error: "bad input"})
		}
		if d, _ := apapi.AccountDigest(in); d != in.AccountDigest {
			return j(apapi.ExitInvalid, apapi.AccountPutOutput{Schema: 1, Stage: "validate", Error: "accountDigest"})
		}
		if s.applied == nil {
			return j(apapi.ExitPrecheck, apapi.AccountPutOutput{Schema: 1, Stage: "precheck", Error: "not applied"})
		}
		if code := f.putExit[in.Tenant]; code != 0 {
			delete(f.putExit, in.Tenant)
			return j(code, apapi.AccountPutOutput{Schema: 1, Tenant: in.Tenant, Stage: "sshd", Error: "sshd." + in.Tenant + " did not start"})
		}
		fp, err := apapi.HostKeyFingerprint(in.HostKey.PrivateKey)
		if err != nil {
			return j(apapi.ExitInvalid, apapi.AccountPutOutput{Schema: 1, Stage: "validate", Error: "hostKey"})
		}
		if f.partial {
			// Files written, the record not yet: listed without a digest.
			f.partial = false
			s.accounts[in.Tenant] = apapi.AccountState{}
			s.ports[in.Tenant] = in.Port
			s.services["sshd."+in.Tenant] = "stopped"
			if f.onPartial != nil {
				f.onPartial()
			}
			return fakepve.GuestResult{Hang: true}
		}
		s.accounts[in.Tenant] = apapi.AccountState{Digest: in.AccountDigest, HostKeyFingerprint: fp}
		s.ports[in.Tenant] = in.Port
		s.services["sshd."+in.Tenant] = "started"
		return j(0, apapi.AccountPutOutput{Schema: 1, OK: true, Tenant: in.Tenant, AccountDigest: in.AccountDigest,
			HostKeyFingerprint: fp, Changed: []string{apapi.PartAccount}})
	case "account delete":
		var in apapi.TenantInput
		if err := json.Unmarshal(input, &in); err != nil || apapi.ValidateTenantInput(&in) != nil {
			return j(apapi.ExitInvalid, apapi.AccountDeleteOutput{Schema: 1, Stage: "validate", Error: "bad input"})
		}
		_, existed := s.accounts[in.Tenant]
		if f.deleteHalf[in.Tenant] {
			delete(f.deleteHalf, in.Tenant)
			s.services["sshd."+in.Tenant] = "stopped"
			return j(apapi.ExitInternal, apapi.AccountDeleteOutput{Schema: 1, Tenant: in.Tenant, Stage: "internal",
				Error: "the account's processes did not end"})
		}
		delete(s.accounts, in.Tenant)
		delete(s.ports, in.Tenant)
		delete(s.services, "sshd."+in.Tenant)
		return j(0, apapi.AccountDeleteOutput{Schema: 1, OK: true, Tenant: in.Tenant, Existed: existed})
	case "check":
		var in apapi.TenantInput
		if err := json.Unmarshal(input, &in); err != nil || apapi.ValidateTenantInput(&in) != nil {
			return j(apapi.ExitInvalid, apapi.CheckOutput{Schema: 1, Error: "bad input"})
		}
		if _, ok := s.accounts[in.Tenant]; !ok {
			return j(apapi.ExitInvalid, apapi.CheckOutput{Schema: 1, Tenant: in.Tenant, Error: "no such account"})
		}
		r := f.checks[in.Tenant]
		if r == "" {
			r = apapi.CheckPass
		}
		return j(0, apapi.CheckOutput{Schema: 1, Tenant: in.Tenant, Result: r, HostKeyFingerprint: "SHA256:work"})
	case "restart-services":
		// The groups on stdin, or every recorded one without stdin; only
		// those with an intact record (04 §14.8).
		look := map[string]bool{}
		if len(input) > 0 {
			var in apapi.RestartInput
			if err := json.Unmarshal(input, &in); err != nil || apapi.ValidateRestartInput(&in) != nil {
				return j(apapi.ExitInvalid, apapi.RestartOutput{Schema: 1, Error: "bad input"})
			}
			for _, id := range in.Tenants {
				look[id] = true
			}
		} else {
			for id := range s.accounts {
				look[id] = true
			}
		}
		for k := range s.services {
			id, group := strings.CutPrefix(k, "sshd.")
			if group && (!look[id] || s.accounts[id].Digest == "") {
				continue
			}
			s.services[k] = "started"
		}
		return j(0, apapi.RestartOutput{Schema: 1, OK: true, Services: s.services})
	}
	return j(apapi.ExitUsage, map[string]any{"schema": 1, "error": "usage"})
}

// probe is the host-side key exchange: the host key the account's sshd
// presents.
func (f *apFake) probe(_ context.Context, addr string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	h, p, err := net.SplitHostPort(addr)
	if err != nil || h != "10.221.1.2" {
		return "", fmt.Errorf("probe of %s", addr)
	}
	port, _ := strconv.Atoi(p)
	if f.unreachable[port] {
		return "", errors.New("connection refused")
	}
	s := f.stateLocked(apVMID)
	for id, pp := range s.ports {
		if pp == port && s.services["sshd."+id] == "started" {
			if f.wrongKey[port] {
				return "SHA256:someone-else", nil
			}
			return s.accounts[id].HostKeyFingerprint, nil
		}
	}
	return "", errors.New("connection refused")
}

// ---------- environment ----------

// syncBuffer collects the agent's log.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type env struct {
	t *testing.T
	// names is the host's naming family (08 rule 3.5).
	names core.Names
	srv   *fakepve.Server
	pc    *pve.Client
	h     *fakehost.Host
	a     *agent.Agent
	c     *accesspoint.Controller
	sdn   *sdntx.Manager
	g     *apFake
	logs  *syncBuffer
	spec  resources.AccessPointSpec
	gen   int64
	// keys holds the private keys generated for this test (leak checks).
	keys map[string]string
	ctx  context.Context
}

func newEnv(t *testing.T) *env { return newEnvIn(t, core.Claudam) }

// hostSpec is the fixture HostConfig in the env's naming family.
func (e *env) hostSpec() resources.HostConfigSpec { return fixture.HostConfigSpec().InFamily(e.names) }

// newEnvIn builds an env on a host of naming family names: a host set up
// before the rename has the cc names and an access point template of the
// retired recipe 1 (08 rule 3.5).
func newEnvIn(t *testing.T, names core.Names) *env {
	t.Helper()
	srv := fakepve.New(node, "claudam-agent@pve!agent=s3cret")
	srv.TaskDuration = 5 * time.Millisecond
	srv.GuestReadyDelay = 5 * time.Millisecond
	url, fp := srv.Start()
	t.Cleanup(srv.Close)
	pc := pve.New(pve.Config{Endpoint: url, Node: node, TokenID: "claudam-agent@pve!agent", TokenSecret: "s3cret",
		CertFingerprint: fp, RequestTimeout: 5 * time.Second, Poll: 2 * time.Millisecond})
	h := fakehost.New(t, srv)
	ctx := context.Background()
	for _, p := range names.Pools() {
		if err := pc.CreatePool(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	// The access point template as the Template controller leaves it.
	srv.AddVolume("local", fakepve.Volume{VolID: "local:19003/base-19003-disk-0.qcow2", VMID: tplVMID, Size: 4 << 30, Format: "qcow2", Content: "images"})
	srv.AddVM(fakepve.VM{VMID: tplVMID, Name: names.TemplateVMName(fixture.AccessTemplateName), Template: true, Pool: names.PoolTemplate(), Config: map[string]string{
		"description": names.TemplateVMMarker(fixture.AccessTemplateName, core.MarkerRoleAccess), "template": "1", "cores": "1", "memory": "512",
		"scsi0": "local:19003/base-19003-disk-0.qcow2,discard=on,iothread=1,ssd=1,size=4G", "scsihw": "virtio-scsi-single", "agent": "enabled=1"}})
	if err := config.WriteController(config.Paths{Root: h.Root}.ControllerJSON(), config.Controller{ControllerID: "ctl-test", Epoch: 1, Pins: []string{"sha256:" + strings.Repeat("ab", 32)}}); err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, names: names, srv: srv, pc: pc, h: h, logs: &syncBuffer{}, spec: fixture.AccessPointSpec(), keys: map[string]string{}, ctx: ctx}
	e.g = newCcap(srv)
	srv.Guest = e.g.handle
	e.start()
	t.Cleanup(func() { _ = e.a.Close() })
	e.seed()
	return e
}

// start builds the agent as a process start would (in-memory state lost).
func (e *env) start() {
	e.t.Helper()
	ctx := context.Background()
	hc := e.hostSpec()
	y := &config.AgentYAML{Schema: 1, Node: node, HostNumber: 1, PublicAddress: hc.Identity.PublicAddress, WANBridge: "vmbr0", CanaryPort: 9444}
	paths := config.Paths{Root: e.h.Root}
	log := slog.New(slog.NewTextHandler(e.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	a, err := agent.New(ctx, agent.Options{Paths: paths, Identity: y, PVE: e.pc, Host: &host.Host{Paths: paths, Run: e.h}, TaskPoll: 2 * time.Millisecond, Log: log})
	if err != nil {
		e.t.Fatal(err)
	}
	e.a = a
	e.sdn = &sdntx.Manager{Root: paths.Root, Node: node, Identity: a.Identity(), PVE: e.pc, Run: e.h, DB: a.DB, Engine: a.Engine,
		Clock: a.Clock(), Log: a.Log(), Poll: 2 * time.Millisecond}
	e.c = accesspoint.Register(a, &accesspoint.Controller{Run: e.h, Budget: 3, StopTimeout: 5, GuestWait: 2 * time.Second,
		Probe: e.g.probe, SharedPatrol: true, StatusInterval: time.Nanosecond, ProbeInterval: time.Nanosecond, RelayInterval: time.Hour})
	if err := a.Recover(ctx); err != nil {
		e.t.Fatal(err)
	}
	if err := e.sdn.Recover(ctx); err != nil && reconcile.ClassOf(err) != reconcile.ClassInProgress {
		e.t.Fatal(err)
	}
}

func (e *env) restart() {
	e.t.Helper()
	_ = e.a.Close()
	e.start()
}

func (e *env) put(kind, name string, gen int64, spec any) {
	e.t.Helper()
	if err := e.tryPut(kind, name, gen, spec); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) tryPut(kind, name string, gen int64, spec any) error {
	env := fixture.Envelope(kind, name, gen, spec)
	_, err := e.a.PutResource(context.Background(), kind, name, resources.Digest(env.Spec), fixture.EnvelopeBytes(env))
	return err
}

func (e *env) publish(kind, name string, gen int64, phase string, st any) {
	e.t.Helper()
	if err := e.a.DB.Tx(context.Background(), func(tx *sqlite.Tx) error {
		_, err := reconcile.Publish(tx, kind, name, gen, phase, st)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
}

// seed declares the host, the platform VNets, the template, the group the
// account belongs to (delivered, its work VM running) and its two keys.
func (e *env) seed() {
	e.t.Helper()
	ctx := context.Background()
	e.put(resources.KindHostConfig, node, 1, e.hostSpec())
	e.hostReady(true)
	zone, plat := e.names.Zone(), e.names.PlatVNet()
	err := e.sdn.Commit(ctx, sdntx.Change{Owner: reconcile.Owner{Kind: resources.KindHostConfig, Name: node}, VNets: []string{"gwout", plat},
		Writes: []sdntx.Write{
			{Method: http.MethodPost, Path: "zones", Params: pve.Params{"zone": zone, "type": "simple"}},
			{Method: http.MethodPost, Path: "vnets", Params: pve.Params{"vnet": "gwout", "zone": zone, "isolate-ports": 1}},
			{Method: http.MethodPost, Path: "vnets/gwout/subnets", Params: pve.Params{"subnet": "10.200.1.0/24", "type": "subnet", "gateway": "10.200.1.1", "snat": 1}},
			{Method: http.MethodPost, Path: "vnets", Params: pve.Params{"vnet": plat, "zone": zone}},
			{Method: http.MethodPost, Path: "vnets/" + plat + "/subnets", Params: pve.Params{"subnet": "10.221.1.0/24", "type": "subnet", "gateway": "10.221.1.1", "snat": 1}},
		}, Present: []string{"gwout", plat}})
	if err != nil {
		e.t.Fatal(err)
	}
	e.seedDeclarations()
}

// seedDeclarations puts what the control plane would send again after a
// store rebuild.
func (e *env) seedDeclarations() {
	e.t.Helper()
	e.put(resources.KindHostConfig, node, 1, e.hostSpec())
	e.hostReady(true)
	e.templateReady(true)
	e.tenant(fixture.TenantSpec(), true, "running")
	for _, n := range []string{"platkey-" + tid, "aphost-" + tid} {
		e.keySecret(n, 1)
	}
}

func (e *env) templateReady(ok bool) {
	e.t.Helper()
	ts := fixture.AccessTemplateSpec()
	if e.names.Legacy {
		ts.Recipe.Version = apapi.LegacyRecipeVersion
	}
	e.put(resources.KindTemplate, fixture.AccessTemplateName, 1, ts)
	var st resources.TemplateStatus
	st.ObservedGeneration, st.Phase = 1, resources.TemplateReady
	if !ok {
		st.Phase = "Building"
	}
	e.publish(resources.KindTemplate, fixture.AccessTemplateName, 1, st.Phase, st)
}

var tenantGen int64

// tenant declares the fixture group and publishes its status as its own
// controller would.
func (e *env) tenant(s resources.TenantSpec, everReady bool, power string) {
	e.t.Helper()
	tenantGen++
	e.put(resources.KindTenant, tid, tenantGen, s)
	var st resources.TenantStatus
	st.ObservedGeneration, st.Phase, st.EverReady = tenantGen, resources.TenantReady, everReady
	if !everReady {
		st.Phase = resources.TenantProvisioning
	}
	st.Work = &resources.WorkStatus{VMID: s.Work.VMID, Incarnation: s.Work.Incarnation, Power: power}
	e.publish(resources.KindTenant, tid, tenantGen, st.Phase, st)
}

// keySecret stores a freshly generated ed25519 key; it never leaves the
// test process.
func (e *env) keySecret(name string, v int64) {
	e.t.Helper()
	_, k, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		e.t.Fatal(err)
	}
	b, err := ssh.MarshalPrivateKey(k, "")
	if err != nil {
		e.t.Fatal(err)
	}
	key := string(pem.EncodeToMemory(b))
	if old, ok := e.keys[fmt.Sprintf("%s/%d", name, v)]; ok {
		key = old // the same version always has the same content
	}
	e.keys[fmt.Sprintf("%s/%d", name, v)] = key
	body, _ := json.Marshal(map[string]any{"type": resources.SecretSSHPrivateKey, "data": map[string]string{"privateKey": key}})
	if _, err := e.a.PutSecret(context.Background(), name, v, body); err != nil {
		e.t.Fatal(err)
	}
}

// hostKeyFP is the fingerprint the access point's sshd of the fixture
// group presents.
func (e *env) hostKeyFP(v int64) string {
	e.t.Helper()
	fp, err := apapi.HostKeyFingerprint(e.keys[fmt.Sprintf("aphost-%s/%d", tid, v)])
	if err != nil {
		e.t.Fatal(err)
	}
	return fp
}

func (e *env) hostReady(ok bool) {
	e.t.Helper()
	status, reason := resources.CondTrue, resources.ReasonDone
	if !ok {
		status, reason = resources.CondFalse, resources.ReasonInProgress
	}
	var st resources.HostConfigStatus
	st.ObservedGeneration, st.Phase = 1, "Ready"
	for _, c := range []string{resources.CondFirewallConfirmed, resources.CondSDNReady, resources.CondLocalStorageReady,
		resources.CondPoolsReady, resources.CondDataDiskReady} {
		st.Conditions = append(st.Conditions, resources.Condition{Type: c, Class: resources.ClassStep, Status: status, Reason: reason, ObservedGeneration: 1})
	}
	e.publish(resources.KindHostConfig, node, 1, st.Phase, st)
}

// declare puts the current spec as the next generation.
func (e *env) declare() {
	e.t.Helper()
	e.gen++
	e.put(resources.KindAccessPoint, apName, e.gen, e.spec)
}

func (e *env) reconcile() (reconcile.Result, error) {
	return e.c.Reconcile(context.Background(), apName)
}

// converge reconciles until the controller stops asking to come back soon.
func (e *env) converge(n int) reconcile.Result {
	e.t.Helper()
	var r reconcile.Result
	for i := 0; i < n; i++ {
		var err error
		r, err = e.reconcile()
		if err != nil {
			e.t.Fatalf("pass %d: %v", i, err)
		}
		if r.Requeue {
			continue
		}
		if r.RequeueAfter == 0 || r.RequeueAfter >= 30*time.Second {
			return r
		}
		e.srv.WaitIdle(2 * time.Second)
		time.Sleep(10 * time.Millisecond)
	}
	e.t.Fatalf("did not settle in %d passes: %s", n, e.statusJSON())
	return r
}

// until reconciles until ok holds (for passes that keep asking to come
// back soon, such as an account in its backoff).
func (e *env) until(n int, ok func() bool) {
	e.t.Helper()
	for i := 0; i < n; i++ {
		if _, err := e.reconcile(); err != nil {
			e.t.Fatalf("pass %d: %v", i, err)
		}
		if ok() {
			return
		}
		e.srv.WaitIdle(2 * time.Second)
		time.Sleep(10 * time.Millisecond)
	}
	e.t.Fatalf("condition not reached in %d passes: %s", n, e.statusJSON())
}

// patrol runs one patrol round and a pass, as the loop and the queue would.
func (e *env) patrol() {
	e.t.Helper()
	e.c.PatrolOnce(context.Background())
	e.converge(30)
}

func (e *env) status() resources.AccessPointStatus {
	e.t.Helper()
	st, err := e.a.DB.GetStatus(context.Background(), resources.KindAccessPoint, apName)
	if err != nil {
		e.t.Fatal(err)
	}
	var s resources.AccessPointStatus
	if err := json.Unmarshal(st.Body, &s); err != nil {
		e.t.Fatal(err)
	}
	return s
}

func (e *env) statusJSON() string {
	st, err := e.a.DB.GetStatus(context.Background(), resources.KindAccessPoint, apName)
	if err != nil {
		return err.Error()
	}
	return string(st.Body)
}

func (e *env) cond(typ string) resources.Condition {
	for _, c := range e.status().Conditions {
		if c.Type == typ {
			return c
		}
	}
	return resources.Condition{}
}

func (e *env) wantCond(typ, status, reason string) resources.Condition {
	e.t.Helper()
	c := e.cond(typ)
	if c.Status != status || c.Reason != reason {
		e.t.Fatalf("%s = %s/%s, want %s/%s: %s", typ, c.Status, c.Reason, status, reason, e.statusJSON())
	}
	return c
}

func (e *env) wantPhase(phase string) {
	e.t.Helper()
	if st := e.status(); st.Phase != phase || st.ObservedGeneration != e.gen {
		e.t.Fatalf("phase %s gen %d, want %s gen %d: %s", st.Phase, st.ObservedGeneration, phase, e.gen, e.statusJSON())
	}
}

func (e *env) account() resources.AccessAccountState {
	e.t.Helper()
	for _, a := range e.status().Accounts {
		if a.Tenant == tid {
			return a
		}
	}
	e.t.Fatalf("no account of %s: %s", tid, e.statusJSON())
	return resources.AccessAccountState{}
}

func (e *env) wantAccount(state, reason string) resources.AccessAccountState {
	e.t.Helper()
	a := e.account()
	if a.State != state || a.Reason != reason {
		e.t.Fatalf("account %s/%s, want %s/%s: %s", a.State, a.Reason, state, reason, e.statusJSON())
	}
	return a
}

func (e *env) events(code string) int {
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

// eventDetails returns the details of the last event with code.
func (e *env) eventDetails(code string) map[string]any {
	var d map[string]any
	_ = e.a.DB.View(context.Background(), func(tx *sqlite.Tx) error {
		evs, _, err := tx.EventsAfter(0, 1000)
		for _, ev := range evs {
			if ev.Code == code {
				d = nil
				_ = json.Unmarshal(ev.Details, &d)
			}
		}
		return err
	})
	return d
}

func (e *env) vm(vmid int) (fakepve.VM, bool) { return e.srv.GetVM(vmid) }

// apVMs lists the non-template VMs on the node.
func (e *env) apVMs() []int {
	var out []int
	for _, v := range e.srv.VMIDs() {
		if vm, _ := e.vm(v); !vm.Template {
			out = append(out, v)
		}
	}
	return out
}

func (e *env) fwFileExists(vmid int) bool {
	_, err := os.Stat(e.h.Abs(fmt.Sprintf("/etc/pve/firewall/%d.fw", vmid)))
	return err == nil
}

// hooks counts the claudam:ap hooks in nat PREROUTING.
func (e *env) hooks() int {
	n := 0
	for _, l := range e.h.NAT("PREROUTING") {
		if strings.Contains(l, `"`+e.names.AccessNATHookComment()+`"`) && strings.HasSuffix(l, "-j "+e.names.AccessNATChain()) {
			n++
		}
	}
	return n
}

// wantForward checks the chain and its hook are there exactly once, and
// the foreign rule placed by the test is untouched.
func (e *env) wantForward() {
	e.t.Helper()
	id := e.a.Identity()
	want := host.ForwardLines(host.Forward(id, &e.spec, e.names))
	if got := e.h.NAT(e.names.AccessNATChain()); strings.Join(got, "\n") != strings.Join(want, "\n") {
		e.t.Fatalf("%s %q, want %q", e.names.AccessNATChain(), got, want)
	}
	if n := e.hooks(); n != 1 {
		e.t.Fatalf("%d hooks: %q", n, e.h.NAT("PREROUTING"))
	}
}

func (e *env) noForward() {
	e.t.Helper()
	if got := e.h.NAT(e.names.AccessNATChain()); got != nil {
		e.t.Fatalf("%s still there: %q", e.names.AccessNATChain(), got)
	}
	if n := e.hooks(); n != 0 {
		e.t.Fatalf("%d hooks left", n)
	}
}

// foreignNAT puts a rule of someone else into nat PREROUTING.
const foreignRule = `-A PREROUTING -i vmbr0 -p tcp -m tcp --dport 8443 -m comment --comment "someone else" -j DNAT --to-destination 192.168.50.2`

func (e *env) foreignNAT() {
	e.h.AddNATRule("PREROUTING", "-i", "vmbr0", "-p", "tcp", "-m", "tcp", "--dport", "8443", "-m", "comment", "--comment", "someone else",
		"-j", "DNAT", "--to-destination", "192.168.50.2")
}

func (e *env) wantForeignNAT() {
	e.t.Helper()
	for _, l := range e.h.NAT("PREROUTING") {
		if l == foreignRule {
			return
		}
	}
	e.t.Fatalf("foreign rule gone: %q", e.h.NAT("PREROUTING"))
}

func (e *env) crashDuring(pt string, n int) bool {
	e.t.Helper()
	restore := faults.Set(faults.CrashAt(pt, 1))
	defer restore()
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
		e.converge(n)
	}()
	return crashed
}

// iptablesRestores counts the chain writes so far.
func (e *env) iptablesRestores() int {
	n := 0
	for _, c := range e.h.Calls() {
		if strings.HasPrefix(c, "iptables-restore") {
			n++
		}
	}
	return n
}

// fakepveVM is a VM someone else made.
func fakepveVM(vmid int, desc string) fakepve.VM {
	return fakepve.VM{VMID: vmid, Name: "other", Status: "stopped", Config: map[string]string{"description": desc, "cores": "1", "memory": "512"}}
}

func TestMain(m *testing.M) { os.Exit(reasons.Main(m)) }
