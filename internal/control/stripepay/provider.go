// Package stripepay collects payments with Stripe's hosted Checkout (14
// §5). It keeps the keys the operator enters, sealed, and is the only
// package that talks to Stripe. The user portal must not import it.
package stripepay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/stripe/stripe-go/v87"
	"github.com/stripe/stripe-go/v87/webhook"

	"claudam/internal/control/commerce"
	"claudam/internal/store/pg"
)

const (
	// Stripe opens no checkout that ends in less than 30 minutes; a minute
	// more, as its clock is not ours.
	shortest = 31 * time.Minute
	// skew widens the search for a checkout by its creation time.
	skew = 10 * time.Minute
	// searchLimit bounds that search. More checkouts than this in one
	// order's hour are not looked through.
	searchLimit = 2000
	// checkoutHost is where Stripe's payment pages are.
	checkoutHost = "checkout.stripe.com"
)

// Events are the notifications to register for (14 §5.3).
var Events = []string{
	string(stripe.EventTypeCheckoutSessionCompleted),
	string(stripe.EventTypeCheckoutSessionExpired),
	string(stripe.EventTypeCheckoutSessionAsyncPaymentSucceeded),
	string(stripe.EventTypeCheckoutSessionAsyncPaymentFailed),
	string(stripe.EventTypeChargeDisputeCreated),
	string(stripe.EventTypeChargeDisputeClosed),
}

// provider is one Stripe environment with its keys, read for one use.
type provider struct {
	api    *stripe.Client
	live   bool
	origin string
	hooks  []string
	now    func() time.Time
}

func (p *provider) Mode() string { return modeName(p.live) }

func modeName(live bool) string {
	if live {
		return commerce.StripeLive
	}
	return commerce.StripeTest
}

// withItems asks for the line items, which Stripe leaves out otherwise.
var withItems = []*string{stripe.String("line_items")}

func (p *provider) params(o pg.OrderRecord) *stripe.CheckoutSessionCreateParams {
	page := p.origin + "/orders/" + o.ID
	ref := map[string]string{"order": o.ID}
	c := &stripe.CheckoutSessionCreateParams{
		Mode:              stripe.String(string(stripe.CheckoutSessionModePayment)),
		ClientReferenceID: &o.ID,
		Metadata:          ref,
		PaymentIntentData: &stripe.CheckoutSessionCreatePaymentIntentDataParams{Metadata: ref, Description: &o.ID},
		SuccessURL:        stripe.String(page + "?checkout=done"),
		CancelURL:         &page,
		ExpiresAt:         stripe.Int64(o.ExpiresAt.Unix()),
		// Cards settle at once. Nothing may change the amount or the
		// currency of the order.
		AllowedPaymentMethodTypes: []*string{stripe.String("card")},
		AdaptivePricing:           &stripe.CheckoutSessionCreateAdaptivePricingParams{Enabled: stripe.Bool(false)},
		LineItems: []*stripe.CheckoutSessionCreateLineItemParams{{
			Quantity: stripe.Int64(1),
			PriceData: &stripe.CheckoutSessionCreateLineItemPriceDataParams{
				Currency:   stripe.String(strings.ToLower(o.Product.Currency)),
				UnitAmount: stripe.Int64(o.Product.Amount),
				ProductData: &stripe.CheckoutSessionCreateLineItemPriceDataProductDataParams{
					Name: stripe.String(o.Product.Name), Description: stripe.String(fmt.Sprintf("%d 个月", o.Product.Months))},
			},
		}},
		Expand: withItems,
	}
	// Every try of an order carries the same key and the same parameters,
	// so that Stripe makes one checkout of them.
	c.SetIdempotencyKey("checkout-" + o.ID)
	return c
}

