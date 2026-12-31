package commerce_test

import (
	"context"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"claudam/internal/control/commerce"
	"claudam/internal/control/ctltest"
	"claudam/internal/control/mockpay"
	"claudam/internal/control/tenants"
	"claudam/internal/faults"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
	"claudam/internal/store/pg/pgtest"
)

func TestMain(m *testing.M) { code := m.Run(); pgtest.Stop(); os.Exit(code) }

func TestAnchor(t *testing.T) {
	for _, tt := range []struct {
		start  string
		months int
		end    string
	}{
		{"2024-01-31T03:04:05Z", 1, "2024-02-29T03:04:05Z"},
		{"2024-01-31T03:04:05Z", 2, "2024-03-31T03:04:05Z"},
		{"2024-02-29T03:04:05Z", 12, "2025-02-28T03:04:05Z"},
		{"2025-01-01T01:00:00+08:00", 2, "2025-02-28T17:00:00Z"},
	} {
		v, err := time.Parse(time.RFC3339, tt.start)
		if err != nil {
			t.Fatal(err)
		}
		if got := pg.AddMonths(v, tt.months).Format(time.RFC3339); got != tt.end {
			t.Error(got, tt)
		}
	}
}

type lab struct {
	*ctltest.Env
	s *commerce.Service
	m *mockpay.Provider
}

func setup(t *testing.T) *lab {
	e := ctltest.New(t, 3, 4)
	e.Routes.Now = e.Now
	e.AddHost("metal-a", 1, ctltest.Capacity{Cores: 300, MemMiB: 512000, DiskGiB: 10000})
	e.AddProxies(10, 1)
	e.AddUser("a", 1)
	e.AddUser("b", 1)
	m, err := mockpay.New(e.Ctx, e.DB, e.Now)
	if err != nil {
		t.Fatal(err)
	}
	s := &commerce.Service{DB: e.DB, Tenants: e.Tenants, Sched: e.Sched, Now: e.Now, Providers: commerce.Only{Provider: m}}
	_, err = e.DB.SaveProduct(e.Ctx, "prd_a", 0, pg.ProductInput{Name: "sample", Months: 1, Amount: 500, Currency: "USD", AllowNew: true, AllowRenew: true, Published: true})
	if err != nil {
		t.Fatal(err)
	}
	e.Exec("UPDATE commerce_settings SET sales=true,payments=true,cleanup=true")
	return &lab{e, s, m}
}
func (e *lab) buy(user, key, tenant string) (pg.Checkout, error) {
	b := pg.Buyer{User: user, Session: user + "-s", Terms: "1", Key: key, Audit: pg.Audit{Actor: pg.Actor(user), Path: "orders", Method: "POST", ResultStatus: 201}}
	req := pg.Buy{Kind: "New", ProductID: "prd_a", ProductVersion: 1}
	if tenant != "" {
		req.Kind = "Renew"
		req.EnvironmentID = tenant
	}
	return e.s.Buy(e.Ctx, b, req)
}
func (e *lab) must(err error) {
	e.T.Helper()
	if err != nil {
		e.T.Fatal(err)
	}
}
func (e *lab) order(id string) pg.OrderRecord {
	o, err := e.DB.Order(e.Ctx, id, "")
	e.must(err)
	return o
}
func (e *lab) pay(key, tenant string) pg.OrderRecord {
	e.T.Helper()
	o, err := e.buy("a", key, tenant)
	e.must(err)
	e.must(e.m.Pay(e.Ctx, "a", o.Order.ID, "Paid"))
	_, err = e.s.Action(e.Ctx, "a", o.Order.ID, "reconcile")
	e.must(err)
	return e.order(o.Order.ID)
}
func (e *lab) report(id, power string) {
	e.T.Helper()
	e.Deliver("metal-a")
	gen := e.Gen(id)
	e.ReportStatus("metal-a", resources.KindTenant, id, gen, resources.TenantReady, resources.TenantStatus{
		CommonStatus: resources.CommonStatus{ObservedGeneration: gen, Phase: resources.TenantReady, Conditions: []resources.Condition{}}, EverReady: true,
		Work: &resources.WorkStatus{Incarnation: e.Spec(id).Work.Incarnation, Power: power}})
}
func (e *lab) jump(at time.Time) {
	e.Advance(at.Sub(e.Now()))
	e.Exec("UPDATE commerce_settings SET last_scan=$1", e.Now())
	e.Exec("UPDATE user_sessions SET expires_at=$1", e.Now().Add(time.Hour))
}

