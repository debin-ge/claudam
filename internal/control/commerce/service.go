// Package commerce coordinates paid orders. No network call runs under a
// database lock. Only a verified provider snapshot authorizes fulfillment.
package commerce

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"claudam/internal/control/scheduler"
	"claudam/internal/control/tenants"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
	"github.com/jackc/pgx/v5"
	"github.com/oklog/ulid/v2"
)

type Service struct {
	DB      *pg.DB
	Sched   *scheduler.Scheduler
	Tenants *tenants.Service
	// Providers may change while the control plane runs; nil: none.
	Providers Source
	Now       func() time.Time
	ReadOnly  func(context.Context) (bool, error)
	Log       *slog.Logger

	wakeOnce sync.Once
	wake     chan struct{}
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.New(slog.DiscardHandler)
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

type Status struct {
	// Mode is the provider that collects now, "off" when there is none.
	// Provider is the one the operator chose, set up or not.
	Mode     string `json:"mode"`
	Provider string `json:"provider"`
	Sales    bool   `json:"sales"`
	Payments bool   `json:"payments"`
	Cleanup  bool   `json:"cleanup"`
	Recovery bool   `json:"recovery"`
	// CleanupOff is why the automatic deletion turned itself off.
	CleanupOff string     `json:"cleanupOff,omitempty"`
	LastEvent  *time.Time `json:"lastEvent,omitempty"`
	LastCheck  *time.Time `json:"lastCheck,omitempty"`
	// Failure is the class of the provider's last fault (02 §7.4),
	// FailureCode its own word for it.
	Failure     string     `json:"failure,omitempty"`
	FailureCode string     `json:"failureCode,omitempty"`
	FailedAt    *time.Time `json:"failedAt,omitempty"`
}

func (s *Service) Status(ctx context.Context) (Status, error) {
	v := Status{Mode: "off"}
	p, err := s.Chosen(ctx, "")
	if err != nil {
		return v, err
	}
	if p != nil {
		v.Mode = p.Mode()
	}
	err = s.DB.Pool.QueryRow(ctx, `SELECT provider,sales,payments,cleanup,recovery,cleanup_off,(SELECT max(received_at) FROM payment_events),last_check,failure,failure_code,failed_at FROM commerce_settings`).
		Scan(&v.Provider, &v.Sales, &v.Payments, &v.Cleanup, &v.Recovery, &v.CleanupOff, &v.LastEvent, &v.LastCheck, &v.Failure, &v.FailureCode, &v.FailedAt)
	return v, err
}
func (s *Service) Available(ctx context.Context) (pg.Selling, error) {
	v, err := s.Status(ctx)
	on := v.Mode != "off" && v.Payments && !v.Recovery
	return pg.Selling{Sales: on && v.Sales, Payments: on, Test: on && v.Mode == StripeTest}, err
}

// sessionLife is how long the provider is asked for a checkout whose
// number was never recorded, before the operator has to look for it.
const sessionLife = 24 * time.Hour

const errUnknownSession = pg.PurchaseConflict("UnknownSession")

// failure is why an order did not get further. The operator reads the
// reason; what the provider answered stays out of it and of the log, for
// it may name a checkout.
type failure struct {
	reason string
	err    error
}

func (f *failure) Error() string { return f.reason + ": " + f.err.Error() }
func (f *failure) Unwrap() error { return f.err }

const (
	reasonProvider = "PaymentUnavailable"
	reasonInternal = "Internal"
)

func reasonOf(err error) string {
	var f *failure
	var conflict pg.PurchaseConflict
	var refusal *resources.Error
	switch {
	case errors.As(err, &f):
		return f.reason
	case errors.As(err, &conflict):
		return string(conflict)
	case errors.Is(err, pg.ErrUserDisabled):
		return "UserDisabled"
	case errors.Is(err, pg.ErrTenantLimit):
		return "TenantLimitReached"
	case errors.Is(err, pg.ErrAlreadyDecided):
		return "AlreadyDecided"
	case errors.As(err, &refusal):
		if r, ok := refusal.Details["reason"].(string); ok {
			return r
		}
		return refusal.Code
	}
	return reasonInternal
}

// failed keeps the reason with the order and sets the next try. An order
// that was closed, or has its environment, waits for nothing here.
func (s *Service) failed(ctx context.Context, id string, cause error) error {
	reason := reasonOf(cause)
	if reason == reasonInternal {
		s.log().Error("order not processed", "order", id, "err", cause)
	}
	_, err := s.DB.Pool.Exec(ctx, `UPDATE orders SET reason=$3::text,
 issue=CASE WHEN $3::text='UnknownSession' THEN 'UnknownSession' WHEN state='Paid' THEN 'DeliveryPending' ELSE 'CheckPending' END,
 next_check=$2::timestamptz + least(greatest(attempts,1),10)*interval '1 minute'
 WHERE id=$1 AND NOT held AND state<>'Closed' AND (kind='Renew' OR tenant_id IS NULL)
 AND NOT EXISTS(SELECT 1 FROM term_grants WHERE order_id=$1)`, id, s.now(), reason)
	return err
}

// Webhook keeps a notification and wakes the job that acts on it. It only
// says which order to look at: the provider is asked for the state.
func (s *Service) Webhook(ctx context.Context, body []byte, signature string) error {
	list, err := s.all(ctx)
	if err != nil {
		return err
	}
	if len(list) == 0 {
		return pg.ErrPaymentOff
	}
	for _, p := range list {
		e, err := p.Verify(body, signature, s.now())
		if err != nil || e.ID == "" {
			continue
		}
		if e.Session == "" && e.Intent == "" {
			return nil
		}
		if _, err = s.DB.Pool.Exec(ctx, `INSERT INTO payment_events(provider,event_id,session_id,intent_id,kind,received_at) VALUES ($1,$2,$3,$4,$5,$6) ON CONFLICT DO NOTHING`,
			p.Mode(), e.ID, e.Session, e.Intent, e.Kind, s.now()); err != nil {
			return err
		}
		select {
		case s.woken() <- struct{}{}:
		default: // it has yet to start on what came before
		}
		return nil
	}
	return pg.ErrInvalidEvent
}

func (s *Service) woken() chan struct{} {
	s.wakeOnce.Do(func() { s.wake = make(chan struct{}, 1) })
	return s.wake
}

func (s *Service) Buy(ctx context.Context, b pg.Buyer, req pg.Buy) (pg.Checkout, error) {
	id := "ord_" + ulid.Make().String()
	now := s.now()
	provider, err := s.Chosen(ctx, "")
	if err != nil {
		return pg.Checkout{}, err
	}
	err = s.DB.Tx(ctx, func(tx pgx.Tx) error {
		u, err := pg.LockActive(ctx, tx, b.User, b.Session)
		if err != nil {
			return err
		}
		if u.TermsVersion != b.Terms {
			return pg.ErrSessionEnded
		}
		var existing string
		err = tx.QueryRow(ctx, `SELECT id FROM orders WHERE user_id=$1 AND request_key=$2`, b.User, b.Key).Scan(&existing)
		if err == nil {
			o, err := pg.LockOrder(ctx, tx, existing)
			if err != nil {
				return err
			}
			if o.Product.ID != req.ProductID || o.Product.Version != req.ProductVersion || o.Kind != req.Kind || req.Kind == "Renew" && o.EnvironmentID != req.EnvironmentID {
				return pg.PurchaseConflict("KeyReused")
			}
			id = existing
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if provider == nil {
			return pg.ErrPaymentOff
		}
		var enabled bool
		// The settings row serializes capacity reservations across buyers.
		if err = tx.QueryRow(ctx, `SELECT payments AND NOT recovery AND ($1='Renew' OR sales) FROM commerce_settings FOR UPDATE`, req.Kind).Scan(&enabled); err != nil {
			return err
		}
		if !enabled {
			return pg.ErrPaymentOff
		}
		p, err := pg.ForSale(ctx, tx, req.ProductID)
		if errors.Is(err, pg.ErrNotFound) {
			return pg.PurchaseConflict("ProductChanged")
		}
		if err != nil {
			return err
		}
		if p.Version != req.ProductVersion || req.Kind == "New" && !p.AllowNew || req.Kind == "Renew" && !p.AllowRenew {
			return pg.PurchaseConflict("ProductChanged")
		}
		var tenant *string
		var version *int64
		switch req.Kind {
		case "New":
			have, err := pg.CountTenants(ctx, tx, u.ID)
			if err != nil {
				return err
			}
			reserved, err := pg.Reserved(ctx, tx, u.ID)
			if err != nil {
				return err
			}
			var incoming int
			if err = tx.QueryRow(ctx, `SELECT count(*) FROM tenants WHERE next_owner_user_id=$1 AND ownership_state='Transferring'`, u.ID).Scan(&incoming); err != nil {
				return err
			}
			if have+incoming+reserved >= u.TenantLimit {
				return pg.ErrTenantLimit
			}
			ok, err := s.Sched.CanSell(ctx, tx)
			if err != nil {
				return err
			}
			if !ok {
				return pg.PurchaseConflict("SoldOut")
			}
		case "Renew":
			t, err := tenants.Lock(ctx, tx, req.EnvironmentID)
			if err != nil {
				return err
			}
			if !t.HeldBy(u.ID) {
				return pg.ErrNotFound
			}
			var can bool
			err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM tenant_terms d JOIN resources r ON r.name=d.tenant_id AND r.kind='Tenant' AND r.deleted_at IS NULL
 WHERE d.tenant_id=$1 AND owner_version=$2 AND state IN ('Active','Suspended') AND retain_until>$3 AND renewal_id IS NULL
 AND (CASE WHEN state='Active' THEN r.spec->'work'->>'power' ELSE previous_power END)<>'Stopped')`, t.ID, t.OwnerVersion, now).Scan(&can)
			if err != nil {
				return err
			}
			if !can || t.Phase == tenants.PendingDeletion || t.Phase == tenants.Deleting {
				return pg.PurchaseConflict("CannotRenew")
			}
			tenant = &t.ID
			version = &t.OwnerVersion
		default:
			return pg.PurchaseConflict("InvalidKind")
		}
		_, err = tx.Exec(ctx, `INSERT INTO orders(id,user_id,kind,product_id,snapshot,terms_version,request_key,tenant_id,owner_version,state,created_at,expires_at,next_check)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,'PendingPayment',$10,$11,$10)`, id, b.User, req.Kind, p.ID, p, b.Terms, b.Key, tenant, version, now, now.Add(time.Hour))
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO payments(order_id,provider) VALUES($1,$2)`, id, provider.Mode()); err != nil {
			return err
		}
		if tenant != nil {
			if _, err = tx.Exec(ctx, `UPDATE tenant_terms SET renewal_id=$2 WHERE tenant_id=$1`, *tenant, id); err != nil {
				return err
			}
		}
		b.Audit.TargetKind = "Order"
		b.Audit.TargetName = id
		return pg.AddAuditTx(ctx, tx, b.Audit)
	})
	if err != nil {
		return pg.Checkout{}, err
	}
	return s.Action(ctx, b.User, id, "checkout")
}

