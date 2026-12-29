package tenants_test

import (
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"claudam/internal/control/ctltest"
	"claudam/internal/control/proxies"
	"claudam/internal/control/scheduler"
	"claudam/internal/control/tenants"
	"claudam/internal/resources"
	"claudam/internal/store/pg/pgtest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Stop()
	os.Exit(code)
}

var big = ctltest.Capacity{Cores: 300, MemMiB: 512000, DiskGiB: 10000}

// ready provisions one tenant and walks it to Ready.
func ready(t *testing.T, e *ctltest.Env) string {
	t.Helper()
	r, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k-" + t.Name(), Count: 1})
	if err != nil || r.Unschedulable != 0 {
		t.Fatalf("%v %+v", err, r)
	}
	id := r.Tenants[0].ID
	e.Deliver("metal-a")
	tn := e.Tenant(id)
	ep := e.Proxy(*tn.ProxyID).Endpoint()
	e.ReportTenant(id, ctltest.Report{Phase: resources.TenantReady, EverReady: true,
		ProxyVerified: ctltest.ProxyCond(true, "Pass", ep, "1.2.3.240")})
	e.WantPhase(id, tenants.Ready, "")
	return id
}

func setup(t *testing.T) *ctltest.Env {
	e := ctltest.New(t, 3, 4)
	e.AddHost("metal-a", 1, big)
	e.AddProxies(10, 4)
	return e
}

// Delete with a grace period stops the work VM and waits; undelete
// brings the power and the phase back.
func TestDestroyGraceUndelete(t *testing.T) {
	e := setup(t)
	id := ready(t, e)
	gen := e.Gen(id)
	tn, err := e.Tenants.Destroy(e.Ctx, id, time.Hour)
	if err != nil || tn.Phase != tenants.PendingDeletion || tn.DeleteAfter == nil {
		t.Fatalf("%v %+v", err, tn)
	}
	if spec := e.Spec(id); spec.Work.Power != resources.PowerStopped || spec.State != resources.StatePresent || e.Gen(id) != gen+1 {
		t.Fatalf("spec %+v", spec.Work)
	}
	// Changes are refused while the deletion is pending.
	ld := resources.DiskLimitsSpec{}
	if _, err := e.Tenants.Apply(e.Ctx, id, tenants.Patch{DiskLimits: &ld}); err == nil {
		t.Fatal("patch during pending deletion")
	}
	// Agent status does not move a pending deletion.
	e.Deliver("metal-a")
	e.ReportTenant(id, ctltest.Report{Phase: resources.TenantReady, EverReady: true})
	e.WantPhase(id, tenants.PendingDeletion, tenants.ReasonWaitingForDelete)

	tn, err = e.Tenants.Undelete(e.Ctx, id)
	if err != nil || tn.Phase != tenants.Updating {
		t.Fatalf("undelete %v %+v", err, tn)
	}
	if spec := e.Spec(id); spec.Work.Power != resources.PowerUnmanaged {
		t.Fatalf("power %s", spec.Work.Power)
	}
	e.Deliver("metal-a")
	e.ReportTenant(id, ctltest.Report{Phase: resources.TenantReady, EverReady: true})
	e.WantPhase(id, tenants.Ready, "")
}

// The grace runs out: Absent, Deleting; the agent's Deleted ends at
// Deleted; the purge releases the slot, marks the proxy Used and drops
// the key material.
func TestExpireAndPurge(t *testing.T) {
	e := setup(t)
	id := ready(t, e)
	proxyID := *e.Tenant(id).ProxyID
	if _, err := e.Tenants.Destroy(e.Ctx, id, time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := e.Tenants.ExpireDeletions(e.Ctx); err != nil {
		t.Fatal(err)
	}
	e.WantPhase(id, tenants.PendingDeletion, "*")
	e.Advance(2 * time.Hour)
	if err := e.Tenants.ExpireDeletions(e.Ctx); err != nil {
		t.Fatal(err)
	}
	e.WantPhase(id, tenants.Deleting, "")
	if spec := e.Spec(id); spec.State != resources.StateAbsent {
		t.Fatalf("state %s", spec.State)
	}
	e.Deliver("metal-a")
	e.ReportTenant(id, ctltest.Report{Phase: resources.TenantDeleting})
	e.WantPhase(id, tenants.Deleting, "")
	e.ReportTenant(id, ctltest.Report{Phase: resources.TenantDeleted})
	e.WantPhase(id, tenants.Deleted, "")

	purge := func() {
		t.Helper()
		if err := e.DB.Tx(e.Ctx, func(tx pgx.Tx) error { return tenants.Purge(e.Ctx, tx, "metal-a", id) }); err != nil {
			t.Fatal(err)
		}
	}
	purge()
	purge() // idempotent
	tn := e.WantPhase(id, tenants.Purged, "")
	if tn.PurgedAt == nil {
		t.Fatal("not purged")
	}
	var slotFree bool
	_ = e.DB.Pool.QueryRow(e.Ctx, `SELECT tenant_id IS NULL FROM slots WHERE host = 'metal-a' AND slot = $1`, *tn.Slot).Scan(&slotFree)
	if !slotFree {
		t.Fatal("slot still held")
	}
	if st := e.Proxy(proxyID).State; st != proxies.Used {
		t.Fatalf("proxy is %s", st)
	}
	if _, err := tenants.WorkPasswordPlain(e.Ctx, e.DB, e.Vault, id); err == nil {
		t.Fatal("password still readable after purge")
	}
	var apKey bool
	if err := e.DB.Pool.QueryRow(e.Ctx, `SELECT ap_host_key_ct IS NOT NULL OR ap_host_key_nonce IS NOT NULL OR ap_host_pub IS NOT NULL FROM tenants WHERE id = $1`, id).Scan(&apKey); err != nil || apKey {
		t.Fatalf("access point host key kept after purge: %v", err)
	}
}

// Delete without grace goes straight to Absent; an Unschedulable tenant
// is purged at once.
func TestDestroyNow(t *testing.T) {
	e := setup(t)
	id := ready(t, e)
	tn, err := e.Tenants.Destroy(e.Ctx, id, 0)
	if err != nil || tn.Phase != tenants.Deleting || e.Spec(id).State != resources.StateAbsent {
		t.Fatalf("%v %+v", err, tn)
	}
	r, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: "u", Count: 1, Host: "nowhere"})
	if err != nil || r.Unschedulable != 1 {
		t.Fatalf("%v %+v", err, r)
	}
	u := r.Tenants[0].ID
	if tn, err := e.Tenants.Destroy(e.Ctx, u, time.Hour); err != nil || tn.Phase != tenants.Purged {
		t.Fatalf("%v %+v", err, tn)
	}
}