func TestCheckoutCrash(t *testing.T) {
	e := setup(t)
	x, err := e.buy("a", "test-key", "")
	e.must(err)
	y, err := e.buy("a", "test-key", "")
	e.must(err)
	id := x.Order.ID
	if y.Order.ID != id || x.URL == "" || e.Count("SELECT count(*) FROM tenants") != 0 {
		t.Fatal(x, y)
	}
	if _, err = e.s.Action(e.Ctx, "b", id, "checkout"); !errors.Is(err, pg.ErrNotFound) {
		t.Fatal(err)
	}
	if _, err = e.buy("a", "second-key", ""); !errors.Is(err, pg.ErrTenantLimit) {
		t.Fatal(err)
	}
	e.must(e.m.Pay(e.Ctx, "a", id, "Paid"))
	body, sig := e.m.Sign(commerce.Event{ID: "evt", Kind: "mock.checkout", Session: e.order(id).SessionID})
	if err := e.s.Webhook(e.Ctx, body, "invalid"); !errors.Is(err, pg.ErrInvalidEvent) {
		t.Fatal(err)
	}
	for range 2 {
		e.must(e.s.Webhook(e.Ctx, body, sig))
	}
	restore := faults.Set(faults.CrashAt("schedule:pre-commit", 1))
	func() {
		defer restore()
		defer func() {
			if recover() == nil {
				t.Fatal("no crash")
			}
		}()
		_ = e.s.Run(e.Ctx)
	}()
	if o := e.order(id); o.State != "Paid" || o.EnvironmentID != "" || e.Count("SELECT count(*) FROM tenants") != 0 {
		t.Fatal(o)
	}
	e.Advance(3 * time.Minute)
	e.must(e.s.Run(e.Ctx))
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			if _, err := e.s.Action(e.Ctx, "a", id, "reconcile"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	o := e.order(id)
	if o.EnvironmentID == "" || o.StartsAt != nil || e.Count("SELECT count(*) FROM payment_events") != 1 || e.Count("SELECT count(*) FROM tenants") != 1 || e.Count("SELECT count(*) FROM mail_outbox WHERE kind='PaymentReceived'") != 1 {
		t.Fatal(o)
	}
	tn := e.Tenant(o.EnvironmentID)
	if !tn.HeldBy("a") || tn.OwnerVersion != 1 || tn.Phase != tenants.Scheduled {
		t.Fatal(tn)
	}
	if _, _, err = tenants.LoginPrivateKey(e.Ctx, e.DB.Pool, e.Vault, tn.ID); err != nil {
		t.Fatal(err)
	}
}

func TestRenewAndRestore(t *testing.T) {
	e := setup(t)
	first := e.pay("first-key", "")
	id := first.EnvironmentID
	if id == "" || first.StartsAt != nil {
		t.Fatal(first)
	}
	e.Advance(2 * time.Hour)
	e.report(id, "running")
	first = e.order(first.ID)
	if first.EndsAt == nil || first.StartsAt.Sub(e.Now()).Abs() > time.Millisecond {
		t.Fatal(first)
	}
	next := e.pay("advance-key", id)
	if next.EndsAt == nil || !next.StartsAt.Equal(*first.EndsAt) || !next.EndsAt.Equal(pg.AddMonths(*first.StartsAt, 2)) {
		t.Fatal(next)
	}
	e.must(e.Tenants.Renew(e.Ctx, "a", next.ID))
	e.jump(*next.EndsAt)
	e.must(e.s.Run(e.Ctx))
	term, err := pg.ReadTerm(e.Ctx, e.DB.Pool, id, e.Now())
	e.must(err)
	if term.LastRenewedAt == nil || term.LastRenewedAt.Sub(*next.PaidAt).Abs() > time.Millisecond {
		t.Fatal("missing renewal time")
	}
	if e.Spec(id).Work.Power != resources.PowerStopped {
		t.Fatal("not stopped")
	}
	e.report(id, "stopped")
	e.jump(next.EndsAt.Add(7*24*time.Hour - time.Minute))
	last, err := e.buy("a", "grace-key", id)
	e.must(err)
	e.must(e.m.Pay(e.Ctx, "a", last.Order.ID, "Paid"))
	e.Advance(2 * time.Minute)
	e.must(e.Tenants.RunTerms(e.Ctx, true, true))
	if e.Tenant(id).Phase == tenants.PendingDeletion {
		t.Fatal("unsettled order lost")
	}
	e.must(e.s.Run(e.Ctx))
	if e.Spec(id).Work.Power != resources.PowerRunning {
		t.Fatal(e.order(last.Order.ID), e.Spec(id).Work.Power)
	}
	e.report(id, "running")
	e.Advance(3 * time.Minute)
	e.must(e.s.Run(e.Ctx))
	o := e.order(last.Order.ID)
	if o.StartsAt == nil || o.StartsAt.Sub(e.Now()).Abs() > time.Millisecond || e.Count("SELECT count(*) FROM term_grants") != 3 || e.Count("SELECT count(*) FROM tenants") != 1 {
		t.Fatal(o)
	}
}

type timeout struct{ *mockpay.Provider }

func (p timeout) Create(ctx context.Context, o pg.OrderRecord) (commerce.Receipt, error) {
	_, err := p.Provider.Create(ctx, o)
	if err != nil {
		return commerce.Receipt{}, err
	}
	return commerce.Receipt{}, context.DeadlineExceeded
}
func TestTimeoutAndMismatch(t *testing.T) {
	e := setup(t)
	e.s.Providers = commerce.Only{Provider: timeout{e.m}}
	x, err := e.buy("a", "timeout-key", "")
	e.must(err)
	if x.URL != "" {
		t.Fatal(x)
	}
	e.s.Providers = commerce.Only{Provider: e.m}
	e.Exec("UPDATE mock_sessions SET state='Paid',amount=1")
	e.Advance(3 * time.Minute)
	e.must(e.s.Run(e.Ctx))
	if o := e.order(x.Order.ID); !o.Held || o.Issue != "PaymentMismatch" || e.Count("SELECT count(*) FROM mock_sessions") != 1 || e.Count("SELECT count(*) FROM tenants") != 0 {
		t.Fatal(o)
	}
}

func TestLastSlotAndSnapshot(t *testing.T) {
	e := setup(t)
	var wg sync.WaitGroup
	var answers [2]pg.Checkout
	var errs [2]error
	users := []string{"a", "b"}
	for i := range 2 {
		wg.Go(func() { answers[i], errs[i] = e.buy(users[i], "purchase-key", "") })
	}
	wg.Wait()
	i := 0
	if errs[0] != nil {
		i = 1
	}
	if errs[i] != nil || !errors.Is(errs[1-i], pg.PurchaseConflict("SoldOut")) {
		t.Fatal(errs)
	}
	id := answers[i].Order.ID
	limit := 0
	if _, err := e.DB.PatchUser(e.Ctx, users[i], pg.UserPatch{TenantLimit: &limit, At: e.Now()}); !errors.Is(err, pg.ErrTenantLimit) {
		t.Fatal(err)
	}
	change := answers[i].Order.Product.ProductInput
	change.Amount *= 2
	change.Published = false
	_, err := e.DB.SaveProduct(e.Ctx, "prd_a", 1, change)
	e.must(err)
	if _, err = e.buy(users[1-i], "new-key2", ""); !errors.Is(err, pg.PurchaseConflict("ProductChanged")) {
		t.Fatal(err)
	}
	if e.order(id).Product.Amount != 500 {
		t.Fatal("price was changed retroactively")
	}
	x, err := e.s.Action(e.Ctx, users[i], id, "cancel")
	e.must(err)
	if x.Order.State != "Closed" || e.m.Pay(e.Ctx, users[i], id, "Paid") == nil {
		t.Fatal(x)
	}
	if _, err = e.DB.PatchUser(e.Ctx, users[i], pg.UserPatch{TenantLimit: &limit, At: e.Now()}); err != nil {
		t.Fatal(err)
	}
}

func TestRecoveryAndDelayedPayment(t *testing.T) {
	e := setup(t)
	x, err := e.buy("a", "first-key", "")
	e.must(err)
	id := x.Order.ID
	e.must(e.m.Pay(e.Ctx, "a", id, "Paid"))
	e.Exec(pg.HoldCommerce)
	e.Advance(2 * time.Minute)
	e.must(e.s.Run(e.Ctx))
	if e.order(id).State != "PendingPayment" {
		t.Fatal("recovery ran jobs")
	}
	e.Exec("UPDATE commerce_settings SET recovery=false")
	e.s.ReadOnly = func(context.Context) (bool, error) { return true, nil }
	e.must(e.s.Run(e.Ctx))
	if e.order(id).State != "PendingPayment" {
		t.Fatal("read-only mutated payment")
	}
	e.s.ReadOnly = nil
	// Collection is still paused. A successful earlier payment wins over cancellation.
	x, err = e.s.Action(e.Ctx, "a", id, "cancel")
	e.must(err)
	if x.Order.State != "Paid" || x.Order.EnvironmentID == "" {
		t.Fatal(x)
	}
	user := "b"
	if _, err = e.Tenants.SetOwner(e.Ctx, x.Order.EnvironmentID, &user); err == nil {
		t.Fatal("paid group handed over")
	}
	if _, err = e.buy(user, "second-key", ""); !errors.Is(err, pg.ErrPaymentOff) {
		t.Fatal(err)
	}
}

func TestNoCapacityAfterPayment(t *testing.T) {
	e := setup(t)
	x, err := e.buy("a", "first-key", "")
	e.must(err)
	e.Exec("UPDATE proxies SET state='Disabled'")
	e.must(e.m.Pay(e.Ctx, "a", x.Order.ID, "Paid"))
	e.Advance(2 * time.Minute)
	e.must(e.s.Run(e.Ctx))
	o := e.order(x.Order.ID)
	if o.Progress != "Queued" || o.StartsAt != nil {
		t.Fatal(o)
	}
	e.AddProxies(20, 1)
	e.Exec(pg.HoldCommerce)
	e.must(e.Sched.Reschedule(e.Ctx))
	if e.Tenant(o.EnvironmentID).Phase != tenants.Unschedulable {
		t.Fatal("placed an unreconciled backup order")
	}
	e.Exec("UPDATE commerce_settings SET recovery=false")
	e.must(e.Sched.Reschedule(e.Ctx))
	if e.Tenant(o.EnvironmentID).Phase != tenants.Scheduled || e.Count("SELECT count(*) FROM tenants") != 1 {
		t.Fatal(o)
	}
	e.Exec(pg.HoldCommerce)
	e.report(o.EnvironmentID, "running")
	if e.order(o.ID).StartsAt != nil || e.Tenant(o.EnvironmentID).EverReady {
		t.Fatal("delivered from an unreconciled backup")
	}
	e.Exec("UPDATE commerce_settings SET recovery=false")
	e.must(e.Status.ReevaluateAll(e.Ctx))
	if e.order(o.ID).StartsAt == nil {
		t.Fatal("missing delivery after reconciliation")
	}
}

func TestStopBeforeCleanup(t *testing.T) {
	for _, undo := range []bool{true, false} {
		e := setup(t)
		x := e.pay("order-key", "")
		id := x.EnvironmentID
		e.report(id, "running")
		end := *e.order(x.ID).EndsAt
		e.jump(end.Add(-48 * time.Hour))
		e.must(e.s.Run(e.Ctx))
		e.must(e.s.Run(e.Ctx))
		if e.Count("SELECT count(*) FROM mail_outbox WHERE kind='ExpiresSoon'") != 1 {
			t.Fatal("reminder count")
		}
		e.jump(end)
		e.must(e.s.Run(e.Ctx))
		e.jump(end.Add(7 * 24 * time.Hour))
		e.must(e.s.Run(e.Ctx))
		if e.Tenant(id).Phase == tenants.PendingDeletion {
			t.Fatal("no stop confirmation")
		}
		e.report(id, "stopped")
		e.must(e.s.Run(e.Ctx))
		if got := e.Tenant(id); got.Phase != tenants.PendingDeletion || got.DeleteAfter == nil || got.DeleteAfter.Sub(e.Now()).Round(time.Second) != 24*time.Hour {
			t.Fatal(got)
		}
		if e.Count("SELECT count(*) FROM mail_outbox WHERE kind='DeletionScheduled'") != 1 {
			t.Fatal("the user was not told of the deletion")
		}
		if undo {
			_, err := e.Tenants.Undelete(e.Ctx, id)
			e.must(err)
			e.must(e.s.Run(e.Ctx))
			term, err := pg.ReadTerm(e.Ctx, e.DB.Pool, id, e.Now())
			e.must(err)
			if term.State != "Suspended" || !term.CanRenew || term.RetainUntil.Sub(e.Now()).Round(time.Second) != pg.Retention {
				t.Fatal(term)
			}
			if e.Count("SELECT count(*) FROM mail_outbox WHERE kind='RetentionExtended'") != 1 {
				t.Fatal("the user was not told the new deadline")
			}
			o := e.pay("after-undo", id)
			e.report(id, "running")
			e.Advance(3 * time.Minute)
			e.must(e.s.Run(e.Ctx))
			if o = e.order(o.ID); o.StartsAt == nil {
				t.Fatal("not renewed after the deletion was taken back", o)
			}
			continue
		}
		e.jump(end.Add(8 * 24 * time.Hour))
		e.Exec("UPDATE commerce_settings SET payments=false")
		e.must(e.Tenants.ExpireDeletions(e.Ctx))
		if e.Spec(id).State == resources.StateAbsent {
			t.Fatal("deleted during outage")
		}
		e.Exec("UPDATE commerce_settings SET payments=true")
		e.must(e.s.Run(e.Ctx))
		e.must(e.Tenants.ExpireDeletions(e.Ctx))
		if e.Spec(id).State != resources.StateAbsent {
			t.Fatal("did not reach destruction")
		}
	}
}
func TestOutageExtendsRetention(t *testing.T) {
	e := setup(t)
	o := e.pay("order-key", "")
	id := o.EnvironmentID
	e.report(id, "running")
	end := *e.order(o.ID).EndsAt
	e.jump(end)
	e.must(e.s.Run(e.Ctx))
	e.report(id, "stopped")
	e.Exec("UPDATE products SET allow_renew=false")
	e.must(e.s.Run(e.Ctx))
	e.Advance(9 * 24 * time.Hour)
	e.Exec("UPDATE products SET allow_renew=true")
	e.must(e.s.Run(e.Ctx))
	term, err := pg.ReadTerm(e.Ctx, e.DB.Pool, id, e.Now())
	e.must(err)
	if !term.CanRenew || term.RetainUntil.Sub(e.Now()).Round(time.Second) != 7*24*time.Hour {
		t.Fatal(term)
	}
	st, err := e.s.Status(e.Ctx)
	e.must(err)
	if st.Cleanup {
		t.Fatal("clock jump did not disarm cleanup")
	}
	e.must(e.s.Run(e.Ctx))
	if e.Count("SELECT count(*) FROM mail_outbox WHERE kind='RetentionExtended'") != 1 {
		t.Fatal("expected one corrected deadline notice")
	}
}
func TestRefundBeforeFulfillment(t *testing.T) {
	e := setup(t)
	x, err := e.buy("a", "order-key", "")
	e.must(err)
	id := x.Order.ID
	e.must(e.m.Pay(e.Ctx, "a", id, "Paid"))
	e.Exec("UPDATE mock_sessions SET adjustment='Refunded'")
	e.Advance(2 * time.Minute)
	e.must(e.s.Run(e.Ctx))
	if o := e.order(id); o.Adjustment != "Refunded" || o.State != "Closed" || o.EnvironmentID != "" {
		t.Fatal(o)
	}
	if _, err = e.buy("a", "after-refund", ""); err != nil {
		t.Fatal(err)
	}
}

// No one-minute run may arm a host-wide batch of destructive actions.
func TestBulkExpiryStopsCleanup(t *testing.T) {
	e := setup(t)
	e.Exec(`INSERT INTO tenants(id,host,slot,phase,owner_user_id,owner_version,ownership_state)
 SELECT 'sim'||lpad(i::text,3,'0'),'metal-a',i,'Ready','a',1,'Assigned' FROM generate_series(1,$1::int) i`, resources.DeleteQuotaHardMax+1)
	e.Exec(`INSERT INTO orders(id,user_id,kind,product_id,snapshot,terms_version,request_key,tenant_id,owner_version,state,created_at,expires_at,next_check)
 SELECT 'ord_'||id,'a','New','prd_a','{}','1',id,id,1,'Paid',now(),now(),now() FROM tenants`)
	e.Exec(`INSERT INTO tenant_terms(tenant_id,purchase_id,owner_version,state,anchor,months,expires_at,retain_until)
 SELECT id,'ord_'||id,1,'Suspended',now()-interval '2 months',1,now()-interval '1 month',now()-interval '1 day' FROM tenants`)
	e.must(e.Tenants.RunTerms(e.Ctx, true, true))
	st, err := e.s.Status(e.Ctx)
	e.must(err)
	if st.Cleanup || st.CleanupOff != "BulkExpiry" || e.Events(resources.EvCPCleanupDisarmed) != 1 || e.Count("SELECT count(*) FROM tenants WHERE phase='PendingDeletion'") != 0 {
		t.Fatal(st)
	}
}

// The notification can arrive before the transaction binding the session
// to the order. A retry uses the original reference and looks it up once.
func TestNotifyBeforeBinding(t *testing.T) {
	e := setup(t)
	e.s.Providers = commerce.Only{Provider: timeout{e.m}}
	x, err := e.buy("a", "early-notification", "")
	e.must(err)
	id := x.Order.ID
	var session string
	e.must(e.DB.Pool.QueryRow(e.Ctx, `UPDATE mock_sessions SET state='Paid' WHERE ref=$1 RETURNING id`, id).Scan(&session))
	body, sig := e.m.Sign(commerce.Event{ID: "early", Session: session, Kind: "mock.checkout"})
	e.must(e.s.Webhook(e.Ctx, body, sig))
	e.s.Providers = commerce.Only{Provider: e.m}
	e.Advance(2 * time.Minute)
	e.must(e.s.Run(e.Ctx))
	if o := e.order(id); o.EnvironmentID == "" || o.SessionID != session || o.State != "Paid" {
		t.Fatal(o)
	}
	e.Advance(4 * time.Minute)
	if err = e.s.Webhook(e.Ctx, body, sig); !errors.Is(err, pg.ErrInvalidEvent) {
		t.Fatal(err)
	}
	if e.Count("SELECT count(*) FROM payment_events WHERE processed_at IS NULL") != 0 {
		t.Fatal("event still waiting")
	}
}

type wrongMode struct{ *mockpay.Provider }

func (p wrongMode) Lookup(ctx context.Context, id string) (commerce.Receipt, error) {
	r, err := p.Provider.Lookup(ctx, id)
	r.Mode = "live"
	return r, err
}
func TestCrossModePayment(t *testing.T) {
	e := setup(t)
	x, err := e.buy("a", "mode-test", "")
	e.must(err)
	id := x.Order.ID
	e.must(e.m.Pay(e.Ctx, "a", id, "Paid"))
	e.s.Providers = commerce.Only{Provider: wrongMode{e.m}}
	e.Advance(2 * time.Minute)
	e.must(e.s.Run(e.Ctx))
	if o := e.order(id); o.Issue != "PaymentMismatch" || !o.Held || o.EnvironmentID != "" {
		t.Fatal(o)
	}
}

func TestDisputePreservesGroup(t *testing.T) {
	e := setup(t)
	o := e.pay("dispute-key", "")
	e.report(o.EnvironmentID, "running")
	e.Exec(`UPDATE mock_sessions SET adjustment='Disputed' WHERE ref=$1`, o.ID)
	_, err := e.s.Action(e.Ctx, "", o.ID, "reconcile")
	e.must(err)
	if o = e.order(o.ID); !o.Held || o.Progress != "Delivered" || o.Adjustment != "Disputed" {
		t.Fatal(o)
	}
	e.jump(*o.EndsAt)
	e.must(e.s.Run(e.Ctx))
	e.report(o.EnvironmentID, "stopped")
	e.jump(o.EndsAt.Add(8 * 24 * time.Hour))
	e.must(e.s.Run(e.Ctx))
	if e.Tenant(o.EnvironmentID).Phase == tenants.PendingDeletion {
		t.Fatal("dispute did not protect data")
	}
}