func (s *Service) Action(ctx context.Context, user, id, action string) (pg.Checkout, error) {
	var out pg.Checkout
	o, err := s.DB.Order(ctx, id, user)
	if err != nil {
		return out, err
	}
	out.Order = o.Order
	v, err := s.Status(ctx)
	if err != nil {
		return out, err
	}
	provider, err := s.named(ctx, o.Provider)
	if err != nil {
		return out, err
	}
	// Nobody starts to pay any more at a provider that was replaced.
	if v.Recovery || provider == nil || action == "checkout" && (!v.Payments || v.Mode != o.Provider) {
		return out, pg.ErrPaymentOff
	}
	if action == "cancel" {
		if _, err = s.DB.Pool.Exec(ctx, `UPDATE orders SET cancelled=true WHERE id=$1 AND state='PendingPayment'`, id); err != nil {
			return out, err
		}
		o.Cancelled = true
	}
	if o.State != "Closed" && (o.State != "Paid" || action == "reconcile" || action == "release" || action == "retry") {
		receipt, err := s.check(ctx, provider, o)
		if err != nil {
			if e := s.failed(ctx, id, err); e != nil {
				return out, e
			}
			if user == "" {
				switch reason := reasonOf(err); reason {
				case reasonProvider:
					return out, pg.ErrPaymentOff
				case reasonInternal:
					return out, err
				default:
					return out, pg.PurchaseConflict(reason)
				}
			}
			if action == "checkout" && faultOf(err).Never {
				return out, pg.ErrPaymentOff
			}
		} else if action == "checkout" {
			out.URL = receipt.URL
		}
	}
	o, err = s.DB.Order(ctx, id, user)
	if err != nil {
		return out, err
	}
	out.Order = o.Order
	if o.State != "PendingPayment" || o.Held || o.Cancelled || !s.now().Before(o.ExpiresAt) {
		out.URL = ""
	}
	return out, nil
}

