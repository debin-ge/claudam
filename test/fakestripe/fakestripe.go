// Package fakestripe stands in for Stripe in tests (14 §5): hosted
// checkouts, their payments and disputes, idempotency keys that also keep a
// failed first answer, restricted keys, and signed notifications.
package fakestripe

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stripe/stripe-go/v87/webhook"
)

// The permissions of a restricted key.
const (
	WriteSessions = "checkout_sessions_write"
	ReadIntents   = "payment_intents_read"
	ReadDisputes  = "disputes_read"
)

// Key makes a key that looks real: kind sk or rk, mode test or live. No
// source file holds one, as scanners look for them.
func Key(kind, mode string) string { return kind + "_" + mode + "_" + "Fake" + rand.Text() }

// HookSecret makes a signing secret.
func HookSecret() string { return "whsec" + "_" + "Fake" + rand.Text() }

// Session is a checkout.
type Session struct {
	ID, Order, Status, Payment, Intent, URL, Currency, Mode string
	Amount, Quantity                                        int64
	Created, Expires                                        time.Time
	Live                                                    bool
	Form                                                    url.Values
	account                                                 string
}

type dispute struct {
	id, intent, status, account string
	amount                      int64
}

type key struct {
	account string
	live    bool
	lacks   []string
}

type answer struct {
	form, body string
	status     int
}

// Failure is what happens to the next requests to Method Path (a prefix).
type Failure struct {
	Method, Path string
	Times        int
	// Status and Code are the answer; status 0 hangs up.
	Status int
	Code   string
	// After: the request was carried out first.
	After bool
}

// Server is a fake Stripe.
type Server struct {
	URL string
	// Least is the smallest amount taken.
	Least int64

	now func() time.Time

	mu       sync.Mutex
	keys     map[string]key
	sessions []*Session
	intents  map[string]string // status
	disputes []dispute
	kept     map[string]answer
	fail     []*Failure
	seen     []string
	n        int
}

// New starts the fake; now is its clock.
func New(t testing.TB, now func() time.Time) *Server {
	s := &Server{now: now, Least: 50, keys: map[string]key{}, intents: map[string]string{}, kept: map[string]answer{}}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	s.URL = srv.URL
	return s
}

// Allow makes a key known, for an account, without some permissions.
func (s *Server) Allow(k, account string, lacks ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keys[k] = key{account, strings.Contains(k, "_live_"), lacks}
}

// Revoke forgets a key.
func (s *Server) Revoke(k string) { s.mu.Lock(); defer s.mu.Unlock(); delete(s.keys, k) }

// Fail breaks requests to come.
func (s *Server) Fail(f Failure) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f.Times == 0 {
		f.Times = 1
	}
	s.fail = append(s.fail, &f)
}

// Fix ends every Failure.
func (s *Server) Fix() { s.mu.Lock(); defer s.mu.Unlock(); s.fail = nil }

// Requests lists what was asked, as "METHOD path".
func (s *Server) Requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.seen...)
}

// Of returns the checkouts of an order.
func (s *Server) Of(order string) []Session {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Session
	for _, c := range s.sessions {
		if s.lapse(c); c.Order == order {
			out = append(out, *c)
		}
	}
	return out
}

// Change edits a checkout, for answers that should not happen.
func (s *Server) Change(id string, f func(*Session)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.sessions {
		if c.ID == id {
			f(c)
		}
	}
}

// Copy adds a checkout like this one for another order, made after it.
func (s *Server) Copy(id, order string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.sessions {
		if c.ID == id {
			d := *c
			d.ID, d.Order = s.id("cs_test"), order
			s.sessions = append(s.sessions, &d)
			return
		}
	}
}

// Pay completes a checkout with a payment in the given state: succeeded, or
// processing for one that takes its time.
func (s *Server) Pay(id, state string) {
	s.Change(id, func(c *Session) {
		if s.lapse(c); c.Status != "open" {
			return
		}
		c.Status, c.Intent, c.Payment = "complete", s.id("pi"), "unpaid"
		if state == "succeeded" {
			c.Payment = "paid"
		}
		s.intents[c.Intent] = state
	})
}

// Settle ends a payment that took its time.
func (s *Server) Settle(id, state string) {
	s.Change(id, func(c *Session) {
		if s.intents[c.Intent] = state; state == "succeeded" {
			c.Payment = "paid"
		}
	})
}

