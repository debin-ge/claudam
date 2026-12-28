package scheduler_test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"claudam/internal/control/ctltest"
	"claudam/internal/control/proxies"
	"claudam/internal/control/scheduler"
	"claudam/internal/control/software"
	"claudam/internal/control/tenants"
	"claudam/internal/core"
	"claudam/internal/faults"
	"claudam/internal/resources"
	"claudam/internal/store/pg/pgtest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Stop()
	os.Exit(code)
}

var big = ctltest.Capacity{Cores: 300, MemMiB: 512000, DiskGiB: 10000}

func ids(r scheduler.Result) []string {
	var out []string
	for _, b := range r.Tenants {
		out = append(out, b.ID)
	}
	return out
}

// A request declares tenants with a slot, a proxy and valid key material;
// the same key returns the same answer; another body with the key is
// refused.
func TestProvisionIdempotent(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	e.AddHost("metal-a", 1, big)
	e.AddProxies(10, 5)
	req := scheduler.Request{Key: "k1", Count: 3, Note: "batch"}
	r1, err := e.Sched.Provision(e.Ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(r1.Tenants) != 3 || r1.Unschedulable != 0 {
		t.Fatalf("result %+v", r1)
	}
	slots := map[int]bool{}
	for _, b := range r1.Tenants {
		if b.Phase != tenants.Scheduled || !core.ValidTenantID(b.ID) {
			t.Fatalf("tenant %+v", b)
		}
		tn := e.Tenant(b.ID)
		if tn.Host == nil || *tn.Host != "metal-a" || tn.Slot == nil || tn.ProxyID == nil || slots[*tn.Slot] {
			t.Fatalf("tenant row %+v", tn)
		}
		slots[*tn.Slot] = true
		if p := e.Proxy(*tn.ProxyID); p.State != proxies.Assigned {
			t.Fatalf("proxy %+v", p)
		}
		spec := e.Spec(b.ID)
		if err := resources.ValidateTenant(b.ID, &spec); err != nil {
			t.Fatal(err)
		}
		if spec.Templates.Gateway != "gw-2026.12.1" || spec.Gateway.Proxy.Credentials.Version < 1 {
			t.Fatalf("spec %+v", spec)
		}
		pw, err := tenants.WorkPasswordPlain(e.Ctx, e.DB, e.Vault, b.ID)
		if err != nil || len(pw) != 20 || spec.Work.RootPasswordHash.Version < 1 || !strings.HasPrefix(spec.Work.PlatformPublicKey, "ssh-ed25519 ") {
			t.Fatalf("key material %v %+v", err, spec.Work)
		}
	}
	r2, err := e.Sched.Provision(e.Ctx, req)
	if err != nil || strings.Join(ids(r2), ",") != strings.Join(ids(r1), ",") {
		t.Fatalf("replay %v %+v", err, r2)
	}
	if _, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k1", Count: 4}); !errors.Is(err, scheduler.ErrKeyReused) {
		t.Fatalf("reused key: %v", err)
	}
	all, _ := tenants.List(e.Ctx, e.DB.Pool, tenants.Filter{})
	if len(all) != 3 {
		t.Fatalf("%d tenants", len(all))
	}
}

// A crash between the tenant row and the commit loses that tenant; the
// retry with the same key completes the count exactly (05 §2.3).
func TestProvisionCrashRetry(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	e.AddHost("metal-a", 1, big)
	e.AddProxies(10, 5)
	req := scheduler.Request{Key: "k2", Count: 3}
	restore := faults.Set(faults.CrashAt("schedule:pre-commit", 2))
	func() {
		defer func() {
			if r := recover(); r == nil {
				t.Fatal("no crash")
			}
		}()
		_, _ = e.Sched.Provision(e.Ctx, req)
	}()
	restore()
	all, _ := tenants.List(e.Ctx, e.DB.Pool, tenants.Filter{IdempotencyKey: "k2"})
	if len(all) != 1 {
		t.Fatalf("%d tenants after the crash", len(all))
	}
	r, err := e.Sched.Provision(e.Ctx, req)
	if err != nil || len(r.Tenants) != 3 {
		t.Fatalf("retry %v %+v", err, r)
	}
	all, _ = tenants.List(e.Ctx, e.DB.Pool, tenants.Filter{})
	if len(all) != 3 {
		t.Fatalf("%d tenants after the retry", len(all))
	}
	var free int
	_ = e.DB.Pool.QueryRow(e.Ctx, `SELECT count(*) FROM proxies WHERE state = 'Free'`).Scan(&free)
	if free != 2 {
		t.Fatalf("%d free proxies", free)
	}
}