func (s *Service) check(ctx context.Context, provider Provider, o pg.OrderRecord) (Receipt, error) {
	var r Receipt
	var err error
	// Taken before the lookup: apply settles the events received up to now,
	// and one that comes in later may not be in the answer.
	now := s.now()
	if o.SessionID == "" {
		r, err = provider.Create(ctx, o)
	} else {
		r, err = provider.Lookup(ctx, o.SessionID)
	}
	if err != nil {
		s.blame(ctx, o.ID, err)
		f := faultOf(err)
		if f.Never {
			if e := s.unopened(ctx, o.ID); e != nil || f.Class == "" {
				return r, e
			}
		} else if o.SessionID != "" && f.Class == FaultNoSession || o.SessionID == "" && now.Sub(o.CreatedAt) >= sessionLife {
			return r, errUnknownSession
		}
		return r, &failure{reasonProvider, err}
	}
	if o.Kind == "Renew" && o.State != "Paid" {
		t, e := pg.ReadTerm(ctx, s.DB.Pool, o.EnvironmentID, now)
		if e != nil {
			return r, e
		}
		if t == nil || t.RetainUntil == nil || !now.Before(*t.RetainUntil) {
			o.Cancelled = true
		}
	}
	if r.Order == o.ID && r.Mode == o.Provider && r.Session != "" && (o.SessionID == "" || r.Session == o.SessionID) && r.State == "Open" && (o.Cancelled || !now.Before(o.ExpiresAt)) {
		r, err = provider.Expire(ctx, r.Session)
		if err != nil {
			s.blame(ctx, o.ID, err)
			return r, &failure{reasonProvider, err}
		}
	}
	err = s.apply(ctx, o.ID, r, now)
	if err == nil && r.State == "Paid" {
		err = s.fulfill(ctx, o.ID)
	}
	return r, err
}

