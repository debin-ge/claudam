// Package commerce coordinates paid orders. No network call runs under a
// database lock. Only a verified provider snapshot authorizes fulfillment.
package commerce

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"claudam/internal/control/scheduler"
	"claudam/internal/control/tenants"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
	"github.com/jackc/pgx/v5"
	"github.com/oklog/ulid/v2"
)

type Service struct {
	DB       *pg.DB
	Sched    *scheduler.Scheduler
	Tenants  *tenants.Service
	Provider Provider
	Now      func() time.Time
	ReadOnly func(context.Context) (bool, error)
	Log      *slog.Logger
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
func (s *Service) mode() string {
	if s.Provider == nil {
		return "off"
	}
	return s.Provider.Mode()
}

type Status struct {
	Mode     string `json:"mode"`
	Sales    bool   `json:"sales"`
	Payments bool   `json:"payments"`
	Cleanup  bool   `json:"cleanup"`
	Recovery bool   `json:"recovery"`
	// CleanupOff is why the automatic deletion turned itself off.
	CleanupOff string     `json:"cleanupOff,omitempty"`
	LastEvent  *time.Time `json:"lastEvent,omitempty"`
	LastCheck  *time.Time `json:"lastCheck,omitempty"`
}

func (s *Service) Status(ctx context.Context) (Status, error) {
	v := Status{Mode: s.mode()}
	err := s.DB.Pool.QueryRow(ctx, `SELECT sales,payments,cleanup,recovery,cleanup_off,(SELECT max(received_at) FROM payment_events),last_check FROM commerce_settings`).Scan(&v.Sales, &v.Payments, &v.Cleanup, &v.Recovery, &v.CleanupOff, &v.LastEvent, &v.LastCheck)
	return v, err
}
func (s *Service) Available(ctx context.Context) (bool, bool, error) {
	v, err := s.Status(ctx)
	on := v.Mode != "off" && v.Payments && !v.Recovery
	return on && v.Sales, on, err
}

// sessionLife is how long a checkout can stay open at the provider. After
// it the order's reference no longer finds one that was never recorded.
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
	switch reason {
	case reasonProvider:
		s.log().Warn("payment provider unavailable", "order", id)
	case reasonInternal:
		s.log().Error("order not processed", "order", id, "err", cause)
	}
	_, err := s.DB.Pool.Exec(ctx, `UPDATE orders SET reason=$3::text,
 issue=CASE WHEN $3::text='UnknownSession' THEN 'UnknownSession' WHEN state='Paid' THEN 'DeliveryPending' ELSE 'CheckPending' END,
 next_check=$2::timestamptz + least(greatest(attempts,1),10)*interval '1 minute'
 WHERE id=$1 AND NOT held AND state<>'Closed' AND (kind='Renew' OR tenant_id IS NULL)
 AND NOT EXISTS(SELECT 1 FROM term_grants WHERE order_id=$1)`, id, s.now(), reason)
	return err
}

type Event struct{ ID, Session, Kind string }
type Receipt struct {
	Order, Session, Intent, Mode, Currency, State, URL string
	Amount                                             int64
	AdjustmentID, Adjustment                           string
	Adjusted                                           int64
}
type Provider interface {
	Mode() string
	Create(context.Context, pg.OrderRecord) (Receipt, error)
	Lookup(context.Context, string) (Receipt, error)
	Expire(context.Context, string) (Receipt, error)
	Verify([]byte, string, time.Time) (Event, error)
}

func (s *Service) Webhook(ctx context.Context, body []byte, signature string) error {
	if s.Provider == nil {
		return pg.ErrPaymentOff
	}
	e, err := s.Provider.Verify(body, signature, s.now())
	if err != nil || e.ID == "" || e.Session == "" {
		return pg.ErrInvalidEvent
	}
	_, err = s.DB.Pool.Exec(ctx, `INSERT INTO payment_events VALUES ($1,$2,$3,$4,$5,NULL) ON CONFLICT DO NOTHING`, s.mode(), e.ID, e.Session, e.Kind, s.now())
	return err
}

