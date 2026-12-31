package stripepay_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"claudam/internal/control/commerce"
	"claudam/internal/control/ctltest"
	"claudam/internal/control/stripepay"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
	"claudam/internal/store/pg/pgtest"
	"claudam/test/fakestripe"
)

func TestMain(m *testing.M) { code := m.Run(); pgtest.Stop(); os.Exit(code) }

const (
	origin = "https://claudam.example"
	hookTo = origin + "/api/user/v1/webhooks/stripe"
)

type lab struct {
	*ctltest.Env
	f    *fakestripe.Server
	set  *stripepay.Settings
	s    *commerce.Service
	log  *bytes.Buffer
	key  string // the test environment's API key
	hook string
}

// setup sells a product through the fake Stripe's test environment.
func setup(t *testing.T) *lab {
	e := ctltest.New(t, 3, 4)
	e.Routes.Now = e.Now
	e.AddHost("metal-a", 1, ctltest.Capacity{Cores: 300, MemMiB: 512000, DiskGiB: 10000})
	e.AddProxies(10, 5)
	e.AddUser("a", 5)
	l := &lab{Env: e, f: fakestripe.New(t, e.Now), log: &bytes.Buffer{}, key: fakestripe.Key("rk", "test"), hook: fakestripe.HookSecret()}
	l.set = &stripepay.Settings{DB: e.DB, Vault: e.Vault, Origin: origin, WebhookURL: hookTo, Now: e.Now, API: l.f.URL}
	l.s = &commerce.Service{DB: e.DB, Tenants: e.Tenants, Sched: e.Sched, Now: e.Now, Providers: l.set, Log: slog.New(slog.NewTextHandler(l.log, nil))}
	l.f.Allow(l.key, "acct-1")
	l.must(l.set.Save(e.Ctx, stripepay.Test, stripepay.Input{APIKey: &l.key, WebhookSecret: &l.hook}))
	l.product(500)
	e.Exec("UPDATE commerce_settings SET sales=true,payments=true")
	// Nothing Stripe says, and no key, may show up in the log.
	t.Cleanup(func() { l.clean("the log", l.log.String()) })
	return l
}

func (l *lab) clean(where, text string) {
	l.T.Helper()
	for _, bad := range []string{l.key, l.hook, "cs_test_", "cs_live_", "cs_fake", "sk_fake", "checkout.stripe.com", "must not be repeated"} {
		if strings.Contains(text, bad) {
			l.T.Errorf("%s has %q: %s", where, bad, text)
		}
	}
}

func (l *lab) must(err error) {
	l.T.Helper()
	if err != nil {
		l.T.Fatal(err)
	}
}

func (l *lab) product(amount int64) {
	l.T.Helper()
	l.Exec("DELETE FROM products")
	_, err := l.DB.SaveProduct(l.Ctx, "prd_a", 0, pg.ProductInput{Name: "样品", Months: 1, Amount: amount, Currency: "USD", AllowNew: true, AllowRenew: true, Published: true})
	l.must(err)
}

func (l *lab) buy(key string) (pg.Checkout, error) {
	return l.s.Buy(l.Ctx, pg.Buyer{User: "a", Session: "a-s", Terms: "1", Key: key, Audit: pg.Audit{Actor: pg.Actor("a"), Path: "orders", Method: "POST", ResultStatus: 201}},
		pg.Buy{Kind: "New", ProductID: "prd_a", ProductVersion: 1})
}

// open buys and returns the order with its one checkout.
func (l *lab) open(key string) (pg.OrderRecord, fakestripe.Session) {
	l.T.Helper()
	x, err := l.buy(key)
	l.must(err)
	return l.order(x.Order.ID), l.one(x.Order.ID)
}

func (l *lab) one(order string) fakestripe.Session {
	l.T.Helper()
	list := l.f.Of(order)
	if len(list) != 1 {
		l.T.Fatalf("%d checkouts of one order", len(list))
	}
	return list[0]
}

func (l *lab) order(id string) pg.OrderRecord {
	l.T.Helper()
	o, err := l.DB.Order(l.Ctx, id, "")
	l.must(err)
	return o
}