// unopened closes an order that nobody can pay for, as it never got a
// checkout. Its place goes to the next one.
func (s *Service) unopened(ctx context.Context, id string) error {
	return s.DB.Tx(ctx, func(tx pgx.Tx) error {
		o, err := pg.LockOrder(ctx, tx, id)
		if err != nil || o.SessionID != "" || o.State != "PendingPayment" {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE orders SET state='Closed',issue=CASE WHEN held THEN issue ELSE '' END,attempts=0 WHERE id=$1`, id); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE tenant_terms SET renewal_id=NULL WHERE renewal_id=$1`, id)
		return err
	})
}

// matches: the receipt is for this order and for what it costs. A closed
// order has nothing left to compare the amount with.
func matches(o pg.OrderRecord, r Receipt) bool {
	return r.Order == o.ID && r.Mode == o.Provider && r.Session != "" && (o.SessionID == "" || o.SessionID == r.Session) &&
		(r.State != "Paid" || r.Intent != "" && (o.IntentID == "" || o.IntentID == r.Intent)) &&
		(o.State == "Closed" || r.Amount == o.Product.Amount && r.Currency == o.Product.Currency)
}

func (s *Service) apply(ctx context.Context, id string, r Receipt, now time.Time) error {
	var tenant, host string
	err := s.DB.Tx(ctx, func(tx pgx.Tx) error {
		o, err := pg.LockOrder(ctx, tx, id)
		if err != nil {
			return err
		}
		mismatch := func() error {
			_, err := tx.Exec(ctx, `UPDATE orders SET held=true,issue='PaymentMismatch' WHERE id=$1`, id)
			return err
		}
		ok, session, intent := matches(o, r), o.SessionID, o.IntentID
		if ok {
			session, intent = r.Session, r.Intent
		}
		// A mismatch settles the events as well: asking again would only
		// bring the same answer.
		if _, err = tx.Exec(ctx, `UPDATE payment_events SET processed_at=$3 WHERE provider=$1 AND (session_id<>'' AND session_id=$2 OR intent_id<>'' AND intent_id=$4) AND processed_at IS NULL AND received_at<=$3`, o.Provider, session, now, intent); err != nil {
			return err
		}
		if !ok {
			return mismatch()
		}
		if _, err = tx.Exec(ctx, `UPDATE payments SET session_id=$2,intent_id=COALESCE(intent_id,NULLIF($3,'')),amount=$4,currency=$5,checked_at=$6 WHERE order_id=$1`, id, r.Session, r.Intent, r.Amount, r.Currency, now); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE commerce_settings SET last_check=$1`, now); err != nil {
			return err
		}
		if o.State == "Closed" && r.State == "Paid" && o.PaidAt == nil && o.Adjustment == "" && !r.returned() {
			// Paid after all, for an order that will not be delivered.
			_, err = tx.Exec(ctx, `UPDATE orders SET held=true,issue='PaymentMismatch',paid_at=$2 WHERE id=$1`, id, now)
			return err
		}
		if o.Issue == "PaymentMismatch" && o.State != "Closed" {
			// It agrees by now. The order stays held until the operator
			// releases it, or settles what else stands against it.
			issue := ""
			if !pg.PaymentKept(o.Adjustment) {
				issue = "Adjustment"
			}
			if _, err = tx.Exec(ctx, `UPDATE orders SET issue=$2 WHERE id=$1`, id, issue); err != nil {
				return err
			}
		}
		kept, changed := true, false
		for _, a := range r.Adjustments {
			tag, err := tx.Exec(ctx, `INSERT INTO payment_adjustments VALUES($1,$2,$3,$4,$5,$6)
 ON CONFLICT(provider,adjustment_id) DO UPDATE SET state=excluded.state,amount=excluded.amount,updated_at=excluded.updated_at
 WHERE payment_adjustments.order_id=excluded.order_id AND (payment_adjustments.state,payment_adjustments.amount)<>(excluded.state,excluded.amount)`, r.Mode, a.ID, id, a.State, a.Amount, now)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				var foreign bool
				if err = tx.QueryRow(ctx, `SELECT order_id<>$3 FROM payment_adjustments WHERE provider=$1 AND adjustment_id=$2`, r.Mode, a.ID, id).Scan(&foreign); err != nil {
					return err
				}
				if foreign {
					return mismatch()
				}
			}
			if !pg.PaymentKept(a.State) {
				kept = false
				changed = changed || tag.RowsAffected() > 0
			}
		}
		if r.returned() && o.StartsAt == nil {
			// Nothing was delivered for it and nothing will be. A tenant
			// already made goes too: DestroyRefunded, below.
			if o.Kind == "Renew" {
				tenant = o.EnvironmentID
				if host, err = s.Tenants.CancelRenewal(ctx, tx, o, false); err != nil {
					return err
				}
			}
			_, err = tx.Exec(ctx, `UPDATE orders SET held=false,issue='Refunded',state='Closed' WHERE id=$1`, id)
			return err
		}
		if !kept {
			if changed { // else the operator may have settled it already
				_, err = tx.Exec(ctx, `UPDATE orders SET held=true,issue='Adjustment' WHERE id=$1`, id)
			}
			return err
		}
		if o.State == "Paid" || o.State == "Closed" {
			return nil
		}
		state := "PendingPayment"
		switch r.State {
		case "Paid":
			state = "Paid"
		case "Closed":
			state = "Closed"
		case "Processing":
			state = "Processing"
		case "Open":
			if o.State == "Processing" {
				return nil
			}
		default:
			return fmt.Errorf("unknown checkout state")
		}
		if _, err = tx.Exec(ctx, `UPDATE orders SET state=$2,paid_at=CASE WHEN $2='Paid' THEN $3::timestamptz END,
 issue=CASE WHEN held THEN issue ELSE '' END,next_check=$4,attempts=0 WHERE id=$1`, id, state, now, now.Add(time.Minute)); err != nil {
			return err
		}
		if state == "Closed" && o.Kind == "Renew" {
			if _, err = tx.Exec(ctx, `UPDATE tenant_terms SET renewal_id=NULL WHERE renewal_id=$1`, id); err != nil {
				return err
			}
		}
		if state == "Paid" {
			if err = pg.QueueNotice(ctx, tx, o.UserID, "PaymentReceived", pg.NoticeData{Order: id}, now); err != nil {
				return err
			}
			return pg.OrderAudit(ctx, tx, id, "paid")
		}
		return nil
	})
	if err == nil && host != "" {
		s.Tenants.Changed(ctx, tenant, host)
	}
	if err == nil && r.returned() {
		// The refund is on record; Run tries again what does not work now.
		if err := s.Tenants.DestroyRefunded(ctx); err != nil {
			s.log().Error("a refunded tenant was not destroyed", "order", id, "err", err)
		}
	}
	return err
}

// Hold keeps an order from being delivered while its payment is in doubt.
// Machines already being made are made, but the user does not get them.
func (s *Service) Hold(ctx context.Context, id string) error {
	return s.DB.Tx(ctx, func(tx pgx.Tx) error {
		o, err := pg.LockOrder(ctx, tx, id)
		if err != nil {
			return err
		}
		var restoring bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM tenant_terms WHERE renewal_id=$1 AND state='Restoring')`, id).Scan(&restoring); err != nil {
			return err
		}
		if o.State == "Closed" || o.StartsAt != nil || restoring {
			return pg.PurchaseConflict("AlreadyDecided")
		}
		_, err = tx.Exec(ctx, `UPDATE orders SET held=true WHERE id=$1`, id)
		return err
	})
}