func (s *Service) Buy(ctx context.Context, b pg.Buyer, req pg.Buy) (pg.Checkout, error) {
	id := "ord_" + ulid.Make().String()
	now := s.now()
	err := s.DB.Tx(ctx, func(tx pgx.Tx) error {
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
		if s.Provider == nil {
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
		if _, err = tx.Exec(ctx, `INSERT INTO payments(order_id,provider) VALUES($1,$2)`, id, s.mode()); err != nil {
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
	if v.Recovery || s.Provider == nil || o.Provider != s.mode() {
		return out, pg.ErrPaymentOff
	}
	if action == "cancel" {
		if _, err = s.DB.Pool.Exec(ctx, `UPDATE orders SET cancelled=true WHERE id=$1 AND state='PendingPayment'`, id); err != nil {
			return out, err
		}
		o.Cancelled = true
	}
	if action == "checkout" && !v.Payments {
		return out, pg.ErrPaymentOff
	}
	if o.State != "Closed" && (o.State != "Paid" || action == "reconcile" || action == "release" || action == "retry") {
		receipt, err := s.check(ctx, o)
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

func (s *Service) check(ctx context.Context, o pg.OrderRecord) (Receipt, error) {
	var r Receipt
	var err error
	// Taken before the lookup: apply settles the events received up to now,
	// and one that comes in later may not be in the answer.
	now := s.now()
	if o.SessionID == "" {
		if now.Sub(o.CreatedAt) >= sessionLife {
			return r, errUnknownSession
		}
		r, err = s.Provider.Create(ctx, o)
	} else {
		r, err = s.Provider.Lookup(ctx, o.SessionID)
	}
	if err != nil {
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
		r, err = s.Provider.Expire(ctx, r.Session)
		if err != nil {
			return r, &failure{reasonProvider, err}
		}
	}
	err = s.apply(ctx, o.ID, r, now)
	if err == nil && r.State == "Paid" {
		err = s.fulfill(ctx, o.ID)
	}
	return r, err
}

// matches: the receipt is for this order and for what it costs. A closed
// order has nothing left to compare the amount with.
func (s *Service) matches(o pg.OrderRecord, r Receipt) bool {
	return r.Order == o.ID && r.Mode == o.Provider && r.Mode == s.mode() && r.Session != "" && (o.SessionID == "" || o.SessionID == r.Session) &&
		(r.State != "Paid" || r.Intent != "" && (o.IntentID == "" || o.IntentID == r.Intent)) &&
		(o.State == "Closed" || r.Amount == o.Product.Amount && r.Currency == o.Product.Currency)
}

// returned: the whole payment went back to the customer.
func (r Receipt) returned() bool { return r.Adjustment == "Refunded" && r.Adjusted == r.Amount }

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
		ok, session := s.matches(o, r), o.SessionID
		if ok {
			session = r.Session
		}
		// A mismatch settles the events as well: asking again would only
		// bring the same answer.
		if _, err = tx.Exec(ctx, `UPDATE payment_events SET processed_at=$3 WHERE provider=$1 AND session_id=$2 AND processed_at IS NULL AND received_at<=$3`, o.Provider, session, now); err != nil {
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
		if r.Adjustment != "" {
			tag, err := tx.Exec(ctx, `INSERT INTO payment_adjustments VALUES($1,$2,$3,$4,$5,$6)
 ON CONFLICT(provider,adjustment_id) DO UPDATE SET state=excluded.state,amount=excluded.amount,updated_at=excluded.updated_at
 WHERE payment_adjustments.order_id=excluded.order_id AND (payment_adjustments.state,payment_adjustments.amount)<>(excluded.state,excluded.amount)`, r.Mode, r.AdjustmentID, id, r.Adjustment, r.Adjusted, now)
			if err != nil {
				return err
			}
			changed := tag.RowsAffected() > 0
			if !changed {
				var foreign bool
				if err = tx.QueryRow(ctx, `SELECT order_id<>$3 FROM payment_adjustments WHERE provider=$1 AND adjustment_id=$2`, r.Mode, r.AdjustmentID, id).Scan(&foreign); err != nil {
					return err
				}
				if foreign {
					return mismatch()
				}
			}
			switch {
			case r.returned() && o.StartsAt == nil:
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
			case !pg.PaymentKept(r.Adjustment):
				if changed { // else the operator may have settled it already
					_, err = tx.Exec(ctx, `UPDATE orders SET held=true,issue='Adjustment' WHERE id=$1`, id)
				}
				return err
			}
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

// Hold keeps an order from being delivered, for a refund at the provider.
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

// strays reports the payments that belong to no order, each session once.
func (s *Service) strays(ctx context.Context, now time.Time) error {
	return s.DB.Tx(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `WITH stray AS (UPDATE payment_events e SET processed_at=$1
 WHERE processed_at IS NULL AND received_at<=$2 AND NOT EXISTS(SELECT 1 FROM payments p WHERE p.provider=e.provider AND p.session_id=e.session_id)
 RETURNING provider,session_id,event_id)
 SELECT provider,session_id,array_agg(event_id ORDER BY event_id) FROM stray GROUP BY provider,session_id ORDER BY session_id`, now, now.Add(-strayAfter))
		if err != nil {
			return err
		}
		var provider, session string
		var ids []string
		var found []map[string]any
		if _, err = pgx.ForEachRow(rows, []any{&provider, &session, &ids}, func() error {
			found = append(found, map[string]any{"provider": provider, "session": session, "events": ids})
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
			if s.Provider == nil || o.Provider != s.mode() {
				return pg.ErrPaymentOff
			}
			r, err := s.Provider.Expire(ctx, o.SessionID)
			if err != nil {
				return pg.ErrPaymentOff
			}
			if r.State != "Paid" && r.State != "Closed" {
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

// Run reconciles even when the customer never returns from Checkout. A
// bounded claim expires on crash. Old notifications can only cause a reread.
func (s *Service) Run(ctx context.Context) error {
	if s.ReadOnly != nil {
		ro, err := s.ReadOnly(ctx)
		if ro || err != nil {
			return err
		}
	}
	st, err := s.Status(ctx)
	if err != nil || st.Recovery {
		return err
	}
	now := s.now()
	if s.Provider != nil {
		rows, err := s.DB.Pool.Query(ctx, `WITH work AS (
 SELECT o.id FROM orders o JOIN payments p ON p.order_id=o.id
 WHERE p.provider=$2 AND (EXISTS(SELECT 1 FROM payment_events e WHERE e.provider=p.provider AND e.session_id=p.session_id AND e.processed_at IS NULL)
 OR (NOT o.held AND o.next_check<=$1 AND (o.state IN ('PendingPayment','Processing') OR
 (o.state='Paid' AND (o.tenant_id IS NULL OR o.kind='Renew') AND NOT EXISTS(SELECT 1 FROM term_grants g WHERE g.order_id=o.id)))))
 ORDER BY o.next_check LIMIT 100 FOR UPDATE OF o SKIP LOCKED)
 UPDATE orders SET next_check=$1::timestamptz + interval '2 minutes',attempts=attempts+1 FROM work WHERE orders.id=work.id RETURNING orders.id`, now, s.mode())
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, id := range ids {
			o, e := s.DB.Order(ctx, id, "")
			if e == nil {
				_, e = s.check(ctx, o)
			}
			if e != nil {
				if err = s.failed(ctx, id, e); err != nil {
					return err
				}
			}
		}
	}
	return errors.Join(s.strays(ctx, now), s.Tenants.DestroyRefunded(ctx), s.Tenants.RunTerms(ctx, s.Provider != nil && st.Payments, st.Cleanup))
}