func (l *lab) want(id, state, issue string, held bool) pg.OrderRecord {
	l.T.Helper()
	o := l.order(id)
	if o.State != state || o.Issue != issue || o.Held != held {
		l.T.Fatalf("order %s issue %q held %v, want %s %q %v (reason %s)", o.State, o.Issue, o.Held, state, issue, held, o.Reason)
	}
	return o
}

// later runs the payment job after some time.
func (l *lab) later(d time.Duration) {
	l.T.Helper()
	l.Advance(d)
	l.must(l.s.RunPayments(l.Ctx))
}

func (l *lab) failure(class, code string) {
	l.T.Helper()
	st, err := l.s.Status(l.Ctx)
	l.must(err)
	if st.Failure != class || st.FailureCode != code {
		l.T.Fatalf("failure %q %q, want %q %q", st.Failure, st.FailureCode, class, code)
	}
}

func (l *lab) notify(secret, kind string, live bool, object map[string]any) error {
	_, body, sig := l.f.Event(secret, kind, live, object)
	return l.s.Webhook(l.Ctx, body, sig)
}

func TestPurchase(t *testing.T) {
	t.Parallel()
	l := setup(t)
	x, err := l.buy("purchase-1")
	l.must(err)
	c := l.one(x.Order.ID)
	if x.URL != c.URL || c.URL == "" {
		t.Fatalf("address %q", x.URL)
	}
	page := origin + "/orders/" + x.Order.ID
	want := map[string]string{"mode": "payment", "client_reference_id": x.Order.ID, "metadata[order]": x.Order.ID, "payment_intent_data[metadata][order]": x.Order.ID,
		"payment_intent_data[description]": x.Order.ID, "success_url": page + "?checkout=done", "cancel_url": page, "allowed_payment_method_types[0]": "card",
		"adaptive_pricing[enabled]": "false", "line_items[0][quantity]": "1", "line_items[0][price_data][currency]": "usd", "line_items[0][price_data][unit_amount]": "500",
		"line_items[0][price_data][product_data][name]": "样品", "line_items[0][price_data][product_data][description]": "1 个月", "expand[0]": "line_items"}
	for k, v := range want {
		if c.Form.Get(k) != v {
			t.Errorf("%s = %q, want %q", k, c.Form.Get(k), v)
		}
	}
	if len(c.Form) != len(want)+1 || !c.Expires.Equal(x.Order.ExpiresAt.Truncate(time.Second)) {
		t.Errorf("sent %v until %v", c.Form, c.Expires)
	}
	// The same request again shows the same checkout.
	if y, err := l.buy("purchase-1"); err != nil || y.URL != x.URL {
		t.Fatal(y.URL, err)
	}
	l.f.Pay(c.ID, "succeeded")
	for range 2 {
		l.must(l.notify(l.hook, "checkout.session.completed", false, c.About()))
	}
	l.must(l.s.RunPayments(l.Ctx))
	o := l.want(x.Order.ID, "Paid", "", false)
	if o.EnvironmentID == "" || o.IntentID == "" || o.SessionID != c.ID || l.Count("SELECT count(*) FROM tenants") != 1 {
		t.Fatalf("%+v", o)
	}
	if l.Count("SELECT count(*) FROM payment_events WHERE processed_at IS NULL") != 0 {
		t.Error("the notification is still open")
	}
	var kept string
	l.must(l.DB.Pool.QueryRow(l.Ctx, `SELECT coalesce((SELECT string_agg(o::text,' ') FROM orders o),'')||coalesce((SELECT string_agg(p::text,' ') FROM payments p),'')||
 coalesce((SELECT string_agg(e::text,' ') FROM payment_events e),'')||coalesce((SELECT string_agg(k::text,' ') FROM stripe_keys k),'')`).Scan(&kept))
	if strings.Contains(kept, "https://") || strings.Contains(kept, l.key) || strings.Contains(kept, l.hook) {
		t.Error("an address or a key is stored in clear")
	}
	st, err := l.s.Available(l.Ctx)
	if l.must(err); !st.Test || !st.Sales {
		t.Error(st)
	}
}