// Without a schedulable host or a free proxy tenants wait as
// Unschedulable and are placed by the periodic reschedule.
func TestUnschedulableThenReschedule(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	r, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k3", Count: 2})
	if err != nil || r.Unschedulable != 2 {
		t.Fatalf("%v %+v", err, r)
	}
	id := r.Tenants[0].ID
	tn := e.WantPhase(id, tenants.Unschedulable, tenants.ReasonNoSchedulableHost)
	if tn.Host != nil || tn.Slot != nil {
		t.Fatalf("row %+v", tn)
	}
	if e.Events(resources.EvCPTenantUnschedulable) == 0 {
		t.Fatal("no event")
	}
	e.AddHost("metal-a", 1, big)
	if err := e.Sched.Reschedule(e.Ctx); err != nil {
		t.Fatal(err)
	}
	e.WantPhase(id, tenants.Unschedulable, tenants.ReasonNoFreeProxy)
	e.AddProxies(10, 1)
	if err := e.Sched.Reschedule(e.Ctx); err != nil {
		t.Fatal(err)
	}
	e.WantPhase(id, tenants.Scheduled, "")
	e.WantPhase(r.Tenants[1].ID, tenants.Unschedulable, tenants.ReasonNoFreeProxy)
}

// Capacity counts the agent's report plus declared VMs not created yet;
// a host that does not fit is skipped.
func TestCapacity(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	// Two default tenants: 3 cores, 4608+512 MiB plus overhead, 42 GiB each.
	e.AddHost("metal-a", 1, ctltest.Capacity{Cores: 6, MemMiB: 12000, DiskGiB: 100})
	e.AddProxies(10, 5)
	hs, err := e.Sched.Evaluate(e.Ctx, e.DB.Pool, "metal-a")
	if err != nil || !hs.Schedulable || hs.TenantsFit != 2 {
		t.Fatalf("%v %+v", err, hs)
	}
	r, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k4", Count: 3})
	if err != nil || r.Unschedulable != 1 {
		t.Fatalf("%v %+v", err, r)
	}
	e.WantPhase(r.Tenants[2].ID, tenants.Unschedulable, tenants.ReasonInsufficientCapacity)
	hs, _ = e.Sched.Evaluate(e.Ctx, e.DB.Pool, "metal-a")
	if hs.TenantsFit != 0 || hs.CPU.Pending != 6 {
		t.Fatalf("after %+v %+v", hs, hs.CPU)
	}
	// A cordoned host is not schedulable.
	if _, err := e.DB.Pool.Exec(e.Ctx, `UPDATE hosts SET cordoned = true`); err != nil {
		t.Fatal(err)
	}
	hs, _ = e.Sched.Evaluate(e.Ctx, e.DB.Pool, "metal-a")
	if hs.Schedulable || len(hs.Reasons) != 1 || hs.Reasons[0] != "cordoned" {
		t.Fatalf("cordoned %+v", hs)
	}
}

// Placing on an explicit host only uses that host.
func TestExplicitHost(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	e.AddHost("metal-a", 1, big)
	e.AddHost("metal-b", 2, big)
	e.AddProxies(10, 4)
	r, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k5", Count: 2, Host: "metal-b"})
	if err != nil || r.Unschedulable != 0 {
		t.Fatalf("%v %+v", err, r)
	}
	for _, b := range r.Tenants {
		if h := e.Tenant(b.ID).Host; h == nil || *h != "metal-b" {
			t.Fatalf("placed on %v", h)
		}
		if spec := e.Spec(b.ID); spec.Gateway.VMID/1000 != 22 || spec.Work.VMID/1000 != 21 {
			t.Fatalf("vmids %d %d", spec.Gateway.VMID, spec.Work.VMID)
		}
	}
}

// Tenants need only schema revision 1: an agent that cannot take access
// points still gets tenants (03 §3.2a); one reporting nothing does not.
func TestAgentRevision(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	e.AddHost("metal-a", 1, big)
	e.AddProxies(10, 4)
	e.SetAgentRevision("metal-a", resources.RevisionBase)
	r, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k-old", Count: 1})
	if err != nil || r.Unschedulable != 0 {
		t.Fatalf("revision 1: %v %+v", err, r)
	}
	e.SetAgentRevision("metal-a", 0)
	r, err = e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k-none", Count: 1})
	if err != nil || r.Unschedulable != 1 {
		t.Fatalf("revision 0: %v %+v", err, r)
	}
}