// Dispute opens a dispute, or changes the one with this number.
func (s *Server) Dispute(id, intent, status string, amount int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.disputes {
		if s.disputes[i].id == id {
			s.disputes[i].status = status
			return
		}
	}
	account := ""
	for _, c := range s.sessions {
		if c.Intent == intent {
			account = c.account
		}
	}
	s.disputes = append(s.disputes, dispute{id, intent, status, account, amount})
}

// Event signs a notification about a checkout ("checkout.session.…"), a
// payment's dispute ("charge.dispute.…") or anything else.
func (s *Server) Event(secret, kind string, live bool, object map[string]any) (id string, body []byte, signature string) {
	s.mu.Lock()
	id = s.id("evt")
	s.mu.Unlock()
	body, _ = json.Marshal(map[string]any{"id": id, "object": "event", "type": kind, "livemode": live,
		"api_version": "2020-08-27", "data": map[string]any{"object": object}})
	return id, body, webhook.GenerateTestSignedPayload(&webhook.UnsignedPayload{Payload: body, Secret: secret}).Header
}

// About is the object of a notification about a checkout.
func (c Session) About() map[string]any {
	return map[string]any{"id": c.ID, "object": "checkout.session", "client_reference_id": c.Order, "url": c.URL}
}

func (s *Server) id(prefix string) string {
	s.n++
	return fmt.Sprintf("%s_%s%d", prefix, "fake", s.n)
}

func (s *Server) lapse(c *Session) {
	if c.Status == "open" && !s.now().Before(c.Expires) {
		c.Status, c.URL = "expired", ""
	}
}