// TestNoNotification: the job finds out alone.
func TestNoNotification(t *testing.T) {
	t.Parallel()
	l := setup(t)
	o, c := l.open("quiet-1")
	l.f.Pay(c.ID, "succeeded")
	l.later(2 * time.Minute)
	l.want(o.ID, "Paid", "", false)

	// Cancelled: nobody can pay for it any more.
	o, _ = l.open("quiet-3")
	if _, err := l.s.Action(l.Ctx, "a", o.ID, "cancel"); err != nil {
		t.Fatal(err)
	}
	l.want(o.ID, "Closed", "", false)
	if c := l.one(o.ID); c.Status != "expired" {
		t.Error(c.Status)
	}

	o, _ = l.open("quiet-2")
	l.later(61 * time.Minute)
	l.want(o.ID, "Closed", "", false)
}

// TestPaidWhileCancelling: Stripe refuses to end a checkout that was paid.
func TestPaidWhileCancelling(t *testing.T) {
	t.Parallel()
	l := setup(t)
	o, c := l.open("race-1")
	p, err := l.set.Chosen(l.Ctx, "")
	l.must(err)
	l.f.Pay(c.ID, "succeeded")
	r, err := p.Expire(l.Ctx, c.ID)
	if l.must(err); r.State != "Paid" || r.Order != o.ID {
		t.Fatalf("%+v", r)
	}
}

func TestCreateFaults(t *testing.T) {
	t.Parallel()
	const always = 1000
	const create = "/v1/checkout/sessions"
	for _, tt := range []struct {
		name        string
		fail        fakestripe.Failure
		class, code string
		// url: the user can pay at once. later: the state after the job ran
		// again.
		url   bool
		later string
	}{
		{"answer lost", fakestripe.Failure{After: true}, "", "", true, "PendingPayment"},
		{"not reached", fakestripe.Failure{Times: always}, "Unreachable", "", false, "PendingPayment"},
		{"error after opening it", fakestripe.Failure{Status: 500, After: true}, "", "", true, "PendingPayment"},
		{"error before opening it", fakestripe.Failure{Status: 500, Code: "api_down"}, "ProviderError", "api_down", false, "Closed"},
		{"too many requests", fakestripe.Failure{Times: always, Status: 429, Code: "rate_limit"}, "RateLimited", "rate_limit", false, "PendingPayment"},
		{"in progress", fakestripe.Failure{Times: always, Status: 409, Code: "idempotency_key_in_use"}, "RequestRefused", "idempotency_key_in_use", false, "PendingPayment"},
		{"permission taken away", fakestripe.Failure{Times: always, Status: 403, Code: "more_permissions_required"}, "PermissionDenied", "more_permissions_required", false, "PendingPayment"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			l := setup(t)
			tt.fail.Method, tt.fail.Path = "POST", create
			l.f.Fail(tt.fail)
			x, err := l.buy("fault-key")
			l.must(err)
			if (x.URL != "") != tt.url || x.Order.State != "PendingPayment" {
				t.Fatalf("address %q, state %s", x.URL, x.Order.State)
			}
			l.failure(tt.class, tt.code)
			l.f.Fix()
			l.later(2 * time.Minute)
			if tt.later == "Closed" {
				// Stripe repeats the first answer for a day. Once it would
				// open none any more, the order has none.
				l.want(x.Order.ID, "PendingPayment", "CheckPending", false)
				l.later(30 * time.Minute)
				if len(l.f.Of(x.Order.ID)) != 0 {
					t.Fatal("a checkout was opened")
				}
			} else {
				l.one(x.Order.ID)
			}
			if o := l.order(x.Order.ID); o.State != tt.later {
				t.Fatalf("%s, %s", o.State, o.Reason)
			}
		})
	}
}

// TestRefusedOrder: an amount that Stripe does not take ends the order at
// once, and its place is free again.
func TestRefusedOrder(t *testing.T) {
	t.Parallel()
	l := setup(t)
	l.Exec("UPDATE users SET tenant_limit=1")
	l.product(20)
	for _, key := range []string{"small-01", "small-02"} {
		if x, err := l.buy(key); !errors.Is(err, pg.ErrPaymentOff) || x.URL != "" {
			t.Fatal(x, err)
		}
	}
	if n := l.Count("SELECT count(*) FROM orders WHERE state='Closed' AND NOT held AND issue=''"); n != 2 {
		t.Fatalf("%d orders closed", n)
	}
	l.failure("RequestRefused", "amount_too_small")
}