func minRevision(t *testing.T, e *ctltest.Env, id string) int {
	t.Helper()
	var rev int
	if err := e.DB.Pool.QueryRow(e.Ctx, `SELECT min_schema_revision FROM resources WHERE kind = 'Tenant' AND name = $1`, id).Scan(&rev); err != nil {
		t.Fatal(err)
	}
	return rev
}

var both = []string{"nodejs", "meridian"}

// A tenant with install items gets their current content in its spec and
// needs revision 3; one without keeps the field out and needs revision 1
// (03 §3.2, 05 §2.6).
func TestSoftwareCopiedIn(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	e.AddHost("metal-a", 1, big)
	e.AddProxies(10, 4)
	r, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k-sw", Count: 1, Software: both})
	if err != nil || r.Unschedulable != 0 {
		t.Fatalf("%v %+v", err, r)
	}
	id := r.Tenants[0].ID
	sw := e.Spec(id).Work.Software
	if len(sw) != 2 || sw[0].Name != "nodejs" || sw[1].Name != "meridian" ||
		sw[0].Revision != 1 || sw[1].TimeoutSeconds != 900 || !strings.Contains(sw[1].Script, "@rynfar/meridian") {
		t.Fatalf("software %+v", sw)
	}
	if got := e.Tenant(id).Software; strings.Join(got, ",") != "nodejs,meridian" {
		t.Fatalf("names %v", got)
	}
	if rev := minRevision(t, e, id); rev != resources.RevisionWorkSoftware {
		t.Fatalf("min revision %d", rev)
	}
	r, err = e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k-plain", Count: 1})
	if err != nil || r.Unschedulable != 0 {
		t.Fatalf("%v %+v", err, r)
	}
	plain := r.Tenants[0].ID
	if e.Spec(plain).Work.Software != nil || minRevision(t, e, plain) != resources.RevisionBase || len(e.Tenant(plain).Software) != 0 {
		t.Fatalf("plain tenant %+v", e.Spec(plain).Work.Software)
	}
	var raw []byte
	if err := e.DB.Pool.QueryRow(e.Ctx, `SELECT spec_bytes FROM resources WHERE kind = 'Tenant' AND name = $1`, plain).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "software") {
		t.Fatalf("plain declaration mentions software: %s", raw)
	}
}

// Unknown names, repeats, malformed names and an item without the one it
// requires in front of it are refused before anything is written.
func TestSoftwareRequestChecked(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	e.AddHost("metal-a", 1, big)
	e.AddProxies(10, 4)
	_, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k-bad", Count: 2, Software: []string{"nodejs", "nope"}})
	re, ok := resources.AsError(err)
	if !ok || re.Code != resources.CodeSchemaInvalidValue || strings.Join(re.Details["unknown"].([]string), ",") != "nope" {
		t.Fatalf("%v", err)
	}
	for _, list := range [][]string{{"nodejs", "nodejs"}, {"Node"}, {"meridian"}, {"meridian", "nodejs"}} {
		if _, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k-bad2", Count: 1, Software: list}); err == nil {
			t.Fatalf("%v accepted", list)
		}
	}
	var n int
	if err := e.DB.Pool.QueryRow(e.Ctx, `SELECT count(*) FROM tenants`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d tenants written", n)
	}
}

// The idempotency key covers the list; a request without one hashes as
// before the field existed.
func TestSoftwareIdempotency(t *testing.T) {
	legacy := scheduler.Request{Count: 2, Host: "h", Note: "n"}
	if legacy.Hash() != (scheduler.Request{Count: 2, Host: "h", Note: "n", Software: []string{}}).Hash() ||
		legacy.Hash() != "sha256:"+sha256hex(`{"count":2,"host":"h","note":"n"}`) {
		t.Fatal("hash without software changed")
	}
	e := ctltest.New(t, 3, 4)
	e.AddHost("metal-a", 1, big)
	e.AddProxies(10, 4)
	r1, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k-i", Count: 1, Software: both})
	if err != nil {
		t.Fatal(err)
	}
	for _, list := range [][]string{nil, {"meridian", "nodejs"}, {"nodejs"}} {
		if _, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k-i", Count: 1, Software: list}); !errors.Is(err, scheduler.ErrKeyReused) {
			t.Fatalf("%v: %v", list, err)
		}
	}
	// The finished request keeps its answer even once an item is gone.
	e.DeleteSoftware("meridian")
	r2, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k-i", Count: 1, Software: both})
	if err != nil || strings.Join(ids(r1), ",") != strings.Join(ids(r2), ",") {
		t.Fatalf("%v %v %v", err, ids(r1), ids(r2))
	}
}

