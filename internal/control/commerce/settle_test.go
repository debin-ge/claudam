package commerce_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"claudam/internal/control/commerce"
	"claudam/internal/control/ctltest"
	"claudam/internal/control/tenants"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

func (e *lab) term(id string) *pg.Term {
	e.T.Helper()
	term, err := pg.ReadTerm(e.Ctx, e.DB.Pool, id, e.Now())
	e.must(err)
	return term
}

// expired is a delivered tenant on the day its paid term ends.
func (e *lab) expired(stopped bool) (id string, end time.Time) {
	e.T.Helper()
	o := e.pay("first-order", "")
	id = o.EnvironmentID
	e.report(id, "running")
	if stopped {
		e.power(id, resources.PowerStopped)
		e.report(id, "stopped")
	}
	end = *e.order(o.ID).EndsAt
	e.jump(end)
	e.must(e.s.Run(e.Ctx))
	e.report(id, "stopped")
	return id, end
}

func (e *lab) power(id, power string) {
	e.T.Helper()
	_, err := e.Tenants.Apply(e.Ctx, id, tenants.Patch{WorkPower: &power})
	e.must(err)
}

// adjust changes the refund or dispute at the provider and has it looked up.
func (e *lab) adjust(id, state string) pg.OrderRecord {
	e.T.Helper()
	e.Exec("UPDATE mock_sessions SET adjustment=$2 WHERE ref=$1", id, state)
	return e.event(id)
}

func (e *lab) event(id string) pg.OrderRecord {
	e.T.Helper()
	e.Advance(time.Minute)
	e.Exec("INSERT INTO payment_events VALUES('mock',gen_random_uuid()::text,$1,'mock.checkout',$2,NULL)", e.order(id).SessionID, e.Now())
	e.must(e.s.Run(e.Ctx))
	if e.Count("SELECT count(*) FROM payment_events WHERE processed_at IS NULL") != 0 {
		e.T.Fatal("the event is still waiting")
	}
	return e.order(id)
}

func refused(t *testing.T, err error, reason string) {
	t.Helper()
	if !errors.Is(err, pg.PurchaseConflict(reason)) {
		t.Fatalf("got %v, want %s", err, reason)
	}
}

// 08 rule 1.31: an operator's stop holds the countdown, and lifting it
// gives the user a full retention period and a VM that starts on renewal.
func TestOperatorStopPausesCountdown(t *testing.T) {
	t.Parallel()
	e := setup(t)
	id, end := e.expired(true)
	if term := e.term(id); term.State != "Suspended" || !term.CountdownPaused || term.CanRenew {
		t.Fatal(term)
	}
	_, err := e.buy("a", "while-stopped", id)
	refused(t, err, "CannotRenew")
	for _, days := range []time.Duration{6, 7, 8, 30} {
		e.jump(end.Add(days*24*time.Hour + time.Minute))
		e.must(e.s.Run(e.Ctx))
		e.must(e.Tenants.ExpireDeletions(e.Ctx))
	}
	if e.Tenant(id).Phase != tenants.Ready || e.Count("SELECT count(*) FROM mail_outbox WHERE kind='RetentionEnding'") != 0 {
		t.Fatal(e.Tenant(id).Phase)
	}
	stop := resources.PowerStopped
	if _, err = e.Tenants.Apply(e.Ctx, id, tenants.Patch{WorkPower: &stop}); err == nil {
		t.Fatal("changed the power of a suspended term")
	}

	e.power(id, resources.PowerUnmanaged)
	term := e.term(id)
	if term.CountdownPaused || !term.CanRenew || term.RetainUntil.Sub(e.Now()).Round(time.Second) != pg.Retention {
		t.Fatal(term)
	}
	if e.Spec(id).Work.Power != resources.PowerStopped || e.Count("SELECT count(*) FROM mail_outbox WHERE kind='RetentionExtended'") != 1 {
		t.Fatal("started without a renewal, or the user was not told")
	}
	o := e.pay("after-stop", id)
	if e.Spec(id).Work.Power != resources.PowerRunning {
		t.Fatal("the renewal did not start the VM", o)
	}
	e.report(id, "running")
	e.Advance(3 * time.Minute)
	e.must(e.s.Run(e.Ctx))
	if o = e.order(o.ID); o.StartsAt == nil || e.Spec(id).Work.Power != resources.PowerUnmanaged {
		t.Fatal(o)
	}
}