// EndRecovery lets orders and terms go on after a restore or a takeover,
// once the operator compared them with the provider. Everything that was
// turned off then stays off.
func (s *Service) EndRecovery(ctx context.Context) error {
	tag, err := s.DB.Pool.Exec(ctx, `UPDATE commerce_settings SET recovery=false WHERE recovery`)
	if err == nil && tag.RowsAffected() == 0 {
		return pg.PurchaseConflict("AlreadyDecided")
	}
	return err
}

// strayAfter is when a notification without an order is given to the
// operator: by then a checkout whose answer was lost has been found.
const strayAfter = 30 * time.Minute

// aboutPayment: the event e names the checkout or the payment of p.
const aboutPayment = `(e.session_id<>'' AND e.session_id=p.session_id OR e.intent_id<>'' AND e.intent_id=p.intent_id)`

// strays reports the payments that belong to no order, each one once.
func (s *Service) strays(ctx context.Context, now time.Time) error {
	return s.DB.Tx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `WITH stray AS (UPDATE payment_events e SET processed_at=$1
 WHERE processed_at IS NULL AND received_at<=$2 AND NOT EXISTS(SELECT 1 FROM payments p WHERE p.provider=e.provider AND `+aboutPayment+`)
 RETURNING provider,session_id,intent_id,event_id)
 SELECT provider,session_id,intent_id,array_agg(event_id ORDER BY event_id) FROM stray GROUP BY provider,session_id,intent_id ORDER BY session_id,intent_id`, now, now.Add(-strayAfter))
		if err != nil {
			return err
		}
		var provider, session, intent string
		var ids []string
		var found []map[string]any
		if _, err = pgx.ForEachRow(rows, []any{&provider, &session, &intent, &ids}, func() error {
			d := map[string]any{"provider": provider, "events": ids}
			if session != "" {
				d["session"] = session
			} else {
				d["intent"] = intent
			}
			found = append(found, d)
			ids = nil
			return nil
		}); err != nil {
			return err
		}
		for _, d := range found {
			if err = pg.AddEventTx(ctx, tx, nil, resources.LevelCritical, resources.EvCPPaymentUnmatched, "", "", "a payment belongs to no order", d); err != nil {
				return err
			}
		}
		return nil
	})
}

