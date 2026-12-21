package tenant_test

import (
	"claudam/test/reasons"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"claudam/internal/agent"
	"claudam/internal/agent/config"
	"claudam/internal/agent/controllers/tenant"
	"claudam/internal/agent/executors/host"
	"claudam/internal/agent/executors/pve"
	"claudam/internal/agent/sdntx"
	"claudam/internal/core"
	"claudam/internal/faults"
	"claudam/internal/guest/gwapi"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/internal/resources/fixture"
	"claudam/internal/store/sqlite"
	"claudam/test/fakehost"
	"claudam/test/fakepve"
)

const (
	node   = fixture.Node
	id     = fixture.TenantID
	gwID   = 12007
	workID = 11007
)

// ---------- simulated guests ----------

// guests answers claudam-gw, cloud-init and the work probe the way healthy VMs
// do. verdicts maps a proxy address to the selfcheck verdict of a gateway
// using it (default Pass).
type guests struct {
	mu       sync.Mutex
	applied  map[int]gwapi.ApplyInput
	verdicts map[string]string
	detail   map[string]string
	egress   map[string]string // proxy address → egress IP (default: itself)
	applyErr map[int]int       // exit code of the next apply
	calls    []string
	probeIP  string                    // egress IP the probe reports ("" = the expected one)
	down     map[int]map[string]string // services claudam-gw status reports not started
	// cloudInit is what `cloud-init status` answers; nil means what the
	// clones on pve01 answer: exit 2, only DEPRECATED (07 §2.11).
	cloudInit *fakepve.GuestResult
	creds     map[int]string // username and password claudam-gw apply received, by VMID
	// inst answers the install shell (04 §7.3a); probeMut changes the
	// n-th work probe's answer (1-based).
	inst     *fakepve.InstallSim
	probeN   int
	probeMut func(n int, out map[string]any)
	// probeIn is the last work probe script the agent sent.
	probeIn string
}

var cloudInitR6 = func() string {
	b, err := os.ReadFile("testdata/cloud-init-status-r6.json")
	if err != nil {
		panic(err)
	}
	return string(b)
}()

func newGuests() *guests {
	return &guests{applied: map[int]gwapi.ApplyInput{}, verdicts: map[string]string{}, detail: map[string]string{}, egress: map[string]string{}, applyErr: map[int]int{}, down: map[int]map[string]string{},
		inst: fakepve.NewInstallSim()}
}

// isGWTool: the gateway command at either recipe's path; the calls log
// shows which one was used.
func isGWTool(p string) bool { return p == gwapi.Tool || p == gwapi.LegacyTool }

func (g *guests) handle(vmid int, cmd []string, input []byte) fakepve.GuestResult {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, fmt.Sprintf("%d %s", vmid, strings.Join(cmd, " ")))
	j := func(v any) fakepve.GuestResult {
		b, _ := json.Marshal(v)
		return fakepve.GuestResult{Stdout: string(b)}
	}
	if r, ok := g.inst.Handle(vmid, cmd, input); ok {
		return r
	}
	switch {
	case len(cmd) >= 2 && isGWTool(cmd[0]) && cmd[1] == "apply":
		if code := g.applyErr[vmid]; code != 0 {
			delete(g.applyErr, vmid)
			r := j(gwapi.ApplyOutput{Schema: 1, Stage: "sing-box", Error: "sing-box did not start"})
			r.Exit = code
			return r
		}
		var in gwapi.ApplyInput
		if err := json.Unmarshal(input, &in); err != nil || in.Proxy.Password == "" || in.Egress.MAC == "" || in.Inner.MAC == "" {
			r := j(gwapi.ApplyOutput{Schema: 1, Stage: "validate", Error: "bad input"})
			r.Exit = gwapi.ExitInvalid
			return r
		}
		if g.creds == nil {
			g.creds = map[int]string{}
		}
		g.creds[vmid] = in.Proxy.Username + "/" + in.Proxy.Password
		in.Proxy.Password = ""
		g.applied[vmid] = in
		return j(gwapi.ApplyOutput{Schema: 1, OK: true, ConfigDigest: in.ConfigDigest})
	case len(cmd) >= 2 && isGWTool(cmd[0]) && cmd[1] == "status":
		st := gwapi.StatusOutput{Schema: 1, FilesIntact: true}
		if in, ok := g.applied[vmid]; ok {
			d := in.ConfigDigest
			st.ConfigDigest, st.SecretVersion = &d, in.Proxy.SecretVersion
		}
		st.Services = g.down[vmid]
		return j(st)
	case len(cmd) >= 2 && isGWTool(cmd[0]) && cmd[1] == "selfcheck":
		in, ok := g.applied[vmid]
		if !ok {
			d := gwapi.DetailServiceDown
			return j(gwapi.SelfcheckOutput{Schema: 1, Verdict: gwapi.VerdictLocalFault, Rounds: 2, Detail: &d})
		}
		v := g.verdicts[in.Proxy.Address]
		if v == "" {
			v = gwapi.VerdictPass
		}
		out := gwapi.SelfcheckOutput{Schema: 1, Verdict: v, Rounds: 2}
		if v == gwapi.VerdictPass {
			out.EgressIP = in.Proxy.Address
			if ip := g.egress[in.Proxy.Address]; ip != "" {
				out.EgressIP = ip
			}
		}
		if d := g.detail[in.Proxy.Address]; d != "" {
			out.Detail = &d
		}
		return j(out)
	case len(cmd) >= 2 && isGWTool(cmd[0]) && cmd[1] == "restart-services":
		delete(g.down, vmid)
		return j(gwapi.RestartOutput{Schema: 1, OK: true, Services: map[string]string{"sing-box": "active", "dnsmasq": "active"}})
	case len(cmd) >= 1 && cmd[0] == "cloud-init":
		if g.cloudInit != nil {
			return *g.cloudInit
		}
		return fakepve.GuestResult{Exit: 2, Stdout: cloudInitR6}
	case len(cmd) == 2 && cmd[0] == "/bin/sh" && cmd[1] == "-s":
		ip := g.probeIP
		if ip == "" {
			for _, l := range strings.Split(string(input), "\n") {
				if v, ok := strings.CutPrefix(l, "EXPECT_IP="); ok {
					ip = v
				}
			}
		}
		g.probeIn = string(input)
		// The probe checks ping the way its header says (04 §7.3).
		ping := "pingBlocked"
		if strings.Contains(g.probeIn, "\nPING_ALLOWED=1\n") {
			ping = "pingAllowed"
		}
		checks := map[string]any{}
		for _, c := range []string{"httpByIP", "dnsReal", "aaaaEmpty", "udp", ping, "privateBlocked", "sshd"} {
			checks[c] = map[string]any{"ok": true}
		}
		checks["httpsByName"] = map[string]any{"ok": g.probeIP == "", "ips": []string{ip, ip}}
		out := map[string]any{"schema": 1, "ok": g.probeIP == "", "checks": checks,
			"sshHostKeys": []map[string]string{{"type": "ssh-ed25519", "key": "AAAAC3NzaC1lZDI1NTE5AAAAIHostKey", "fingerprint": "SHA256:x"}}}
		g.probeN++
		if g.probeMut != nil {
			g.probeMut(g.probeN, out)
		}
		return j(out)
	}
	return fakepve.GuestResult{}
}

func (g *guests) count(sub string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := 0
	for _, c := range g.calls {
		if strings.Contains(c, sub) {
			n++
		}
	}
	return n
}

func (g *guests) set(f func(g *guests)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	f(g)
}

// ---------- environment ----------

type env struct {
	t *testing.T
	// names is the host's naming family (08 rule 3.5).
	names core.Names
	srv   *fakepve.Server
	pc    *pve.Client
	h     *fakehost.Host
	a     *agent.Agent
	c     *tenant.Controller
	sdn   *sdntx.Manager
	g     *guests
	dials map[string]error
	spec  resources.TenantSpec
	gen   int64
	// clock, when set, is the agent's clock from the next start; logs
	// is everything the agent logged.
	clock reconcile.Clock
	logs  *lockedBuf
	// gwRecipe, when set, is the fixture gateway template's recipe.
	gwRecipe int
}

// lockedBuf is a buffer the agent's logger and the test share.
type lockedBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func newEnv(t *testing.T) *env { return newEnvIn(t, core.Claudam) }

// hostSpec is the fixture HostConfig in the env's naming family.
func (e *env) hostSpec() resources.HostConfigSpec { return fixture.HostConfigSpec().InFamily(e.names) }

// gwTemplate is the fixture gateway template; on a cc host it is of the
// retired recipe 1, as the templates built before the rename are.
func (e *env) gwTemplate() resources.TemplateSpec {
	s := fixture.GatewayTemplateSpec()
	if e.names.Legacy {
		s.Recipe.Version = gwapi.LegacyRecipeVersion
	}
	if e.gwRecipe != 0 {
		s.Recipe.Version = e.gwRecipe
	}
	return s
}

// newEnvIn builds an env on a host of naming family names: a host set up
// before the rename has the cc names (08 rule 3.5).
func newEnvIn(t *testing.T, names core.Names) *env { return newEnvRecipe(t, names, 0) }

