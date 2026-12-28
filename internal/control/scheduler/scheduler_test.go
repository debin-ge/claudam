package scheduler_test

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"strings"
	"testing"

	"claudam/internal/control/ctltest"
	"claudam/internal/control/proxies"
	"claudam/internal/control/scheduler"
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

// Tenants without install items need only schema revision 1: an agent that cannot take access
// points still gets tenants (03 §3.2a); one reporting nothing does not.
func TestAgentRevision(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	e.AddHost("metal-a", 1, big)
	e.AddProxies(10, 4)
	e.NoSoftware()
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

// Every tenant gets all install items, in their order and with their
// current content, and needs revision 3 then (08 rule 5.24). With no items
// the field stays out and revision 1 is enough (03 §3.2, 05 §2.6).
func TestSoftwareCopiedIn(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	e.AddHost("metal-a", 1, big)
	e.AddProxies(10, 4)
	open := func(key string) string {
		t.Helper()
		r, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: key, Count: 1})
		if err != nil || r.Unschedulable != 0 {
			t.Fatalf("%v %+v", err, r)
		}
		return r.Tenants[0].ID
	}
	id := open("k-sw")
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
	// Another order and another item are for the tenants after it.
	gen := e.Gen(id)
	e.PutSoftware("tool", "true\n", "true")
	e.OrderSoftware("tool", "nodejs", "meridian")
	if got := strings.Join(e.Tenant(open("k-order")).Software, ","); got != "tool,nodejs,meridian" {
		t.Fatalf("names %v", got)
	}
	if e.Gen(id) != gen || len(e.Spec(id).Work.Software) != 2 {
		t.Fatalf("a declared tenant changed: %+v", e.Spec(id).Work.Software)
	}
	// What an item requires is the control plane's: not in the declaration.
	raw := func(id string) string {
		t.Helper()
		var b []byte
		if err := e.DB.Pool.QueryRow(e.Ctx, `SELECT spec_bytes FROM resources WHERE kind = 'Tenant' AND name = $1`, id).Scan(&b); err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if s := raw(id); strings.Contains(s, "requires") || strings.Contains(s, "position") {
		t.Fatalf("the declaration holds more of an item than it should: %s", s)
	}

	e.NoSoftware()
	plain := open("k-plain")
	if e.Spec(plain).Work.Software != nil || minRevision(t, e, plain) != resources.RevisionBase || len(e.Tenant(plain).Software) != 0 {
		t.Fatalf("plain tenant %+v", e.Spec(plain).Work.Software)
	}
	if s := raw(plain); strings.Contains(s, "software") {
		t.Fatalf("plain declaration mentions software: %s", s)
	}
}

// Install items no tenant can have, stored before the checks across items
// were there: nothing is opened (03 §4.6).
func TestSoftwareRequestChecked(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	e.AddHost("metal-a", 1, big)
	e.AddProxies(10, 4)
	refused := func(detail string) {
		t.Helper()
		_, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k-bad", Count: 2})
		re, ok := resources.AsError(err)
		if !ok || re.Code != resources.CodeSchemaInvalidValue || re.Details["field"] != "software" || (detail != "" && re.Details[detail] == nil) {
			t.Fatalf("%v", err)
		}
		if n := e.Count(`SELECT count(*) FROM tenants`); n != 0 {
			t.Fatalf("%d tenants written", n)
		}
	}
	e.Exec(`UPDATE software_items SET position = 0 WHERE name = 'meridian'`)
	refused("requires")
	e.OrderSoftware("nodejs", "meridian")
	e.Exec(`INSERT INTO software_items (name, revision, script, verify, timeout_seconds, position)
		SELECT 'big' || n, 1, 'true', 'true', 1800, 10 + n FROM generate_series(1, 2) n`)
	refused("")
}

// The request digest is what it was before install items were ever part of
// a request, and a finished request keeps its answer whatever becomes of
// the items.
func TestSoftwareIdempotency(t *testing.T) {
	if (scheduler.Request{Count: 2, Host: "h", Note: "n"}).Hash() != "sha256:"+sha256hex(`{"count":2,"host":"h","note":"n"}`) {
		t.Fatal("hash changed")
	}
	e := ctltest.New(t, 3, 4)
	e.AddHost("metal-a", 1, big)
	e.AddProxies(10, 4)
	r1, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k-i", Count: 1})
	if err != nil {
		t.Fatal(err)
	}
	e.Exec(`UPDATE software_items SET position = 0 WHERE name = 'meridian'`) // none could be opened now
	r2, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k-i", Count: 1})
	if err != nil || strings.Join(ids(r1), ",") != strings.Join(ids(r2), ",") {
		t.Fatalf("%v %v %v", err, ids(r1), ids(r2))
	}
}

func sha256hex(s string) string {
	d := sha256.Sum256([]byte(s))
	return hex.EncodeToString(d[:])
}