// TestLateCheckout: Stripe opens none for less than half an hour. The one
// that was opened, but not recorded, is found.
func TestLateCheckout(t *testing.T) {
	t.Parallel()
	l := setup(t)
	o, c := l.open("late-001")
	l.Exec("UPDATE payments SET session_id=NULL,intent_id=NULL")
	for range 120 { // so that it is on the second page
		l.f.Copy(c.ID, "ord_other")
	}
	l.f.Pay(c.ID, "succeeded")
	l.later(40 * time.Minute)
	if o = l.want(o.ID, "Paid", "", false); o.SessionID != c.ID {
		t.Fatal("another checkout")
	}
}

func TestUnusualCheckouts(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name         string
		change       func(*fakestripe.Session)
		state, issue string
	}{
		{"other amount", func(c *fakestripe.Session) { c.Amount = 1 }, "PendingPayment", "PaymentMismatch"},
		{"other currency", func(c *fakestripe.Session) { c.Currency = "eur" }, "PendingPayment", "PaymentMismatch"},
		{"other order", func(c *fakestripe.Session) { c.Order = "ord_other" }, "PendingPayment", "PaymentMismatch"},
		{"two of them", func(c *fakestripe.Session) { c.Quantity = 2 }, "PendingPayment", "PaymentMismatch"},
		{"a subscription", func(c *fakestripe.Session) { c.Mode = "subscription" }, "PendingPayment", "PaymentMismatch"},
		{"nothing to pay", func(c *fakestripe.Session) { c.Payment = "no_payment_required" }, "PendingPayment", "PaymentMismatch"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			l := setup(t)
			o, c := l.open("unusual-1")
			l.f.Pay(c.ID, "succeeded")
			l.f.Change(c.ID, tt.change)
			l.later(2 * time.Minute)
			l.want(o.ID, tt.state, tt.issue, true)
			if l.Count("SELECT count(*) FROM tenants") != 0 {
				t.Error("delivered")
			}
		})
	}
	t.Run("address elsewhere", func(t *testing.T) {
		for _, address := range []string{"https://checkout.stripe.com.example/c", "http://checkout.stripe.com/c", "https://x" + "@checkout.stripe.com/c", "javascript:alert(1)", ""} {
			l := setup(t)
			_, c := l.open("elsewhere-1")
			l.f.Change(c.ID, func(c *fakestripe.Session) { c.URL = address })
			x, err := l.buy("elsewhere-1")
			if l.must(err); x.URL != "" {
				t.Errorf("sent to %s", x.URL)
			}
			l.failure("UntrustedAddress", "")
		}
	})
}

// TestSlowPayment: complete and unpaid is settled by the payment itself.
func TestSlowPayment(t *testing.T) {
	t.Parallel()
	for end, state := range map[string]string{"succeeded": "Paid", "requires_payment_method": "Closed", "canceled": "Closed"} {
		l := setup(t)
		o, c := l.open("slow-001")
		l.f.Pay(c.ID, "processing")
		l.later(2 * time.Minute)
		l.want(o.ID, "Processing", "", false)
		l.f.Settle(c.ID, end)
		l.must(l.notify(l.hook, "checkout.session.async_payment_"+map[bool]string{true: "succeeded", false: "failed"}[state == "Paid"], false, c.About()))
		l.must(l.s.RunPayments(l.Ctx))
		l.want(o.ID, state, "", false)
	}
}