// Without a renewal, the countdown runs again once the stop is lifted.
func TestLiftedStopExpires(t *testing.T) {
	t.Parallel()
	e := setup(t)
	id, end := e.expired(true)
	e.jump(end.Add(20 * 24 * time.Hour))
	e.power(id, resources.PowerRunning)
	e.report(id, "stopped")
	e.jump(e.Now().Add(pg.Retention - time.Hour))
	e.must(e.s.Run(e.Ctx))
	if e.Tenant(id).Phase == tenants.PendingDeletion {
		t.Fatal("destroyed early")
	}
	e.jump(e.Now().Add(time.Hour))
	e.must(e.s.Run(e.Ctx))
	if e.Tenant(id).Phase != tenants.PendingDeletion {
		t.Fatal(e.Tenant(id).Phase)
	}
}

// A renewal paid before the operator stopped the VM waits for the stop to
// be lifted and is then fulfilled.
func TestStopDuringRenewal(t *testing.T) {
	t.Parallel()
	e := setup(t)
	first := e.pay("first-order", "")
	id := first.EnvironmentID
	e.report(id, "running")
	end := *e.order(first.ID).EndsAt
	e.jump(end.Add(-time.Minute))
	x, err := e.buy("a", "renew-key", id)
	e.must(err)
	e.power(id, resources.PowerStopped)
	e.jump(end)
	e.must(e.s.Run(e.Ctx))
	e.report(id, "stopped")
	e.must(e.m.Pay(e.Ctx, "a", x.Order.ID, "Paid"))
	e.Advance(3 * time.Minute)
	e.must(e.s.Run(e.Ctx))
	if o := e.order(x.Order.ID); o.State != "Paid" || o.StartsAt != nil || o.Issue != "DeliveryPending" || o.Reason != "OperatorStopped" {
		t.Fatal(o)
	}
	e.power(id, resources.PowerRunning)
	e.Advance(20 * time.Minute)
	e.must(e.s.Run(e.Ctx))
	e.report(id, "running")
	e.Advance(3 * time.Minute)
	e.must(e.s.Run(e.Ctx))
	if o := e.order(x.Order.ID); o.StartsAt == nil {
		t.Fatal(o, e.term(id))
	}
}

// A refund before the delivery closes the order, and what was made for it
// goes at once: nobody was ever let in. The user may then buy again.
func TestRefundUndelivered(t *testing.T) {
	for _, queued := range []bool{true, false} {
		t.Run(map[bool]string{true: "queued", false: "preparing"}[queued], func(t *testing.T) {
			t.Parallel()
			e := setup(t)
			x, err := e.buy("a", "first-order", "")
			e.must(err)
			if queued {
				e.Exec("UPDATE proxies SET state='Disabled'")
			}
			e.must(e.m.Pay(e.Ctx, "a", x.Order.ID, "Paid"))
			e.Advance(2 * time.Minute)
			e.must(e.s.Run(e.Ctx))
			o := e.order(x.Order.ID)
			id := o.EnvironmentID
			if _, err = e.Tenants.Destroy(e.Ctx, id, 0); err == nil {
				t.Fatal("destroyed a paid tenant before its delivery")
			}
			e.must(e.Tenants.DestroyRefunded(e.Ctx))
			if p := e.Tenant(id).Phase; p != tenants.Unschedulable && p != tenants.Scheduled {
				t.Fatal("destroyed without a refund:", p)
			}
			if o = e.adjust(o.ID, "Refunded"); o.State != "Closed" || o.Held || o.Issue != "Refunded" {
				t.Fatal(o)
			}
			if queued {
				if e.Tenant(id).Phase != tenants.Purged || e.term(id).State != "Ended" {
					t.Fatal(e.Tenant(id).Phase, e.term(id))
				}
				e.AddProxies(20, 1)
			} else {
				if e.Tenant(id).Phase != tenants.Deleting || e.Spec(id).State != resources.StateAbsent {
					t.Fatal(e.Tenant(id).Phase)
				}
				e.Deliver("metal-a")
				e.ReportTenant(id, ctltest.Report{Phase: resources.TenantDeleted})
				e.must(e.Status.OnPurged(e.Ctx, "metal-a", resources.KindTenant, id))
			}
			list, err := e.DB.Orders(e.Ctx, pg.OrderQuery{State: "Attention", Limit: 10})
			e.must(err)
			if len(list) != 0 || e.Count("SELECT count(*) FROM audit_log WHERE target_name=$1 AND request_summary->>'result'='destroyed'", o.ID) != 1 {
				t.Fatal(list)
			}
			if _, err = e.buy("a", "buys-again", ""); err != nil {
				t.Fatal("the refunded environment still takes the user's place:", err)
			}
		})
	}
}