// A settled tenant takes a change as a new generation and goes Updating;
// a manual proxy change releases the old proxy as Used.
func TestApply(t *testing.T) {
	e := setup(t)
	id := ready(t, e)
	old := *e.Tenant(id).ProxyID
	gen := e.Gen(id)
	g, err := e.Tenants.Apply(e.Ctx, id, tenants.Patch{Proxy: &tenants.ProxyChoice{Auto: true}})
	if err != nil || g != gen+1 {
		t.Fatalf("%v gen %d", err, g)
	}
	tn := e.WantPhase(id, tenants.Updating, "")
	if *tn.ProxyID == old || e.Proxy(old).State != proxies.Used || e.Proxy(*tn.ProxyID).State != proxies.Assigned {
		t.Fatalf("proxies %+v", tn)
	}
	if tn.ProxySwaps != 0 {
		t.Fatal("a manual change counted as an automatic swap")
	}
	// The same change twice is no new generation.
	lim := e.Spec(id).Gateway.Limits
	if g2, err := e.Tenants.Apply(e.Ctx, id, tenants.Patch{Limits: &lim}); err != nil || g2 != g {
		t.Fatalf("no-op %v %d", err, g2)
	}
	e.Deliver("metal-a")
	e.WantPhase(id, tenants.Converging, "")
	// An invalid value is refused by validation.
	bad := resources.DiskLimitsSpec{IOPSRead: -1}
	if _, err := e.Tenants.Apply(e.Ctx, id, tenants.Patch{DiskLimits: &bad}); err == nil {
		t.Fatal("invalid disk limits accepted")
	}
}

// A slot change is refused before it is declared (06 M5 「不可变」).
func TestImmutableSlot(t *testing.T) {
	e := setup(t)
	id := ready(t, e)
	spec := e.Spec(id)
	spec.Slot++
	err := e.DB.Tx(e.Ctx, func(tx pgx.Tx) error {
		_, err := tenants.PutSpec(e.Ctx, tx, "metal-a", id, spec)
		return err
	})
	if resources.CodeOf(err) != resources.CodeImmutableFieldChanged {
		t.Fatalf("slot change: %v", err)
	}
}

// Swapping, scheduling and purging share the same pool, including rows
// marked Used before a controller restart.
func TestProxyReuseAcrossTenants(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	e.AddHost("metal-a", 1, big)
	ids := e.AddProxies(10, 3)
	disabled := proxies.Disabled
	if _, err := proxies.Patch(e.Ctx, e.DB, ids[2], &disabled, nil); err != nil {
		t.Fatal(err)
	}
	first := ready(t, e)
	if _, err := e.Tenants.Apply(e.Ctx, first, tenants.Patch{Proxy: &tenants.ProxyChoice{Auto: true}}); err != nil {
		t.Fatal(err)
	}
	e.Deliver("metal-a")
	if e.Proxy(ids[0]).State != proxies.Used || *e.Tenant(first).ProxyID != ids[1] {
		t.Fatal("swap did not release the old proxy")
	}
	r, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: "next-round", Count: 2})
	if err != nil || r.Unschedulable != 1 {
		t.Fatalf("capacity after swap: %v %+v", err, r)
	}
	second := r.Tenants[0].ID
	if *e.Tenant(second).ProxyID != ids[0] || e.Proxy(ids[2]).State != proxies.Disabled {
		t.Fatal("wrong proxy in the next round")
	}
	if err := e.DB.Tx(e.Ctx, func(tx pgx.Tx) error { return tenants.Purge(e.Ctx, tx, "metal-a", second) }); err != nil {
		t.Fatal(err)
	}
	if e.Proxy(ids[0]).State != proxies.Used || e.Proxy(ids[0]).InUse {
		t.Fatal("purge did not release the proxy")
	}
	r, err = e.Sched.Provision(e.Ctx, scheduler.Request{Key: "after-purge", Count: 1})
	if err != nil || r.Unschedulable != 0 || *e.Tenant(r.Tenants[0].ID).ProxyID != ids[0] {
		t.Fatalf("purged proxy not reusable: %v %+v", err, r)
	}
}

func TestProxyStalePurgeCannotReleaseNewAssignment(t *testing.T) {
	e := setup(t)
	id := ready(t, e)
	pid := *e.Tenant(id).ProxyID
	e.Exec(`UPDATE proxies SET tenant_id = 'other' WHERE id = $1`, pid)
	if err := e.DB.Tx(e.Ctx, func(tx pgx.Tx) error { return tenants.Purge(e.Ctx, tx, "metal-a", id) }); err != nil {
		t.Fatal(err)
	}
	if e.Proxy(pid).State != proxies.Assigned {
		t.Fatal("purge released another assignment")
	}
}