func sha256hex(s string) string {
	d := sha256.Sum256([]byte(s))
	return hex.EncodeToString(d[:])
}

// A host whose agent is below revision 3, or not on its last confirmed
// version, takes no tenant with install items: AgentTooOld, retried every
// minute. Tenants without items still go there (03 §3.2).
func TestSoftwareNeedsConfirmedAgent(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	e.AddHost("metal-a", 1, big)
	e.AddProxies(10, 6)
	e.SetAgentRevision("metal-a", resources.RevisionAccessPoint)
	r, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k-old", Count: 1, Software: both})
	if err != nil || r.Unschedulable != 1 {
		t.Fatalf("%v %+v", err, r)
	}
	id := r.Tenants[0].ID
	e.WantPhase(id, tenants.Unschedulable, tenants.ReasonAgentTooOld)
	if got := e.Tenant(id).Software; strings.Join(got, ",") != "nodejs,meridian" {
		t.Fatalf("names kept %v", got)
	}
	r, err = e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k-old-plain", Count: 1})
	if err != nil || r.Unschedulable != 0 {
		t.Fatalf("plain on old agent: %v %+v", err, r)
	}

	// Upgraded but in trial: still not.
	e.SetAgentRevision("metal-a", resources.RevisionWorkSoftware)
	trial := resources.AgentStatus{Version: "1.1.0", SchemaRevision: 3, State: resources.AgentTrial, LastConfirmed: "1.0.0", Target: "1.1.0"}
	for _, st := range []resources.AgentStatus{trial,
		{Version: "1.1.0", SchemaRevision: 3, State: resources.AgentRunning, LastConfirmed: "1.0.0"},
		{Version: "1.0.0", SchemaRevision: 3, State: resources.AgentRollingBack, LastConfirmed: "1.0.0"},
		{}} {
		e.SetAgentStatus("metal-a", st)
		if err := e.Sched.Reschedule(e.Ctx); err != nil {
			t.Fatal(err)
		}
		e.WantPhase(id, tenants.Unschedulable, tenants.ReasonAgentTooOld)
	}
	// A staged upgrade still runs the confirmed version.
	e.SetAgentStatus("metal-a", resources.AgentStatus{Version: "1.1.0", SchemaRevision: 3, State: resources.AgentRunning, LastConfirmed: "1.1.0"})
	if err := e.Sched.Reschedule(e.Ctx); err != nil {
		t.Fatal(err)
	}
	e.WantPhase(id, tenants.Scheduled, "")
	if len(e.Spec(id).Work.Software) != 2 {
		t.Fatal("items not copied at the retry")
	}
}

// Of several reasons the most useful wins: a new enough host that is full
// says InsufficientCapacity even when another is too old; a host that is
// not schedulable at all leaves NoSchedulableHost.
func TestSoftwareReasonOrder(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	e.AddHost("metal-a", 1, big)
	e.AddHost("metal-b", 2, ctltest.Capacity{Cores: 1, MemMiB: 1000, DiskGiB: 10})
	e.AddProxies(10, 4)
	e.SetAgentRevision("metal-a", resources.RevisionAccessPoint)
	r, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k-o", Count: 1, Software: both})
	if err != nil || r.Unschedulable != 1 {
		t.Fatalf("%v %+v", err, r)
	}
	id := r.Tenants[0].ID
	e.WantPhase(id, tenants.Unschedulable, tenants.ReasonInsufficientCapacity)
	if _, err := e.DB.Pool.Exec(e.Ctx, `UPDATE hosts SET cordoned = true WHERE name = 'metal-b'`); err != nil {
		t.Fatal(err)
	}
	if err := e.Sched.Reschedule(e.Ctx); err != nil {
		t.Fatal(err)
	}
	e.WantPhase(id, tenants.Unschedulable, tenants.ReasonAgentTooOld)
	if _, err := e.DB.Pool.Exec(e.Ctx, `UPDATE hosts SET cordoned = true`); err != nil {
		t.Fatal(err)
	}
	if err := e.Sched.Reschedule(e.Ctx); err != nil {
		t.Fatal(err)
	}
	e.WantPhase(id, tenants.Unschedulable, tenants.ReasonNoSchedulableHost)
}