// Release lets a held order go on after the provider was asked once more.
func (s *Service) Release(ctx context.Context, id string) error {
	if _, err := s.Action(ctx, "", id, "release"); err != nil {
		return err
	}
	return s.DB.Tx(ctx, func(tx pgx.Tx) error {
		o, err := pg.LockOrder(ctx, tx, id)
		if err != nil {
			return err
		}
		if !o.Held || !pg.PaymentKept(o.Adjustment) || o.Issue == "PaymentMismatch" {
			return pg.PurchaseConflict("OrderHeld")
		}
		_, err = tx.Exec(ctx, `UPDATE orders SET held=false,issue='',next_check=$2 WHERE id=$1`, id, s.now())
		return err
	})
}

// expirySkew allows for a provider whose clock is behind.
const expirySkew = 10 * time.Minute

func settleable(o pg.OrderRecord) error {
	if pg.AdjustmentPending(o.Adjustment) {
		return pg.PurchaseConflict("AdjustmentPending")
	}
	switch o.Issue {
	case "PaymentMismatch", "Adjustment", "UnknownSession":
		return nil
	}
	return pg.PurchaseConflict("NothingToSettle")
}

// Settle ends an order that the provider's answers cannot end, after the
// operator looked into the payment there. It neither delivers nor refunds:
// what was delivered stays, what was not never will be.
func (s *Service) Settle(ctx context.Context, id string) error {
	v, err := s.Status(ctx)
	if err != nil {
		return err
	}
	if v.Recovery {
		return pg.ErrPaymentOff
	}
	o, err := s.DB.Order(ctx, id, "")
	if err != nil {
		return err
	}
	if err = settleable(o); err != nil {
		return err
	}
	paid := false
	if o.State != "Closed" && o.PaidAt == nil {
		// Nobody may pay for it any more.
		if o.SessionID == "" {
			if s.now().Sub(o.CreatedAt) < sessionLife {
				return pg.PurchaseConflict("CheckoutOpen")
			}
		} else {
			provider, err := s.named(ctx, o.Provider)
			if err != nil {
				return err
			}
			if provider == nil {
				return pg.ErrPaymentOff
			}
			r, err := provider.Expire(ctx, o.SessionID)
			gone := faultOf(err).Class == FaultNoSession
			if err != nil && !gone {
				s.blame(ctx, id, err)
				return pg.ErrPaymentOff
			}
			// One that the provider does not know may be another account's:
			// it can be paid for until the order runs out.
			if !gone && r.State != "Paid" && r.State != "Closed" || gone && s.now().Before(o.ExpiresAt.Add(expirySkew)) {
				return pg.PurchaseConflict("CheckoutOpen")
			}
			paid = r.State == "Paid"
		}
	}
	var host string
	err = s.DB.Tx(ctx, func(tx pgx.Tx) error {
		if o, err = pg.LockOrder(ctx, tx, id); err != nil {
			return err
		}
		if err = settleable(o); err != nil {
			return err
		}
		if o.StartsAt != nil {
			_, err = tx.Exec(ctx, `UPDATE orders SET held=false,issue='' WHERE id=$1`, id)
			return err
		}
		if o.Kind == "Renew" {
			if host, err = s.Tenants.CancelRenewal(ctx, tx, o, true); err != nil {
				return err
			}
		}
		// With the payment on record, a repeated event does not bring the
		// order back.
		_, err = tx.Exec(ctx, `UPDATE orders SET state='Closed',held=false,issue='',
 paid_at=CASE WHEN $2 THEN coalesce(paid_at,$3) ELSE paid_at END WHERE id=$1`, id, paid, s.now())
		return err
	})
	if err == nil && host != "" {
		s.Tenants.Changed(ctx, o.EnvironmentID, host)
	}
	return err
}