func TestNotifications(t *testing.T) {
	t.Parallel()
	l := setup(t)
	_, c := l.open("notify-01")
	rows := func() int { return l.Count("SELECT count(*) FROM payment_events") }
	for name, err := range map[string]error{
		"another secret":        l.notify(fakestripe.HookSecret(), "checkout.session.completed", false, c.About()),
		"the other environment": l.notify(l.hook, "checkout.session.completed", true, c.About()),
	} {
		if !errors.Is(err, pg.ErrInvalidEvent) {
			t.Errorf("%s: %v", name, err)
		}
	}
	_, body, sig := l.f.Event(l.hook, "checkout.session.completed", false, c.About())
	if err := l.s.Webhook(l.Ctx, append(body, ' '), sig); !errors.Is(err, pg.ErrInvalidEvent) {
		t.Errorf("changed body: %v", err)
	}
	// Answered, so that Stripe does not send them again, and not kept.
	foreign := c.About()
	foreign["client_reference_id"] = "shop-7"
	l.must(l.notify(l.hook, "checkout.session.completed", false, foreign))
	l.must(l.notify(l.hook, "customer.created", false, map[string]any{"id": "cus_1"}))
	if rows() != 0 {
		t.Fatal("kept one that is about nothing here")
	}

	// A new signing secret: the old one is good for a day.
	next := fakestripe.HookSecret()
	l.must(l.set.Save(l.Ctx, stripepay.Test, stripepay.Input{WebhookSecret: &next}))
	l.must(l.notify(l.hook, "checkout.session.completed", false, c.About()))
	l.must(l.notify(next, "checkout.session.completed", false, c.About()))
	if v, err := l.set.View(l.Ctx); err != nil || v.Test.OldWebhookUntil == nil || !v.Test.OldWebhookUntil.Equal(l.Now().Add(24*time.Hour)) {
		t.Errorf("%+v %v", v.Test, err)
	}
	l.Advance(24 * time.Hour)
	if err := l.notify(l.hook, "checkout.session.completed", false, c.About()); !errors.Is(err, pg.ErrInvalidEvent) {
		t.Errorf("the old secret after a day: %v", err)
	}
	l.must(l.notify(next, "checkout.session.completed", false, c.About()))
	if v, err := l.set.View(l.Ctx); err != nil || v.Test.OldWebhookUntil != nil || rows() != 3 {
		t.Errorf("%+v %v, %d kept", v.Test, err, rows())
	}
}

func TestDisputes(t *testing.T) {
	t.Parallel()
	states := map[string]string{"needs_response": "Disputed", "under_review": "Disputed", "warning_needs_response": "Disputed", "warning_under_review": "Disputed",
		"appeal_under_review": "Disputed", "something_new": "Disputed", "won": "DisputeWon", "warning_closed": "DisputeWon", "lost": "DisputeLost", "prevented": "DisputeLost"}
	l := setup(t)
	o, c := l.open("dispute-1")
	l.f.Pay(c.ID, "succeeded")
	l.later(2 * time.Minute)
	o = l.want(o.ID, "Paid", "", false)
	about := map[string]any{"id": "dp_1", "object": "dispute", "payment_intent": o.IntentID}
	state := func(id string) (out string) {
		l.must(l.DB.Pool.QueryRow(l.Ctx, `SELECT state FROM payment_adjustments WHERE adjustment_id=$1`, id).Scan(&out))
		return out
	}
	for status, want := range states {
		l.f.Dispute("dp_1", o.IntentID, status, 500)
		l.must(l.notify(l.hook, "charge.dispute.closed", false, about))
		l.must(l.s.RunPayments(l.Ctx))
		if got := state("dp_1"); got != want {
			t.Errorf("%s is %s, want %s", status, got, want)
		}
	}
	// The second one of the same payment stands for itself.
	l.f.Dispute("dp_1", o.IntentID, "won", 500)
	l.f.Dispute("dp_2", o.IntentID, "needs_response", 500)
	l.must(l.notify(l.hook, "charge.dispute.created", false, about))
	l.must(l.s.RunPayments(l.Ctx))
	if state("dp_1") != "DisputeWon" || state("dp_2") != "Disputed" {
		t.Error(state("dp_1"), state("dp_2"))
	}
	l.want(o.ID, "Paid", "Adjustment", true)

	// A dispute about a payment that is not from here.
	about["payment_intent"] = "pi_elsewhere"
	l.must(l.notify(l.hook, "charge.dispute.created", false, about))
	l.later(31 * time.Minute)
	if l.Events(resources.EvCPPaymentUnmatched) != 1 {
		t.Error("not reported")
	}
}

