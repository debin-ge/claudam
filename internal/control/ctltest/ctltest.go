// Package ctltest builds a control plane on a throwaway PostgreSQL for
// tests: hosts that look enrolled and schedulable, a proxy pool, and an
// agent stand-in that acknowledges deliveries and reports tenant status
// the way the sync loop would.
package ctltest

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"claudam/internal/agent/vault"
	"claudam/internal/control/accesspoint"
	"claudam/internal/control/keys"
	"claudam/internal/control/proxies"
	"claudam/internal/control/scheduler"
	"claudam/internal/control/software"
	"claudam/internal/control/status"
	"claudam/internal/control/tenants"
	"claudam/internal/resources"
	"claudam/internal/resources/fixture"
	"claudam/internal/store/pg"
	"claudam/internal/store/pg/pgtest"
	"claudam/internal/version"
)

// ServiceDomain is the environment's CLAUDAM_SERVICE_DOMAIN.
const ServiceDomain = "claudam.example"

// Env is one control plane.
type Env struct {
	T       testing.TB
	Ctx     context.Context
	DB      *pg.DB
	Keys    *keys.Dir
	Vault   *vault.Vault
	Sched   *scheduler.Scheduler
	Tenants *tenants.Service
	Status  *status.Deriver
	// Routes is the service route table, kept by Tenants and Status.
	Routes *tenants.Routes
	// AccessPoints changes access points; APChanged counts the status
	// mirror's AccessPointChanged calls per host.
	AccessPoints *accesspoint.Service
	APChanged    map[string]int

	mu    sync.Mutex
	wall  bool
	now   time.Time
	seq   map[string]int64
	kicks map[string]int
}