// The operator settles an order whose environment is being made. What
// becomes of the environment stays theirs to decide.
func TestSettleUndelivered(t *testing.T) {
	t.Parallel()
	e := setup(t)
	o := e.pay("first-order", "")
	id := o.EnvironmentID
	e.adjust(o.ID, "DisputeLost")
	e.must(e.s.Settle(e.Ctx, o.ID))
	e.must(e.s.Run(e.Ctx))
	if o = e.order(o.ID); o.State != "Closed" || o.Issue != "DestroyPending" || e.Tenant(id).Phase != tenants.Scheduled {
		t.Fatal(o, e.Tenant(id).Phase)
	}
	e.report(id, "running")
	if e.Tenant(id).EverReady {
		t.Fatal("delivered a settled order")
	}
	_, err := e.Tenants.Destroy(e.Ctx, id, 0)
	e.must(err)
	if o = e.order(o.ID); o.Issue != "" {
		t.Fatal(o)
	}
}

// waiting returns once a query waits for a lock in this test's database.
func (e *lab) waiting() {
	e.T.Helper()
	for range 500 {
		if e.Count("SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock'") > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	e.T.Fatal("nothing waits")
}

// A refund or a hold that arrives while the first delivery is being
// written sees that delivery: the environment stays, and so does the order.
func TestDeliveryWins(t *testing.T) {
	for _, what := range []string{"refund", "hold"} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			e := setup(t)
			o := e.pay("first-order", "")
			id := o.EnvironmentID
			e.Exec("UPDATE mock_sessions SET adjustment=$1", map[string]string{"refund": "Refunded", "hold": ""}[what])
			done := make(chan error, 1)
			e.must(e.DB.Tx(e.Ctx, func(tx pgx.Tx) error {
				if _, err := tenants.Lock(e.Ctx, tx, id); err != nil {
					return err
				}
				if blocked, err := pg.DeliveryBlocked(e.Ctx, tx, id); err != nil || blocked {
					t.Error("blocked", err)
				}
				go func() {
					if what == "hold" {
						done <- e.s.Hold(e.Ctx, o.ID)
						return
					}
					_, err := e.s.Action(e.Ctx, "", o.ID, "reconcile")
					done <- err
				}()
				e.waiting()
				if _, err := tx.Exec(e.Ctx, "UPDATE tenants SET ever_ready=true,delivered_at=$2,phase='Ready' WHERE id=$1", id, e.Now()); err != nil {
					return err
				}
				return pg.Grant(e.Ctx, tx, id, e.Now(), false)
			}))
			err := <-done
			e.must(e.s.Run(e.Ctx))
			o = e.order(o.ID)
			if e.Tenant(id).Phase != tenants.Ready || e.term(id).State != "Active" || o.State != "Paid" || o.StartsAt == nil {
				t.Fatal(o, e.Tenant(id).Phase)
			}
			if what == "hold" {
				refused(t, err, "AlreadyDecided")
				if o.Held {
					t.Fatal("held after the delivery")
				}
			} else if e.must(err); !o.Held || o.Issue != "Adjustment" {
				t.Fatal(o)
			}
		})
	}
}

// Support holds an order before the refund, also while the environment is
// being made: it gets ready but is not handed over.
func TestHoldWhilePreparing(t *testing.T) {
	t.Parallel()
	e := setup(t)
	o := e.pay("first-order", "")
	id := o.EnvironmentID
	e.must(e.s.Hold(e.Ctx, o.ID))
	e.report(id, "running")
	e.must(e.s.Run(e.Ctx))
	if o = e.order(o.ID); o.StartsAt != nil || e.Tenant(id).EverReady || !o.Held {
		t.Fatal("delivered a held order", o)
	}
	e.must(e.s.Release(e.Ctx, o.ID))
	e.must(e.Status.ReevaluateAll(e.Ctx))
	if o = e.order(o.ID); o.StartsAt == nil {
		t.Fatal(o)
	}
	refused(t, e.s.Hold(e.Ctx, o.ID), "AlreadyDecided")
}

type down struct{ commerce.Provider }

