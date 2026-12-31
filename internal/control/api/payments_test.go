package api_test

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"claudam/internal/control/api"
	"claudam/internal/control/ctltest"
	"claudam/internal/control/stripepay"
	"claudam/test/fakestripe"
)

const (
	paymentsPath = "/api/v1/payments/"
	stripePath   = paymentsPath + "stripe"
)

// The Stripe keys: tried first, write-only, audited without them; real
// payments need the signing secret and their own confirmation (14 §5.1).
func TestStripeRoutes(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	f := fakestripe.New(t, e.Now)
	set := &stripepay.Settings{DB: e.DB, Vault: e.Keys.Master, Origin: "https://claudam.example", WebhookURL: "https://claudam.example/hook", API: f.URL}
	srv := httptest.NewServer(api.New(&api.Server{DB: e.DB, Keys: e.Keys, Sched: e.Sched, Tenants: e.Tenants, Stripe: set}).Handler())
	t.Cleanup(srv.Close)
	c := &client{t: t, srv: srv, tok: e.Keys.Token}
	test, live, hook := fakestripe.Key("rk", "test"), fakestripe.Key("rk", "live"), fakestripe.HookSecret()
	secrets := []string{test, live, hook}
	clean := func(where, text string) {
		t.Helper()
		for _, s := range secrets {
			if strings.Contains(text, s) {
				t.Errorf("%s has a key: %s", where, text)
			}
		}
	}
	do := func(want int, method, path string, body map[string]any) map[string]any {
		t.Helper()
		b := []byte("")
		if body != nil {
			b, _ = json.Marshal(body)
		}
		code, out := c.do(method, path, string(b), nil)
		clean("the answer", fmt.Sprint(out))
		if code != want {
			t.Fatalf("%s %s: %d %v, want %d", method, path, code, out, want)
		}
		return out
	}
	reason := func(out map[string]any) any {
		d, _ := out["error"].(map[string]any)["details"].(map[string]any)
		return d["reason"]
	}
	switches := func(provider, confirm string) map[string]any {
		m := map[string]any{"sales": true, "payments": true, "cleanup": false, "confirm": confirm}
		if provider != "" {
			m["provider"] = provider
		}
		return m
	}

	if out := do(200, "GET", stripePath, nil); out["webhookUrl"] != set.WebhookURL || out["test"].(map[string]any)["keySet"] != false {
		t.Fatal(out)
	}
	do(503, "PUT", paymentsPath+"settings", switches("", "payments"))
	if out := do(400, "PUT", stripePath+"/test", map[string]any{"apiKey": test}); reason(out) != "KeyRejected" {
		t.Error(out)
	}
	f.Allow(test, "acct-1")
	f.Allow(live, "acct-1")
	f.Fail(fakestripe.Failure{Method: "GET", Path: "/v1/", Status: 500, Times: 1000})
	if out := do(503, "PUT", stripePath+"/test", map[string]any{"apiKey": test}); reason(out) != "ProviderError" {
		t.Error(out)
	}
	f.Fix()
	do(400, "PUT", stripePath+"/live", map[string]any{"apiKey": test})
	do(400, "PUT", stripePath+"/test", map[string]any{"apiKey": test, "typo": live})
	do(404, "PUT", stripePath+"/other", map[string]any{"apiKey": test})
	do(200, "PUT", stripePath+"/test", map[string]any{"apiKey": test})
	if out := do(200, "PUT", paymentsPath+"settings", switches("", "payments")); out["mode"] != "stripe_test" || out["sales"] != true {
		t.Error(out)
	}

	do(503, "PUT", paymentsPath+"settings", switches("stripe_live", "live"))
	do(200, "PUT", stripePath+"/live", map[string]any{"apiKey": live})
	do(400, "PUT", paymentsPath+"settings", switches("stripe_live", "payments"))
	if out := do(409, "PUT", paymentsPath+"settings", switches("stripe_live", "live")); reason(out) != "WebhookMissing" {
		t.Error(out)
	}
	do(200, "PUT", stripePath+"/live", map[string]any{"webhookSecret": hook})
	if out := do(200, "PUT", paymentsPath+"settings", switches("stripe_live", "live")); out["mode"] != "stripe_live" {
		t.Error(out)
	}
	// Once it is on, and to turn it off, the usual word will do; without a
	// provider the chosen one stays.
	if out := do(200, "PUT", paymentsPath+"settings", switches("", "payments")); out["provider"] != "stripe_live" {
		t.Error(out)
	}
	do(400, "PUT", paymentsPath+"settings", switches("paypal", "payments"))

	do(400, "DELETE", stripePath+"/live?confirm=stripe-test", nil)
	if out := do(409, "DELETE", stripePath+"/live?confirm=stripe-live", nil); reason(out) != "ProviderInUse" {
		t.Error(out)
	}
	do(200, "DELETE", stripePath+"/test?confirm=stripe-test", nil)
	do(404, "DELETE", stripePath+"/test?confirm=stripe-test", nil)

	var audit string
	if err := e.DB.Pool.QueryRow(t.Context(), `SELECT string_agg(to_jsonb(a)::text, ' ') FROM audit_log a`).Scan(&audit); err != nil {
		t.Fatal(err)
	}
	if clean("the audit", audit); !strings.Contains(audit, `"apiKey": true`) || !strings.Contains(audit, "stripe-live") {
		t.Errorf("audit %s", audit)
	}
	// Also where a handler has no summary of its own.
	clean("a redacted body", string(api.Redacted([]byte(`{"apiKey":"`+live+`","webhookSecret":"`+hook+`"}`))))
}