// New builds an environment. maxSwaps and breaker are the proxy limits.
func New(t testing.TB, maxSwaps, breaker int) *Env {
	t.Helper()
	ctx := context.Background()
	db, err := pg.Open(ctx, pgtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	k, _, err := keys.Ensure(t.TempDir(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.InitInstance(ctx, k.Instance.ControllerID, k.Instance.Epoch); err != nil {
		t.Fatal(err)
	}
	// The shipped meridian asks for a port, and with it for a gateway template
	// that serves ports on every host. Tests that are about that put the port
	// in themselves (PutSoftware).
	for _, q := range []string{`UPDATE software_items SET revision = 1, script = 'echo meridian', verify = 'true' WHERE name = 'meridian'`,
		`UPDATE software_revisions SET last_revision = 1 WHERE name = 'meridian'`} {
		if _, err := db.Pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	e := &Env{T: t, Ctx: ctx, DB: db, Keys: k, Vault: k.Master, now: time.Now().UTC(), seq: map[string]int64{}, kicks: map[string]int{},
		APChanged: map[string]int{}}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	kick := func(h string) { e.mu.Lock(); e.kicks[h]++; e.mu.Unlock() }
	e.Routes = &tenants.Routes{DB: db, Vault: k.Master, Log: log}
	if err := e.Routes.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	e.Status = &status.Deriver{Routes: e.Routes, DB: db, Vault: k.Master, Log: log, Kick: kick, MaxSwaps: maxSwaps, Breaker: breaker, Now: e.Now,
		AccessPointChanged: func(h string) { e.mu.Lock(); e.APChanged[h]++; e.mu.Unlock() }}
	e.AccessPoints = &accesspoint.Service{DB: db, Vault: k.Master, Kick: kick}
	e.Sched = &scheduler.Scheduler{DB: db, Vault: k.Master, Log: log, Kick: kick, Now: e.Now, ServiceDomain: ServiceDomain}
	e.Tenants = &tenants.Service{DB: db, Vault: k.Master, Log: log, Kick: kick, Now: e.Now, ServiceDomain: ServiceDomain, Routes: e.Routes}
	return e
}

// Attach completes e, which has the parts of a control plane the test
// assembled itself (DB, Keys, Vault, Sched, Tenants, Status, AccessPoints),
// so that the helpers here play its hosts. The time is the real one, and
// Advance does nothing.
func Attach(t testing.TB, e *Env) *Env {
	e.T, e.Ctx, e.wall = t, context.Background(), true
	e.seq, e.kicks, e.APChanged = map[string]int64{}, map[string]int{}, map[string]int{}
	return e
}

// Now is the environment's wall clock.
func (e *Env) Now() time.Time {
	if e.wall {
		return time.Now()
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.now
}

// Advance moves the clock.
func (e *Env) Advance(d time.Duration) {
	e.mu.Lock()
	e.now = e.now.Add(d)
	e.mu.Unlock()
}

// Capacity of a host as the agent reports it.
type Capacity struct {
	Cores, MemMiB, DiskGiB int64
}

// AddHost registers a schedulable host: Ready, agent online at the
// current schema, default templates, firewall Confirmed, capacity
// reported.
func (e *Env) AddHost(name string, number int, c Capacity) {
	e.T.Helper()
	ctx := e.Ctx
	must := func(err error) {
		e.T.Helper()
		if err != nil {
			e.T.Fatal(err)
		}
	}
	must(e.DB.AddHost(ctx, pg.Host{Name: name, HostNumber: number, Address: fmt.Sprintf("203.0.113.%d", 120+number), Phase: "Ready"}, "sha256:pin"))
	must(e.DB.UpdateAgentInfo(ctx, name, "1.0.0", version.SchemaRevision, "boot-1"))
	must(e.DB.AdoptStoreID(ctx, name, "store-"+name))
	_, err := e.DB.Pool.Exec(ctx, `UPDATE agents SET last_contact_at = $2 WHERE host = $1`, name, e.Now())
	must(err)
	must(e.DB.SetDefaultTemplates(ctx, name, GatewayTemplate, "work-2026.12.1"))
	spec := fixture.HostConfigSpec()
	spec.Identity.Node, spec.Identity.HostNumber = name, number
	b, err := resources.Canonicalize(spec)
	must(err)
	var gen int64
	must(e.DB.Tx(ctx, func(tx pgx.Tx) error {
		gen, _, err = pg.PutResource(ctx, tx, name, resources.KindHostConfig, name, b, nil)
		return err
	}))
	must(e.DB.MarkDelivered(ctx, name, resources.KindHostConfig, name, gen))
	rep, _ := json.Marshal(resources.CapacityReport{CPU: resources.CapacityCPU{LimitCores: c.Cores},
		Memory:  resources.CapacityMemory{LimitMiB: c.MemMiB},
		Storage: map[string]resources.CapacityStorage{"local": {LimitGiB: c.DiskGiB}}})
	st := resources.HostConfigStatus{CommonStatus: resources.CommonStatus{ObservedGeneration: gen, Phase: resources.HostReady, Conditions: []resources.Condition{}},
		Firewall: resources.FirewallStatus{State: resources.FirewallConfirmed}, Capacity: rep,
		Agent: resources.AgentStatus{Version: "1.0.0", SchemaRevision: version.SchemaRevision, State: resources.AgentRunning, LastConfirmed: "1.0.0"}}
	e.report(name, resources.KindHostConfig, name, gen, resources.HostReady, st)
}

// PutHostConfig declares the host's HostConfig with these bytes and marks
// it delivered. The status is not touched.
func (e *Env) PutHostConfig(name string, spec []byte) {
	e.T.Helper()
	var gen int64
	if err := e.DB.Tx(e.Ctx, func(tx pgx.Tx) error {
		var err error
		gen, _, err = pg.PutResource(e.Ctx, tx, name, resources.KindHostConfig, name, spec, nil)
		return err
	}); err != nil {
		e.T.Fatal(err)
	}
	if err := e.DB.MarkDelivered(e.Ctx, name, resources.KindHostConfig, name, gen); err != nil {
		e.T.Fatal(err)
	}
}

// SetHostCapacity changes what the agent reports.
func (e *Env) SetHostCapacity(name string, c Capacity) {
	e.T.Helper()
	st, err := e.DB.GetStatus(e.Ctx, name, resources.KindHostConfig, name)
	if err != nil {
		e.T.Fatal(err)
	}
	var hs resources.HostConfigStatus
	_ = json.Unmarshal(st.Status, &hs)
	hs.Capacity, _ = json.Marshal(resources.CapacityReport{CPU: resources.CapacityCPU{LimitCores: c.Cores},
		Memory:  resources.CapacityMemory{LimitMiB: c.MemMiB},
		Storage: map[string]resources.CapacityStorage{"local": {LimitGiB: c.DiskGiB}}})
	e.report(name, resources.KindHostConfig, name, st.ObservedGeneration, st.Phase, hs)
}

// AddProxies imports n proxies 1.2.3.<first..>:1080 and returns their
// ids.
func (e *Env) AddProxies(first, n int) []int64 {
	e.T.Helper()
	var entries []proxies.Entry
	for i := range n {
		entries = append(entries, proxies.Entry{Line: i + 1, Address: fmt.Sprintf("1.2.3.%d", first+i), Port: 1080, Username: "u", Password: "p-test"})
	}
	if _, _, err := proxies.Import(e.Ctx, e.DB, e.Vault, entries); err != nil {
		e.T.Fatal(err)
	}
	var ids []int64
	for i := range n {
		var id int64
		if err := e.DB.Pool.QueryRow(e.Ctx, `SELECT id FROM proxies WHERE host(address) = $1 AND port = 1080`, fmt.Sprintf("1.2.3.%d", first+i)).Scan(&id); err != nil {
			e.T.Fatal(err)
		}
		ids = append(ids, id)
	}
	return ids
}

// Deliver acknowledges every undelivered resource of host at its current
// generation, as the sync loop does after the agent accepted it.
func (e *Env) Deliver(host string) {
	e.T.Helper()
	list, err := e.DB.Undelivered(e.Ctx, host)
	if err != nil {
		e.T.Fatal(err)
	}
	for _, r := range list {
		if err := e.DB.MarkDelivered(e.Ctx, host, r.Kind, r.Name, r.Generation); err != nil {
			e.T.Fatal(err)
		}
		e.Status.OnDelivered(e.Ctx, host, r.Kind, r.Name, r.Generation)
	}
}

// Report is one tenant status from the agent.
type Report struct {
	VerifiedMeridian bool
	Generation       int64 // 0 = the current generation
	Phase            string
	EverReady        bool
	Blocked          string
	// ProxyVerified: nil = absent. Its generation defaults to the
	// report's.
	ProxyVerified *resources.Condition
	// FailedStep is a step condition False with this reason.
	FailedStep string
	// Steps are the types of step conditions that are True.
	Steps []string
	// Health are health conditions, in the agent's order.
	Health []resources.Condition
	// WorkHostKeys are status.work.sshHostKeys; WorkIncarnation is
	// status.work.incarnation (0 = the declared one). Without keys there is
	// no status.work.
	WorkHostKeys    []string
	WorkIncarnation int64
}

// Gen is the current generation of a tenant.
func (e *Env) Gen(id string) int64 {
	e.T.Helper()
	t, err := tenants.Get(e.Ctx, e.DB.Pool, id)
	if err != nil || t.Host == nil {
		e.T.Fatalf("tenant %s: %v", id, err)
	}
	r, err := e.DB.GetResource(e.Ctx, *t.Host, resources.KindTenant, id)
	if err != nil {
		e.T.Fatal(err)
	}
	return r.Generation
}

// ReportTenant stores a tenant status as the agent would send it.
func (e *Env) ReportTenant(id string, r Report) {
	e.T.Helper()
	t, err := tenants.Get(e.Ctx, e.DB.Pool, id)
	if err != nil || t.Host == nil {
		e.T.Fatalf("tenant %s: %v", id, err)
	}
	gen := r.Generation
	if gen == 0 {
		gen = e.Gen(id)
	}
	st := resources.TenantStatus{CommonStatus: resources.CommonStatus{ObservedGeneration: gen, Phase: r.Phase, Conditions: []resources.Condition{}},
		EverReady: r.EverReady}
	if r.Blocked != "" {
		st.Blocked = &resources.BlockedInfo{Reason: r.Blocked, Step: "GatewayCreated"}
	}
	if pv := r.ProxyVerified; pv != nil {
		c := *pv
		c.Type, c.Class = resources.CondProxyVerified, resources.ClassStep
		if c.ObservedGeneration == 0 {
			c.ObservedGeneration = gen
		}
		st.Conditions = append(st.Conditions, c)
	}
	if r.FailedStep != "" {
		st.Conditions = append(st.Conditions, resources.Condition{Type: resources.CondGatewayCreated, Class: resources.ClassStep,
			Status: resources.CondFalse, Reason: r.FailedStep, ObservedGeneration: gen})
	}
	for _, typ := range r.Steps {
		st.Conditions = append(st.Conditions, resources.Condition{Type: typ, Class: resources.ClassStep, Status: resources.CondTrue, ObservedGeneration: gen})
	}
	for _, c := range r.Health {
		c.Class, c.ObservedGeneration = resources.ClassHealth, gen
		st.Conditions = append(st.Conditions, c)
	}
	if len(r.WorkHostKeys) > 0 {
		inc := r.WorkIncarnation
		if inc == 0 {
			inc = e.Spec(id).Work.Incarnation
		}
		st.Work = &resources.WorkStatus{Incarnation: inc, SSHHostKeys: r.WorkHostKeys}
	}
	if r.VerifiedMeridian {
		w := e.Spec(id).Work
		if st.Work == nil {
			st.Work = &resources.WorkStatus{Incarnation: w.Incarnation}
		}
		for _, it := range w.Software {
			st.Work.Software = append(st.Work.Software, resources.SoftwareProgress{Name: it.Name, Revision: it.Revision, State: resources.SoftwareDone})
		}
		st.Conditions = append(st.Conditions, resources.Condition{Type: resources.CondWorkSoftwareInstalled, Class: resources.ClassStep, ObservedGeneration: gen, Status: resources.CondTrue})
	}
	e.report(*t.Host, resources.KindTenant, id, gen, r.Phase, st)
}

// ReportTenantStatus mirrors a tenant status given as raw JSON on the
// current generation, the way an agent newer than this control plane
// sends it: fields and conditions the types here do not know included.
func (e *Env) ReportTenantStatus(id, phase string, status json.RawMessage) {
	e.T.Helper()
	t, err := tenants.Get(e.Ctx, e.DB.Pool, id)
	if err != nil || t.Host == nil {
		e.T.Fatalf("tenant %s: %v", id, err)
	}
	e.report(*t.Host, resources.KindTenant, id, e.Gen(id), phase, status)
}

// AddAccessTemplate declares a Present Access template on host and marks
// it delivered.
func (e *Env) AddAccessTemplate(host, name string, number int) {
	e.T.Helper()
	spec := fixture.AccessTemplateSpec()
	spec.VMID = number*10000 + 9003
	spec.BuildAddress = fmt.Sprintf("10.200.%d.9/24", number)
	b, err := resources.Canonicalize(spec)
	if err != nil {
		e.T.Fatal(err)
	}
	var gen int64
	if err := e.DB.Tx(e.Ctx, func(tx pgx.Tx) error {
		gen, _, err = pg.PutResource(e.Ctx, tx, host, resources.KindTemplate, name, b, nil)
		return err
	}); err != nil {
		e.T.Fatal(err)
	}
	if err := e.DB.MarkDelivered(e.Ctx, host, resources.KindTemplate, name, gen); err != nil {
		e.T.Fatal(err)
	}
}

// AddGatewayTemplate declares a Present Gateway template of recipe on host
// and marks it delivered. AddHost's default gateway template is only a
// name; tests that look at its recipe declare it with this.
func (e *Env) AddGatewayTemplate(host, name string, number, recipe int) {
	e.T.Helper()
	spec := fixture.GatewayTemplateSpec()
	spec.VMID = number*10000 + 9000 + recipe
	spec.BuildAddress = fmt.Sprintf("10.200.%d.%d/24", number, 2+recipe)
	spec.Recipe.Version = recipe
	b, err := resources.Canonicalize(spec)
	if err != nil {
		e.T.Fatal(err)
	}
	var gen int64
	if err := e.DB.Tx(e.Ctx, func(tx pgx.Tx) error {
		gen, _, err = pg.PutResource(e.Ctx, tx, host, resources.KindTemplate, name, b, nil)
		return err
	}); err != nil {
		e.T.Fatal(err)
	}
	if err := e.DB.MarkDelivered(e.Ctx, host, resources.KindTemplate, name, gen); err != nil {
		e.T.Fatal(err)
	}
}

// GatewayTemplate is the default gateway template name of every host.
const GatewayTemplate = "gw-2026.12.1"

// CreateAccessPoint declares the Access template fixture.AccessTemplateName
// on host and sets up the host's access point with it.
func (e *Env) CreateAccessPoint(host string, number int) tenants.AccessPoint {
	e.T.Helper()
	e.AddAccessTemplate(host, fixture.AccessTemplateName, number)
	if _, err := e.AccessPoints.Patch(e.Ctx, host, []byte(`{"template":"`+fixture.AccessTemplateName+`"}`), MergeTop); err != nil {
		e.T.Fatal(err)
	}
	return e.AccessPoint(host)
}

// MergeTop is a merge patch for flat patches: it replaces doc's top-level
// fields with the patch's.
func MergeTop(doc, patch []byte) ([]byte, error) {
	var d, p map[string]json.RawMessage
	if err := json.Unmarshal(doc, &d); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(patch, &p); err != nil {
		return nil, err
	}
	maps.Copy(d, p)
	return json.Marshal(d)
}

// AccessPoint reads the host's access point that is not purged.
func (e *Env) AccessPoint(host string) tenants.AccessPoint {
	e.T.Helper()
	ap, err := tenants.LiveAccessPoint(e.Ctx, e.DB.Pool, host)
	if err != nil {
		e.T.Fatalf("access point of %s: %v", host, err)
	}
	return ap
}

// ReportAccessPoint stores an AccessPoint status for the host's access
// point at its current generation, as the agent would send it.
func (e *Env) ReportAccessPoint(host string, st resources.AccessPointStatus) {
	e.T.Helper()
	ap := e.AccessPoint(host)
	st.ObservedGeneration = ap.Generation
	if st.Conditions == nil {
		st.Conditions = []resources.Condition{}
	}
	if st.Accounts == nil {
		st.Accounts = []resources.AccessAccountState{}
	}
	e.report(host, resources.KindAccessPoint, ap.Name, ap.Generation, st.Phase, st)
}

// SetAgentRevision sets the schema revision the host's agent reports.
func (e *Env) SetAgentRevision(host string, rev int) {
	e.T.Helper()
	if _, err := e.DB.Pool.Exec(e.Ctx, `UPDATE agents SET schema_revision = $2 WHERE host = $1`, host, rev); err != nil {
		e.T.Fatal(err)
	}
}

// SetAgentStatus replaces the agent section of the host's HostConfig
// status (version, revision, upgrade state).
func (e *Env) SetAgentStatus(host string, a resources.AgentStatus) {
	e.T.Helper()
	st, err := e.DB.GetStatus(e.Ctx, host, resources.KindHostConfig, host)
	if err != nil {
		e.T.Fatal(err)
	}
	var hs resources.HostConfigStatus
	if err := json.Unmarshal(st.Status, &hs); err != nil {
		e.T.Fatal(err)
	}
	hs.Agent = a
	e.report(host, resources.KindHostConfig, host, st.ObservedGeneration, st.Phase, hs)
}

// PutSoftware creates or replaces an install item with a 600 s timeout.
func (e *Env) PutSoftware(name, script, verify string) software.Item {
	e.T.Helper()
	var it software.Item
	if err := e.DB.Tx(e.Ctx, func(tx pgx.Tx) error {
		var err error
		it, _, err = software.Put(e.Ctx, tx, name, software.Input{Script: script, Verify: verify})
		return err
	}); err != nil {
		e.T.Fatal(err)
	}
	return it
}

// DeleteSoftware deletes an install item.
func (e *Env) DeleteSoftware(name string) {
	e.T.Helper()
	if err := e.DB.Tx(e.Ctx, func(tx pgx.Tx) error {
		_, _, err := software.Delete(e.Ctx, tx, name)
		return err
	}); err != nil {
		e.T.Fatal(err)
	}
}

// NoSoftware deletes every install item, for tenants without any.
func (e *Env) NoSoftware() {
	e.T.Helper()
	e.Exec(`DELETE FROM software_items`)
}

// OrderSoftware sets the install order.
func (e *Env) OrderSoftware(names ...string) {
	e.T.Helper()
	if err := e.DB.Tx(e.Ctx, func(tx pgx.Tx) error { return software.Reorder(e.Ctx, tx, names) }); err != nil {
		e.T.Fatal(err)
	}
}

// ProxyCond builds a ProxyVerified condition about proxy "addr:port".
func ProxyCond(ok bool, reason, proxy, egress string) *resources.Condition {
	c := &resources.Condition{Status: resources.CondFalse, Reason: reason}
	if ok {
		c.Status = resources.CondTrue
	}
	d := map[string]string{"proxy": proxy}
	if egress != "" {
		d["egressIP"] = egress
	}
	c.Details, _ = json.Marshal(d)
	return c
}

// ReportStatus stores a status of any kind at generation gen, as the
// agent would send it.
func (e *Env) ReportStatus(host, kind, name string, gen int64, phase string, st any) {
	e.T.Helper()
	e.report(host, kind, name, gen, phase, st)
}

func (e *Env) report(host, kind, name string, gen int64, phase string, st any) {
	e.T.Helper()
	b, err := json.Marshal(st)
	if err != nil {
		e.T.Fatal(err)
	}
	e.mu.Lock()
	e.seq[host]++
	seq := e.seq[host]
	e.mu.Unlock()
	items := []pg.StatusItem{{Kind: kind, Name: name, Generation: gen, StatusSeq: seq, ObservedGeneration: gen, Phase: phase, Status: b}}
	err = e.DB.ApplyStatusBatch(e.Ctx, host, "store-"+host, seq, items, func(tx pgx.Tx) error {
		return e.Status.OnStatus(e.Ctx, tx, host, items)
	})
	e.Status.AfterStatus(e.Ctx, host, err == nil)
	if err != nil {
		e.T.Fatal(err)
	}
}

// Tenant reads a tenant.
func (e *Env) Tenant(id string) tenants.Tenant {
	e.T.Helper()
	t, err := tenants.Get(e.Ctx, e.DB.Pool, id)
	if err != nil {
		e.T.Fatal(err)
	}
	return t
}

// Spec reads a tenant's current spec.
func (e *Env) Spec(id string) resources.TenantSpec {
	e.T.Helper()
	t := e.Tenant(id)
	var spec resources.TenantSpec
	if err := e.DB.Tx(e.Ctx, func(tx pgx.Tx) error {
		var err error
		_, spec, err = tenants.LoadSpec(e.Ctx, tx, *t.Host, id)
		return err
	}); err != nil {
		e.T.Fatal(err)
	}
	return spec
}

// Proxy reads a proxy.
func (e *Env) Proxy(id int64) proxies.Proxy {
	e.T.Helper()
	p, err := proxies.GetDB(e.Ctx, e.DB, id)
	if err != nil {
		e.T.Fatal(err)
	}
	return p
}

// Events counts control-plane events with code.
func (e *Env) Events(code string) int {
	e.T.Helper()
	var n int
	if err := e.DB.Pool.QueryRow(e.Ctx, `SELECT count(*) FROM events WHERE code = $1`, code).Scan(&n); err != nil {
		e.T.Fatal(err)
	}
	return n
}

// WantPhase checks a tenant's control-plane phase and reason.
func (e *Env) WantPhase(id, phase, reason string) tenants.Tenant {
	e.T.Helper()
	t := e.Tenant(id)
	if t.Phase != phase || (reason != "*" && t.PhaseReason != reason) {
		e.T.Fatalf("tenant %s is %s/%s, want %s/%s", id, t.Phase, t.PhaseReason, phase, reason)
	}
	return t
}

// AddUser makes an active user of the portal who may have limit tenants,
// logged in with the session "<id>-s".
func (e *Env) AddUser(id string, limit int) {
	e.T.Helper()
	now := e.Now()
	u := pg.User{ID: id, Email: id + "@example" + ".com", TermsVersion: "1", TermsAt: now, CreatedAt: now}
	if err := e.DB.CreateUser(e.Ctx, pg.NewUser{User: u, GoogleSubject: "google-" + id, PilotOnly: true, InPilot: true,
		Session: pg.UserSession{ID: id + "-s", UserID: id, TokenSHA256: []byte("sha256 of " + id), CreatedAt: now, LastUsedAt: now, VerifiedAt: now, ExpiresAt: now.Add(24 * time.Hour)},
		Audit:   pg.Audit{Method: "POST", Path: "register", ResultStatus: 201, Actor: pg.Actor(id)}}); err != nil {
		e.T.Fatal(err)
	}
	e.Exec(`UPDATE users SET tenant_limit = $2 WHERE id = $1`, id, limit)
}

// Request makes a pending request of a user.
func (e *Env) Request(id, user string) {
	e.T.Helper()
	r := pg.EnvRequest{ID: id, Purpose: "what " + user + " wants it for", CreatedAt: e.Now()}
	if err := e.DB.SubmitRequest(e.Ctx, pg.NewRequest{Request: r, UserID: user, Session: user + "-s", Audit: pg.Audit{Method: "POST", Path: "requests", ResultStatus: 201, Actor: pg.Actor(user)}}); err != nil {
		e.T.Fatal(err)
	}
}

// Exec runs one statement.
func (e *Env) Exec(sql string, args ...any) {
	e.T.Helper()
	if _, err := e.DB.Pool.Exec(e.Ctx, sql, args...); err != nil {
		e.T.Fatal(err)
	}
}

// Count runs a query for one number.
func (e *Env) Count(sql string, args ...any) int {
	e.T.Helper()
	var n int
	if err := e.DB.Pool.QueryRow(e.Ctx, sql, args...).Scan(&n); err != nil {
		e.T.Fatal(err)
	}
	return n
}