func (down) Lookup(context.Context, string) (commerce.Receipt, error) {
	return commerce.Receipt{}, errors.New("GET https://pay.example/secret-checkout: timeout")
}

func TestReasons(t *testing.T) {
	t.Parallel()
	e := setup(t)
	var log bytes.Buffer
	e.s.Log = slog.New(slog.NewTextHandler(&log, nil))
	x, err := e.buy("a", "first-order", "")
	e.must(err)
	id := x.Order.ID
	e.s.Providers = commerce.Only{Provider: down{e.m}}
	e.Advance(2 * time.Minute)
	e.must(e.s.Run(e.Ctx))
	if o := e.order(id); o.Issue != "CheckPending" || o.Reason != "PaymentUnavailable" {
		t.Fatal(o)
	}
	if !strings.Contains(log.String(), id) || strings.Contains(log.String(), "secret-checkout") {
		t.Fatal("the log: ", log.String())
	}
	if _, err = e.s.Action(e.Ctx, "", id, "reconcile"); !errors.Is(err, pg.ErrPaymentOff) {
		t.Fatal(err)
	}
	e.s.Providers = commerce.Only{Provider: e.m}
	e.must(e.m.Pay(e.Ctx, "a", id, "Paid"))
	e.Exec("UPDATE users SET disabled_at=now() WHERE id='a'")
	e.Advance(20 * time.Minute)
	e.must(e.s.Run(e.Ctx))
	if o := e.order(id); o.State != "Paid" || o.Issue != "DeliveryPending" || o.Reason != "UserDisabled" {
		t.Fatal(o)
	}
	_, err = e.s.Action(e.Ctx, "", id, "retry")
	refused(t, err, "UserDisabled")
	e.Exec("UPDATE users SET disabled_at=NULL")
	_, err = e.s.Action(e.Ctx, "", id, "retry")
	e.must(err)
	if o := e.order(id); o.EnvironmentID == "" || o.Issue != "" || o.Reason != "" {
		t.Fatal(o)
	}
}

// A payment without an order reaches the operator once, however many
// notifications there were.
func TestStrayPayment(t *testing.T) {
	t.Parallel()
	e := setup(t)
	for _, id := range []string{"one", "two"} {
		body, sig := e.m.Sign(commerce.Event{ID: id, Kind: "mock.checkout", Session: "mock_nobody"})
		e.must(e.s.Webhook(e.Ctx, body, sig))
	}
	e.Advance(29 * time.Minute)
	e.must(e.s.Run(e.Ctx))
	if e.Events(resources.EvCPPaymentUnmatched) != 0 {
		t.Fatal("reported while its order may still be found")
	}
	for range 3 {
		e.Advance(2 * time.Minute)
		e.must(e.s.Run(e.Ctx))
	}
	if e.Count("SELECT count(*) FROM events WHERE code='CP_PAYMENT_UNMATCHED' AND level='Critical' AND details->>'session'='mock_nobody' AND jsonb_array_length(details->'events')=2") != 1 ||
		e.Events(resources.EvCPPaymentUnmatched) != 1 {
		t.Fatal("not reported once")
	}
}

func TestDisarmIsTold(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.must(e.s.Run(e.Ctx))
	e.Advance(20 * time.Minute)
	for range 2 {
		e.must(e.s.Run(e.Ctx))
	}
	st, err := e.s.Status(e.Ctx)
	e.must(err)
	if st.Cleanup || st.CleanupOff != "ScanGap" || e.Events(resources.EvCPCleanupDisarmed) != 1 {
		t.Fatal(st, e.Events(resources.EvCPCleanupDisarmed))
	}
	// Off by the operator's own hand: nothing to tell.
	e.Exec("UPDATE commerce_settings SET cleanup_off=''")
	e.Advance(20 * time.Minute)
	e.must(e.s.Run(e.Ctx))
	if st, err = e.s.Status(e.Ctx); err != nil || st.CleanupOff != "" || e.Events(resources.EvCPCleanupDisarmed) != 1 {
		t.Fatal(st, err)
	}
}