// Create opens the order's checkout. Stripe keeps the first answer under
// the idempotency key, a failure too, and drops the key after a day. So
// where asking again would not help, the checkout is looked for instead.
func (p *provider) Create(ctx context.Context, o pg.OrderRecord) (commerce.Receipt, error) {
	ctx, cancel := context.WithTimeout(ctx, turnTime)
	defer cancel()
	never := &commerce.Fault{Never: true}
	if o.ExpiresAt.Sub(p.now()) >= shortest {
		c, err := p.api.V1CheckoutSessions.Create(ctx, p.params(o))
		if err == nil {
			return p.receipt(ctx, c)
		}
		f := faultOf(err)
		switch {
		case f.Status == http.StatusBadRequest || f.Status == http.StatusPaymentRequired:
			f.Never = true
		case f.Status < 500:
			return commerce.Receipt{}, f
		}
		never = f
	}
	id, err := p.find(ctx, o)
	switch {
	case err != nil:
		return commerce.Receipt{}, err
	case id == "":
		return commerce.Receipt{}, never
	}
	return p.Lookup(ctx, id)
}

// find looks for the order's checkout among those made in its time; "" when
// there is none.
func (p *provider) find(ctx context.Context, o pg.OrderRecord) (string, error) {
	q := &stripe.CheckoutSessionListParams{CreatedRange: &stripe.RangeQueryParams{
		GreaterThanOrEqual: o.CreatedAt.Add(-skew).Unix(), LesserThanOrEqual: o.ExpiresAt.Add(skew).Unix()}}
	q.Limit = stripe.Int64(100)
	n := 0
	for c, err := range p.api.V1CheckoutSessions.List(ctx, q).All(ctx) {
		if err != nil {
			return "", faultOf(err)
		}
		if c.ClientReferenceID == o.ID {
			return c.ID, nil
		}
		if n++; n >= searchLimit {
			return "", &commerce.Fault{Class: commerce.FaultRefused, Code: "too_many_sessions"}
		}
	}
	return "", nil
}

func (p *provider) Lookup(ctx context.Context, id string) (commerce.Receipt, error) {
	ctx, cancel := context.WithTimeout(ctx, turnTime)
	defer cancel()
	c, err := p.api.V1CheckoutSessions.Retrieve(ctx, id, &stripe.CheckoutSessionRetrieveParams{Expand: withItems})
	if err != nil {
		return commerce.Receipt{}, faultOf(err)
	}
	return p.receipt(ctx, c)
}

// Expire closes an open checkout. Stripe refuses that for one that was paid
// or has ended: then its state is the answer.
func (p *provider) Expire(ctx context.Context, id string) (commerce.Receipt, error) {
	ctx, cancel := context.WithTimeout(ctx, turnTime)
	defer cancel()
	c, err := p.api.V1CheckoutSessions.Expire(ctx, id, &stripe.CheckoutSessionExpireParams{Expand: withItems})
	if err != nil {
		if f := faultOf(err); f.Status != http.StatusBadRequest {
			return commerce.Receipt{}, f
		}
		return p.Lookup(ctx, id)
	}
	return p.receipt(ctx, c)
}

// receipt says what a checkout means for its order. One that is not of the
// kind made here names no order, so that it is never taken for a payment.
func (p *provider) receipt(ctx context.Context, c *stripe.CheckoutSession) (commerce.Receipt, error) {
	r := commerce.Receipt{Session: c.ID, Mode: modeName(c.Livemode), Amount: c.AmountTotal, Currency: strings.ToUpper(string(c.Currency))}
	if c.PaymentIntent != nil {
		r.Intent = c.PaymentIntent.ID
	}
	single := c.LineItems == nil || len(c.LineItems.Data) == 1 && c.LineItems.Data[0].Quantity == 1 && !c.LineItems.HasMore
	if c.Mode == stripe.CheckoutSessionModePayment && single {
		r.Order = c.ClientReferenceID
	}
	switch c.Status {
	case stripe.CheckoutSessionStatusOpen:
		r.State = "Open"
		if !trusted(c.URL) {
			return commerce.Receipt{}, &commerce.Fault{Class: commerce.FaultAddress}
		}
		r.URL = c.URL
	case stripe.CheckoutSessionStatusExpired:
		r.State = "Closed"
	case stripe.CheckoutSessionStatusComplete:
		return p.complete(ctx, c, r)
	}
	return r, nil
}