func problem(status int, code string) (int, any) {
	kind := "invalid_request_error"
	switch {
	case code == "idempotency_error":
		kind, code = code, ""
	case status >= 500:
		kind = "api_error"
	}
	return status, map[string]any{"error": map[string]any{"type": kind, "code": code, "message": "text that must not be repeated: cs_fake sk_fake https://checkout.stripe.com/c/pay/x"}}
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	form, _ := url.ParseQuery(string(raw))
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen = append(s.seen, r.Method+" "+r.URL.Path)
	status, body := s.answer(r, form, string(raw))
	if status == 0 {
		panic(http.ErrAbortHandler)
	}
	b, ok := body.(string)
	if !ok {
		j, _ := json.Marshal(body)
		b = string(j)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Request-Id", "req_fake"+strconv.Itoa(len(s.seen)))
	w.WriteHeader(status)
	_, _ = io.WriteString(w, b)
}

func (s *Server) answer(r *http.Request, form url.Values, raw string) (int, any) {
	k, known := s.keys[strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")]
	if !known {
		return problem(401, "")
	}
	var broken *Failure
	for _, f := range s.fail {
		if f.Times > 0 && f.Method == r.Method && strings.HasPrefix(r.URL.Path, f.Path) {
			f.Times--
			broken = f
			break
		}
	}
	idem := r.Header.Get("Idempotency-Key")
	if idem != "" {
		idem = k.account + "/" + idem
	}
	if old, ok := s.kept[idem]; ok && idem != "" {
		if old.form != raw {
			return problem(400, "idempotency_error")
		}
		return old.status, old.body
	}
	if broken != nil && !broken.After && broken.Status < 500 {
		if broken.Status == 0 {
			return 0, nil
		}
		return problem(broken.Status, broken.Code)
	}
	var status int
	var body any
	if broken != nil && !broken.After {
		status, body = problem(broken.Status, broken.Code)
	} else {
		status, body = s.run(k, r, form)
		if broken != nil && broken.Status != 0 {
			status, body = problem(broken.Status, broken.Code)
		}
	}
	// What was refused before anything ran is not kept.
	if idem != "" && r.Method == "POST" && (status < 400 || status >= 500) {
		b, _ := json.Marshal(body)
		s.kept[idem] = answer{raw, string(b), status}
	}
	if broken != nil && broken.Status == 0 {
		return 0, nil
	}
	return status, body
}

func (k key) can(permission string) bool {
	for _, l := range k.lacks {
		if l == permission {
			return false
		}
	}
	return true
}

func (s *Server) run(k key, r *http.Request, form url.Values) (int, any) {
	path := strings.Split(strings.TrimPrefix(r.URL.Path, "/v1/"), "/")
	q := r.URL.Query()
	switch {
	case path[0] == "checkout" && len(path) >= 2 && path[1] == "sessions":
		if r.Method == "POST" && !k.can(WriteSessions) {
			return problem(403, "")
		}
		if len(path) == 2 {
			if r.Method == "POST" {
				return s.create(k, form)
			}
			return s.list(k, q)
		}
		for _, c := range s.sessions {
			if c.ID != path[2] || c.account != k.account || c.Live != k.live {
				continue
			}
			s.lapse(c)
			if len(path) == 4 && path[3] == "expire" {
				if c.Status != "open" {
					return problem(400, "")
				}
				c.Status, c.URL = "expired", ""
			}
			return 200, c.json(form.Get("expand[0]") == "line_items" || q.Get("expand[0]") == "line_items")
		}
	case path[0] == "payment_intents":
		if !k.can(ReadIntents) {
			return problem(403, "")
		}
		if len(path) == 1 {
			return 200, page(nil, false)
		}
		if status, ok := s.intents[path[1]]; ok {
			return 200, map[string]any{"id": path[1], "object": "payment_intent", "status": status}
		}
	case path[0] == "disputes" && len(path) == 1:
		if !k.can(ReadDisputes) {
			return problem(403, "")
		}
		var out []any
		for _, d := range s.disputes {
			if d.account == k.account && (q.Get("payment_intent") == "" || q.Get("payment_intent") == d.intent) {
				out = append(out, map[string]any{"id": d.id, "object": "dispute", "amount": d.amount, "status": d.status, "payment_intent": d.intent})
			}
		}
		return 200, page(out, false)
	}
	return problem(404, "resource_missing")
}

func page(items []any, more bool) map[string]any {
	if items == nil {
		items = []any{}
	}
	return map[string]any{"object": "list", "data": items, "has_more": more}
}

func (s *Server) create(k key, f url.Values) (int, any) {
	expires, _ := strconv.ParseInt(f.Get("expires_at"), 10, 64)
	amount, _ := strconv.ParseInt(f.Get("line_items[0][price_data][unit_amount]"), 10, 64)
	quantity, _ := strconv.ParseInt(f.Get("line_items[0][quantity]"), 10, 64)
	c := &Session{Order: f.Get("client_reference_id"), Status: "open", Payment: "unpaid", Currency: f.Get("line_items[0][price_data][currency]"),
		Mode: f.Get("mode"), Amount: amount * quantity, Quantity: quantity, Created: s.now(), Expires: time.Unix(expires, 0), Live: k.live, Form: f, account: k.account}
	switch left := c.Expires.Sub(s.now()); {
	case left < 30*time.Minute || left > 24*time.Hour:
		return problem(400, "parameter_invalid_integer")
	case c.Amount < s.Least:
		return problem(400, "amount_too_small")
	}
	c.ID = s.id("cs_" + map[bool]string{true: "live", false: "test"}[k.live])
	c.URL = "https://checkout.stripe.com/c/pay/" + c.ID
	s.sessions = append(s.sessions, c)
	return 200, c.json(f.Get("expand[0]") == "line_items")
}

func (s *Server) list(k key, q url.Values) (int, any) {
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit == 0 {
		limit = 10
	}
	from, _ := strconv.ParseInt(q.Get("created[gte]"), 10, 64)
	to, _ := strconv.ParseInt(q.Get("created[lte]"), 10, 64)
	after := q.Get("starting_after")
	var out []any
	for i := len(s.sessions) - 1; i >= 0; i-- { // the newest first
		c := s.sessions[i]
		if c.account != k.account || c.Live != k.live || c.Created.Unix() < from || to != 0 && c.Created.Unix() > to {
			continue
		}
		if after != "" {
			if c.ID == after {
				after = ""
			}
			continue
		}
		if len(out) == limit {
			return 200, page(out, true)
		}
		s.lapse(c)
		out = append(out, c.json(false))
	}
	return 200, page(out, false)
}

func (c *Session) json(items bool) map[string]any {
	null := func(v string) any {
		if v == "" {
			return nil
		}
		return v
	}
	m := map[string]any{"id": c.ID, "object": "checkout.session", "status": c.Status, "payment_status": c.Payment, "url": null(c.URL),
		"client_reference_id": null(c.Order), "amount_total": c.Amount, "currency": c.Currency, "livemode": c.Live, "mode": c.Mode,
		"payment_intent": null(c.Intent), "created": c.Created.Unix(), "expires_at": c.Expires.Unix()}
	if items {
		m["line_items"] = page([]any{map[string]any{"id": "li_fake", "object": "item", "quantity": c.Quantity}}, false)
	}
	return m
}
