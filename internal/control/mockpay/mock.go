// Package mockpay is linked only by tests and explicit mockpayments builds.
// The simulated provider's ledger is independent of the application's
// payments table. Closing the browser does not lose a captured payment.
package mockpay

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"claudam/internal/control/commerce"
	"claudam/internal/store/pg"
	"github.com/oklog/ulid/v2"
)

type Provider struct {
	DB  *pg.DB
	now func() time.Time
	key [32]byte
}

func New(ctx context.Context, db *pg.DB, clock func() time.Time) (*Provider, error) {
	p := &Provider{DB: db, now: clock}
	rand.Read(p.key[:])
	_, err := db.Pool.Exec(ctx, `CREATE TABLE IF NOT EXISTS mock_sessions (
 id text PRIMARY KEY, ref text UNIQUE NOT NULL, amount bigint NOT NULL, currency text NOT NULL,
 expires_at timestamptz NOT NULL, state text NOT NULL, adjustment text NOT NULL DEFAULT '')`)
	return p, err
}
func (p *Provider) Mode() string { return "mock" }
func (p *Provider) Create(ctx context.Context, o pg.OrderRecord) (commerce.Receipt, error) {
	var session string
	err := p.DB.Pool.QueryRow(ctx, `INSERT INTO mock_sessions (id,ref,amount,currency,expires_at,state)
 VALUES($1,$2,$3,$4,$5,'Open') ON CONFLICT(ref) DO UPDATE SET ref=excluded.ref RETURNING id`,
		"mock_"+ulid.Make().String(), o.ID, o.Product.Amount, o.Product.Currency, o.ExpiresAt).Scan(&session)
	if err != nil {
		return commerce.Receipt{}, err
	}
	return p.Lookup(ctx, session)
}
func (p *Provider) Lookup(ctx context.Context, id string) (commerce.Receipt, error) {
	r := commerce.Receipt{Mode: p.Mode(), Session: id}
	var adjustment string
	err := p.DB.Pool.QueryRow(ctx, `UPDATE mock_sessions SET state=CASE WHEN state='Open' AND expires_at<=$2 THEN 'Closed' ELSE state END
 WHERE id=$1 RETURNING ref,amount,currency,state,adjustment`, id, p.now()).Scan(&r.Order, &r.Amount, &r.Currency, &r.State, &adjustment)
	if r.State == "Open" {
		r.URL = "/orders/" + r.Order + "#checkout"
	}
	if r.State == "Paid" {
		r.Intent = "mock_intent_" + id
	}
	if adjustment != "" {
		r.Adjustments = []commerce.Adjustment{{ID: "adjust_" + id, State: adjustment, Amount: r.Amount}}
	}
	return r, err
}
func (p *Provider) Expire(ctx context.Context, id string) (commerce.Receipt, error) {
	if _, err := p.DB.Pool.Exec(ctx, `UPDATE mock_sessions SET state='Closed' WHERE id=$1 AND state='Open'`, id); err != nil {
		return commerce.Receipt{}, err
	}
	return p.Lookup(ctx, id)
}
func (p *Provider) Pay(ctx context.Context, user, id, outcome string) error {
	o, err := p.DB.Order(ctx, id, user)
	if err != nil {
		return err
	}
	if o.State != "PendingPayment" || o.Cancelled || o.Held || o.Provider != p.Mode() {
		return pg.PurchaseConflict("CheckoutClosed")
	}
	if outcome != "Paid" && outcome != "Processing" && outcome != "Closed" {
		return pg.PurchaseConflict("InvalidOutcome")
	}
	if o.Kind == "Renew" {
		term, err := pg.ReadTerm(ctx, p.DB.Pool, o.EnvironmentID, p.now())
		if err != nil {
			return err
		}
		if term == nil || term.RetainUntil == nil || !p.now().Before(*term.RetainUntil) {
			return pg.PurchaseConflict("CannotRenew")
		}
	}
	tag, err := p.DB.Pool.Exec(ctx, `UPDATE mock_sessions SET state=$2 WHERE id=$1 AND state='Open' AND expires_at>$3 AND EXISTS
 (SELECT 1 FROM commerce_settings WHERE payments AND NOT recovery)`, o.SessionID, outcome, p.now())
	if err == nil && tag.RowsAffected() == 0 {
		return pg.PurchaseConflict("CheckoutClosed")
	}
	return err
}
func (p *Provider) digest(body []byte, ts string) []byte {
	mac := hmac.New(sha256.New, p.key[:])
	mac.Write([]byte(ts + "."))
	mac.Write(body)
	return mac.Sum(nil)
}
func (p *Provider) Sign(e commerce.Event) ([]byte, string) {
	b, _ := json.Marshal(e)
	ts := strconv.FormatInt(p.now().Unix(), 10)
	return b, ts + "." + hex.EncodeToString(p.digest(b, ts))
}
func (p *Provider) Verify(body []byte, sig string, now time.Time) (commerce.Event, error) {
	var e commerce.Event
	stamp, raw, _ := strings.Cut(sig, ".")
	t, err := strconv.ParseInt(stamp, 10, 64)
	got, decodeErr := hex.DecodeString(raw)
	if err != nil || decodeErr != nil || now.Sub(time.Unix(t, 0)).Abs() > 5*time.Minute || !hmac.Equal(got, p.digest(body, stamp)) || json.Unmarshal(body, &e) != nil || e.Kind != "mock.checkout" {
		return e, errors.New("unverified mock event")
	}
	return e, nil
}

func (p *Provider) Checkout(s *commerce.Service) func(context.Context, string, string, string) error {
	return func(ctx context.Context, user, id, outcome string) error {
		if err := p.Pay(ctx, user, id, outcome); err != nil {
			return err
		}
		o, err := p.DB.Order(ctx, id, user)
		if err != nil {
			return err
		}
		b, sig := p.Sign(commerce.Event{ID: ulid.Make().String(), Session: o.SessionID, Kind: "mock.checkout"})
		return s.Webhook(ctx, b, sig)
	}
}