func TestSaveKeys(t *testing.T) {
	t.Parallel()
	l := setup(t)
	reason := func(err error) (string, any) {
		var e *resources.Error
		if !errors.As(err, &e) {
			return "", err
		}
		l.clean("the error", e.Message)
		r, _ := e.Details["reason"].(string)
		if r == "" {
			r = e.Code
		}
		return r, e.Details["permission"]
	}
	save := func(mode, key, hook string) (string, any) {
		var in stripepay.Input
		if key != "" {
			in.APIKey = &key
		}
		if hook != "" {
			in.WebhookSecret = &hook
		}
		err := l.set.Save(l.Ctx, mode, in)
		if err == nil {
			return "", nil
		}
		return reason(err)
	}
	live := fakestripe.Key("sk", "live")
	for _, tt := range []struct{ mode, key, hook, want string }{
		{"test", "", "", resources.CodeSchemaMissingField},
		{"live", "", fakestripe.HookSecret(), resources.CodeSchemaMissingField},
		{"test", live, "", resources.CodeSchemaInvalidValue},
		{"live", fakestripe.Key("rk", "test"), "", resources.CodeSchemaInvalidValue},
		{"test", fakestripe.Key("pk", "test"), "", resources.CodeSchemaInvalidValue},
		{"test", "sk" + "_org_live_" + "abcdefghij", "", resources.CodeSchemaInvalidValue},
		{"test", l.key + "\n", "", resources.CodeSchemaInvalidValue},
		{"test", "", "secret", resources.CodeSchemaInvalidValue},
		{"test", fakestripe.Key("rk", "test"), "", "KeyRejected"},
		{"live", live, "", "KeyRejected"},
	} {
		if got, _ := save(tt.mode, tt.key, tt.hook); got != tt.want {
			t.Errorf("%s key %.8s: %s, want %s", tt.mode, tt.key, got, tt.want)
		}
	}
	for permission, want := range map[string]string{fakestripe.WriteSessions: "Checkout Sessions: Write", fakestripe.ReadIntents: "PaymentIntents: Read", fakestripe.ReadDisputes: "Disputes: Read"} {
		k := fakestripe.Key("rk", "test")
		l.f.Allow(k, "acct-1", permission)
		if got, which := save("test", k, ""); got != "PermissionDenied" || which != want {
			t.Errorf("without %s: %s %v", permission, got, which)
		}
	}
	again := fakestripe.Key("rk", "test")
	l.f.Allow(again, "acct-1")
	l.f.Fail(fakestripe.Failure{Method: "GET", Path: "/v1/checkout", Times: 1000})
	if got, _ := save("test", again, ""); got != "Unreachable" {
		t.Error(got)
	}
	l.f.Fix()

	// With an order under way, only a key of the same account.
	o, c := l.open("keys-001")
	other := fakestripe.Key("rk", "test")
	l.f.Allow(other, "acct-2")
	if got, _ := save("test", other, ""); got != "OtherAccount" {
		t.Error(got)
	}
	remove := func(mode string) string {
		_, err := l.set.Delete(l.Ctx, mode)
		if err == nil {
			return ""
		}
		r, _ := reason(err)
		return r
	}
	if got := remove("test"); got != "ProviderInUse" {
		t.Error(got)
	}
	l.Exec("UPDATE commerce_settings SET sales=false,payments=false")
	if got := remove("test"); got != "OrdersOpen" {
		t.Error(got)
	}
	// The key was revoked: the order waits, and goes on with the new one.
	l.f.Revoke(l.key)
	l.f.Pay(c.ID, "succeeded")
	l.later(2 * time.Minute)
	l.want(o.ID, "PendingPayment", "CheckPending", false)
	l.failure("KeyRejected", "invalid_request_error")
	if got, _ := save("test", again, ""); got != "" {
		t.Fatal(got)
	}
	l.later(5 * time.Minute)
	l.want(o.ID, "Paid", "", false)
	if got := remove("test"); got != "OrdersOpen" {
		t.Errorf("before it is delivered: %s", got)
	}
	l.Exec("UPDATE orders SET state='Closed'")
	if got := remove("test"); got != "" {
		t.Error(got)
	}
	if v, err := l.set.View(l.Ctx); err != nil || v.Test.KeySet || v.Live.KeySet || v.WebhookURL == nil || *v.WebhookURL != hookTo || len(v.Events) != 6 {
		t.Errorf("%+v %v", v, err)
	}
	if st, err := l.s.Status(l.Ctx); err != nil || st.Mode != "off" || st.Provider != "stripe_test" {
		t.Errorf("%+v %v", st, err)
	}
}

