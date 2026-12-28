package scheduler_test

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"sync"
	"testing"
	"time"

	"claudam/internal/control/ctltest"
	"claudam/internal/control/scheduler"
	"claudam/internal/control/tenants"
	"claudam/internal/faults"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

func approve(e *ctltest.Env, id string) (scheduler.Brief, error) {
	return e.Sched.Approve(e.Ctx, scheduler.Approval{Request: id, By: "token"})
}

func approvals(t *testing.T) *ctltest.Env {
	t.Helper()
	e := ctltest.New(t, 3, 4)
	e.AddHost("metal-a", 1, big)
	e.AddProxies(10, 40)
	e.AddUser("a", 1)
	return e
}

// request reads one request.
func request(t *testing.T, e *ctltest.Env, id string) pg.EnvRequest {
	t.Helper()
	list, err := e.DB.Requests(e.Ctx, pg.RequestQuery{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range list {
		if r.ID == id {
			return r
		}
	}
	t.Fatalf("no request %s", id)
	return pg.EnvRequest{}
}

func conflictReason(err error) string {
	if re, ok := resources.AsError(err); ok && re.Code == resources.CodeConflict {
		s, _ := re.Details["reason"].(string)
		return s
	}
	return ""
}

// However often and by however many a request is approved, it is one
// tenant, one owner and one mail (06 M14 「申请」).
func TestApproveOnce(t *testing.T) {
	e := approvals(t)
	e.Request("r1", "a", "nodejs")
	var wg sync.WaitGroup
	got := make([]scheduler.Brief, 8)
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var err error
			if got[i], err = approve(e, "r1"); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	for _, b := range got {
		if b.ID == "" || b.ID != got[0].ID || b.Phase != tenants.Scheduled {
			t.Fatalf("%+v", got)
		}
	}
	tn := e.Tenant(got[0].ID)
	if tn.OwnerID == nil || *tn.OwnerID != "a" || tn.Ownership != tenants.Assigned || tn.OwnerVersion != 1 || strings.Join(tn.Software, ",") != "nodejs" {
		t.Fatalf("%+v", tn)
	}
	if r := request(t, e, "r1"); r.State != pg.RequestApproved || r.TenantID == nil || *r.TenantID != tn.ID || r.DecidedBy != "token" || r.DecidedAt == nil {
		t.Fatalf("%+v", r)
	}
	if n := e.Count(`SELECT count(*) FROM tenants`); n != 1 {
		t.Fatalf("%d tenants", n)
	}
	if n := e.Count(`SELECT count(*) FROM mail_outbox WHERE user_id = 'a' AND kind = $1 AND data->>'environment' = $2`, pg.NoticeApproved, tn.ID); n != 1 {
		t.Fatalf("%d mails", n)
	}
	if _, _, err := tenants.LoginPrivateKey(e.Ctx, e.DB.Pool, e.Vault, tn.ID); err != nil {
		t.Fatalf("no login key: %v", err)
	}
}

// A crash part way leaves nothing of an approval, and the next one does all
// of it (06 M14 「申请」).
func TestApproveCrash(t *testing.T) {
	e := approvals(t)
	e.Request("r1", "a")
	restore := faults.Set(faults.CrashAt("schedule:pre-commit", 1))
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("no crash")
			}
		}()
		_, _ = approve(e, "r1")
	}()
	restore()
	if n := e.Count(`SELECT (SELECT count(*) FROM tenants) + (SELECT count(*) FROM mail_outbox) + (SELECT count(*) FROM resources WHERE kind = 'Tenant') + (SELECT count(*) FROM proxies WHERE state <> 'Free')`); n != 0 {
		t.Fatalf("%d rows left behind", n)
	}
	if r := request(t, e, "r1"); r.State != pg.RequestPending {
		t.Fatalf("%+v", r)
	}
	b, err := approve(e, "r1")
	if err != nil {
		t.Fatal(err)
	}
	e.WantPhase(b.ID, tenants.Scheduled, "")
}

