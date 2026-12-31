package api

import (
	"claudam/internal/control/commerce"
	"claudam/internal/control/stripepay"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
	"errors"
	"github.com/oklog/ulid/v2"
	"net/http"
	"strings"
	"time"
)

func (s *Server) routesCommerce() {
	s.handle("GET /api/v1/products", func(w http.ResponseWriter, r *http.Request) error {
		items, err := s.DB.Products(r.Context(), false)
		if err != nil {
			return err
		}
		return OK(w, map[string]any{"items": items})
	})
	s.handle("POST /api/v1/products", s.saveProduct)
	s.handle("PATCH /api/v1/products/{id}", s.saveProduct)
	s.handle("GET /api/v1/orders", s.orders)
	s.handle("GET /api/v1/orders/{id}", s.order)
	for _, action := range []string{"reconcile", "retry", "hold", "release", "close"} {
		s.handle("POST /api/v1/orders/{id}/"+action, func(w http.ResponseWriter, r *http.Request) error {
			var req struct {
				Reason string `json:"reason" claudam:"optional"`
			}
			if err := DecodeJSON(r, &req); err != nil {
				return err
			}
			id := r.PathValue("id")
			Target(r, "Order", id)
			if action == "hold" || action == "release" || action == "close" {
				if !plainText(req.Reason, 200, false) {
					return invalid("reason", "provide a reason")
				}
				AuditSummary(r, map[string]string{"reason": req.Reason})
			}
			var err error
			switch action {
			case "hold":
				err = s.Commerce.Hold(r.Context(), id)
			case "release":
				err = s.Commerce.Release(r.Context(), id)
			case "close":
				err = s.Commerce.Settle(r.Context(), id)
			default:
				_, err = s.Commerce.Action(r.Context(), "", id, action)
			}
			if err != nil {
				return orderRefusal(err)
			}
			return s.order(w, r)
		})
	}
	s.handle("GET /api/v1/payments/status", s.paymentStatus)
	s.handle("PUT /api/v1/payments/settings", s.paymentSettings)
	s.handle("POST /api/v1/payments/end-recovery", s.endRecovery)
	s.handle("GET /api/v1/payments/stripe", s.stripeKeys)
	s.handle("PUT /api/v1/payments/stripe/{mode}", s.putStripeKeys)
	s.handle("DELETE /api/v1/payments/stripe/{mode}", s.deleteStripeKeys)
}

// orderRefusal names why an order cannot be changed.
func orderRefusal(err error) error {
	if errors.Is(err, pg.ErrPaymentOff) {
		return Errorf(503, resources.CodeUnavailable, "payment service unavailable")
	}
	var reason pg.PurchaseConflict
	if errors.As(err, &reason) {
		return conflictErr(string(reason), "the order cannot be changed now")
	}
	return err
}