// TestAccountGone: the old account cannot be asked any more. After a day
// another one may take its place, and the operator settles what is left.
func TestAccountGone(t *testing.T) {
	t.Parallel()
	l := setup(t)
	o, _ := l.open("gone-0001")
	other := fakestripe.Key("rk", "test")
	l.f.Allow(other, "acct-2")
	l.f.Revoke(l.key)
	l.later(23 * time.Hour)
	l.want(o.ID, "PendingPayment", "CheckPending", false)
	var e *resources.Error
	if err := l.set.Save(l.Ctx, stripepay.Test, stripepay.Input{APIKey: &other}); !errors.As(err, &e) || e.Details["reason"] != "OtherAccount" {
		t.Fatal(err)
	}
	l.Advance(time.Hour)
	l.must(l.set.Save(l.Ctx, stripepay.Test, stripepay.Input{APIKey: &other}))
	l.later(11 * time.Minute)
	l.want(o.ID, "PendingPayment", "UnknownSession", false)
	l.must(l.s.Settle(l.Ctx, o.ID))
	l.want(o.ID, "Closed", "", false)
}

// TestSwitchToLive: an order stays with the environment it was made in.
func TestSwitchToLive(t *testing.T) {
	t.Parallel()
	l := setup(t)
	o, c := l.open("switch-1")
	key, hook := fakestripe.Key("sk", "live"), fakestripe.HookSecret()
	l.f.Allow(key, "acct-1")
	l.must(l.set.Save(l.Ctx, stripepay.Live, stripepay.Input{APIKey: &key, WebhookSecret: &hook}))
	l.Exec("UPDATE commerce_settings SET provider='stripe_live'")
	if _, err := l.s.Action(l.Ctx, "a", o.ID, "checkout"); !errors.Is(err, pg.ErrPaymentOff) {
		t.Errorf("still offers the test checkout: %v", err)
	}
	n, d := l.open("switch-2")
	if !d.Live || n.Provider != "stripe_live" {
		t.Fatalf("%+v", d)
	}
	if st, err := l.s.Available(l.Ctx); err != nil || st.Test {
		t.Error(st, err)
	}
	l.f.Pay(c.ID, "succeeded")
	l.f.Pay(d.ID, "succeeded")
	l.must(l.notify(l.hook, "checkout.session.completed", false, c.About()))
	l.must(l.notify(hook, "checkout.session.completed", true, d.About()))
	l.must(l.s.RunPayments(l.Ctx))
	l.want(o.ID, "Paid", "", false)
	l.want(n.ID, "Paid", "", false)
	if v, err := l.set.View(l.Ctx); err != nil || !v.Test.Restricted || v.Live.Restricted || !v.Live.WebhookSet {
		t.Errorf("%+v %v", v, err)
	}
	b, err := json.Marshal(func() stripepay.View { v, _ := l.set.View(l.Ctx); return v }())
	if l.must(err); bytes.Contains(b, []byte(key)) || bytes.Contains(b, []byte(hook)) {
		t.Error("the view has a key")
	}
}

// TestOutage: one order that cannot be asked about is enough for a round.
func TestOutage(t *testing.T) {
	t.Parallel()
	l := setup(t)
	for _, k := range []string{"outage-1", "outage-2", "outage-3"} {
		l.open(k)
	}
	before := len(l.f.Requests())
	l.f.Fail(fakestripe.Failure{Method: "GET", Path: "/v1/checkout", Status: 429, Times: 100})
	l.later(2 * time.Minute)
	if n := len(l.f.Requests()) - before; n > 2 {
		t.Errorf("%d requests", n)
	}
}

// TestPortalOff: without the portal nothing is sold.
func TestPortalOff(t *testing.T) {
	t.Parallel()
	l := setup(t)
	l.set.Origin = ""
	if p, err := l.set.Chosen(context.Background(), "stripe_test"); p != nil || err != nil {
		t.Fatal(p, err)
	}
	if !slices.Contains(stripepay.Events, "charge.dispute.created") {
		t.Error(stripepay.Events)
	}
}
