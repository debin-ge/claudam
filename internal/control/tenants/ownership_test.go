package tenants_test

import (
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"claudam/internal/control/ctltest"
	"claudam/internal/control/scheduler"
	"claudam/internal/control/tenants"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

func setOwner(t *testing.T, e *ctltest.Env, id string, user *string, pending bool) {
	t.Helper()
	got, err := e.Tenants.SetOwner(e.Ctx, id, user)
	if err != nil || got != pending {
		t.Fatalf("SetOwner: pending %v, want %v (%v)", got, pending, err)
	}
}

func who(id string) *string { return &id }

// wantOwner checks a tenant's ownership; "" is nobody.
func wantOwner(t *testing.T, e *ctltest.Env, id, state, owner, next string, version int64) tenants.Tenant {
	t.Helper()
	str := func(s *string) string {
		if s == nil {
			return ""
		}
		return *s
	}
	tn := e.Tenant(id)
	if tn.Ownership != state || str(tn.OwnerID) != owner || str(tn.NextOwnerID) != next || tn.OwnerVersion != version ||
		(tn.TransferStartedAt != nil) != (state == tenants.Transferring) {
		t.Fatalf("ownership %s of %q, next %q, version %d, since %v; want %s of %q, next %q, version %d",
			tn.Ownership, str(tn.OwnerID), str(tn.NextOwnerID), tn.OwnerVersion, tn.TransferStartedAt, state, owner, next, version)
	}
	return tn
}

func wantCleanup(t *testing.T, e *ctltest.Env, id, ssh, services, data string) {
	t.Helper()
	_, v, err := tenants.Ownership(e.Ctx, e.DB.Pool, e.Tenant(id))
	if err != nil {
		t.Fatal(err)
	}
	if want := (tenants.Cleanup{SSH: ssh, Services: services, Data: data}); v.Cleanup == nil || *v.Cleanup != want {
		t.Fatalf("cleanup %+v, want %+v", v.Cleanup, want)
	}
}

const (
	cDone    = tenants.CleanupDone
	cPending = tenants.CleanupPending
)

// owned is a delivered tenant of user a, with a login key in the access
// point and an open port. Users b and c exist, c is disabled.
func owned(t *testing.T) (*ctltest.Env, string) {
	t.Helper()
	e, id := svcReady(t)
	for _, u := range []string{"a", "b", "c"} {
		e.AddUser(u, 1)
	}
	disable(t, e, "c", true)
	withAP(t, e)
	if _, err := e.Tenants.SetServicePorts(e.Ctx, id, ports(3456)); err != nil {
		t.Fatal(err)
	}
	e.Deliver(apHost)
	hostKeys(t, e, id)
	accounts(e, "", true)
	setOwner(t, e, id, who("a"), false)
	return e, id
}

func disable(t *testing.T, e *ctltest.Env, user string, on bool) {
	t.Helper()
	if _, err := e.DB.PatchUser(e.Ctx, user, pg.UserPatch{Disabled: &on, At: e.Now()}); err != nil {
		t.Fatal(err)
	}
}

// accounts reports that the access point went through its accounts; stuck
// is a tenant whose account it could not change.
func accounts(e *ctltest.Env, stuck string, ok bool) {
	c := resources.Condition{Type: resources.CondAccountsInSync, Class: resources.ClassHealth, Status: resources.CondTrue, Reason: resources.ReasonHealthy,
		ObservedGeneration: e.AccessPoint(apHost).Generation}
	if !ok {
		c.Status, c.Reason = resources.CondFalse, "ApplyFailed"
		c.Details, _ = json.Marshal(map[string]any{"tenants": []string{stuck}})
	}
	e.ReportAccessPoint(apHost, resources.AccessPointStatus{CommonStatus: resources.CommonStatus{Phase: "Ready", Conditions: []resources.Condition{c}}})
}

var gatewaySteps = []string{resources.CondGatewayFirewalled, resources.CondGatewayConfigured}

// remade reports the tenant Ready with a new work VM and its gateway up to
// date.
func remade(t *testing.T, e *ctltest.Env, id string) {
	t.Helper()
	e.Deliver(apHost)
	e.ReportTenant(id, ctltest.Report{Phase: resources.TenantReady, EverReady: true, Steps: gatewaySteps, WorkHostKeys: []string{ed25519Line(t)}})
}

func reset(t *testing.T, e *ctltest.Env, id string) {
	t.Helper()
	if _, err := e.Tenants.ResetWork(e.Ctx, id, ""); err != nil {
		t.Fatal(err)
	}
}

func evaluate(t *testing.T, e *ctltest.Env, id string) {
	t.Helper()
	if err := e.Status.Evaluate(e.Ctx, id); err != nil {
		t.Fatal(err)
	}
}

// Giving a tenant that is nobody's to a user changes nothing else in it
// (05 §2.8).
func TestFirstAssignment(t *testing.T) {
	e, id := svcReady(t)
	e.AddUser("a", 0) // the limit is for requests only
	e.AddUser("b", 1)
	withAP(t, e)
	if _, err := e.Tenants.SetServicePorts(e.Ctx, id, ports(3456)); err != nil {
		t.Fatal(err)
	}
	hostKeys(t, e, id)
	key, route, gen, ap := loginKey(t, e, id), open(e, id, 3456), e.Gen(id), e.AccessPoint(apHost).Generation
	if route == "" {
		t.Fatal("the port is not open")
	}
	wantOwner(t, e, id, tenants.Unassigned, "", "", 0)
	setOwner(t, e, id, nil, false)
	wantOwner(t, e, id, tenants.Unassigned, "", "", 0)

	setOwner(t, e, id, who("a"), false)
	setOwner(t, e, id, who("a"), false)
	wantOwner(t, e, id, tenants.Assigned, "a", "", 1)
	if string(loginKey(t, e, id)) != string(key) || open(e, id, 3456) != route || e.Gen(id) != gen || e.AccessPoint(apHost).Generation != ap {
		t.Fatal("the first assignment touched the tenant")
	}
	owner, v, err := tenants.Ownership(e.Ctx, e.DB.Pool, e.Tenant(id))
	if err != nil || owner == nil || owner.ID != "a" || v.Cleanup != nil || v.NextOwner != nil || v.StartedAt != nil {
		t.Fatalf("%+v %+v %v", owner, v, err)
	}
	if err := e.DB.OwnsTenant(e.Ctx, "a", id); err != nil {
		t.Fatal(err)
	}
	if err := e.DB.OwnsTenant(e.Ctx, "b", id); !errors.Is(err, pg.ErrNotFound) {
		t.Fatalf("someone else: %v", err)
	}
}

// A handover, step by step (05 §2.8). The order in which the parts are
// cleaned up does not matter, nothing is given on before the last one, and
// every step works from the database alone: a new process carries on.
func TestHandover(t *testing.T) {
	e, id := owned(t)
	inc, routeBefore := e.Spec(id).Work.Incarnation, open(e, id, 3456)
	if routeBefore == "" || !slices.Contains(accountIDs(e.AccessPoint(apHost)), id) {
		t.Fatal("nothing to take away")
	}
	setOwner(t, e, id, who("b"), true)
	tn := wantOwner(t, e, id, tenants.Transferring, "a", "b", 2)
	if tn.TransferIncarnation != inc || len(tn.Services) != 0 || e.Spec(id).Gateway.Services != nil {
		t.Fatalf("%+v", tn)
	}
	noStoredKey(t, e, id)
	if keyView(t, e, id) != nil || open(e, id, 3456) != "" || slices.Contains(accountIDs(e.AccessPoint(apHost)), id) {
		t.Fatal("the old owner still gets in")
	}
	hidden := func() {
		t.Helper()
		for _, u := range []string{"a", "b"} {
			if err := e.DB.OwnsTenant(e.Ctx, u, id); !errors.Is(err, pg.ErrNotFound) {
				t.Fatalf("%s sees the tenant: %v", u, err)
			}
		}
		evaluate(t, e, id)
		wantOwner(t, e, id, tenants.Transferring, "a", "b", 2)
	}
	hidden()
	wantCleanup(t, e, id, cPending, cPending, cPending)
	// Asking again tells how far it is.
	setOwner(t, e, id, who("b"), true)

	// The gateway closed the ports; the work VM is still the old one, even
	// if it reports its host key once more.
	remade(t, e, id)
	hidden()
	wantCleanup(t, e, id, cPending, cDone, cPending)
	// The access point has not looked at the new list, then could not
	// write this tenant's account, then only another one's.
	accounts(e, id, false)
	hidden()
	wantCleanup(t, e, id, cPending, cDone, cPending)
	accounts(e, "zzzz", false)
	hidden()
	wantCleanup(t, e, id, cDone, cDone, cPending)

	// Only the reset is left. Declared is not done, nor is a late report
	// of the old work VM.
	old := e.Gen(id)
	reset(t, e, id)
	hidden()
	e.Deliver(apHost)
	e.ReportTenant(id, ctltest.Report{Generation: old, Phase: resources.TenantReady, EverReady: true, Steps: gatewaySteps, WorkIncarnation: inc, WorkHostKeys: []string{ed25519Line(t)}})
	hidden()
	e.ReportTenant(id, ctltest.Report{Phase: resources.TenantProvisioning, EverReady: true, Steps: gatewaySteps, WorkHostKeys: []string{ed25519Line(t)}})
	hidden()
	wantCleanup(t, e, id, cDone, cDone, cPending)

	remade(t, e, id)
	wantOwner(t, e, id, tenants.Assigned, "b", "", 3)
	if err := e.DB.OwnsTenant(e.Ctx, "b", id); err != nil {
		t.Fatal(err)
	}
	if err := e.DB.OwnsTenant(e.Ctx, "a", id); !errors.Is(err, pg.ErrNotFound) {
		t.Fatalf("the old owner: %v", err)
	}
	if keyView(t, e, id) != nil {
		t.Fatal("the new owner starts with a key they did not make")
	}
	if n := e.Count(`SELECT count(*) FROM audit_log WHERE actor = 'system' AND method = 'PUT' AND target_kind = 'Tenant' AND target_name = $1
		AND request_summary->>'result' = 'handedOver' AND request_summary->>'user' = 'b'`, id); n != 1 {
		t.Fatalf("%d audit records", n)
	}
	// It is theirs to use.
	if _, err := e.Tenants.GenerateAccessKey(e.Ctx, id); err != nil {
		t.Fatal(err)
	}
	evaluate(t, e, id)
	wantOwner(t, e, id, tenants.Assigned, "b", "", 3)
}

// Taking a tenant from its owner without a next one is a handover too.
func TestHandoverToNobody(t *testing.T) {
	e, id := owned(t)
	setOwner(t, e, id, nil, true)
	wantOwner(t, e, id, tenants.Transferring, "a", "", 2)
	if _, err := e.Tenants.SetOwner(e.Ctx, id, who("b")); reasonIs(t, err) != tenants.ReasonOwnershipPending {
		t.Fatal(err)
	}
	accounts(e, "", true)
	reset(t, e, id)
	remade(t, e, id)
	wantOwner(t, e, id, tenants.Unassigned, "", "", 3)
	setOwner(t, e, id, who("b"), false)
	wantOwner(t, e, id, tenants.Assigned, "b", "", 4)
}

func reasonIs(t *testing.T, err error) string {
	t.Helper()
	r, _ := reasonOf(t, err)
	return r
}

// A next owner who is disabled on the way does not get it; the operator
// can let it go to nobody, which is done at once when all is clean.
func TestHandoverNextOwnerDisabled(t *testing.T) {
	e, id := owned(t)
	setOwner(t, e, id, who("b"), true)
	disable(t, e, "b", true)
	accounts(e, "", true)
	reset(t, e, id)
	remade(t, e, id)
	wantCleanup(t, e, id, cDone, cDone, cDone)
	wantOwner(t, e, id, tenants.Transferring, "a", "b", 2)
	if _, err := e.Tenants.SetOwner(e.Ctx, id, who("a")); reasonIs(t, err) != tenants.ReasonOwnershipPending {
		t.Fatal(err)
	}
	setOwner(t, e, id, nil, false)
	wantOwner(t, e, id, tenants.Unassigned, "", "", 3)
	for _, u := range []string{"b", "c"} {
		if _, err := e.Tenants.SetOwner(e.Ctx, id, who(u)); reasonIs(t, err) != tenants.ReasonUserDisabled {
			t.Fatal(err)
		}
	}

	// Enabled again, the next look finishes it.
	setOwner(t, e, id, who("a"), false)
	if _, err := e.Tenants.SetOwner(e.Ctx, id, who("b")); reasonIs(t, err) != tenants.ReasonUserDisabled {
		t.Fatal(err)
	}
	disable(t, e, "b", false)
	setOwner(t, e, id, who("b"), true)
	disable(t, e, "b", true)
	reset(t, e, id)
	remade(t, e, id)
	wantOwner(t, e, id, tenants.Transferring, "a", "b", 5)
	disable(t, e, "b", false)
	evaluate(t, e, id)
	wantOwner(t, e, id, tenants.Assigned, "b", "", 6)
}

// While a tenant is handed over nobody can put a new way in; taking one
// away still works (05 §2.8).
func TestHandoverRefusals(t *testing.T) {
	e, id := owned(t)
	setOwner(t, e, id, who("b"), true)
	k, err := tenants.ParseAccessKey(ed25519Line(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Tenants.SetAccessKey(e.Ctx, id, k); reasonIs(t, err) != tenants.ReasonOwnershipPending {
		t.Fatal(err)
	}
	if _, err := e.Tenants.GenerateAccessKey(e.Ctx, id); reasonIs(t, err) != tenants.ReasonOwnershipPending {
		t.Fatal(err)
	}
	if _, err := e.Tenants.SetServicePorts(e.Ctx, id, ports(3456)); reasonIs(t, err) != tenants.ReasonOwnershipPending {
		t.Fatal(err)
	}
	if err := e.Tenants.ClearAccessKey(e.Ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Tenants.SetServicePorts(e.Ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Tenants.SetOwner(e.Ctx, id, who("nobody")); !isCode(err, resources.CodeNotFound) {
		t.Fatal(err)
	}
	if _, err := e.Tenants.SetOwner(e.Ctx, "zzzz", who("a")); !errors.Is(err, pg.ErrNotFound) && !isCode(err, resources.CodeNotFound) {
		t.Fatal(err)
	}
	if err := e.DB.DeleteUser(e.Ctx, "a", "", nil); !errors.Is(err, pg.ErrOwnsTenants) {
		t.Fatalf("the old owner leaves: %v", err)
	}
	if err := e.DB.DeleteUser(e.Ctx, "b", "", nil); !errors.Is(err, pg.ErrOwnsTenants) {
		t.Fatalf("the next owner leaves: %v", err)
	}
}

// A tenant that waits for a host can change hands too: no VM of the old
// owner ever was, so the first one that is Ready is the new owner's. It
// gets no login key when it is placed in between.
func TestHandoverUnscheduled(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	e.AddUser("a", 1)
	e.AddUser("b", 1)
	r, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k", Count: 1})
	if err != nil || r.Unschedulable != 1 {
		t.Fatalf("%v %+v", err, r)
	}
	id := r.Tenants[0].ID
	setOwner(t, e, id, who("a"), false)
	setOwner(t, e, id, who("b"), true)
	if tn := wantOwner(t, e, id, tenants.Transferring, "a", "b", 2); tn.TransferIncarnation != 0 {
		t.Fatalf("%+v", tn)
	}
	wantCleanup(t, e, id, cDone, cDone, cPending)
	evaluate(t, e, id)

	e.AddHost(apHost, 1, big)
	e.AddProxies(10, 2)
	if err := e.Sched.Reschedule(e.Ctx); err != nil {
		t.Fatal(err)
	}
	e.WantPhase(id, tenants.Scheduled, "")
	if keyView(t, e, id) != nil {
		t.Fatal("a login key in a handover")
	}
	remade(t, e, id)
	wantOwner(t, e, id, tenants.Assigned, "b", "", 3)
}

// Deleting a tenant ends its handover: it stays with the owner it was
// taken from, for the record, and holds neither of them (05 §2.8).
func TestHandoverDestroyed(t *testing.T) {
	e, id := owned(t)
	setOwner(t, e, id, who("b"), true)
	if _, err := e.Tenants.Destroy(e.Ctx, id, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Tenants.SetOwner(e.Ctx, id, nil); !isCode(err, resources.CodeConflict) {
		t.Fatal(err)
	}
	evaluate(t, e, id)
	wantOwner(t, e, id, tenants.Transferring, "a", "b", 2)
	if err := e.DB.Tx(e.Ctx, func(tx pgx.Tx) error { return tenants.Purge(e.Ctx, tx, apHost, id) }); err != nil {
		t.Fatal(err)
	}
	wantOwner(t, e, id, tenants.Assigned, "a", "", 2)
	for _, u := range []string{"b", "a"} {
		if err := e.DB.DeleteUser(e.Ctx, u, "", nil); err != nil {
			t.Fatal(err)
		}
	}
	wantOwner(t, e, id, tenants.Unassigned, "", "", 2)

	// One that never had a host is gone at once.
	e.AddUser("d", 1)
	e.AddUser("f", 1)
	e.Exec(`UPDATE proxies SET state = 'Bad' WHERE state IN ('Free', 'Used')`)
	r, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k2", Count: 1})
	if err != nil || r.Unschedulable != 1 {
		t.Fatalf("%v %+v", err, r)
	}
	id = r.Tenants[0].ID
	setOwner(t, e, id, who("d"), false)
	setOwner(t, e, id, who("f"), true)
	if _, err := e.Tenants.Destroy(e.Ctx, id, 0); err != nil {
		t.Fatal(err)
	}
	wantOwner(t, e, id, tenants.Assigned, "d", "", 2)
}

// Owners, status reports, the minute's look and leaving users at once:
// nothing deadlocks, and nobody is left with half a tenant (06 M14
// 「批准与交接」).
func TestOwnershipConcurrent(t *testing.T) {
	e, id := owned(t)
	setOwner(t, e, id, who("b"), true)
	accounts(e, "", true)
	reset(t, e, id)
	e.Deliver(apHost)
	key := ed25519Line(t)
	gen := e.Gen(id)
	spec := e.Spec(id)
	report := func() error {
		return e.DB.Tx(e.Ctx, func(tx pgx.Tx) error {
			t, err := tenants.Lock(e.Ctx, tx, id)
			if err != nil {
				return err
			}
			if _, err := tenants.StoreWorkHostKey(e.Ctx, tx, id, resources.TenantReady, spec,
				resources.TenantStatus{Work: &resources.WorkStatus{Incarnation: spec.Work.Incarnation, SSHHostKeys: []string{key}}}); err != nil {
				return err
			}
			_, err = tenants.FinishHandover(e.Ctx, tx, &t)
			return err
		})
	}
	st, err := json.Marshal(resources.TenantStatus{CommonStatus: resources.CommonStatus{ObservedGeneration: gen, Phase: resources.TenantReady, Conditions: []resources.Condition{
		{Type: resources.CondGatewayFirewalled, Class: resources.ClassStep, Status: resources.CondTrue, ObservedGeneration: gen},
		{Type: resources.CondGatewayConfigured, Class: resources.ClassStep, Status: resources.CondTrue, ObservedGeneration: gen}}}, EverReady: true})
	if err != nil {
		t.Fatal(err)
	}
	e.ReportTenantStatus(id, resources.TenantReady, st)
	wantOwner(t, e, id, tenants.Transferring, "a", "b", 2)

	var wg sync.WaitGroup
	run := func(fn func() error, fine ...error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 5 {
				err := fn()
				if err != nil && !isCode(err, resources.CodeConflict) && !isCode(err, resources.CodeNotFound) &&
					!slices.ContainsFunc(fine, func(f error) bool { return errors.Is(err, f) }) {
					t.Error(err)
				}
			}
		}()
	}
	run(report)
	run(func() error { return e.Status.Evaluate(e.Ctx, id) })
	run(func() error { _, err := e.Tenants.SetOwner(e.Ctx, id, who("b")); return err })
	run(func() error { _, err := e.Tenants.SetOwner(e.Ctx, id, nil); return err })
	run(func() error { _, err := e.Tenants.SetOwner(e.Ctx, id, who("a")); return err })
	run(func() error { return e.DB.DeleteUser(e.Ctx, "b", "", nil) }, pg.ErrOwnsTenants, pg.ErrNotFound)
	run(func() error { return e.DB.DeleteUser(e.Ctx, "a", "", nil) }, pg.ErrOwnsTenants, pg.ErrNotFound)
	wg.Wait()
	if n := e.Count(`SELECT count(*) FROM tenants t WHERE id = $1 AND (
		(owner_user_id IS NULL) <> (ownership_state = 'Unassigned') OR (next_owner_user_id IS NOT NULL AND ownership_state <> 'Transferring'))`, id); n != 0 {
		t.Fatalf("a torn ownership: %+v", e.Tenant(id))
	}
}