func (s *Service) fulfill(ctx context.Context, id string) error {
	o, err := s.DB.Order(ctx, id, "")
	if err != nil {
		return err
	}
	if o.State != "Paid" || o.Held || o.StartsAt != nil {
		return nil
	}
	if o.Kind == "New" {
		return s.Sched.Purchase(ctx, o.UserID, id)
	}
	return s.Tenants.Renew(ctx, o.UserID, id)
}

// Run does everything once.
func (s *Service) Run(ctx context.Context) error {
	return errors.Join(s.RunPayments(ctx), s.RunTerms(ctx))
}

// Loop handles payments every interval, and at once after a notification.
// It runs beside the other jobs: a provider that takes its time holds up
// neither scheduling nor deletion.
func (s *Service) Loop(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if err := s.RunPayments(ctx); err != nil && ctx.Err() == nil {
			s.log().Error("payment job failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.woken():
		}
	}
}

// resting: read-only, or recovering from a restore or a takeover.
func (s *Service) resting(ctx context.Context) (Status, bool, error) {
	if s.ReadOnly != nil {
		if ro, err := s.ReadOnly(ctx); ro || err != nil {
			return Status{}, true, err
		}
	}
	st, err := s.Status(ctx)
	return st, err != nil || st.Recovery, err
}

