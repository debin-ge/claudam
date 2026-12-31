package api

import (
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
		Confirm  string `json:"confirm"`
	}
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	Target(r, "Commerce", "settings")
	if req.Confirm != "payments" {
		return invalid("confirm", "confirm payments")
	}
	if (req.Sales || req.Cleanup) && !req.Payments {
		return invalid("payments", "collection is disabled")
	}
	if req.Payments && s.Commerce.Provider == nil {
		return Errorf(503, resources.CodeUnavailable, "payment integration has not been configured")
	}
	tag, err := s.DB.Pool.Exec(r.Context(), `UPDATE commerce_settings SET sales=$1,payments=$2,cleanup=$3,cleanup_off='',
 outage_since=CASE WHEN NOT $2 THEN COALESCE(outage_since,$4) ELSE outage_since END WHERE NOT recovery`, req.Sales, req.Payments, req.Cleanup, s.Now())
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return conflictErr("RecoveryActive", "end the recovery first")
	}
	return s.paymentStatus(w, r)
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
