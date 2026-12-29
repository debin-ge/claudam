package tenants_test

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"claudam/internal/control/ctltest"
	"claudam/internal/control/proxies"
	"claudam/internal/control/tenants"
	"claudam/internal/core"
)

// specWith returns id's current spec bytes with slot and proxy replaced.
func specWith(t *testing.T, e *ctltest.Env, id string, slot int, addr string, port int) []byte {
	t.Helper()
	spec := e.Spec(id)
	spec.Slot = slot
	spec.Gateway.Proxy.Address, spec.Gateway.Proxy.Port = addr, port
	b, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func importIn(e *ctltest.Env, id string, spec []byte) ([]tenants.ProxyChange, error) {
	var ch []tenants.ProxyChange
	err := e.DB.Tx(e.Ctx, func(tx pgx.Tx) error {
		var err error
		ch, err = tenants.Import(e.Ctx, tx, "metal-a", id, spec)
		return err
	})
	return ch, err
}

// 03 §3.7: imported tenants get their id, slot and proxy back; a tenant
// that moved proxy after the backup leaves its old one Suspect; slot and
// proxy conflicts are refused without changes.
func TestImportTenant(t *testing.T) {
	e := setup(t)
	id := ready(t, e)
	old := e.Tenant(id)
	ids := e.AddProxies(40, 3)
	p2, p3 := e.Proxy(ids[0]), e.Proxy(ids[1])

	// The agent holds id on another proxy.
	ch, err := importIn(e, id, specWith(t, e, id, *old.Slot, p2.Address, p2.Port))
	if err != nil {
		t.Fatal(err)
	}
	if len(ch) != 2 || ch[0].Change != "OldProxySuspect" || ch[1].Change != "Free->Assigned" {
		t.Fatalf("changes %+v", ch)
	}
	if p := e.Proxy(*old.ProxyID); p.State != proxies.Suspect {
		t.Fatalf("old proxy %+v", p)
	}
	if p := e.Proxy(p2.ID); p.State != proxies.Assigned || p.TenantID == nil || *p.TenantID != id {
		t.Fatalf("new proxy %+v", p)
	}
	if tn := e.Tenant(id); *tn.ProxyID != p2.ID || *tn.Slot != *old.Slot {
		t.Fatalf("tenant %+v", tn)
	}

	// A tenant the database never knew.
	newID := "imp-" + id
	spec := specWith(t, e, id, 200, p3.Address, p3.Port)
	if _, err := importIn(e, newID, spec); err != nil {
		t.Fatal(err)
	}
	tn := e.Tenant(newID)
	if tn.Phase != tenants.Declared || tn.PhaseReason != tenants.ReasonImported || *tn.Slot != 200 || *tn.ProxyID != p3.ID {
		t.Fatalf("imported %+v", tn)
	}
	var holder string
	if err := e.DB.Pool.QueryRow(e.Ctx, `SELECT tenant_id FROM slots WHERE host = 'metal-a' AND slot = 200`).Scan(&holder); err != nil || holder != newID {
		t.Fatalf("slot %q %v", holder, err)
	}
	var n int
	_ = e.DB.Pool.QueryRow(e.Ctx, `SELECT count(*) FROM id_registry WHERE id_lower = $1`, core.IDKey(newID)).Scan(&n)
	if n != 1 {
		t.Fatal("id not registered")
	}
	// Importing again changes nothing.
	if ch, err := importIn(e, newID, spec); err != nil || len(ch) != 0 {
		t.Fatalf("again: %v %+v", err, ch)
	}

	// Conflicts: the slot of another tenant, the proxy of another tenant.
	if _, err := importIn(e, "imp-x", specWith(t, e, id, *old.Slot, "203.0.113.9", 1080)); !errors.Is(err, tenants.ErrImportConflict) {
		t.Fatalf("slot conflict: %v", err)
	}
	if _, err := importIn(e, "imp-y", specWith(t, e, id, 201, p2.Address, p2.Port)); !errors.Is(err, tenants.ErrImportConflict) {
		t.Fatalf("proxy conflict: %v", err)
	}
	// A proxy not in the pool.
	ch, err = importIn(e, "imp-z", specWith(t, e, id, 202, "203.0.113.9", 1080))
	if err != nil || len(ch) != 1 || ch[0].Change != "NotInPool" || e.Tenant("imp-z").ProxyID != nil {
		t.Fatalf("not in pool: %v %+v", err, ch)
	}
}

// Importing a previously purged tenant must not release another tenant's
// assignment, even if the old database row still has its previous proxy ID.
func TestTakeoverAfterProxyReuse(t *testing.T) {
	e := setup(t)
	id := ready(t, e)
	old := e.Tenant(id)
	current := e.Proxy(*old.ProxyID)
	next := e.Proxy(e.AddProxies(70, 1)[0])
	spec := specWith(t, e, id, *old.Slot, next.Address, next.Port)
	if err := e.DB.Tx(e.Ctx, func(tx pgx.Tx) error { return tenants.Purge(e.Ctx, tx, "metal-a", id) }); err != nil {
		t.Fatal(err)
	}
	if _, err := importIn(e, "other", specWith(t, e, id, 200, current.Address, current.Port)); err != nil {
		t.Fatal(err)
	}
	if _, err := importIn(e, id, spec); err != nil {
		t.Fatal(err)
	}
	if p := e.Proxy(current.ID); p.State != proxies.Assigned || p.TenantID == nil || *p.TenantID != "other" {
		t.Fatal("takeover disturbed a recycled proxy")
	}
}

func TestTakeoverCannotStealLiveProxy(t *testing.T) {
	e := setup(t)
	id := ready(t, e)
	original := e.Proxy(*e.Tenant(id).ProxyID)
	spec := specWith(t, e, id, 200, original.Address, original.Port)
	for _, state := range []string{proxies.Suspect, proxies.Bad, proxies.Duplicate, proxies.Free} {
		e.Exec(`UPDATE proxies SET state = $1 WHERE id = $2`, state, original.ID)
		if _, err := importIn(e, "other", spec); !errors.Is(err, tenants.ErrImportConflict) {
			t.Fatalf("%s: takeover should refuse a live reference, got %v", state, err)
		}
	}
	if e.Count(`SELECT count(*) FROM tenants WHERE proxy_id = $1`, original.ID) != 1 {
		t.Fatal("more than one tenant on the same proxy")
	}
}