func (s *Server) saveProduct(w http.ResponseWriter, r *http.Request) error {
	var p pg.ProductInput
	id := r.PathValue("id")
	v := 0
	if id == "" {
		if err := DecodeJSON(r, &p); err != nil {
			return err
		}
		id = "prd_" + ulid.Make().String()
	} else {
		var req struct {
			Version int             `json:"version"`
			Product pg.ProductInput `json:"product"`
		}
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		if req.Version < 1 {
			return invalid("version", "a positive version is required")
		}
		v, p = req.Version, req.Product
	}
	Target(r, "Product", id)
	p.Name = strings.TrimSpace(p.Name)
	p.Description = strings.TrimSpace(p.Description)
	if p.Position < 0 || p.Position > 99999999 {
		return invalid("position", "expected 0 to 99999999")
	}
	if !plainText(p.Name, 80, false) || p.Description != "" && !plainText(p.Description, 800, true) {
		return invalid("name", "invalid product text")
	}
	if p.Months < 1 || p.Months > 120 {
		return invalid("months", "expected 1 to 120 months")
	}
	if p.Published && !p.AllowNew && !p.AllowRenew {
		return invalid("published", "choose new purchases or renewals")
	}
	p.Currency = strings.ToUpper(p.Currency)
	switch p.Currency {
	case "USD", "CNY", "EUR", "HKD", "JPY":
	default:
		return invalid("currency", "unsupported currency")
	}
	if p.Amount < 1 || p.Amount > 99999999 {
		return invalid("amount", "price must be positive and at most eight digits in minor units")
	}
	saved, err := s.DB.SaveProduct(r.Context(), id, v, p)
	if errors.Is(err, pg.ErrNotFound) {
		return conflictErr("ProductChanged", "refresh the product before editing")
	}
	if err != nil {
		return err
	}
	if v == 0 {
		return Created(w, saved)
	}
	return OK(w, saved)
}
func (s *Server) orders(w http.ResponseWriter, r *http.Request) error {
	limit, err := pageLimit(r)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	query := pg.OrderQuery{ID: q.Get("id"), State: q.Get("state"), Tenant: q.Get("tenant"), User: q.Get("user"), Before: q.Get("before"), Limit: limit, Progress: q.Get("progress")}
	for k, dst := range map[string]**time.Time{"from": &query.From, "to": &query.To} {
		if val := q.Get(k); val != "" {
			t, e := time.Parse(time.RFC3339, val)
			if e != nil {
				return invalid(k, "expected a timestamp")
			}
			*dst = &t
		}
	}
	items, err := s.DB.Orders(r.Context(), query)
	if err != nil {
		return err
	}
	return page(w, items, limit, func(o pg.OrderRecord) any { return o.ID })
}
func (s *Server) order(w http.ResponseWriter, r *http.Request) error {
	o, err := s.DB.Order(r.Context(), r.PathValue("id"), "")
	if err != nil {
		return err
	}
	return OK(w, o)
}
func (s *Server) paymentStatus(w http.ResponseWriter, r *http.Request) error {
	st, err := s.Commerce.Status(r.Context())
	if err != nil {
		return err
	}
	return OK(w, st)
}
func (s *Server) paymentSettings(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Sales    bool   `json:"sales"`
		Payments bool   `json:"payments"`
		Cleanup  bool   `json:"cleanup"`
		Provider string `json:"provider" claudam:"optional"`
		Confirm  string `json:"confirm"`
	}
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	Target(r, "Commerce", "settings")
	now, err := s.Commerce.Status(r.Context())
	if err != nil {
		return err
	}
	switch req.Provider {
	case "":
		req.Provider = now.Provider
	case commerce.StripeTest, commerce.StripeLive:
	default:
		return invalid("provider", "expected stripe_test or stripe_live")
	}
	live := req.Payments && req.Provider == commerce.StripeLive
	want := "payments"
	if live && !(now.Payments && now.Provider == req.Provider) {
		want = "live"
	}
	if req.Confirm != want {
		return invalid("confirm", "confirm must be %q", want)
	}
	if (req.Sales || req.Cleanup) && !req.Payments {
		return invalid("payments", "collection is disabled")
	}
	if req.Payments {
		p, err := s.Commerce.Chosen(r.Context(), req.Provider)
		if err != nil {
			return err
		}
		if p == nil {
			return Errorf(503, resources.CodeUnavailable, "payment integration has not been configured")
		}
	}
	if live {
		v, err := s.Stripe.View(r.Context())
		if err != nil {
			return err
		}
		if !v.Live.WebhookSet {
			return conflictErr("WebhookMissing", "set the signing secret of the notifications first")
		}
	}
	tag, err := s.DB.Pool.Exec(r.Context(), `UPDATE commerce_settings SET sales=$1,payments=$2,cleanup=$3,provider=$5,cleanup_off='',
 outage_since=CASE WHEN NOT $2 THEN COALESCE(outage_since,$4) ELSE outage_since END WHERE NOT recovery`, req.Sales, req.Payments, req.Cleanup, s.Now(), req.Provider)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return conflictErr("RecoveryActive", "end the recovery first")
	}
	return s.paymentStatus(w, r)
}

func (s *Server) stripeKeys(w http.ResponseWriter, r *http.Request) error {
	v, err := s.Stripe.View(r.Context())
	if err != nil {
		return err
	}
	return OK(w, v)
}

// stripeMode reads {mode}: test or live.
func stripeMode(r *http.Request) (string, error) {
	mode := r.PathValue("mode")
	if mode != stripepay.Test && mode != stripepay.Live {
		return "", Errorf(http.StatusNotFound, resources.CodeNotFound, "expected test or live")
	}
	Target(r, "Commerce", "stripe-"+mode)
	return mode, nil
}

func (s *Server) putStripeKeys(w http.ResponseWriter, r *http.Request) error {
	// Before anything can fail: no part of the body goes into the audit.
	sent := map[string]bool{}
	AuditSummary(r, sent)
	mode, err := stripeMode(r)
	if err != nil {
		return err
	}
	var in stripepay.Input
	if err = DecodeJSON(r, &in); err != nil {
		return err
	}
	sent["apiKey"], sent["webhookSecret"] = in.APIKey != nil, in.WebhookSecret != nil
	if err = s.Stripe.Save(r.Context(), mode, in); err != nil {
		var e *resources.Error
		if errors.As(err, &e) && e.Code == resources.CodeUnavailable {
			return &HTTPError{Status: http.StatusServiceUnavailable, Err: e}
		}
		return err
	}
	return s.stripeKeys(w, r)
}

func (s *Server) deleteStripeKeys(w http.ResponseWriter, r *http.Request) error {
	mode, err := stripeMode(r)
	if err != nil {
		return err
	}
	if err = RequireConfirm(r.URL.Query().Get("confirm"), "stripe-"+mode); err != nil {
		return err
	}
	found, err := s.Stripe.Delete(r.Context(), mode)
	if err != nil {
		return err
	}
	if !found {
		return Errorf(http.StatusNotFound, resources.CodeNotFound, "no keys are set")
	}
	return s.stripeKeys(w, r)
}

// endRecovery is its own step, so that turning a switch does not end the
// protection by the way.
func (s *Server) endRecovery(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Reason  string `json:"reason"`
		Confirm string `json:"confirm"`
	}
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	Target(r, "Commerce", "recovery")
	if !plainText(req.Reason, 200, false) {
		return invalid("reason", "provide a reason")
	}
	if req.Confirm != "recovery" {
		return invalid("confirm", "confirm recovery")
	}
	AuditSummary(r, map[string]string{"reason": req.Reason})
	if err := s.Commerce.EndRecovery(r.Context()); err != nil {
		return orderRefusal(err)
	}
	return s.paymentStatus(w, r)
}