// An item deleted while its tenant waits is skipped when the tenant is
// scheduled (03 §3.2, the owner's rule of 2026-12-17): the rest is copied,
// the name leaves the tenant's list in the same transaction and
// CP_TENANT_SOFTWARE_SKIPPED names it. Until the tenant is placed its list
// stays, so an item made again under its name in the meantime is copied
// with its new revision. With every item deleted the tenant goes out
// without install items.
func TestSoftwareDeletedWhileWaiting(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	r, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k-w", Count: 2, Software: both})
	if err != nil || r.Unschedulable != 2 {
		t.Fatalf("%v %+v", err, r)
	}
	a, b := r.Tenants[0].ID, r.Tenants[1].ID
	e.DeleteSoftware("meridian")
	if err := e.Sched.Reschedule(e.Ctx); err != nil {
		t.Fatal(err)
	}
	// No host yet: nothing skipped, both lists as chosen.
	for _, id := range []string{a, b} {
		e.WantPhase(id, tenants.Unschedulable, tenants.ReasonNoSchedulableHost)
		if got := e.Tenant(id).Software; strings.Join(got, ",") != "nodejs,meridian" {
			t.Fatalf("%s: list changed while waiting %v", id, got)
		}
	}
	if n := e.Events(resources.EvCPTenantSoftwareSkipped); n != 0 {
		t.Fatalf("%d skip events before scheduling", n)
	}

	// One free proxy: the older tenant goes out without meridian.
	e.AddHost("metal-a", 1, big)
	e.AddProxies(10, 1)
	if err := e.Sched.Reschedule(e.Ctx); err != nil {
		t.Fatal(err)
	}
	e.WantPhase(a, tenants.Scheduled, "")
	if sw := e.Spec(a).Work.Software; len(sw) != 1 || sw[0].Name != "nodejs" {
		t.Fatalf("declared %+v", sw)
	}
	if got := e.Tenant(a).Software; strings.Join(got, ",") != "nodejs" {
		t.Fatalf("list after scheduling %v", got)
	}
	var host, msg string
	var details []byte
	if err := e.DB.Pool.QueryRow(e.Ctx, `SELECT host, message, details FROM events WHERE code = $1 AND resource_kind = 'Tenant' AND resource_name = $2`,
		resources.EvCPTenantSoftwareSkipped, a).Scan(&host, &msg, &details); err != nil {
		t.Fatal(err)
	}
	if host != "metal-a" || !strings.Contains(msg, "meridian") || string(details) != `{"skipped": ["meridian"]}` {
		t.Fatalf("event %s %q %s", host, msg, details)
	}
	e.WantPhase(b, tenants.Unschedulable, tenants.ReasonNoFreeProxy)
	if got := e.Tenant(b).Software; strings.Join(got, ",") != "nodejs,meridian" {
		t.Fatalf("waiting list changed %v", got)
	}

	// meridian made again before b is placed: copied, revision 2.
	e.PutSoftware("meridian", "echo again\n", "true")
	e.AddProxies(20, 1)
	if err := e.Sched.Reschedule(e.Ctx); err != nil {
		t.Fatal(err)
	}
	e.WantPhase(b, tenants.Scheduled, "")
	if sw := e.Spec(b).Work.Software; len(sw) != 2 || sw[1].Revision != 2 || sw[1].Script != "echo again\n" {
		t.Fatalf("copied %+v", sw)
	}
	if n := e.Events(resources.EvCPTenantSoftwareSkipped); n != 1 {
		t.Fatalf("%d skip events", n)
	}

	// Every item deleted: a tenant without install items.
	r, err = e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k-w2", Count: 1, Software: []string{"nodejs"}})
	if err != nil || r.Unschedulable != 1 {
		t.Fatalf("%v %+v", err, r)
	}
	c := r.Tenants[0].ID
	e.DeleteSoftware("nodejs")
	e.AddProxies(30, 1)
	if err := e.Sched.Reschedule(e.Ctx); err != nil {
		t.Fatal(err)
	}
	e.WantPhase(c, tenants.Scheduled, "")
	if sw := e.Spec(c).Work.Software; sw != nil || len(e.Tenant(c).Software) != 0 {
		t.Fatalf("declared %+v, list %v", sw, e.Tenant(c).Software)
	}
}