// After a restore nothing is destroyed for a refund either, until the
// operator ended the recovery.
func TestRecoveryKeepsRefunded(t *testing.T) {
	t.Parallel()
	e := setup(t)
	o := e.pay("first-order", "")
	e.Exec("UPDATE orders SET state='Closed',issue='Refunded'")
	e.Exec(pg.HoldCommerce)
	e.must(e.s.Run(e.Ctx))
	e.must(e.Tenants.DestroyRefunded(e.Ctx))
	if e.Tenant(o.EnvironmentID).Phase != tenants.Scheduled {
		t.Fatal(e.Tenant(o.EnvironmentID).Phase)
	}
	e.must(e.s.EndRecovery(e.Ctx))
	refused(t, e.s.EndRecovery(e.Ctx), "AlreadyDecided")
	st, err := e.s.Status(e.Ctx)
	e.must(err)
	if st.Recovery || st.Sales || st.Payments || st.Cleanup {
		t.Fatal("a switch came on by itself", st)
	}
	e.must(e.s.Run(e.Ctx))
	if e.Tenant(o.EnvironmentID).Phase != tenants.Deleting {
		t.Fatal(e.Tenant(o.EnvironmentID).Phase)
	}
}

// Refunding a renewal takes its restart back and lets the user renew again.
func TestRefundRenewal(t *testing.T) {
	t.Parallel()
	e := setup(t)
	id, end := e.expired(false)
	o := e.pay("renew-key", id)
	if e.term(id).State != "Restoring" {
		t.Fatal(e.term(id))
	}
	if o = e.adjust(o.ID, "Refunded"); o.State != "Closed" || o.Held || o.Issue != "Refunded" {
		t.Fatal(o)
	}
	term := e.term(id)
	if term.State != "Suspended" || !term.CanRenew || !term.RetainUntil.Equal(end.Add(pg.Retention)) || e.Spec(id).Work.Power != resources.PowerStopped {
		t.Fatal(term)
	}
	if _, err := e.buy("a", "renew-again", id); err != nil {
		t.Fatal(err)
	}
}

func TestLateEvents(t *testing.T) {
	t.Parallel()
	e := setup(t)
	x, err := e.buy("a", "first-order", "")
	e.must(err)
	e.must(e.m.Pay(e.Ctx, "a", x.Order.ID, "Paid"))
	for range 3 { // the refund, then the same news again
		if o := e.adjust(x.Order.ID, "Refunded"); o.State != "Closed" || o.Held || o.Issue != "Refunded" {
			t.Fatal(o)
		}
	}

	// A payment for an order that was closed unpaid has to be looked at once.
	x, err = e.buy("a", "second-order", "")
	e.must(err)
	_, err = e.s.Action(e.Ctx, "a", x.Order.ID, "cancel")
	e.must(err)
	e.Exec("UPDATE mock_sessions SET state='Paid' WHERE ref=$1", x.Order.ID)
	for range 2 {
		if o := e.event(x.Order.ID); o.State != "Closed" || !o.Held || o.Issue != "PaymentMismatch" || o.PaidAt == nil {
			t.Fatal(o)
		}
	}
	refused(t, e.s.Release(e.Ctx, x.Order.ID), "OrderHeld")
	e.must(e.s.Settle(e.Ctx, x.Order.ID))
	if o := e.event(x.Order.ID); o.State != "Closed" || o.Held || o.Issue != "" {
		t.Fatal(o)
	}
	e.must(e.DB.DeleteUser(e.Ctx, "a", "a-s", nil))
}

func TestDisputeOutcomes(t *testing.T) {
	t.Parallel()
	e := setup(t)
	o := e.pay("first-order", "")
	if o = e.adjust(o.ID, "Disputed"); !o.Held || o.Issue != "Adjustment" {
		t.Fatal(o)
	}
	refused(t, e.s.Release(e.Ctx, o.ID), "OrderHeld")
	refused(t, e.s.Settle(e.Ctx, o.ID), "AdjustmentPending")
	e.report(o.EnvironmentID, "running")
	if e.order(o.ID).StartsAt != nil {
		t.Fatal("delivered during the dispute")
	}
	// Won before the delivery: the operator lets it go on.
	if o = e.adjust(o.ID, "DisputeWon"); !o.Held {
		t.Fatal("released by itself")
	}
	e.must(e.s.Release(e.Ctx, o.ID))
	e.must(e.Status.ReevaluateAll(e.Ctx))
	if o = e.order(o.ID); o.StartsAt == nil || o.Held || o.Issue != "" {
		t.Fatal(o)
	}
	// Lost after it: settling leaves the service alone, and the same news
	// does not hold the order again.
	if o = e.adjust(o.ID, "DisputeLost"); !o.Held {
		t.Fatal(o)
	}
	e.must(e.s.Settle(e.Ctx, o.ID))
	if o = e.event(o.ID); o.Held || o.Issue != "" || o.State != "Paid" || e.term(o.EnvironmentID).State != "Active" {
		t.Fatal(o)
	}
	refused(t, e.s.Settle(e.Ctx, o.ID), "NothingToSettle")
	// A mismatch that went away leaves the lost dispute to settle again.
	e.Exec("UPDATE mock_sessions SET amount=1")
	if o = e.event(o.ID); o.Issue != "PaymentMismatch" {
		t.Fatal(o)
	}
	e.Exec("UPDATE mock_sessions SET amount=500")
	if o = e.event(o.ID); !o.Held || o.Issue != "Adjustment" {
		t.Fatal(o)
	}
	e.must(e.s.Settle(e.Ctx, o.ID))
	if _, err := e.buy("a", "renew-key", o.EnvironmentID); err != nil {
		t.Fatal(err)
	}
}