// newEnvRecipe is newEnvIn with the fixture gateway template of recipe
// gwRecipe (0: the fixture's own).
func newEnvRecipe(t *testing.T, names core.Names, gwRecipe int) *env {
	t.Helper()
	srv := fakepve.New(node, "claudam-agent@pve!agent=s3cret")
	srv.TaskDuration = 5 * time.Millisecond
	srv.GuestReadyDelay = 5 * time.Millisecond
	url, fp := srv.Start()
	t.Cleanup(srv.Close)
	pc := pve.New(pve.Config{Endpoint: url, Node: node, TokenID: "claudam-agent@pve!agent", TokenSecret: "s3cret",
		CertFingerprint: fp, RequestTimeout: 5 * time.Second, Poll: 2 * time.Millisecond})
	h := fakehost.New(t, srv)
	srv.AddStorage(fakepve.Storage{ID: "data2", Type: "dir", Path: "/mnt/data2", Content: "images", TotalBytes: 500 << 30, Active: true})
	ctx := context.Background()
	for _, p := range names.Pools() {
		if err := pc.CreatePool(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	// The two templates as the Template controller leaves them.
	gwTpl, workTpl := fixture.GatewayTemplateSpec(), fixture.WorkTemplateSpec()
	srv.AddVolume("local", fakepve.Volume{VolID: "local:19001/base-19001-disk-0.qcow2", VMID: 19001, Size: 2 << 30, Format: "qcow2", Content: "images"})
	srv.AddVM(fakepve.VM{VMID: gwTpl.VMID, Name: names.TemplateVMName("gw-2026.12.1"), Template: true, Pool: names.PoolTemplate(), Config: map[string]string{
		"description": names.TemplateVMMarker("gw-2026.12.1", core.MarkerRoleGateway), "template": "1", "cores": "1", "memory": "512",
		"scsi0": "local:19001/base-19001-disk-0.qcow2,discard=on,iothread=1,ssd=1,size=2G", "scsihw": "virtio-scsi-single", "agent": "enabled=1"}})
	srv.AddVolume("local", fakepve.Volume{VolID: "local:19002/base-19002-disk-0.qcow2", VMID: 19002, Size: 3584 << 20, Format: "qcow2", Content: "images"})
	srv.AddVM(fakepve.VM{VMID: workTpl.VMID, Name: names.TemplateVMName("work-2026.12.1"), Template: true, Pool: names.PoolTemplate(), Config: map[string]string{
		"description": names.TemplateVMMarker("work-2026.12.1", core.MarkerRoleWork), "template": "1", "cores": "2", "memory": "4096",
		"scsi0": "local:19002/base-19002-disk-0.qcow2,discard=on,iothread=1,ssd=1,size=3584M", "scsihw": "virtio-scsi-single", "agent": "enabled=1"}})
	if err := config.WriteController(config.Paths{Root: h.Root}.ControllerJSON(), config.Controller{ControllerID: "ctl-test", Epoch: 1, Pins: []string{"sha256:" + strings.Repeat("ab", 32)}}); err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, names: names, srv: srv, pc: pc, h: h, g: newGuests(), dials: map[string]error{}, spec: fixture.TenantSpec(), logs: &lockedBuf{}, gwRecipe: gwRecipe}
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
	a, err := agent.New(ctx, agent.Options{Paths: paths, Identity: y, PVE: e.pc, Host: &host.Host{Paths: paths, Run: e.h}, TaskPoll: 2 * time.Millisecond,
		Clock: e.clock, Log: slog.New(slog.NewTextHandler(e.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	if err != nil {
		e.t.Fatal(err)
	}
	e.a = a
	e.sdn = &sdntx.Manager{Root: paths.Root, Node: node, Identity: a.Identity(), PVE: e.pc, Run: e.h, DB: a.DB, Engine: a.Engine,
		Clock: a.Clock(), Log: a.Log(), Poll: 2 * time.Millisecond}
	e.c = tenant.Register(a, &tenant.Controller{SDN: e.sdn, Budget: 3, StopTimeout: 5, StatusInterval: time.Nanosecond, SelfcheckInterval: time.Nanosecond,
		Dial: func(_ context.Context, addr string) error {
			if err, ok := e.dials[addr]; ok {
				return err
			}
			return nil
		}})
	if err := a.Recover(ctx); err != nil {
		e.t.Fatal(err)
	}
	// An apply still running after the restart is finished by the next
	// transaction (04 §4.2).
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
	env := fixture.Envelope(kind, name, gen, spec)
	if _, err := e.a.PutResource(context.Background(), kind, name, resources.Digest(env.Spec), fixture.EnvelopeBytes(env)); err != nil {
		e.t.Fatal(err)
	}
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

// seed declares the host, its SDN, the templates and the secrets.
func (e *env) seed() {
	e.t.Helper()
	ctx := context.Background()
	hc := e.hostSpec()
	e.put(resources.KindHostConfig, node, 1, hc)
	e.hostReady(true)
	// Zone and the platform VNets, as the HostConfig SDN section leaves them.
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
	for _, tp := range []struct {
		name string
		spec resources.TemplateSpec
	}{{"gw-2026.12.1", e.gwTemplate()}, {"work-2026.12.1", fixture.WorkTemplateSpec()}} {
		e.put(resources.KindTemplate, tp.name, 1, tp.spec)
		var st resources.TemplateStatus
		st.ObservedGeneration, st.Phase = 1, resources.TemplateReady
		e.publish(resources.KindTemplate, tp.name, 1, resources.TemplateReady, st)
	}
	e.secret("proxy-"+id, 2, "proxy-user", "proxy-pass-2")
	e.workSecret(1)
}

func (e *env) secret(name string, v int64, user, pass string) {
	e.t.Helper()
	b, _ := json.Marshal(map[string]any{"type": resources.SecretProxyCredentials, "data": map[string]string{"username": user, "password": pass}})
	if _, err := e.a.PutSecret(context.Background(), name, v, b); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) workSecret(v int64) {
	e.t.Helper()
	b, _ := json.Marshal(map[string]any{"type": resources.SecretPasswordHash, "data": map[string]string{"hash": fmt.Sprintf("$6$salt%d$fixturehashfixturehash", v)}})
	if _, err := e.a.PutSecret(context.Background(), "workpw-"+id, v, b); err != nil {
		e.t.Fatal(err)
	}
}

// hostReady writes a HostConfig status with the tenant prerequisites.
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
	e.put(resources.KindTenant, id, e.gen, e.spec)
}

func (e *env) reconcile() (reconcile.Result, error) {
	return e.c.Reconcile(context.Background(), id)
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

func (e *env) status() resources.TenantStatus {
	e.t.Helper()
	st, err := e.a.DB.GetStatus(context.Background(), resources.KindTenant, id)
	if err != nil {
		e.t.Fatal(err)
	}
	var s resources.TenantStatus
	if err := json.Unmarshal(st.Body, &s); err != nil {
		e.t.Fatal(err)
	}
	return s
}

func (e *env) statusJSON() string {
	st, err := e.a.DB.GetStatus(context.Background(), resources.KindTenant, id)
	if err != nil {
		return err.Error()
	}
	return string(st.Body)
}

// wantPassDetails checks the details of a True ProxyVerified: the fields
// of 02 §7.2, under the names the control plane reads (status.Passed).
func (e *env) wantPassDetails(proxy string, secretVersion float64, egress string) {
	e.t.Helper()
	c := e.cond(resources.CondProxyVerified)
	var d map[string]any
	_ = json.Unmarshal(c.Details, &d)
	if c.Status != resources.CondTrue || d["proxy"] != proxy || d["secretVersion"] != secretVersion || d["egressIP"] != egress ||
		d["rounds"] == nil || d["verdict"] != gwapi.VerdictPass {
		e.t.Fatalf("ProxyVerified %+v details %s", c, c.Details)
	}
}

func (e *env) cond(typ string) resources.Condition {
	for _, c := range e.status().Conditions {
		if c.Type == typ {
			return c
		}
	}
	return resources.Condition{}
}

func (e *env) wantPhase(phase string) {
	e.t.Helper()
	if st := e.status(); st.Phase != phase || st.ObservedGeneration != e.gen {
		e.t.Fatalf("phase %s gen %d, want %s gen %d: %s", st.Phase, st.ObservedGeneration, phase, e.gen, e.statusJSON())
	}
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

// eventDetails are the details of the last event with code.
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

// allEvents is every event's message and details, for leak checks.
func (e *env) allEvents() string {
	var b strings.Builder
	_ = e.a.DB.View(context.Background(), func(tx *sqlite.Tx) error {
		evs, _, err := tx.EventsAfter(0, 1000)
		for _, ev := range evs {
			b.WriteString(ev.Message + " " + string(ev.Details) + "\n")
		}
		return err
	})
	return b.String()
}

func (e *env) vm(vmid int) (fakepve.VM, bool) { return e.srv.GetVM(vmid) }

var errUnreachable = errors.New("connection refused")

// ---------- tests ----------

// TestProvision walks a tenant from declaration to Ready and checks what
// PVE holds afterwards (04 §5.1, §5.2, §5.5).
func TestProvision(t *testing.T) {
	e := newEnv(t)
	e.declare()
	e.converge(60)
	e.wantPhase(resources.TenantReady)
	st := e.status()
	if !st.EverReady || st.EgressIP != e.spec.Gateway.Proxy.Address || len(st.Work.SSHHostKeys) != 1 || st.Gateway.ConfigDigest == "" ||
		st.Gateway.SecretVersion != 2 || st.Gateway.Power != "running" || st.Work.Power != "running" {
		t.Fatalf("status %s", e.statusJSON())
	}
	for _, c := range st.Conditions {
		if c.Status != resources.CondTrue || c.ObservedGeneration != e.gen {
			t.Fatalf("condition %+v", c)
		}
	}
	// The control plane records the pass from these (02 §7.2); a restart
	// keeps them.
	e.wantPassDetails("1.2.3.161:17842", 2, "1.2.3.161")
	e.restart()
	e.converge(3)
	e.wantPassDetails("1.2.3.161:17842", 2, "1.2.3.161")
	gw, ok := e.vm(gwID)
	if !ok || gw.Config["description"] != core.Claudam.TenantVMMarker(id, "gw", 1) || gw.Pool != core.Claudam.PoolGateway() ||
		!strings.Contains(gw.Config["net0"], "bridge=gwout,firewall=1") || !strings.Contains(gw.Config["net1"], "bridge=tnaB3xQ9,firewall=0") ||
		gw.Config["onboot"] != "1" || gw.Config["startup"] != "order=10" || gw.Config["balloon"] != "0" || gw.Config["protection"] != "0" ||
		!strings.HasPrefix(gw.Config["scsi0"], "data2:12007/") {
		t.Fatalf("gateway %+v", gw)
	}
	work, ok := e.vm(workID)
	if !ok || work.Config["description"] != core.Claudam.DeliveredWorkMarker(id, 1) || !strings.Contains(work.Config["scsi0"], "size=40G") ||
		!strings.Contains(work.Config["scsi0"], "iops_rd=30000") || !strings.Contains(work.Config["scsi0"], "bps_wr_max_length=60") ||
		work.Config["ipconfig0"] != "ip=10.210.0.2/30,gw=10.210.0.1" || work.Config["ciupgrade"] != "0" ||
		!strings.HasPrefix(work.Config["cipassword"], "$6$salt1$") || strings.Contains(work.Config["sshkeys"], " ") ||
		!strings.Contains(work.Config["net0"], "bridge=tnaB3xQ9,firewall=0") {
		t.Fatalf("work %+v", work)
	}
	opts, rules, ok := e.srv.FirewallScope(fmt.Sprintf("vm:%d", gwID))
	if !ok || opts["enable"] != "1" || opts["policy_out"] != "DROP" || opts["ipfilter"] != "1" || len(rules) != 3 ||
		!gatewayRuleOrder(rules) || rules[0]["dest"] != "1.2.3.161" || rules[2]["source"] != "10.221.1.2" {
		t.Fatalf("firewall %v %v", opts, rules)
	}
	// claudam-gw got the MACs PVE generated and the credentials of version 2.
	in := e.g.applied[gwID]
	if in.Egress.MAC == "" || !strings.Contains(gw.Config["net0"], in.Egress.MAC) || in.Proxy.SecretVersion != 2 || in.Relay.Target != "10.210.0.2:22" {
		t.Fatalf("apply input %+v", in)
	}
	// A recipe 2 gateway keeps ping refused (08 rule 5.19).
	if in.ICMP != nil || !strings.Contains(e.g.probeIn, "\nPING_ALLOWED=0\n") {
		t.Fatalf("recipe 2 gateway: icmp %+v, probe %q", in.ICMP, e.g.probeIn[:120])
	}
	if !strings.Contains(strings.Join(e.srv.Bridges(), ","), "tnaB3xQ9") {
		t.Fatalf("bridges %v", e.srv.Bridges())
	}
	// A settled tenant does nothing more.
	before := len(e.srv.Writes())
	e.converge(5)
	if after := len(e.srv.Writes()); after != before {
		t.Fatalf("writes after Ready: %v", e.srv.Writes()[before:])
	}
	if n := e.g.count("selfcheck"); n != 1 {
		t.Fatalf("selfcheck ran %d times", n)
	}
}

// 08 rule 5.19: a gateway cloned from a recipe 3 template lets the work
// VM ping out: claudam-gw gets icmp with the host's public address, the
// VM firewall carries rule 4, and the probe wants ping answered
// (04 §5.5, §6.2, §7.3).
func TestICMPEgressRecipe3(t *testing.T) {
	e := newEnvRecipe(t, core.Claudam, 3)
	e.declare()
	e.converge(60)
	e.wantPhase(resources.TenantReady)
	in := e.g.applied[gwID]
	if in.ICMP == nil || in.ICMP.HostAddress != e.hostSpec().Identity.PublicAddress {
		t.Fatalf("apply input icmp %+v", in.ICMP)
	}
	_, rules, ok := e.srv.FirewallScope(fmt.Sprintf("vm:%d", gwID))
	if !ok || len(rules) != 4 || !gatewayRuleOrder(rules[:3]) || rules[3]["type"] != "out" || rules[3]["proto"] != "icmp" ||
		rules[3]["icmp-type"] != "echo-request" || rules[3]["iface"] != "net0" || rules[3]["dest"] != "" ||
		rules[3]["comment"] != core.Claudam.Mark(tenant.CommentICMP) {
		t.Fatalf("firewall rules %v", rules)
	}
	if !strings.Contains(e.g.probeIn, "\nPING_ALLOWED=1\n") {
		t.Fatalf("probe header %q", e.g.probeIn[:120])
	}
	// Settled: the digests with icmp and rule 4 match what was written.
	before := len(e.srv.Writes())
	applies := e.g.count("claudam-gw apply")
	e.converge(5)
	if after := len(e.srv.Writes()); after != before || e.g.count("claudam-gw apply") != applies {
		t.Fatalf("writes after Ready: %v", e.srv.Writes()[before:])
	}
	// A probe that only reports pingBlocked does not pass on this gateway.
	e.g.set(func(g *guests) {
		g.probeMut = func(_ int, out map[string]any) {
			c := out["checks"].(map[string]any)
			c["pingBlocked"] = c["pingAllowed"]
			delete(c, "pingAllowed")
		}
	})
	rec := e.action(resources.ActionVerify, resources.GenerationPre{Generation: e.gen}, resources.VerifyParams{IncludeWork: true})
	var vr tenant.VerifyResult
	_ = json.Unmarshal(rec.Status.Result, &vr)
	if vr.Work == nil || vr.Work.OK || vr.Work.Checks["pingAllowed"] {
		t.Fatalf("verify includeWork with pingBlocked only: %s", rec.Status.Result)
	}
	if _, ok := vr.Work.Checks["pingBlocked"]; ok {
		t.Fatalf("pingBlocked listed for a recipe 3 gateway: %s", rec.Status.Result)
	}
}

// 08 rule 3.5: on a host set up before the rename (HostConfig zone
// cczone) the agent keeps writing the cc names: VM names, pools, markers,
// the VNet alias, rule comments, and the gateway command of the recipe its
// template was built with.
func TestLegacyHostKeepsOldNames(t *testing.T) {
	e := newEnvIn(t, core.CC)
	e.declare()
	e.converge(60)
	e.wantPhase(resources.TenantReady)
	gw, ok := e.vm(gwID)
	if !ok || gw.Name != core.CC.GatewayVMName(id) || gw.Pool != core.CC.PoolGateway() ||
		gw.Config["description"] != core.CC.TenantVMMarker(id, "gw", 1) || gw.Config["tags"] != core.CC.PoolGateway() {
		t.Fatalf("gateway %s pool %s config %v", gw.Name, gw.Pool, gw.Config)
	}
	work, ok := e.vm(workID)
	if !ok || work.Name != core.CC.WorkVMName(id) || work.Pool != core.CC.PoolWork() ||
		work.Config["description"] != core.CC.DeliveredWorkMarker(id, 1) {
		t.Fatalf("work %s pool %s config %v", work.Name, work.Pool, work.Config)
	}
	objs, err := e.a.PVE.SDNObjects(context.Background(), "vnets", false)
	if err != nil {
		t.Fatal(err)
	}
	alias := ""
	for _, o := range objs {
		if o["vnet"] == e.spec.Network.VNet {
			alias = o["alias"]
		}
	}
	if alias != core.CC.TenantVNetMarker(id) {
		t.Fatalf("VNet alias %q", alias)
	}
	_, rules, _ := e.srv.FirewallScope(fmt.Sprintf("vm:%d", gwID))
	for _, r := range rules {
		if !strings.HasPrefix(r["comment"], "cc:") {
			t.Fatalf("rule comment %q", r["comment"])
		}
	}
	if e.g.count(gwapi.LegacyTool+" apply") == 0 || e.g.count(gwapi.Tool+" ") != 0 {
		t.Fatalf("gateway commands %v", e.g.calls)
	}
	for _, w := range e.srv.Writes() {
		if strings.Contains(w, "claudam") {
			t.Fatalf("write on a cc host names claudam: %s", w)
		}
	}
}

// A delivered work VM keeps its name: the hostname cloud-init took the
// instance id from (07 §2.28). One delivered before the host's names
// changed keeps cc-work-<id> and its tag, in the patrol and when its
// config is written again (08 rule 3.5).
func TestDeliveredWorkVMKeepsOldName(t *testing.T) {
	e := ready(t)
	e.srv.SetVMConfig(workID, "name", core.CC.WorkVMName(id))
	e.srv.SetVMConfig(workID, "tags", core.CC.PoolWork())
	e.srv.SetVMConfig(workID, "description", core.CC.DeliveredWorkMarker(id, 1))
	e.pass()
	e.wantCond(resources.CondConfigInSync, resources.CondTrue, "")
	if n := e.events(resources.EvTenantConfigDrift); n != 0 {
		t.Fatalf("%d drift events", n)
	}
	// A declared change writes the work VM's config again.
	e.spec.Work.DiskLimits.IOPSRead = 12000
	e.declare()
	e.converge(10)
	e.wantPhase(resources.TenantReady)
	work, _ := e.vm(workID)
	if !strings.Contains(work.Config["scsi0"], "iops_rd=12000") {
		t.Fatalf("scsi0 %s", work.Config["scsi0"])
	}
	// The marker may stay in either family's form; both read as delivered.
	if d := work.Config["description"]; work.Config["name"] != core.CC.WorkVMName(id) || work.Config["tags"] != core.CC.PoolWork() ||
		(d != core.Claudam.DeliveredWorkMarker(id, 1) && d != core.CC.DeliveredWorkMarker(id, 1)) {
		t.Fatalf("work VM %s %s %s", work.Config["name"], work.Config["tags"], work.Config["description"])
	}
}

// tickClock's wall time moves on a second each time it is read, so
// conditions stamped at different moments of one pass differ.
type tickClock struct {
	*reconcile.RealClock
	base  time.Time
	reads atomic.Int64
}

func (c *tickClock) Now() time.Time { return c.base.Add(time.Duration(c.reads.Add(1)) * time.Second) }

// 02 §7: a condition's lastTransitionTime is when its status changed. The
// first pass runs the steps one after another and waits on PVE tasks, so
// each step is stamped when it turned True, not when the pass began (R14:
// nine steps of one tenant showed the same second). Later passes keep the
// times.
func TestStepTransitionTimes(t *testing.T) {
	e := newEnv(t)
	e.clock = &tickClock{RealClock: reconcile.NewRealClock(), base: time.Date(2026, 12, 18, 5, 45, 0, 0, time.UTC)}
	e.restart()
	e.declare()
	e.converge(60)
	e.wantPhase(resources.TenantReady)
	times := map[string]string{}
	prev := ""
	for _, s := range resources.TenantSteps {
		c := e.cond(s.Step)
		if c.Status != resources.CondTrue || c.LastTransitionTime <= prev {
			t.Fatalf("%s at %q after %q: %s", s.Step, c.LastTransitionTime, prev, e.statusJSON())
		}
		prev, times[s.Step] = c.LastTransitionTime, c.LastTransitionTime
	}
	e.converge(5)
	for _, s := range resources.TenantSteps {
		if got := e.cond(s.Step).LastTransitionTime; got != times[s.Step] {
			t.Fatalf("%s moved from %s to %s", s.Step, times[s.Step], got)
		}
	}
}

// published reads the status row: the step conditions that are True, the
// phase and the status sequence number.
func (e *env) published() (done int, phase string, seq int64) {
	e.t.Helper()
	row, err := e.a.DB.GetStatus(context.Background(), resources.KindTenant, id)
	if err != nil {
		e.t.Fatal(err)
	}
	var st resources.TenantStatus
	_ = json.Unmarshal(row.Body, &st)
	for _, c := range st.Conditions {
		if c.Class == resources.ClassStep && c.IsTrue() {
			done++
		}
	}
	return done, row.Phase, row.StatusSeq
}

// stepsDoneIn lists the steps a TENANT_STEP_DONE event recorded for gen.
func (e *env) stepsDoneIn(gen int64) []string {
	var out []string
	_ = e.a.DB.View(context.Background(), func(tx *sqlite.Tx) error {
		evs, _, err := tx.EventsAfter(0, 1000)
		for _, ev := range evs {
			var d struct {
				Step       string
				Generation int64
			}
			if ev.Code == resources.EvTenantStepDone && json.Unmarshal(ev.Details, &d) == nil && d.Generation == gen {
				out = append(out, d.Step)
			}
		}
		return err
	})
	return out
}

// 01 §6.2, 08 §7.22: a pass ends once a step is done, so every step shows
// in a published status of its own and the status sequence moves each
// time. Before the first PVE write the published phase is already
// Provisioning: a host action is refused from then on (invariant 11 reads
// the published phase). R14 showed Pending and no step for two minutes.
func TestStatusAfterEveryStep(t *testing.T) {
	e := newEnv(t)
	e.declare()
	before := len(e.srv.Writes())
	if _, err := e.reconcile(); err != nil {
		t.Fatal(err)
	}
	n, phase, seq := e.published()
	if n != 1 || phase != resources.TenantProvisioning || len(e.srv.Writes()) != before ||
		e.cond(resources.CondNetworkReady).Reason != resources.ReasonInProgress {
		t.Fatalf("after the first pass: %d steps, %s, %d writes: %s", n, phase, len(e.srv.Writes())-before, e.statusJSON())
	}
	seen := map[int]bool{n: true}
	for pass := 0; pass < 80 && n < len(resources.TenantSteps); pass++ {
		r, err := e.reconcile()
		if err != nil {
			t.Fatal(err)
		}
		m, _, s := e.published()
		if m > n+1 {
			t.Fatalf("one pass made %d steps visible: %s", m-n, e.statusJSON())
		}
		if m > n && s <= seq {
			t.Fatalf("status sequence %d after %d", s, seq)
		}
		n, seq, seen[m] = m, s, true
		if !r.Requeue {
			e.srv.WaitIdle(2 * time.Second)
			time.Sleep(10 * time.Millisecond)
		}
	}
	for k := 1; k <= len(resources.TenantSteps); k++ {
		if !seen[k] {
			t.Fatalf("no published status with %d steps done", k)
		}
	}
	e.converge(10)
	e.wantPhase(resources.TenantReady)
}

// 02 §6: no new step while a Reboot or UpgradePackages runs. With a pass
// per step this holds between steps: maintenance that starts while the
// gateway is being created stops the steps after it (08 §7.22).
func TestMaintenanceBetweenSteps(t *testing.T) {
	e := newEnv(t)
	setMaint := func(v string) {
		if err := e.a.DB.Tx(context.Background(), func(tx *sqlite.Tx) error {
			return tx.SetMeta(sqlite.MetaMaintenanceAction, v)
		}); err != nil {
			t.Fatal(err)
		}
	}
	restore := faults.Set(func(pt string) {
		if pt == opGwClonePoint {
			setMaint("act-maint")
		}
	})
	e.declare()
	for pass := 0; pass < 6; pass++ {
		if _, err := e.reconcile(); err != nil {
			t.Fatal(err)
		}
	}
	restore()
	if got := e.stepsDoneIn(e.gen); strings.Join(got, ",") != "Admitted,NetworkReady,GatewayCreated" {
		t.Fatalf("steps done with maintenance on: %v", got)
	}
	setMaint("")
	e.converge(60)
	e.wantPhase(resources.TenantReady)
}

// 08 §7.22: a new generation that arrives while a step runs takes effect
// at the next step; the old inputs are not carried through the steps
// after it (they were, to the end of a pass that could take minutes).
func TestNewGenerationBetweenSteps(t *testing.T) {
	e := newEnv(t)
	fired := false
	restore := faults.Set(func(pt string) {
		if pt == opGwClonePoint && !fired {
			fired = true
			e.secret("proxy-"+id, 3, "proxy-user", "proxy-pass-3")
			e.spec.Gateway.Proxy.Address, e.spec.Gateway.Proxy.Port = "1.2.3.170", 20000
			e.spec.Gateway.Proxy.Credentials.Version = 3
			e.declare()
		}
	})
	e.declare()
	e.converge(60)
	restore()
	e.wantPhase(resources.TenantReady)
	if got := e.stepsDoneIn(1); !fired || strings.Join(got, ",") != "Admitted,NetworkReady,GatewayCreated" {
		t.Fatalf("steps done for generation 1: %v (new generation sent: %v)", got, fired)
	}
	if in := e.g.applied[gwID]; in.Proxy.SecretVersion != 3 {
		t.Fatalf("gateway applied with %+v", in.Proxy)
	}
	if st := e.status(); st.ObservedGeneration != 2 || st.EgressIP != "1.2.3.170" {
		t.Fatalf("status %s", e.statusJSON())
	}
}

// opGwClonePoint is where the gateway VM is cloned and the task is done:
// inside GatewayCreated, outside any store transaction.
const opGwClonePoint = "tenant.gw.clone:done"

// otherSpec is a second tenant on the same host.
const other = "bC4yR9"

func otherSpec() resources.TenantSpec {
	s := fixture.TenantSpec()
	s.Slot, s.Network.VNet = 8, "tn"+other
	s.Gateway.VMID, s.Work.VMID = 12008, 11008
	s.Gateway.EgressAddress = "10.200.1.18/24"
	s.Gateway.Proxy.Address = "1.2.3.162"
	s.Gateway.Proxy.Credentials = resources.SecretRef{Name: "proxy-" + other, Version: 1}
	s.Work.RootPasswordHash = resources.SecretRef{Name: "workpw-" + other, Version: 1}
	return s
}

func (e *env) declareOther(gen int64, s resources.TenantSpec) {
	e.t.Helper()
	e.secret("proxy-"+other, 1, "u2", "p2")
	b, _ := json.Marshal(map[string]any{"type": resources.SecretPasswordHash, "data": map[string]string{"hash": "$6$o$otherhashotherhash"}})
	if _, err := e.a.PutSecret(context.Background(), "workpw-"+other, 1, b); err != nil {
		e.t.Fatal(err)
	}
	e.put(resources.KindTenant, other, gen, s)
}

func (e *env) statusOf(name string) resources.TenantStatus {
	e.t.Helper()
	st, err := e.a.DB.GetStatus(context.Background(), resources.KindTenant, name)
	if err != nil {
		e.t.Fatal(err)
	}
	var s resources.TenantStatus
	_ = json.Unmarshal(st.Body, &s)
	return s
}

// crashDuring runs converge with a crash hook at pt and reports whether
// the point was reached.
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

// tenantVMs lists the non-template VMs on the node.
func (e *env) tenantVMs() []int {
	var out []int
	for _, v := range e.srv.VMIDs() {
		if vm, _ := e.vm(v); !vm.Template {
			out = append(out, v)
		}
	}
	return out
}

// A proxy swap redoes exactly GatewayFirewalled, GatewayConfigured and
// ProxyVerified (02 §5): no clone, no work VM call, new rules added before
// the old ones go.
// 04 §7.2: a recoverable error other than a deprecation stops WorkBooted;
// once cloud-init is clean the step completes without a new VM.
func TestCloudInitRecoverableError(t *testing.T) {
	e := newEnv(t)
	e.g.set(func(g *guests) {
		g.cloudInit = &fakepve.GuestResult{Exit: 2, Stdout: strings.Replace(cloudInitR6, `"DEPRECATED": [
        "'user'`, `"WARNING": [
        "'user'`, 1)}
	})
	e.declare()
	for i := 0; i < 40; i++ {
		if _, err := e.reconcile(); err != nil {
			t.Fatal(err)
		}
		e.srv.WaitIdle(time.Second)
		if c := e.cond(resources.CondWorkBooted); c.Reason == "StartFailed" {
			break
		}
	}
	if c := e.cond(resources.CondWorkBooted); c.Status != resources.CondFalse || c.Reason != "StartFailed" ||
		!strings.Contains(c.Message, "recoverable errors WARNING") {
		t.Fatalf("WorkBooted %+v", c)
	}
	// Once cloud-init reports only the deprecation, the step completes on
	// the same VM.
	before := len(e.srv.Writes())
	if !strings.Contains(strings.Join(e.srv.Writes(), "\n"), "/clone") {
		t.Fatalf("no clone among the writes: %v", e.srv.Writes())
	}
	e.g.set(func(g *guests) { g.cloudInit = nil })
	if err := e.a.DB.Tx(context.Background(), func(tx *sqlite.Tx) error {
		return e.a.Engine.ClearFailures(context.Background(), tx, resources.KindTenant, id)
	}); err != nil {
		t.Fatal(err)
	}
	e.converge(60)
	e.wantPhase(resources.TenantReady)
	for _, w := range e.srv.Writes()[before:] {
		if strings.HasSuffix(w, "/clone") || w == "POST /nodes/pve01/qemu" {
			t.Fatalf("a VM was created again: %s", w)
		}
	}
}

// Proxy credentials may hold any characters, but PVE's input-data only
// carries ASCII intact (07 §2.1): the claudam-gw apply JSON escapes the rest, and
// the gateway gets the credentials unchanged through the fake's
// PVE-faithful decoding.
func TestNonASCIIProxyCredentials(t *testing.T) {
	e := newEnv(t)
	const user, pass = "usér", "pässwörd-中文-😀"
	e.secret("proxy-"+id, 3, user, pass)
	e.spec.Gateway.Proxy.Credentials.Version = 3
	e.declare()
	e.converge(60)
	e.wantPhase(resources.TenantReady)
	var got []string
	e.g.set(func(g *guests) {
		for _, c := range g.creds {
			got = append(got, c)
		}
	})
	if len(got) != 1 || got[0] != user+"/"+pass {
		t.Fatalf("gateway received %q", got)
	}
}

func TestProxySwapRedoesThreeSteps(t *testing.T) {
	e := newEnv(t)
	e.declare()
	e.converge(60)
	e.wantPhase(resources.TenantReady)
	workCalls := e.g.count(fmt.Sprintf("%d ", workID))
	before := len(e.srv.Writes())

	e.secret("proxy-"+id, 3, "proxy-user", "proxy-pass-3")
	e.spec.Gateway.Proxy.Address, e.spec.Gateway.Proxy.Port = "1.2.3.170", 20000
	e.spec.Gateway.Proxy.Credentials.Version = 3
	e.declare()
	redo := map[string]bool{}
	for _, c := range e.status().Conditions {
		redo[c.Type] = c.Status != resources.CondTrue
	}
	if _, err := e.reconcile(); err != nil {
		t.Fatal(err)
	}
	e.converge(40)
	e.wantPhase(resources.TenantReady)
	writes := e.srv.Writes()[before:]
	for _, w := range writes {
		if strings.Contains(w, "/clone") || strings.Contains(w, "/resize") || strings.Contains(w, fmt.Sprintf("/qemu/%d/", workID)) {
			t.Fatalf("unexpected write %s", w)
		}
	}
	// Rules: three added on top, then the three old ones deleted.
	var adds, dels []int
	for i, w := range writes {
		if strings.HasPrefix(w, "POST") && strings.HasSuffix(w, "/firewall/rules") {
			adds = append(adds, i)
		}
		if strings.HasPrefix(w, "DELETE") && strings.Contains(w, "/firewall/rules/") {
			dels = append(dels, i)
		}
	}
	if len(adds) != 3 || len(dels) != 3 || adds[2] > dels[0] {
		t.Fatalf("rule writes %v", writes)
	}
	_, rules, _ := e.srv.FirewallScope(fmt.Sprintf("vm:%d", gwID))
	if len(rules) != 3 || !gatewayRuleOrder(rules) || rules[0]["dest"] != "1.2.3.170" || rules[0]["dport"] != "20000" {
		t.Fatalf("rules %v", rules)
	}
	if in := e.g.applied[gwID]; in.Proxy.Address != "1.2.3.170" || in.Proxy.SecretVersion != 3 {
		t.Fatalf("apply %+v", in)
	}
	if st := e.status(); st.EgressIP != "1.2.3.170" || st.Gateway.SecretVersion != 3 || !st.EverReady {
		t.Fatalf("status %s", e.statusJSON())
	}
	e.wantPassDetails("1.2.3.170:20000", 3, "1.2.3.170")
	// Delivered work VM: no Guest Agent call (01 §5.5).
	if n := e.g.count(fmt.Sprintf("%d ", workID)); n != workCalls {
		t.Fatalf("work VM guest calls %d → %d", workCalls, n)
	}
	if n := e.g.count("selfcheck"); n != 2 {
		t.Fatalf("selfcheck ran %d times", n)
	}
}

// A stored pass that is not for the current proxy and credentials version
// gives no details: the control plane then records no pass rather than a
// wrong one (02 §7.2).
func TestPassDetailsOfAnotherProxy(t *testing.T) {
	for name, edit := range map[string]func(d map[string]any){
		"proxy":         func(d map[string]any) { d["proxy"] = "1.2.3.170:17842" },
		"secretVersion": func(d map[string]any) { d["secretVersion"] = 1 },
		"no egressIP":   func(d map[string]any) { delete(d, "egressIP") },
	} {
		t.Run(name, func(t *testing.T) { passDetailsOfAnotherProxy(t, edit) })
	}
}

func passDetailsOfAnotherProxy(t *testing.T, edit func(d map[string]any)) {
	e := newEnv(t)
	e.declare()
	e.converge(60)
	e.wantPhase(resources.TenantReady)
	if err := e.a.DB.Tx(context.Background(), func(tx *sqlite.Tx) error {
		raw, err := tx.Meta("tenant_info:" + id)
		if err != nil {
			return err
		}
		var inf map[string]any
		if err := json.Unmarshal([]byte(raw), &inf); err != nil {
			return err
		}
		d := inf["proxy"].(map[string]any)
		edit(d)
		b, _ := json.Marshal(inf)
		return tx.SetMeta("tenant_info:"+id, string(b))
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.reconcile(); err != nil {
		t.Fatal(err)
	}
	if c := e.cond(resources.CondProxyVerified); c.Status != resources.CondTrue || len(c.Details) != 0 {
		t.Fatalf("ProxyVerified %+v details %s", c, c.Details)
	}
	// The next pass (new credentials) stores and reports its own.
	e.secret("proxy-"+id, 3, "u", "p3")
	e.spec.Gateway.Proxy.Credentials.Version = 3
	e.declare()
	e.converge(40)
	e.wantPhase(resources.TenantReady)
	e.wantPassDetails("1.2.3.161:17842", 3, "1.2.3.161")
}

// A proxy-side verdict blocks the tenant with what the control plane
// needs to swap, is not tested again until the inputs change, and a
// swap continues (01 §8.3).
func TestProxyCheckFailedHeld(t *testing.T) {
	e := newEnv(t)
	e.g.set(func(g *guests) { g.verdicts["1.2.3.161"] = gwapi.VerdictProxyAuthFailed })
	e.declare()
	e.converge(60)
	e.wantPhase(resources.TenantBlocked)
	st := e.status()
	if st.Blocked == nil || st.Blocked.Reason != resources.BlockedProxyCheckFailed || st.Blocked.Step != resources.CondProxyVerified {
		t.Fatalf("blocked %s", e.statusJSON())
	}
	c := e.cond(resources.CondProxyVerified)
	var d map[string]any
	_ = json.Unmarshal(c.Details, &d)
	if c.Reason != "ProxyAuthFailed" || d["proxy"] != "1.2.3.161:17842" || d["secretVersion"] != float64(2) || d["verdict"] != "ProxyAuthFailed" {
		t.Fatalf("condition %+v %v", c, d)
	}
	if e.events(resources.EvTenantProxyCheckFailed) != 1 || e.events(resources.EvTenantBlocked) != 1 {
		t.Fatalf("events")
	}
	// Held: further passes and a restart do not run the check again.
	e.converge(3)
	e.restart()
	e.converge(3)
	if n := e.g.count("selfcheck"); n != 1 {
		t.Fatalf("selfcheck ran %d times", n)
	}
	e.wantPhase(resources.TenantBlocked)
	// A change that redoes no step up to ProxyVerified keeps the status
	// Blocked when adopted.
	e.spec.Work.DiskLimits.IOPSRead = 12000
	e.declare()
	if st := e.status(); st.Phase != resources.TenantBlocked || st.Blocked == nil || st.ObservedGeneration != e.gen {
		t.Fatalf("adopted without redo: %s", e.statusJSON())
	}
	// The control plane swaps the proxy. R7 (07 §2.12): the status
	// published on adoption, before any pass, no longer reports the
	// previous proxy's Blocked against the new generation (01 §4.2).
	e.secret("proxy-"+id, 3, "u", "p3")
	e.spec.Gateway.Proxy.Address, e.spec.Gateway.Proxy.Credentials.Version = "1.2.3.170", 3
	e.declare()
	if st := e.status(); st.Phase != resources.TenantPending || st.Blocked != nil || st.ObservedGeneration != e.gen ||
		e.cond(resources.CondProxyVerified).Reason != resources.ReasonInProgress {
		t.Fatalf("adopted swap: %s", e.statusJSON())
	}
	e.converge(40)
	e.wantPhase(resources.TenantReady)
}

// ConnectFailed is decided from the host (04 §6.5).
func TestTriangleCheck(t *testing.T) {
	proxy := "1.2.3.161:17842"
	for _, tc := range []struct {
		name          string
		proxy, anchor error
		phase, reason string
	}{
		{"host reaches proxy", nil, nil, resources.TenantProvisioning, gwapi.VerdictLocalFault},
		{"proxy down", errUnreachable, nil, resources.TenantBlocked, gwapi.VerdictProxyUnreachable},
		{"host offline", errUnreachable, errUnreachable, resources.TenantProvisioning, gwapi.VerdictHostNetworkFault},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.g.set(func(g *guests) {
				g.verdicts["1.2.3.161"] = gwapi.VerdictProxyUnreachable
				g.detail["1.2.3.161"] = gwapi.DetailConnectFailed
			})
			e.dials[proxy] = tc.proxy
			e.dials["1.1.1.1:443"], e.dials["8.8.8.8:443"] = tc.anchor, tc.anchor
			e.declare()
			for i := 0; i < 30; i++ {
				if _, err := e.reconcile(); err != nil {
					t.Fatal(err)
				}
				e.srv.WaitIdle(time.Second)
				if c := e.cond(resources.CondProxyVerified); c.Reason == tc.reason {
					break
				}
			}
			if c := e.cond(resources.CondProxyVerified); c.Reason != tc.reason {
				t.Fatalf("ProxyVerified %+v", c)
			}
			e.wantPhase(tc.phase)
		})
	}
}

// Two tenants with the same egress IP: the second is EgressDuplicate.
func TestEgressDuplicate(t *testing.T) {
	e := newEnv(t)
	e.declare()
	e.converge(60)
	e.wantPhase(resources.TenantReady)
	// Another proxy that leaves through the same IP.
	e.g.set(func(g *guests) { g.egress["1.2.3.162"] = "1.2.3.161" })
	e.declareOther(1, otherSpec())
	for i := 0; i < 60; i++ {
		if _, err := e.c.Reconcile(context.Background(), other); err != nil {
			t.Fatal(err)
		}
		e.srv.WaitIdle(time.Second)
		if e.statusOf(other).Phase == resources.TenantBlocked {
			break
		}
	}
	st := e.statusOf(other)
	if st.Phase != resources.TenantBlocked || st.Blocked.Reason != resources.BlockedProxyCheckFailed {
		t.Fatalf("other %+v", st)
	}
	for _, c := range st.Conditions {
		if c.Type == resources.CondProxyVerified && c.Reason != gwapi.VerdictEgressDuplicate {
			t.Fatalf("ProxyVerified %+v", c)
		}
	}
}

// One tenant at a time does steps (01 §6.1): the second waits Pending.
func TestProvisioningSlot(t *testing.T) {
	e := newEnv(t)
	// The first tenant stops at its gateway's Guest Agent: still
	// Provisioning, still holding the slot.
	e.srv.GuestReadyDelay = time.Hour
	e.c.GuestWaitGateway = 20 * time.Millisecond
	e.declare()
	for i := 0; i < 20 && e.cond(resources.CondGatewayConfigured).Reason != "GuestAgentTimeout"; i++ {
		if _, err := e.reconcile(); err != nil {
			t.Fatal(err)
		}
		e.srv.WaitIdle(time.Second)
	}
	e.wantPhase(resources.TenantProvisioning)
	e.declareOther(1, otherSpec())
	if _, err := e.c.Reconcile(context.Background(), other); err != nil {
		t.Fatal(err)
	}
	st := e.statusOf(other)
	if st.Phase != resources.TenantPending || !strings.Contains(st.Conditions[0].Message, "slot (held by "+id+")") {
		t.Fatalf("other %+v", st)
	}
	if _, ok := e.vm(12008); ok {
		t.Fatal("the waiting tenant created a VM")
	}
	e.srv.GuestReadyDelay = 5 * time.Millisecond
	e.srv.SetVMStatus(gwID, "running")
	e.c.GuestWaitGateway = time.Minute
	if err := e.a.DB.Tx(context.Background(), func(tx *sqlite.Tx) error {
		return e.a.Engine.ClearFailures(context.Background(), tx, resources.KindTenant, id)
	}); err != nil {
		t.Fatal(err)
	}
	e.converge(60)
	e.wantPhase(resources.TenantReady)
	for i := 0; i < 60 && e.statusOf(other).Phase != resources.TenantReady; i++ {
		if _, err := e.c.Reconcile(context.Background(), other); err != nil {
			t.Fatal(err)
		}
		e.srv.WaitIdle(time.Second)
	}
	if st := e.statusOf(other); st.Phase != resources.TenantReady || st.EgressIP != "1.2.3.162" {
		t.Fatalf("other %+v", st)
	}
}

// R7 (07 §2.12), 04 §4.5: the slot holder keeps the slot while a pass of
// it runs, even when its published phase is still the Pending of the wait.
// With a pass per step (08 §7.22) that is only so before its first step is
// published; the test recreates it by publishing Pending in the middle of
// a pass. Between passes the holder is Provisioning: still held.
func TestProvisioningSlotDuringFirstPass(t *testing.T) {
	e := newEnv(t)
	e.declare()
	e.declareOther(1, otherSpec())
	var st resources.TenantStatus
	e.duringGatewayClone(func() {
		e.publish(resources.KindTenant, id, e.gen, resources.TenantPending,
			resources.TenantStatus{Phase: resources.TenantPending, ObservedGeneration: e.gen})
		if _, err := e.c.Reconcile(context.Background(), other); err != nil {
			t.Fatal(err)
		}
		st = e.statusOf(other)
	})
	if st.Phase != resources.TenantPending || !strings.Contains(st.Conditions[0].Message, "slot (held by "+id+")") {
		t.Fatalf("other %+v", st)
	}
	if _, ok := e.vm(12008); ok {
		t.Fatal("the waiting tenant created a VM")
	}
	e.wantPhase(resources.TenantProvisioning)
	if _, err := e.c.Reconcile(context.Background(), other); err != nil {
		t.Fatal(err)
	}
	if st := e.statusOf(other); st.Phase != resources.TenantPending {
		t.Fatalf("other %+v", st)
	}
}

// duringGatewayClone runs the tenant's passes until it clones its gateway
// and calls f there, while that pass still runs.
func (e *env) duringGatewayClone(f func()) {
	e.t.Helper()
	called := false
	restore := faults.Set(func(pt string) {
		if pt == opGwClonePoint && !called {
			called = true
			f()
		}
	})
	defer restore()
	for i := 0; i < 20 && !called; i++ {
		if _, err := e.reconcile(); err != nil {
			e.t.Fatal(err)
		}
	}
	if !called {
		e.t.Fatal("the tenant did not clone its gateway")
	}
}

// failOther drives the other tenant to Failed: its gateway's claudam-gw apply
// rejects the input (Final, no retries).
func (e *env) failOther() {
	e.t.Helper()
	e.g.set(func(g *guests) { g.applyErr[12008] = gwapi.ExitInvalid })
	e.declareOther(1, otherSpec())
	for i := 0; i < 60 && e.statusOf(other).Phase != resources.TenantFailed; i++ {
		if _, err := e.c.Reconcile(context.Background(), other); err != nil {
			e.t.Fatal(err)
		}
		e.srv.WaitIdle(time.Second)
	}
	if st := e.statusOf(other); st.Phase != resources.TenantFailed {
		e.t.Fatalf("other %+v", st)
	}
}

// R7 (07 §2.12): a tenant out of retries that finds the slot taken stays
// Failed; only Retry or new inputs make it try again.
func TestFailedTenantWaitsFailed(t *testing.T) {
	e := newEnv(t)
	e.failOther()
	before := e.statusOf(other)
	want, _ := before.Cond(resources.CondGatewayConfigured)
	e.declare()
	e.duringGatewayClone(func() {
		if _, err := e.c.Reconcile(context.Background(), other); err != nil {
			t.Fatal(err)
		}
	})
	st := e.statusOf(other)
	if c, _ := st.Cond(resources.CondGatewayConfigured); st.Phase != resources.TenantFailed || !reflect.DeepEqual(c, want) {
		t.Fatalf("other %+v", st)
	}
}

// R7 (07 §2.12): with two tenants out of retries the agent idles. Releasing
// the slot woke every tenant, the releaser included, so the two took the
// slot, failed and released it in turn without pause.
func TestFailedTenantsIdle(t *testing.T) {
	e := newEnv(t)
	e.failOther()
	e.g.set(func(g *guests) { g.applyErr[gwID] = gwapi.ExitInvalid })
	e.declare()
	e.converge(60)
	e.wantPhase(resources.TenantFailed)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.a.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	time.Sleep(300 * time.Millisecond) // the passes Run starts with
	n0 := e.srv.RequestCount()
	time.Sleep(time.Second)
	if n := e.srv.RequestCount() - n0; n > 20 {
		t.Fatalf("%d PVE requests in a second", n)
	}
	for _, n := range []string{id, other} {
		if st := e.statusOf(n); st.Phase != resources.TenantFailed {
			t.Fatalf("%s %+v", n, st)
		}
	}
}

// Prerequisites missing: Pending with the reason on the step that needs it.
func TestPrerequisites(t *testing.T) {
	e := newEnv(t)
	e.hostReady(false)
	e.declare()
	e.converge(3)
	e.wantPhase(resources.TenantPending)
	if c := e.cond(resources.CondAdmitted); c.Reason != resources.ReasonWaitingForHost {
		t.Fatalf("Admitted %+v", c)
	}
	e.hostReady(true)
	e.spec.Gateway.Proxy.Credentials.Version = 9 // not delivered yet
	e.declare()
	e.converge(3)
	e.wantPhase(resources.TenantPending)
	if c := e.cond(resources.CondGatewayConfigured); c.Reason != "WaitingForSecret" {
		t.Fatalf("GatewayConfigured %+v", c)
	}
	if len(e.tenantVMs()) != 0 {
		t.Fatalf("VMs created while waiting: %v", e.tenantVMs())
	}
	e.secret("proxy-"+id, 9, "u", "p9")
	e.converge(60)
	e.wantPhase(resources.TenantReady)
}

// Not enough capacity: Blocked, re-evaluated every 5 minutes.
func (e *env) online(cpus string) {
	e.t.Helper()
	if err := os.WriteFile(e.h.Abs("/sys/devices/system/cpu/online"), []byte(cpus+"\n"), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func TestInsufficientCapacity(t *testing.T) {
	e := newEnv(t)
	// Two CPUs online on the host (capacity reads the host, 04 §4.5).
	e.online("0-1")
	e.declare()
	r := e.converge(5)
	e.wantPhase(resources.TenantBlocked)
	if st := e.status(); st.Blocked.Reason != resources.BlockedInsufficientCapacity || e.cond(resources.CondAdmitted).Reason != "InsufficientCPU" {
		t.Fatalf("status %s", e.statusJSON())
	}
	if r.RequeueAfter != resources.CapacityRecheck {
		t.Fatalf("requeue %v", r)
	}
	e.online("0-31")
	e.converge(60)
	e.wantPhase(resources.TenantReady)
}

// A VM created by hand counts in the admission: the tenant waits Blocked
// and continues once the VM is gone (06 M6 「准入」).
func TestAdmissionCountsManualVM(t *testing.T) {
	e := newEnv(t)
	e.srv.AddVM(fakepve.VM{VMID: 500, Name: "manual", Status: "running", Config: map[string]string{"cores": "2", "memory": "126000"}})
	e.declare()
	r := e.converge(5)
	e.wantPhase(resources.TenantBlocked)
	if e.cond(resources.CondAdmitted).Reason != "InsufficientMemory" || r.RequeueAfter != resources.CapacityRecheck {
		t.Fatalf("status %s, requeue %v", e.statusJSON(), r)
	}
	e.srv.RemoveVM(500)
	e.converge(60)
	e.wantPhase(resources.TenantReady)
}

// A VM without our marker on the tenant's VMID is never touched.
func TestOwnershipConflict(t *testing.T) {
	e := newEnv(t)
	e.srv.AddVM(fakepve.VM{VMID: gwID, Name: "someone", Config: map[string]string{"description": "hand made"}})
	e.declare()
	e.converge(20)
	e.wantPhase(resources.TenantBlocked)
	if st := e.status(); st.Blocked.Reason != resources.BlockedOwnershipConflict || st.Blocked.Step != resources.CondGatewayCreated {
		t.Fatalf("status %s", e.statusJSON())
	}
	if vm, _ := e.vm(gwID); vm.Config["description"] != "hand made" {
		t.Fatalf("foreign VM changed: %+v", vm)
	}
	// Deleting the tenant leaves it alone too.
	e.spec.State = resources.StateAbsent
	e.declare()
	e.converge(20)
	e.wantPhase(resources.TenantDeleted)
	if _, ok := e.vm(gwID); !ok {
		t.Fatal("foreign VM deleted")
	}
}

// Apply failures count against the budget; Retry (scope Steps) resumes.
func TestApplyFailureBudget(t *testing.T) {
	e := newEnv(t)
	e.c.Budget = 2
	e.g.set(func(g *guests) { g.applyErr[gwID] = gwapi.ExitSingBox })
	e.declare()
	for i := 0; i < 40; i++ {
		if _, err := e.reconcile(); err != nil {
			t.Fatal(err)
		}
		e.srv.WaitIdle(time.Second)
		if c := e.cond(resources.CondGatewayConfigured); c.Reason == "ServiceFailed" {
			break
		}
	}
	if c := e.cond(resources.CondGatewayConfigured); c.Reason != "ServiceFailed" || c.Status != resources.CondFalse {
		t.Fatalf("GatewayConfigured %+v", c)
	}
	// The next attempt (after the backoff) succeeds.
	if err := e.a.DB.Tx(context.Background(), func(tx *sqlite.Tx) error {
		return e.a.Engine.ClearFailures(context.Background(), tx, resources.KindTenant, id)
	}); err != nil {
		t.Fatal(err)
	}
	e.converge(60)
	e.wantPhase(resources.TenantReady)
}

func (e *env) fwFileExists(vmid int) bool {
	_, err := os.Stat(e.h.Abs(fmt.Sprintf("/etc/pve/firewall/%d.fw", vmid)))
	return err == nil
}

// Deleting a tenant removes both VMs, their firewall files and the VNet
// (04 §4.6) and counts once against the delete quota.
func TestDelete(t *testing.T) {
	e := newEnv(t)
	e.declare()
	e.converge(60)
	e.wantPhase(resources.TenantReady)
	if !e.fwFileExists(gwID) {
		t.Fatal("no firewall file for the gateway")
	}
	e.spec.State = resources.StateAbsent
	e.declare()
	e.converge(30)
	e.wantPhase(resources.TenantDeleted)
	if vms := e.tenantVMs(); len(vms) != 0 {
		t.Fatalf("VMs left: %v", vms)
	}
	if e.fwFileExists(gwID) {
		t.Fatal("firewall file left")
	}
	if vols := e.srv.Volumes("data2"); len(vols) != 0 {
		t.Fatalf("volumes left: %v", vols)
	}
	if strings.Contains(strings.Join(e.srv.SDNVNets(), ","), "tnaB3xQ9") || strings.Contains(strings.Join(e.srv.Bridges(), ","), "tnaB3xQ9") {
		t.Fatalf("VNet left: %v %v", e.srv.SDNVNets(), e.srv.Bridges())
	}
	if q := e.a.DeleteQuotaView(context.Background()); q.UsedInWindow != 1 {
		t.Fatalf("quota %+v", q)
	}
	if e.events(resources.EvTenantDeleted) != 1 {
		t.Fatal("no TENANT_DELETED")
	}
	// Redoing is a no-op and does not count again.
	e.restart()
	e.converge(5)
	e.wantPhase(resources.TenantDeleted)
	if q := e.a.DeleteQuotaView(context.Background()); q.UsedInWindow != 1 {
		t.Fatalf("quota %+v", q)
	}
}

// Something that is not a VM NIC on the tenant's VNet bridge (a
// container's veth): deleting the VNet leaves the bridge in the kernel
// (07 §2.31), the tenant is Blocked with BridgeNotRemoved and nothing is
// reloaded again; once it is gone one more apply removes the bridge and
// the delete finishes (04 §4.2, §4.6 step 8).
func TestDeleteBridgeNotRemoved(t *testing.T) {
	e := newEnv(t)
	e.declare()
	e.converge(60)
	e.wantPhase(resources.TenantReady)
	vnet := e.spec.Network.VNet
	e.srv.AddPort(vnet, "veth555i0")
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
	e.spec.State = resources.StateAbsent
	e.declare()
	e.converge(30)
	st := e.status()
	if st.Phase != resources.TenantBlocked || st.Blocked == nil || st.Blocked.Reason != resources.BlockedBridgeNotRemoved || st.Blocked.Step != "Delete" {
		t.Fatalf("status %+v", st)
	}
	if slices.Contains(e.srv.SDNVNets(), vnet) || !slices.Contains(e.srv.Bridges(), vnet) {
		t.Fatalf("VNets %v, bridges %v", e.srv.SDNVNets(), e.srv.Bridges())
	}
	e.converge(10)
	if n := applies(); n != 1 {
		t.Fatalf("%d SDN applies, want the VNet's delete only", n)
	}
	e.srv.RemovePort(vnet, "veth555i0")
	e.converge(30)
	e.wantPhase(resources.TenantDeleted)
	if slices.Contains(e.srv.Bridges(), vnet) {
		t.Fatalf("bridges %v", e.srv.Bridges())
	}
	if n := applies(); n != 2 {
		t.Fatalf("%d SDN applies, want one more to remove the bridge", n)
	}
}

// A delete step that keeps failing (07 §2.20: the SDN dry-run refused)
// turns Failed after the budget and stays there without counting further
// failures; the stored error is the one that used the budget up. Retry
// (scope Steps) runs the flow again and it finishes.
func TestDeleteFailedBudget(t *testing.T) {
	e := newEnv(t)
	e.declare()
	e.converge(60)
	e.wantPhase(resources.TenantReady)
	refuse := atomic.Bool{}
	refuse.Store(true)
	e.srv.InterfacesDiffHook = func(d string) string {
		if refuse.Load() {
			return d + "@@ -90,0 +91 @@\n+\tpost-up ip link set vmbr0 down\n"
		}
		return d
	}
	e.spec.State = resources.StateAbsent
	e.declare()
	streak := func() (int, string) {
		var n int
		var last string
		if err := e.a.DB.View(context.Background(), func(tx *sqlite.Tx) error {
			st, err := tx.GetStep(resources.KindTenant, id, "Delete")
			n, last = st.FailStreak, st.LastError
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return n, last
	}
	for i := 0; i < 40 && e.status().Phase != resources.TenantFailed; i++ {
		_, _ = e.reconcile()
		e.srv.WaitIdle(time.Second)
	}
	e.wantPhase(resources.TenantFailed)
	n, last := streak()
	if n != 3 || !strings.Contains(last, `naming "vmbr0"`) || strings.Contains(last, "delete failed") {
		t.Fatalf("streak %d %q", n, last)
	}
	for i := 0; i < 5; i++ {
		_, _ = e.reconcile()
	}
	if n2, last2 := streak(); n2 != n || last2 != last {
		t.Fatalf("after more passes: %d %q", n2, last2)
	}
	e.wantPhase(resources.TenantFailed)
	// status.failed says why (02 §4.2); the event carries step and reason
	// but not the error text (02 §8).
	f := e.status().Failed
	if f == nil || f.Step != "Delete" || f.Reason != "ApplyFailed" || !strings.Contains(f.Message, `naming "vmbr0"`) ||
		strings.Contains(f.Message, "delete failed") || f.Since == "" {
		t.Fatalf("failed %s", e.statusJSON())
	}
	d := e.eventDetails(resources.EvTenantStepFailed)
	if d["step"] != "Delete" || d["reason"] != "ApplyFailed" || e.events(resources.EvTenantStepFailed) != 1 {
		t.Fatalf("event %v", d)
	}
	since := f.Since
	time.Sleep(1100 * time.Millisecond) // past the RFC 3339 second
	_, _ = e.reconcile()
	if f := e.status().Failed; f == nil || f.Since != since {
		t.Fatalf("since moved: %s", e.statusJSON())
	}
	refuse.Store(false)
	if err := e.a.DB.Tx(context.Background(), func(tx *sqlite.Tx) error {
		return e.a.Engine.ClearFailures(context.Background(), tx, resources.KindTenant, id)
	}); err != nil {
		t.Fatal(err)
	}
	e.converge(30)
	e.wantPhase(resources.TenantDeleted)
	if slices.Contains(e.srv.SDNVNets(), "tnaB3xQ9") {
		t.Fatal("VNet left")
	}
	if e.status().Failed != nil {
		t.Fatalf("failed after the delete: %s", e.statusJSON())
	}
}

// status.failed.message and the stored error never carry the group's
// secret values, even when the error quotes one (02 §4.2).
func TestDeleteFailedScrubsSecrets(t *testing.T) {
	e := newEnv(t)
	e.declare()
	e.converge(60)
	e.srv.InterfacesDiffHook = func(d string) string {
		return d + "@@ -90,0 +91 @@\n+\tpost-up echo proxy-user:proxy-pass-2 > /dev/null; ip link set vmbr0 down\n"
	}
	e.spec.State = resources.StateAbsent
	e.declare()
	for i := 0; i < 40 && e.status().Phase != resources.TenantFailed; i++ {
		_, _ = e.reconcile()
		e.srv.WaitIdle(time.Second)
	}
	e.wantPhase(resources.TenantFailed)
	f := e.status().Failed
	if f == nil || !strings.Contains(f.Message, "echo ***:*** >") {
		t.Fatalf("failed %s", e.statusJSON())
	}
	var last string
	if err := e.a.DB.View(context.Background(), func(tx *sqlite.Tx) error {
		st, err := tx.GetStep(resources.KindTenant, id, "Delete")
		last = st.LastError
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, where := range []string{e.statusJSON(), last, e.allEvents()} {
		if strings.Contains(where, "proxy-pass-2") || strings.Contains(where, "proxy-user") {
			t.Fatalf("secret in %q", where)
		}
	}
}

// Over the hourly quota the delete is held until a grant, even after the
// window passes (01 §4.5).
func TestDeleteQuota(t *testing.T) {
	e := newEnv(t)
	e.declare()
	e.converge(60)
	if err := e.a.DB.Tx(context.Background(), func(tx *sqlite.Tx) error {
		for i := 0; i < 3; i++ {
			if err := tx.AddDeleteGuard(sqlite.DeleteGuardRow{AtMono: int64(e.a.Clock().Mono()), Tenant: "x", Kind: "delete"}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	e.spec.State = resources.StateAbsent
	e.declare()
	e.converge(5)
	e.wantPhase(resources.TenantBlocked)
	if st := e.status(); st.Blocked.Reason != resources.BlockedDeleteQuotaExceeded {
		t.Fatalf("status %s", e.statusJSON())
	}
	if len(e.tenantVMs()) != 2 || e.events(resources.EvDeleteQuotaExceeded) != 1 {
		t.Fatalf("VMs %v, events %d", e.tenantVMs(), e.events(resources.EvDeleteQuotaExceeded))
	}
	// The window passing does not release it.
	if err := e.a.DB.Tx(context.Background(), func(tx *sqlite.Tx) error { return tx.PruneDeleteGuard("9999") }); err != nil {
		t.Fatal(err)
	}
	e.converge(5)
	e.wantPhase(resources.TenantBlocked)
	if e.events(resources.EvDeleteQuotaExceeded) != 1 {
		t.Fatal("event repeated")
	}
	grant := func(tenant string) {
		t.Helper()
		if err := e.a.DB.Tx(context.Background(), func(tx *sqlite.Tx) error {
			return tx.AddDeleteGrant(agent.NewDeleteGrant(e.a.Clock(), 3600, 1, tenant))
		}); err != nil {
			t.Fatal(err)
		}
	}
	// A grant for another tenant (Retry on that one) does not help.
	grant("zZ9yY8")
	e.converge(5)
	e.wantPhase(resources.TenantBlocked)
	// A grant made before an agent restart lapses (05 §3.4).
	grant(id)
	e.restart()
	e.converge(5)
	e.wantPhase(resources.TenantBlocked)
	// Retry with scope DeleteQuota on this tenant grants one operation.
	grant(id)
	e.converge(30)
	e.wantPhase(resources.TenantDeleted)
	if q := e.a.DeleteQuotaView(context.Background()); q.GrantRemaining != 0 {
		t.Fatalf("grant not used: %+v", q)
	}
}

// Incarnations: a new gateway incarnation rebuilds the gateway without
// the quota; a new work incarnation reinstalls the work VM through the
// quota and runs its first boot and probe again (01 §10.6).
func TestIncarnations(t *testing.T) {
	e := newEnv(t)
	e.declare()
	e.converge(60)
	e.spec.Gateway.Incarnation = 2
	e.declare()
	e.converge(60)
	e.wantPhase(resources.TenantReady)
	if gw, _ := e.vm(gwID); gw.Config["description"] != core.Claudam.TenantVMMarker(id, "gw", 2) {
		t.Fatalf("gateway %+v", gw)
	}
	if q := e.a.DeleteQuotaView(context.Background()); q.UsedInWindow != 0 {
		t.Fatalf("gateway rebuild counted: %+v", q)
	}
	probes := e.g.count("/bin/sh -s")
	e.workSecret(2)
	e.spec.Work.Incarnation, e.spec.Work.RootPasswordHash.Version = 2, 2
	e.declare()
	e.converge(60)
	e.wantPhase(resources.TenantReady)
	work, _ := e.vm(workID)
	if work.Config["description"] != core.Claudam.DeliveredWorkMarker(id, 2) || !strings.HasPrefix(work.Config["cipassword"], "$6$salt2$") {
		t.Fatalf("work %+v", work)
	}
	if q := e.a.DeleteQuotaView(context.Background()); q.UsedInWindow != 1 {
		t.Fatalf("reinstall not counted: %+v", q)
	}
	if n := e.g.count("/bin/sh -s"); n != probes+1 {
		t.Fatalf("probes %d → %d", probes, n)
	}
	// A newer incarnation than declared is never touched.
	e.srv.SetVMConfig(workID, "description", core.Claudam.TenantVMMarker(id, "work", 5))
	e.spec.Work.Incarnation = 3
	e.workSecret(3)
	e.spec.Work.RootPasswordHash.Version = 3
	e.declare()
	e.converge(20)
	if st := e.status(); st.Phase != resources.TenantBlocked || st.Blocked.Reason != resources.BlockedOwnershipConflict {
		t.Fatalf("status %s", e.statusJSON())
	}
}

// Crash at each fault point of each operation (04 §4.5): after a
// restart the tenant converges to the same result with nothing doubled.
func TestCrashPoints(t *testing.T) {
	var points []string
	for _, op := range []string{"tenant.gw.clone", "tenant.gw.config", "tenant.gw.fw", "tenant.gw.start", "tenant.gw.apply",
		"tenant.work.clone", "tenant.work.resize", "tenant.work.config", "tenant.work.start", "tenant.work.mark", "sdn.lock", "sdn.write", "sdn.apply"} {
		for _, p := range []string{"pre", "sent", "tracked", "done"} {
			points = append(points, op+":"+p)
		}
	}
	points = withoutTracked(points, "tenant.gw.config", "tenant.gw.fw", "tenant.gw.apply", "tenant.work.config", "tenant.work.mark", "sdn.lock", "sdn.write")
	points = append(points, "tenant.gw.selfcheck:pre", "tenant.gw.selfcheck:done", "tenant.work.probe:pre", "tenant.work.probe:done")
	for _, pt := range points {
		t.Run(pt, func(t *testing.T) {
			e := newEnv(t)
			e.declare()
			if !e.crashDuring(pt, 60) {
				t.Fatalf("point %s never reached", pt)
			}
			e.restart()
			e.converge(60)
			e.wantPhase(resources.TenantReady)
			if vms := e.tenantVMs(); len(vms) != 2 {
				t.Fatalf("VMs %v", vms)
			}
			if _, rules, _ := e.srv.FirewallScope(fmt.Sprintf("vm:%d", gwID)); len(rules) != 3 {
				t.Fatalf("rules %v", rules)
			}
			if n := strings.Count(strings.Join(e.srv.Writes(), "\n"), "/clone"); n != 2 {
				t.Fatalf("%d clones", n)
			}
			if vm, _ := e.vm(workID); vm.Config["description"] != core.Claudam.DeliveredWorkMarker(id, 1) {
				t.Fatalf("work marker %q", vm.Config["description"])
			}
		})
	}
}

// Crash at each fault point of the delete flow (04 §4.6).
func TestDeleteCrashPoints(t *testing.T) {
	var points []string
	for _, op := range []string{"tenant.del.stop", "tenant.del.work", "tenant.del.gw", "tenant.del.fwfile", "sdn.lock", "sdn.write", "sdn.apply"} {
		for _, p := range []string{"pre", "sent", "tracked", "done"} {
			points = append(points, op+":"+p)
		}
	}
	points = withoutTracked(points, "tenant.del.fwfile", "sdn.lock", "sdn.write")
	for _, pt := range points {
		t.Run(pt, func(t *testing.T) {
			e := newEnv(t)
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
			if vms := e.tenantVMs(); len(vms) != 0 {
				t.Fatalf("VMs %v", vms)
			}
			if q := e.a.DeleteQuotaView(context.Background()); q.UsedInWindow != 1 {
				t.Fatalf("quota %+v", q)
			}
		})
	}
}

// withoutTracked drops the :tracked point of synchronous operations: they
// return no task, so there is nothing to track (04 §4.1).
func withoutTracked(points []string, sync ...string) []string {
	var out []string
	for _, p := range points {
		op, at, _ := strings.Cut(p, ":")
		if at == "tracked" && contains(sync, op) {
			continue
		}
		out = append(out, p)
	}
	return out
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// gatewayRuleOrder checks the gateway rules are in the declared order. PVE
// puts every new rule at position 0 (07 §2.9), so writing them in forward
// order would reverse them.
func gatewayRuleOrder(rules []map[string]string) bool {
	want := []string{tenant.CommentProxyTCP, tenant.CommentProxyUDP, tenant.CommentRelay}
	if len(rules) != len(want) {
		return false
	}
	for i, r := range rules {
		if r["comment"] != core.Claudam.Mark(want[i]) && r["comment"] != core.CC.Mark(want[i]) {
			return false
		}
	}
	return true
}

// stepDone lists the steps of the TENANT_STEP_DONE events, in order.
func (e *env) stepDone() []string {
	e.t.Helper()
	var out []string
	_ = e.a.DB.View(context.Background(), func(tx *sqlite.Tx) error {
		evs, _, err := tx.EventsAfter(0, 1000)
		for _, ev := range evs {
			if ev.Code != resources.EvTenantStepDone {
				continue
			}
			var d struct {
				Step string `json:"step"`
			}
			_ = json.Unmarshal(ev.Details, &d)
			out = append(out, d.Step)
		}
		return err
	})
	return out
}

// TENANT_STEP_DONE (02 §8): once per step as it becomes done, nine for a
// provisioning; none while the tenant stays Ready; three for a proxy swap.
func TestStepDoneEvents(t *testing.T) {
	e := newEnv(t)
	e.declare()
	e.converge(60)
	e.wantPhase(resources.TenantReady)
	var all []string
	for _, s := range resources.TenantSteps {
		all = append(all, s.Step)
	}
	if got := e.stepDone(); !slices.Equal(got, all) {
		t.Fatalf("provisioning: %v", got)
	}
	e.converge(5)
	if got := e.stepDone(); len(got) != len(all) {
		t.Fatalf("idle passes added events: %v", got[len(all):])
	}
	e.secret("proxy-"+id, 3, "proxy-user", "proxy-pass-3")
	e.spec.Gateway.Proxy.Address, e.spec.Gateway.Proxy.Port = "1.2.3.170", 20000
	e.spec.Gateway.Proxy.Credentials.Version = 3
	e.declare()
	e.converge(40)
	e.wantPhase(resources.TenantReady)
	want := []string{resources.CondGatewayFirewalled, resources.CondGatewayConfigured, resources.CondProxyVerified}
	if got := e.stepDone(); !slices.Equal(got[len(all):], want) {
		t.Fatalf("swap: %v", got[len(all):])
	}
}

// reconcileUntil reconciles until ok holds on the status.
func (e *env) reconcileUntil(what string, ok func(resources.TenantStatus) bool) resources.TenantStatus {
	e.t.Helper()
	for i := 0; i < 40; i++ {
		if _, err := e.reconcile(); err != nil {
			e.t.Fatal(err)
		}
		if st := e.status(); ok(st) {
			return st
		}
		e.srv.WaitIdle(time.Second)
	}
	e.t.Fatalf("%s: %s", what, e.statusJSON())
	return resources.TenantStatus{}
}

// TestWaitingOnBusyVM follows 04 §4.1 (R12 step 1, R7 step 7): while a VM
// is locked or has someone else's task, the wait is visible in
// status.waiting for the steps, the health pass and the delete; past the
// overdue limit it is flagged and recorded once, and its end is recorded.
func TestWaitingOnBusyVM(t *testing.T) {
	e := newEnv(t)
	e.c.WaitOverdue = 300 * time.Millisecond
	e.declare()
	e.converge(60)
	e.wantPhase(resources.TenantReady)
	if st := e.status(); st.Waiting != nil {
		t.Fatalf("waiting while idle: %+v", st.Waiting)
	}
	consoleOf := func(w *resources.WaitingInfo, vmid int) bool {
		return w != nil && w.VMID == vmid && w.Foreign && len(w.Tasks) == 1 && w.Tasks[0].Type == resources.ConsoleTaskType &&
			w.Tasks[0].User == "root@pam" && strings.Contains(w.Message, "a console is open") && w.Since != ""
	}

	// Health: the gateway's console is open; its conditions are kept and
	// the wait is shown.
	console := e.srv.OpenConsole(gwID)
	st := e.reconcileUntil("health wait", func(st resources.TenantStatus) bool { return st.Waiting != nil })
	if w := st.Waiting; w.Step != resources.WaitingHealth || !consoleOf(w, gwID) || w.Overdue {
		t.Fatalf("health wait %+v", w)
	}
	since := st.Waiting.Since
	time.Sleep(400 * time.Millisecond)
	st = e.reconcileUntil("overdue", func(st resources.TenantStatus) bool { return st.Waiting != nil && st.Waiting.Overdue })
	if st.Waiting.Since != since || e.events(resources.EvTenantVMBusy) != 1 {
		t.Fatalf("overdue wait %+v, %d events", st.Waiting, e.events(resources.EvTenantVMBusy))
	}
	e.reconcileUntil("still overdue", func(st resources.TenantStatus) bool { return st.Waiting != nil && st.Waiting.Overdue })
	if n := e.events(resources.EvTenantVMBusy); n != 1 {
		t.Fatalf("%d TENANT_VM_BUSY events, want 1", n)
	}
	e.srv.CloseConsole(console)
	e.reconcileUntil("wait over", func(st resources.TenantStatus) bool { return st.Waiting == nil })
	if n := e.events(resources.EvTenantVMBusyCleared); n != 1 {
		t.Fatalf("%d TENANT_VM_BUSY_CLEARED events, want 1", n)
	}

	// Steps: a reinstall of the work VM waits for its console; the step
	// condition says why and carries the busy VM.
	console = e.srv.OpenConsole(workID)
	e.workSecret(2)
	e.spec.Work.Incarnation, e.spec.Work.RootPasswordHash.Version = 2, 2
	e.declare()
	st = e.reconcileUntil("step wait", func(st resources.TenantStatus) bool {
		return st.ObservedGeneration == e.gen && st.Waiting != nil && st.Waiting.Step != resources.WaitingHealth
	})
	if w := st.Waiting; !consoleOf(w, workID) {
		t.Fatalf("step wait %+v", w)
	}
	cd := e.cond(st.Waiting.Step)
	var d struct {
		Busy resources.VMBusy `json:"busy"`
	}
	if err := json.Unmarshal(cd.Details, &d); err != nil || cd.Reason != resources.ReasonInProgress || d.Busy.VMID != workID ||
		cd.Message != st.Waiting.Message {
		t.Fatalf("step condition %+v", cd)
	}
	if work, _ := e.vm(workID); work.Config["description"] != core.Claudam.DeliveredWorkMarker(id, 1) {
		t.Fatal("work VM touched while its console was open")
	}
	e.srv.CloseConsole(console)
	e.converge(60)
	e.wantPhase(resources.TenantReady)
	if st := e.status(); st.Waiting != nil {
		t.Fatalf("waiting after the reinstall: %+v", st.Waiting)
	}

	// Delete: it had no conditions at all while waiting (R12 step 1).
	console = e.srv.OpenConsole(workID)
	e.spec.State = resources.StateAbsent
	e.declare()
	st = e.reconcileUntil("delete wait", func(st resources.TenantStatus) bool {
		return st.ObservedGeneration == e.gen && st.Waiting != nil
	})
	if w := st.Waiting; w.Step != resources.WaitingDelete || !consoleOf(w, workID) {
		t.Fatalf("delete wait %+v", w)
	}
	e.srv.CloseConsole(console)
	e.converge(30)
	e.wantPhase(resources.TenantDeleted)
	if st := e.status(); st.Waiting != nil {
		t.Fatalf("waiting after the delete: %+v", st.Waiting)
	}
}

// reseed puts back what the control plane resends to a new store (03
// §3.5): HostConfig, templates, secrets and the tenant at its generation.
func (e *env) reseed() {
	e.t.Helper()
	e.put(resources.KindHostConfig, node, 1, fixture.HostConfigSpec())
	e.hostReady(true)
	for _, tp := range []struct {
		name string
		spec resources.TemplateSpec
	}{{"gw-2026.12.1", fixture.GatewayTemplateSpec()}, {"work-2026.12.1", fixture.WorkTemplateSpec()}} {
		e.put(resources.KindTemplate, tp.name, 1, tp.spec)
		var st resources.TemplateStatus
		st.ObservedGeneration, st.Phase = 1, resources.TemplateReady
		e.publish(resources.KindTemplate, tp.name, 1, resources.TemplateReady, st)
	}
	e.secret("proxy-"+id, 2, "proxy-user", "proxy-pass-2")
	e.workSecret(1)
	e.put(resources.KindTenant, id, e.gen, e.spec)
}

// The delivery of the work VM is kept on PVE (04 §7.4): after the local
// store is lost the tenant is adopted as delivered and the work VM's Guest
// Agent is not called again; a delivery recorded only locally (an agent
// from before the marker) is written to the marker on the next pass.
func TestDeliveredSurvivesStoreLoss(t *testing.T) {
	e := newEnv(t)
	e.declare()
	e.converge(60)
	e.wantPhase(resources.TenantReady)
	plain := core.Claudam.TenantVMMarker(id, core.MarkerRoleWork, 1)
	want := plain + ";delivered=1"
	desc := func() string {
		vm, ok := e.vm(workID)
		if !ok {
			t.Fatal("work VM is gone")
		}
		return vm.Config["description"]
	}
	if d := desc(); d != want {
		t.Fatalf("work marker after delivery %q, want %q", d, want)
	}

	// Delivered by an agent from before the marker.
	e.srv.SetVMConfig(workID, "description", plain)
	e.restart()
	e.converge(60)
	e.wantPhase(resources.TenantReady)
	if d := desc(); d != want {
		t.Fatalf("work marker not written for an earlier delivery: %q", d)
	}

	// The local store is lost.
	_ = e.a.Close()
	db := config.Paths{Root: e.h.Root}.DB()
	for _, f := range []string{db, db + "-wal", db + "-shm"} {
		if err := os.Remove(f); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	e.start()
	e.reseed()
	calls := e.srv.GuestAgentCalls(workID)
	e.converge(80)
	e.wantPhase(resources.TenantReady)
	if n := e.srv.GuestAgentCalls(workID) - calls; n != 0 {
		t.Fatalf("%d Guest Agent calls to the delivered work VM after the store was lost", n)
	}
	st := e.status()
	if !st.EverReady || st.Work == nil || st.Work.Incarnation != 1 {
		t.Fatalf("adopted status %s", e.statusJSON())
	}
	if d := desc(); d != want {
		t.Fatalf("work marker after adoption %q", d)
	}
	for _, typ := range []string{resources.CondWorkCreated, resources.CondWorkBooted, resources.CondWorkVerified} {
		if c := e.cond(typ); c.Status != resources.CondTrue {
			t.Fatalf("%s after adoption: %+v", typ, c)
		}
	}
}

func TestMain(m *testing.M) { os.Exit(reasons.Main(m)) }