// What an approval looks at again (12 §6): the user, their limit and the
// catalogue may have changed since the request.
func TestApproveChecks(t *testing.T) {
	e := approvals(t)
	limit := func(n int) {
		t.Helper()
		if _, err := e.DB.PatchUser(e.Ctx, "a", pg.UserPatch{TenantLimit: &n, At: e.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	disable := func(on bool) {
		t.Helper()
		if _, err := e.DB.PatchUser(e.Ctx, "a", pg.UserPatch{Disabled: &on, At: e.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	untouched := func() {
		t.Helper()
		if r := request(t, e, "r1"); r.State != pg.RequestPending || r.TenantID != nil {
			t.Fatalf("%+v", r)
		}
	}
	if _, err := approve(e, "nope"); !errors.Is(err, pg.ErrNotFound) {
		t.Fatal(err)
	}
	e.PutSoftware("tool", "true", "true")
	e.Request("r1", "a", "tool", "nodejs")

	limit(0)
	if _, err := approve(e, "r1"); !errors.Is(err, pg.ErrTenantLimit) {
		t.Fatal(err)
	}
	untouched()
	limit(1)
	disable(true)
	if _, err := approve(e, "r1"); conflictReason(err) != tenants.ReasonUserDisabled {
		t.Fatal(err)
	}
	untouched()
	disable(false)
	e.Exec(`UPDATE user_sessions SET revoked_at = NULL`) // logged in again

	// The operator gave the user a tenant by hand in the meantime.
	r, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k", Count: 1})
	if err != nil {
		t.Fatal(err)
	}
	user := "a"
	if _, err := e.Tenants.SetOwner(e.Ctx, r.Tenants[0].ID, &user); err != nil {
		t.Fatal(err)
	}
	if _, err := approve(e, "r1"); !errors.Is(err, pg.ErrTenantLimit) {
		t.Fatal(err)
	}
	untouched()
	limit(2)

	// An item of the request is no longer in the catalogue.
	e.DeleteSoftware("tool")
	_, err = approve(e, "r1")
	if re, ok := resources.AsError(err); !ok || re.Code != resources.CodeSchemaInvalidValue || strings.Join(re.Details["unknown"].([]string), ",") != "tool" {
		t.Fatal(err)
	}
	untouched()
	// Nor is one approved without what it requires.
	_, err = e.Sched.Approve(e.Ctx, scheduler.Approval{Request: "r1", Software: &[]string{"meridian", "nodejs"}, By: "token"})
	if re, ok := resources.AsError(err); !ok || re.Code != resources.CodeSchemaInvalidValue || re.Details["item"] != "meridian" {
		t.Fatal(err)
	}
	untouched()
	b, err := e.Sched.Approve(e.Ctx, scheduler.Approval{Request: "r1", Software: &[]string{"nodejs", "meridian"}, By: "token"})
	if err != nil {
		t.Fatal(err)
	}
	if got := e.Tenant(b.ID).Software; strings.Join(got, ",") != "nodejs,meridian" {
		t.Fatalf("installs %v", got)
	}
	if r := request(t, e, "r1"); strings.Join(r.Software, ",") != "tool,nodejs" {
		t.Fatalf("the request changed: %+v", r)
	}

	// Rejected and withdrawn ones stay so.
	limit(5)
	e.Request("r2", "a")
	if _, err := e.DB.RejectRequest(e.Ctx, "r2", "not now", "token", e.Now()); err != nil {
		t.Fatal(err)
	}
	e.Request("r3", "a")
	if err := e.DB.WithdrawRequest(e.Ctx, "a", "a-s", "r3", e.Now(), pg.Audit{Method: "DELETE", Path: "requests", Actor: pg.Actor("a")}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"r2", "r3"} {
		if _, err := approve(e, id); !errors.Is(err, pg.ErrAlreadyDecided) {
			t.Fatalf("%s: %v", id, err)
		}
		if _, err := e.DB.RejectRequest(e.Ctx, id, "", "token", e.Now()); !errors.Is(err, pg.ErrAlreadyDecided) {
			t.Fatalf("%s: %v", id, err)
		}
	}
	if n := e.Count(`SELECT count(*) FROM mail_outbox WHERE kind = $1`, pg.NoticeRejected); n != 1 {
		t.Fatalf("%d mails about rejections", n)
	}
}

// Without a proxy the request is still approved; its tenant waits like any
// other and is the user's already.
func TestApproveWaits(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	e.AddHost("metal-a", 1, big)
	e.AddUser("a", 1)
	e.Request("r1", "a")
	b, err := approve(e, "r1")
	if err != nil || b.Phase != tenants.Unschedulable {
		t.Fatalf("%+v %v", b, err)
	}
	tn := e.WantPhase(b.ID, tenants.Unschedulable, tenants.ReasonNoFreeProxy)
	if tn.OwnerID == nil || *tn.OwnerID != "a" || e.Events(resources.EvCPTenantUnschedulable) != 1 {
		t.Fatalf("%+v", tn)
	}
	e.AddProxies(10, 1)
	if err := e.Sched.Reschedule(e.Ctx); err != nil {
		t.Fatal(err)
	}
	if tn := e.WantPhase(b.ID, tenants.Scheduled, ""); tn.OwnerID == nil || tn.OwnerVersion != 1 {
		t.Fatalf("%+v", tn)
	}
}

// Approval, rejection, withdrawal, a lowered limit, disabling, a tenant
// given by hand and closing the account at the same moment (06 M14
// 「批准与交接」): whoever wins, no tenant too many, no second mail, no
// request in between.
func TestApproveRaces(t *testing.T) {
	e := approvals(t)
	const rounds = 18
	spare, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: "spare", Count: rounds})
	if err != nil || spare.Unschedulable != 0 {
		t.Fatalf("%+v %v", spare, err)
	}
	seen := map[string]int{}
	for i := range rounds {
		u, r := fmt.Sprintf("u%d", i), fmt.Sprintf("req%d", i)
		e.AddUser(u, 1)
		e.Request(r, u)
		zero, yes := 0, true
		ops := []func() error{
			func() error { _, err := approve(e, r); return err },
			func() error { _, err := approve(e, r); return err },
			func() error {
				return e.DB.WithdrawRequest(e.Ctx, u, u+"-s", r, e.Now(), pg.Audit{Method: "DELETE", Path: "requests", Actor: pg.Actor(u)})
			},
			func() error { _, err := e.DB.RejectRequest(e.Ctx, r, "no", "token", e.Now()); return err },
			func() error { return e.DB.DeleteUser(e.Ctx, u, u+"-s", nil) },
			func() error { return e.Sched.Reschedule(e.Ctx) },
		}
		switch i % 3 {
		case 0:
			ops = append(ops, func() error {
				_, err := e.DB.PatchUser(e.Ctx, u, pg.UserPatch{TenantLimit: &zero, At: e.Now()})
				return err
			})
		case 1:
			ops = append(ops, func() error {
				_, err := e.DB.PatchUser(e.Ctx, u, pg.UserPatch{Disabled: &yes, At: e.Now()})
				return err
			})
		case 2:
			ops = append(ops, func() error { _, err := e.Tenants.SetOwner(e.Ctx, spare.Tenants[i].ID, &u); return err })
		}
		var wg sync.WaitGroup
		for k := range ops {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if k > 1 { // the approvals take longer to get going
					time.Sleep(rand.N(4 * time.Millisecond))
				}
				err := ops[k]()
				for _, fine := range []error{nil, pg.ErrNotFound, pg.ErrAlreadyDecided, pg.ErrTenantLimit, pg.ErrOwnsTenants, pg.ErrUserDisabled, pg.ErrSessionEnded} {
					if errors.Is(err, fine) {
						return
					}
				}
				re, ok := resources.AsError(err)
				if !ok || (re.Code != resources.CodeNotFound && conflictReason(err) != tenants.ReasonUserDisabled) {
					t.Errorf("round %d: %v", i, err)
				}
			}()
		}
		wg.Wait()

		q := request(t, e, r)
		seen[q.State]++
		opened := e.Count(`SELECT count(*) FROM tenants WHERE owner_user_id = $1 AND id <> $2`, u, spare.Tenants[i].ID)
		byHand := e.Count(`SELECT count(*) FROM tenants WHERE owner_user_id = $1 AND id = $2`, u, spare.Tenants[i].ID)
		mails := func(kind string) int {
			return e.Count(`SELECT count(*) FROM mail_outbox WHERE user_id = $1 AND kind = $2`, u, kind)
		}
		switch {
		case q.State == pg.RequestPending && q.UserID == nil:
			t.Fatalf("round %d: a pending request of nobody", i)
		case (q.State == pg.RequestApproved) != (opened == 1) || opened > 1 || (q.State == pg.RequestApproved) != (q.TenantID != nil):
			t.Fatalf("round %d: %s with %d tenants opened, %v", i, q.State, opened, q.TenantID)
		case mails(pg.NoticeApproved) != opened:
			t.Fatalf("round %d: %d mails for %d tenants", i, mails(pg.NoticeApproved), opened)
		case q.UserID != nil && (mails(pg.NoticeRejected) == 1) != (q.State == pg.RequestRejected):
			t.Fatalf("round %d: %s with %d mails", i, q.State, mails(pg.NoticeRejected))
		case q.UserID == nil && opened+byHand > 0:
			t.Fatalf("round %d: tenants of a closed account", i)
		}
	}
	t.Logf("how the requests ended: %v", seen)
	if n := e.Count(`SELECT count(*) FROM tenants WHERE id NOT IN (SELECT tenant_id FROM environment_requests WHERE tenant_id IS NOT NULL)`); n != rounds {
		t.Fatalf("%d tenants without a request, want the %d spare ones", n, rounds)
	}
}
