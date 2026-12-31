package app

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"claudam/internal/control/portal"
	"claudam/internal/control/stripepay"
	"claudam/internal/store/pg/pgtest"
	"claudam/test/fakestripe"
)

// The assembled control plane takes Stripe's notifications at the address
// it tells the operator to register, and acts on them at once (14 §5.3).
func TestStripeAssembled(t *testing.T) {
	f := fakestripe.New(t, time.Now)
	dir := t.TempDir()
	var log portalLog
	a, err := Open(t.Context(), Config{DatabaseURL: pgtest.URL(t), KeysDir: filepath.Join(dir, "keys"), ArtifactsDir: filepath.Join(dir, "agents"),
		UserOrigin: "https://claudam.example", StripeAPI: f.URL, JobInterval: time.Hour}, slog.New(slog.NewTextHandler(&log, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); _ = a.Serve(ctx, ln) }()
	defer func() { cancel(); <-done }()
	do := func(method, path, signature string, body []byte) (int, map[string]any) {
		t.Helper()
		r, err := http.NewRequest(method, "http://"+ln.Addr().String()+path, strings.NewReader(string(body)))
		if err != nil {
			t.Fatal(err)
		}
		r.Host = "claudam.example"
		r.Header.Set("Content-Type", "application/json; charset=utf-8")
		r.Header.Set("Stripe-Signature", signature)
		res, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		b, _ := io.ReadAll(res.Body)
		var out map[string]any
		_ = json.Unmarshal(b, &out)
		return res.StatusCode, out
	}

	key, hook := fakestripe.Key("rk", "test"), fakestripe.HookSecret()
	f.Allow(key, "acct-1")
	v, err := a.API.Stripe.View(ctx)
	if err != nil || v.WebhookURL == nil {
		t.Fatal(v, err)
	}
	path, ok := strings.CutPrefix(*v.WebhookURL, "https://claudam.example")
	if !ok {
		t.Fatal(*v.WebhookURL)
	}
	_, body, sig := f.Event(hook, "checkout.session.completed", false, map[string]any{"id": "cs" + "_test_1", "client_reference_id": "ord_1"})
	if code, _ := do("POST", path, sig, body); code != 503 {
		t.Errorf("without keys %d", code)
	}
	if err = a.API.Stripe.Save(ctx, stripepay.Test, stripepay.Input{APIKey: &key, WebhookSecret: &hook}); err != nil {
		t.Fatal(err)
	}
	if _, err = a.DB.Pool.Exec(ctx, `UPDATE commerce_settings SET sales=true,payments=true`); err != nil {
		t.Fatal(err)
	}
	if code, out := do("GET", portal.Prefix+"/products", "", nil); code != 200 || out["test"] != true || out["sales"] != true || out["simulation"] != false {
		t.Errorf("%d %v", code, out)
	}
	if code, _ := do("POST", path, "t=1,v1=00", body); code != 400 {
		t.Errorf("wrong signature %d", code)
	}
	// Received long ago, so that the job reports it right away: the job's
	// own turn is an hour from now.
	if _, err = a.DB.Pool.Exec(ctx, `INSERT INTO payment_events(provider,event_id,session_id,kind,received_at) VALUES('stripe_test','evt_old','cs_old','checkout.session.completed',now()-interval '1 day')`); err != nil {
		t.Fatal(err)
	}
	if code, _ := do("POST", path, sig, body); code != 204 {
		t.Errorf("notification %d", code)
	}
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		var kept, handled int
		if err = a.DB.Pool.QueryRow(ctx, `SELECT count(*),count(processed_at) FROM payment_events`).Scan(&kept, &handled); err != nil {
			t.Fatal(err)
		}
		if kept == 2 && handled == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d kept, %d handled", kept, handled)
		}
	}
	if s := log.String(); strings.Contains(s, key) || strings.Contains(s, hook) || strings.Contains(s, sig) {
		t.Error("the log has a secret")
	}
}