func TestSettleMismatch(t *testing.T) {
	t.Parallel()
	e := setup(t)
	x, err := e.buy("a", "first-order", "")
	e.must(err)
	id := x.Order.ID
	refused(t, e.s.Settle(e.Ctx, id), "NothingToSettle")
	e.Exec("UPDATE mock_sessions SET amount=1")
	if o := e.event(id); !o.Held || o.Issue != "PaymentMismatch" {
		t.Fatal(o)
	}
	// The amounts agree again: it may go on, but not by itself.
	e.Exec("UPDATE mock_sessions SET amount=500")
	if o := e.event(id); !o.Held || o.Issue != "" {
		t.Fatal(o)
	}
	e.must(e.s.Release(e.Ctx, id))
	e.Exec("UPDATE mock_sessions SET amount=1")
	e.event(id)
	e.Exec("UPDATE mock_sessions SET state='Processing'")
	refused(t, e.s.Settle(e.Ctx, id), "CheckoutOpen")
	e.Exec("UPDATE mock_sessions SET state='Open'")
	e.must(e.s.Settle(e.Ctx, id))
	if o := e.event(id); o.State != "Closed" || o.Held || o.Issue != "" || o.PaidAt != nil || e.Count("SELECT count(*) FROM mock_sessions WHERE state='Closed'") != 1 {
		t.Fatal(o)
	}

	// Paid with the wrong amount: settled once, whatever is repeated.
	x, err = e.buy("a", "second-order", "")
	e.must(err)
	id = x.Order.ID
	e.Exec("UPDATE mock_sessions SET amount=1,state='Paid' WHERE ref=$1", id)
	e.event(id)
	e.must(e.s.Settle(e.Ctx, id))
	if o := e.event(id); o.State != "Closed" || o.Held || o.PaidAt == nil || o.EnvironmentID != "" {
		t.Fatal(o)
	}
}

type lost struct{ commerce.Provider }

func (lost) Create(context.Context, pg.OrderRecord) (commerce.Receipt, error) {
	return commerce.Receipt{}, context.DeadlineExceeded
}

// A renewal whose checkout was never found blocks the next one until the
// operator settles it.
func TestSettleUnknownRenewal(t *testing.T) {
	t.Parallel()
	e := setup(t)
	id, end := e.expired(false)
	e.s.Providers = commerce.Only{Provider: lost{e.m}}
	x, err := e.buy("a", "renew-key", id)
	e.must(err)
	e.Advance(3 * time.Minute)
	e.must(e.s.Run(e.Ctx))
	if o := e.order(x.Order.ID); o.Issue != "CheckPending" {
		t.Fatal(o)
	}
	refused(t, e.s.Settle(e.Ctx, x.Order.ID), "NothingToSettle")
	e.jump(end.Add(8 * 24 * time.Hour))
	e.must(e.s.Run(e.Ctx))
	if o := e.order(x.Order.ID); o.Issue != "UnknownSession" || e.Tenant(id).Phase == tenants.PendingDeletion {
		t.Fatal(o)
	}
	_, err = e.s.Action(e.Ctx, "", x.Order.ID, "reconcile")
	refused(t, err, "UnknownSession")
	e.must(e.s.Settle(e.Ctx, x.Order.ID))
	term := e.term(id)
	if o := e.order(x.Order.ID); o.State != "Closed" || !term.CanRenew || term.RetainUntil.Sub(e.Now()).Round(time.Second) != pg.Retention {
		t.Fatal(o, term)
	}
}