// A host whose agent is below revision 3, or not on its last confirmed
// version, takes no tenant while there are install items: AgentTooOld,
// retried every minute (03 §3.2).
func TestSoftwareNeedsConfirmedAgent(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	e.AddHost("metal-a", 1, big)
	e.AddProxies(10, 6)
	e.SetAgentRevision("metal-a", resources.RevisionAccessPoint)
	r, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k-old", Count: 1})
	if err != nil || r.Unschedulable != 1 {
		t.Fatalf("%v %+v", err, r)
	}
	id := r.Tenants[0].ID
	e.WantPhase(id, tenants.Unschedulable, tenants.ReasonAgentTooOld)
	if got := e.Tenant(id).Software; len(got) != 0 {
		t.Fatalf("a list before it is scheduled: %v", got)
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
	// Without any items an old agent will do.
	e.SetAgentRevision("metal-a", resources.RevisionAccessPoint)
	e.NoSoftware()
	r, err = e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k-old-plain", Count: 1})
	if err != nil || r.Unschedulable != 0 {
		t.Fatalf("plain on old agent: %v %+v", err, r)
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
	r, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k-o", Count: 1})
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

// A tenant that waits has no list of its own: it gets the items as they are
// when it is scheduled (08 rule 5.24), whatever was added, deleted, changed
// or reordered in the meantime.
func TestSoftwareChangedWhileWaiting(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	r, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k-w", Count: 2})
	if err != nil || r.Unschedulable != 2 {
		t.Fatalf("%v %+v", err, r)
	}
	a, b := r.Tenants[0].ID, r.Tenants[1].ID
	e.DeleteSoftware("meridian")
	e.PutSoftware("tool", "echo new\n", "true")
	e.OrderSoftware("tool", "nodejs")
	e.AddHost("metal-a", 1, big)
	e.AddProxies(10, 1)
	if err := e.Sched.Reschedule(e.Ctx); err != nil {
		t.Fatal(err)
	}
	e.WantPhase(a, tenants.Scheduled, "")
	if sw := e.Spec(a).Work.Software; len(sw) != 2 || sw[0].Name != "tool" || sw[0].Script != "echo new\n" || sw[1].Name != "nodejs" {
		t.Fatalf("declared %+v", sw)
	}
	if got := e.Tenant(a).Software; strings.Join(got, ",") != "tool,nodejs" {
		t.Fatalf("list after scheduling %v", got)
	}
	e.WantPhase(b, tenants.Unschedulable, tenants.ReasonNoFreeProxy)
	if got := e.Tenant(b).Software; len(got) != 0 {
		t.Fatalf("a list before it is scheduled: %v", got)
	}
	e.NoSoftware()
	e.AddProxies(20, 1)
	if err := e.Sched.Reschedule(e.Ctx); err != nil {
		t.Fatal(err)
	}
	e.WantPhase(b, tenants.Scheduled, "")
	if sw := e.Spec(b).Work.Software; sw != nil || len(e.Tenant(b).Software) != 0 {
		t.Fatalf("declared %+v, list %v", sw, e.Tenant(b).Software)
	}
	if n := e.Events(resources.EvCPTenantSoftwareSkipped); n != 0 {
		t.Fatalf("%d skip events", n)
	}
}

// Items no tenant can have, stored before the checks across items were
// there, are SoftwareInvalid for a tenant that waits: nothing is picked out
// of them and nothing is taken; put right, it goes through (03 §3.2).
func TestSoftwareInvalidWhileWaiting(t *testing.T) {
	for name, c := range map[string]struct {
		broken string
		repair func(e *ctltest.Env)
	}{
		"over a limit": {`UPDATE software_items SET timeout_seconds = 1801 * 2`, func(e *ctltest.Env) {
			e.Exec(`UPDATE software_items SET timeout_seconds = 600`)
		}},
		"wrong way round": {`UPDATE software_items SET position = 0 WHERE name = 'meridian'`, func(e *ctltest.Env) {
			e.OrderSoftware("nodejs", "meridian")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			e := ctltest.New(t, 3, 4)
			r, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k-o", Count: 1})
			if err != nil || r.Unschedulable != 1 {
				t.Fatalf("%v %+v", err, r)
			}
			id := r.Tenants[0].ID
			e.Exec(c.broken)
			e.AddHost("metal-a", 1, big)
			e.AddProxies(10, 2)
			if err := e.Sched.Reschedule(e.Ctx); err != nil {
				t.Fatal(err)
			}
			e.WantPhase(id, tenants.Unschedulable, tenants.ReasonSoftwareInvalid)
			if n := e.Count(`SELECT count(*) FROM proxies WHERE state = 'Free'`); n != 2 {
				t.Fatalf("a proxy was taken: %d free", n)
			}
			c.repair(e)
			if err := e.Sched.Reschedule(e.Ctx); err != nil {
				t.Fatal(err)
			}
			e.WantPhase(id, tenants.Scheduled, "")
		})
	}
}
