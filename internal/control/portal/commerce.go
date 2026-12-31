package portal

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"time"

	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

type Store interface {
	Available(context.Context) (pg.Selling, error)
	Buy(context.Context, pg.Buyer, pg.Buy) (pg.Checkout, error)
	Action(context.Context, string, string, string) (pg.Checkout, error)
	Webhook(context.Context, []byte, string) error
}

const webhookPath = "/webhooks/stripe"

// WebhookURL is where a portal takes the notifications, as registered with
// Stripe.
func WebhookURL(origin string) string { return origin + Prefix + webhookPath }

func (s *Server) routesCommerce() {
	s.handle(route{pattern: "GET /products", run: s.products, public: true})
	s.handle(route{pattern: "GET /orders", run: s.orders})
	s.handle(route{pattern: "GET /orders/{order}", run: s.order})
	s.handle(route{pattern: "POST /orders", run: s.buy})
	for _, op := range []string{"checkout", "cancel", "reconcile"} {
		s.handle(route{pattern: "POST /orders/{order}/" + op, run: func(c *call) error { return s.paymentAction(c, op) }})
	}
	s.handle(route{pattern: "POST " + webhookPath, run: s.webhook, public: true, webhook: true})
	if s.TestCheckout != nil {
		s.handle(route{pattern: "POST /mock-checkout/{order}", run: func(c *call) error {
			var req struct {
				Outcome string `json:"outcome"`
			}
			if err := c.decode(&req); err != nil {
				return err
			}
			id := c.r.PathValue("order")
			if err := s.TestCheckout(c.ctx(), c.user.ID, id, req.Outcome); err != nil {
				return purchaseError(err)
			}
			x, err := s.Store.Action(c.ctx(), c.user.ID, id, "reconcile")
			if err != nil {
				return purchaseError(err)
			}
			return c.ok(userOrder(x.Order))
		}})
	}
}

func (s *Server) webhook(c *call) error {
	c.audited = true
	if s.Store == nil {
		return purchaseError(pg.ErrPaymentOff)
	}
	if err := s.Store.Webhook(c.ctx(), c.body, c.r.Header.Get("Stripe-Signature")); err != nil {
		if errors.Is(err, pg.ErrInvalidEvent) {
			return invalid("signature", "invalid payment event")
		}
		return purchaseError(pg.ErrPaymentOff)
	}
	return c.empty(http.StatusNoContent)
}
func publicProduct(p pg.Product) pg.Product {
	p.Name = UserWords(p.Name)
	p.Description = UserWords(p.Description)
	return p
}
func userOrder(o pg.Order) pg.Order { o.Product = publicProduct(o.Product); return o }
func (s *Server) products(c *call) error {
	items, err := s.DB.Products(c.ctx(), true)
	if err != nil {
		return err
	}
	for i := range items {
		items[i] = publicProduct(items[i])
	}
	var now pg.Selling
	if s.Store != nil {
		now, err = s.Store.Available(c.ctx())
		if err != nil {
			return err
		}
	}
	return c.ok(map[string]any{"items": items, "sales": now.Sales, "payments": now.Payments, "test": now.Test, "simulation": s.TestCheckout != nil})
}

func (s *Server) orders(c *call) error {
	list, err := s.DB.Orders(c.ctx(), pg.OrderQuery{User: c.user.ID, Before: c.r.URL.Query().Get("before"), Limit: 51})
	if err != nil {
		return err
	}
	var next string
	if len(list) > 50 {
		list = list[:50]
		next = list[49].ID
	}
	items := make([]pg.Order, len(list))
	for i, o := range list {
		items[i] = userOrder(o.Order)
	}
	return c.ok(map[string]any{"items": items, "nextBefore": next})
}
func (s *Server) order(c *call) error {
	o, err := s.DB.Order(c.ctx(), c.r.PathValue("order"), c.user.ID)
	if err != nil {
		return err
	}
	return c.ok(userOrder(o.Order))
}
func purchaseError(err error) error {
	var conflictCode pg.PurchaseConflict
	if errors.As(err, &conflictCode) {
		return conflict(string(conflictCode), "order unavailable")
	}
	if errors.Is(err, pg.ErrPaymentOff) {
		return refuse(503, resources.CodeUnavailable, "PaymentsDisabled", "checkout unavailable")
	}
	return userChangeRefused(err)
}

var purchaseKey = regexp.MustCompile(`^[a-zA-Z0-9_-]{8,96}$`)

func (s *Server) buy(c *call) error {
	var req pg.Buy
	if err := c.decode(&req); err != nil {
		return err
	}
	if req.Kind != "New" && req.Kind != "Renew" || (req.Kind == "Renew") != (req.EnvironmentID != "") {
		return invalid("kind", "invalid order type or target")
	}
	key := c.r.Header.Get("Idempotency-Key")
	if !purchaseKey.MatchString(key) || len(c.r.Header.Values("Idempotency-Key")) != 1 {
		return invalid("Idempotency-Key", "one random key required")
	}
	if s.Store == nil {
		return purchaseError(pg.ErrPaymentOff)
	}
	if wait := s.checkoutLimits.take(c.user.ID, s.Mono()); wait > 0 {
		return c.limited(wait)
	}
	c.result("ordered")
	x, err := s.Store.Buy(c.ctx(), pg.Buyer{User: c.user.ID, Session: c.session.ID, Terms: TermsVersion, Key: key, Audit: c.auditRecord(201)}, req)
	if err != nil {
		c.result("refused")
		return purchaseError(err)
	}
	c.audited = true
	x.Order = userOrder(x.Order)
	if x.Order.State == "PendingPayment" && x.URL == "" {
		return c.json(http.StatusAccepted, x)
	}
	return c.json(201, x)
}
func (s *Server) paymentAction(c *call, action string) error {
	if err := c.noBody(); err != nil {
		return err
	}
	if s.Store == nil {
		return purchaseError(pg.ErrPaymentOff)
	}
	id := c.r.PathValue("order")
	c.target("Order", id)
	if wait := s.checkoutLimits.take(c.user.ID, s.Mono()); wait > 0 {
		return c.limited(wait)
	}
	x, err := s.Store.Action(c.ctx(), c.user.ID, id, action)
	if err != nil {
		return purchaseError(err)
	}
	c.result(action)
	x.Order = userOrder(x.Order)
	return c.ok(x)
}

func (s *Server) initCheckouts() { s.checkoutLimits = newWindows(20, time.Minute); s.routesCommerce() }