// RunPayments reconciles even when the customer never returns from
// Checkout. A bounded claim expires on crash. Old notifications can only
// cause a reread.
func (s *Service) RunPayments(ctx context.Context) error {
	if _, rest, err := s.resting(ctx); rest || err != nil {
		return err
	}
	now := s.now()
	list, err := s.all(ctx)
	if err != nil {
		return err
	}
	providers := map[string]Provider{}
	var modes []string
	for _, p := range list {
		providers[p.Mode()] = p
		modes = append(modes, p.Mode())
	}
	rows, err := s.DB.Pool.Query(ctx, `WITH work AS (
 SELECT o.id FROM orders o JOIN payments p ON p.order_id=o.id
 WHERE p.provider=ANY($2) AND (EXISTS(SELECT 1 FROM payment_events e WHERE e.provider=p.provider AND `+aboutPayment+` AND e.processed_at IS NULL)
 OR (NOT o.held AND o.next_check<=$1 AND (o.state IN ('PendingPayment','Processing') OR
 (o.state='Paid' AND (o.tenant_id IS NULL OR o.kind='Renew') AND NOT EXISTS(SELECT 1 FROM term_grants g WHERE g.order_id=o.id)))))
 ORDER BY o.next_check LIMIT 100 FOR UPDATE OF o SKIP LOCKED)
 UPDATE orders SET next_check=$1::timestamptz + interval '2 minutes',attempts=attempts+1 FROM work WHERE orders.id=work.id RETURNING orders.id`, now, modes)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	down := map[string]bool{}
	for _, id := range ids {
		o, e := s.DB.Order(ctx, id, "")
		if e == nil {
			if down[o.Provider] {
				continue // its next check is set
			}
			_, e = s.check(ctx, providers[o.Provider], o)
			down[o.Provider] = silent(e)
		}
		if e != nil {
			if err = s.failed(ctx, id, e); err != nil {
				return err
			}
		}
	}
	return s.strays(ctx, now)
}

// silent: the provider would not answer about the next order either.
func silent(err error) bool {
	var f *Fault
	return errors.As(err, &f) && (f.Class == FaultUnreachable || f.Class == FaultKey || f.Class == FaultRate)
}

// RunTerms ends the terms that ran out, and what a refund left behind.
func (s *Service) RunTerms(ctx context.Context) error {
	st, rest, err := s.resting(ctx)
	if rest || err != nil {
		return err
	}
	return errors.Join(s.Tenants.DestroyRefunded(ctx), s.Tenants.RunTerms(ctx, st.Mode != "off" && st.Payments, st.Cleanup))
}
