package sync

import (
	"context"
	"io"
	"log/slog"
	"os"
	gosync "sync"
	"testing"

	"claudam/internal/control/agentclient"
	"claudam/internal/control/ctltest"
	"claudam/internal/control/proxies"
	"claudam/internal/control/scheduler"
	"claudam/internal/control/tenants"
	"claudam/internal/faults"
	"claudam/internal/resources"
	"claudam/internal/store/pg/pgtest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Stop()
	os.Exit(code)
}

// fakeAgent records removals. Resources it already removed answer
// NotFound; secrets in inUse answer SecretInUse.
type fakeAgent struct {
	mu        gosync.Mutex
	removed   map[string]bool
	resources []string
	secrets   []string
	inUse     map[string]bool
}

func (f *fakeAgent) DeleteResource(_ context.Context, kind, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resources = append(f.resources, kind+"/"+name)
	if f.removed[kind+"/"+name] {
		return &agentclient.Error{Status: 404, Code: resources.CodeNotFound}
	}
	f.removed[kind+"/"+name] = true
	return nil
}

func (f *fakeAgent) DeleteSecret(_ context.Context, name string, version int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.inUse[name] {
		return &agentclient.Error{Status: 409, Code: resources.CodeSecretInUse}
	}
	f.secrets = append(f.secrets, name)
	return nil
}

func provision(t *testing.T, e *ctltest.Env, n int) []string {
	t.Helper()
	r, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: t.Name(), Count: n})
	if err != nil || r.Unschedulable != 0 {
		t.Fatalf("%v %+v", err, r)
	}
	var ids []string
	for _, b := range r.Tenants {
		ids = append(ids, b.ID)
	}
	e.Deliver("metal-a")
	if _, err := e.DB.Pool.Exec(e.Ctx, `UPDATE secrets SET delivered = true`); err != nil {
		t.Fatal(err)
	}
	return ids
}

func liveSecrets(t *testing.T, e *ctltest.Env) int {
	t.Helper()
	var n int
	if err := e.DB.Pool.QueryRow(e.Ctx, `SELECT count(*) FROM secrets WHERE purged_at IS NULL`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A tenant the agent reports Deleted is removed from the agent, marked
// purged and finished (slot, proxy, keys); a crash between the DELETE and
// the mark is finished by the next round. Then the secrets nothing
// references any more are deleted; those still in use on the agent wait.
func TestPurgeAndSecretCleanup(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	e.AddHost("metal-a", 1, ctltest.Capacity{Cores: 300, MemMiB: 512000, DiskGiB: 10000})
	e.AddProxies(10, 3)
	ids := provision(t, e, 2)
	gone, kept := ids[0], ids[1]
	proxyID := *e.Tenant(gone).ProxyID

	h := &hostSync{s: New(Config{DB: e.DB, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Hooks: Hooks{OnPurged: e.Status.OnPurged}}), name: "metal-a", log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	ag := &fakeAgent{removed: map[string]bool{}, inUse: map[string]bool{}}

	// Nothing finished yet: nothing removed.
	if err := h.purge(e.Ctx, ag); err != nil || len(ag.resources) != 0 {
		t.Fatalf("%v %v", err, ag.resources)
	}
	before := liveSecrets(t, e)
	if err := h.cleanSecrets(e.Ctx, ag, 2); err != nil || liveSecrets(t, e) != before {
		t.Fatalf("cleaned referenced secrets: %v", err)
	}

	if _, err := e.Tenants.Destroy(e.Ctx, gone, 0); err != nil {
		t.Fatal(err)
	}
	// Undelivered Absent: secrets wait for the delivery.
	if err := h.cleanSecrets(e.Ctx, ag, 2); err != nil || len(ag.secrets) != 0 {
		t.Fatalf("cleaned before delivery: %v %v", err, ag.secrets)
	}
	e.Deliver("metal-a")
	e.ReportTenant(gone, ctltest.Report{Phase: resources.TenantDeleted})
	e.WantPhase(gone, tenants.Deleted, "")

	restore := faults.Set(faults.CrashAt("sync:after-delete-before-mark-purged", 1))
	func() {
		defer func() {
			if r := recover(); r == nil {
				t.Fatal("no crash")
			}
		}()
		_ = h.purge(e.Ctx, ag)
	}()
	restore()
	e.WantPhase(gone, tenants.Deleted, "")
	if err := h.purge(e.Ctx, ag); err != nil {
		t.Fatal(err)
	}
	if len(ag.resources) != 2 || ag.resources[1] != "Tenant/"+gone {
		t.Fatalf("deletes %v", ag.resources)
	}
	tn := e.WantPhase(gone, tenants.Purged, "")
	if tn.PurgedAt == nil || e.Proxy(proxyID).State != proxies.Used {
		t.Fatalf("not finished %+v", tn)
	}
	if r, err := e.DB.GetResource(e.Ctx, "metal-a", resources.KindTenant, gone); err != nil || r.DeletedAt == nil {
		t.Fatalf("resource %v %+v", err, r)
	}
	// Another round does nothing more.
	if err := h.purge(e.Ctx, ag); err != nil || len(ag.resources) != 2 {
		t.Fatalf("%v %v", err, ag.resources)
	}

	// The purged tenant's two secrets go; one still in use waits.
	spec := e.Spec(kept)
	ag.inUse["proxy-"+gone] = true
	if err := h.cleanSecrets(e.Ctx, ag, 2); err != nil {
		t.Fatal(err)
	}
	if liveSecrets(t, e) != before-1 {
		t.Fatalf("%d live secrets, want %d (%v)", liveSecrets(t, e), before-1, ag.secrets)
	}
	delete(ag.inUse, "proxy-"+gone)
	if err := h.cleanSecrets(e.Ctx, ag, 2); err != nil {
		t.Fatal(err)
	}
	if liveSecrets(t, e) != before-2 {
		t.Fatalf("%d live secrets, want %d", liveSecrets(t, e), before-2)
	}
	for _, s := range ag.secrets {
		if s == spec.Gateway.Proxy.Credentials.Name || s == spec.Work.RootPasswordHash.Name {
			t.Fatalf("deleted a secret of a live tenant: %s", s)
		}
	}
}