func (p *provider) complete(ctx context.Context, c *stripe.CheckoutSession, r commerce.Receipt) (commerce.Receipt, error) {
	switch c.PaymentStatus {
	case stripe.CheckoutSessionPaymentStatusPaid:
		r.State = "Paid"
	case stripe.CheckoutSessionPaymentStatusUnpaid:
		r.State = "Processing"
		if r.Intent == "" {
			return r, nil
		}
		// The checkout stays complete and unpaid when the payment fails
		// later; only the payment itself tells.
		i, err := p.api.V1PaymentIntents.Retrieve(ctx, r.Intent, nil)
		if err != nil {
			return commerce.Receipt{}, faultOf(err)
		}
		if i.Status == stripe.PaymentIntentStatusRequiresPaymentMethod || i.Status == stripe.PaymentIntentStatusCanceled {
			r.State = "Closed"
		}
		return r, nil
	default:
		// Nothing was charged. Without a payment it matches no order.
		r.State, r.Intent = "Paid", ""
		return r, nil
	}
	if r.Intent == "" {
		return r, nil
	}
	for d, err := range p.api.V1Disputes.List(ctx, &stripe.DisputeListParams{PaymentIntent: &r.Intent}).All(ctx) {
		if err != nil {
			return commerce.Receipt{}, faultOf(err)
		}
		r.Adjustments = append(r.Adjustments, commerce.Adjustment{ID: d.ID, State: disputeState(d.Status), Amount: d.Amount})
	}
	return r, nil
}

// disputeState: what this version does not know is still open.
func disputeState(s stripe.DisputeStatus) string {
	switch s {
	case stripe.DisputeStatusWon, stripe.DisputeStatusWarningClosed:
		return "DisputeWon"
	case stripe.DisputeStatusLost, stripe.DisputeStatusPrevented:
		// Prevented: a rule gave the money back to the cardholder.
		return "DisputeLost"
	}
	return "Disputed"
}

func trusted(address string) bool {
	u, err := url.Parse(address)
	return err == nil && u.Scheme == "https" && u.Host == checkoutHost && u.User == nil
}

var errEvent = errors.New("not a signed event of this environment")

// Verify checks the signature and its time (5 minutes). The event only
// names what to look up, so its API version does not matter. The SDK
// compares with the machine's clock.
func (p *provider) Verify(body []byte, signature string, _ time.Time) (commerce.Event, error) {
	for _, secret := range p.hooks {
		e, err := webhook.ConstructEventWithOptions(body, signature, secret, webhook.ConstructEventOptions{IgnoreAPIVersionMismatch: true})
		if err != nil {
			continue
		}
		if e.Livemode != p.live || e.Data == nil {
			break
		}
		var about struct {
			ID            string `json:"id"`
			Reference     string `json:"client_reference_id"`
			PaymentIntent string `json:"payment_intent"`
		}
		out := commerce.Event{ID: e.ID, Kind: string(e.Type)}
		switch kind, _, _ := strings.Cut(string(e.Type), "."); {
		case strings.HasPrefix(string(e.Type), "checkout.session."), strings.HasPrefix(string(e.Type), "charge.dispute."):
			if json.Unmarshal(e.Data.Raw, &about) != nil {
				return commerce.Event{}, errEvent
			}
			if kind == "charge" {
				out.Intent = about.PaymentIntent
			} else if strings.HasPrefix(about.Reference, "ord_") {
				// Others are not from here: the account may sell more.
				out.Session = about.ID
			}
		}
		return out, nil
	}
	return commerce.Event{}, errEvent
}

// faultOf keeps the class of an error and drops its text: that can hold a
// checkout's number or part of the key.
func faultOf(err error) *commerce.Fault {
	var known *commerce.Fault
	if errors.As(err, &known) {
		return known
	}
	var e *stripe.Error
	if !errors.As(err, &e) || e.HTTPStatusCode == 0 {
		return &commerce.Fault{Class: commerce.FaultUnreachable}
	}
	f := &commerce.Fault{Class: commerce.FaultRefused, Status: e.HTTPStatusCode, Code: string(e.Code), Request: e.RequestID}
	if f.Code == "" {
		f.Code = string(e.Type)
	}
	switch {
	case f.Status == http.StatusUnauthorized:
		f.Class = commerce.FaultKey
	case f.Status == http.StatusForbidden:
		f.Class = commerce.FaultPermission
	case f.Status == http.StatusNotFound:
		f.Class = commerce.FaultNoSession
	case f.Status == http.StatusTooManyRequests:
		f.Class = commerce.FaultRate
	case f.Status >= 500:
		f.Class = commerce.FaultProvider
	}
	return f
}