// A list that no longer fits 02 §4.3 because an item grew while its
// tenant waited is SoftwareInvalid: nothing is picked out of it, the
// tenant waits, nothing is taken; a smaller item lets it through.
func TestSoftwareOverLimitWhileWaiting(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	put := func(name string, timeout int) {
		t.Helper()
		if err := e.DB.Tx(e.Ctx, func(tx pgx.Tx) error {
			_, _, err := software.Put(e.Ctx, tx, name, software.Input{Script: "true\n", Verify: "true", TimeoutSeconds: &timeout})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []string{"a1", "a2", "a3"} {
		put(n, 1200) // 3600 s together: the limit
	}
	r, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k-o", Count: 1, Software: []string{"a1", "a2", "a3"}})
	if err != nil || r.Unschedulable != 1 {
		t.Fatalf("%v %+v", err, r)
	}
	id := r.Tenants[0].ID
	put("a2", 1800)
	e.AddHost("metal-a", 1, big)
	e.AddProxies(10, 2)
	if err := e.Sched.Reschedule(e.Ctx); err != nil {
		t.Fatal(err)
	}
	e.WantPhase(id, tenants.Unschedulable, tenants.ReasonSoftwareInvalid)
	var free int
	if err := e.DB.Pool.QueryRow(e.Ctx, `SELECT count(*) FROM proxies WHERE state = 'Free'`).Scan(&free); err != nil || free != 2 {
		t.Fatalf("a proxy was taken: %d free", free)
	}
	if got := e.Tenant(id).Software; strings.Join(got, ",") != "a1,a2,a3" {
		t.Fatalf("list changed %v", got)
	}
	put("a2", 1200)
	if err := e.Sched.Reschedule(e.Ctx); err != nil {
		t.Fatal(err)
	}
	e.WantPhase(id, tenants.Scheduled, "")
}

// While a tenant waits, an item it chose comes to require another one that
// is not in its list: SoftwareInvalid until the list is put right; nothing
// is added to it (03 §3.2).
func TestSoftwareRequiresWhileWaiting(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	put := func(name string, requires ...string) {
		t.Helper()
		if err := e.DB.Tx(e.Ctx, func(tx pgx.Tx) error {
			_, _, err := software.Put(e.Ctx, tx, name, software.Input{Requires: requires, Script: "true\n", Verify: "true"})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	put("a1")
	r, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k-q", Count: 1, Software: []string{"a1"}})
	if err != nil || r.Unschedulable != 1 {
		t.Fatalf("%v %+v", err, r)
	}
	id := r.Tenants[0].ID
	put("a1", "nodejs")
	e.AddHost("metal-a", 1, big)
	e.AddProxies(10, 2)
	if err := e.Sched.Reschedule(e.Ctx); err != nil {
		t.Fatal(err)
	}
	e.WantPhase(id, tenants.Unschedulable, tenants.ReasonSoftwareInvalid)
	if got := e.Tenant(id).Software; strings.Join(got, ",") != "a1" {
		t.Fatalf("list changed %v", got)
	}
	if _, err := e.Tenants.Apply(e.Ctx, id, tenants.Patch{Software: &[]string{"nodejs", "a1"}}); err != nil {
		t.Fatal(err)
	}
	if err := e.Sched.Reschedule(e.Ctx); err != nil {
		t.Fatal(err)
	}
	e.WantPhase(id, tenants.Scheduled, "")
	if sw := e.Spec(id).Work.Software; len(sw) != 2 || sw[0].Name != "nodejs" || sw[1].Name != "a1" || sw[1].Revision != 1 {
		t.Fatalf("declared %+v", sw)
	}
	// What an item requires is the control plane's: not in the declaration.
	var raw []byte
	if err := e.DB.Pool.QueryRow(e.Ctx, `SELECT spec_bytes FROM resources WHERE kind = 'Tenant' AND name = $1`, id).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "requires") {
		t.Fatalf("the declaration says what an item requires: %s", raw)
	}
}
