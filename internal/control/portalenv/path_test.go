package portalenv_test

import (
	"bytes"
	"claudam/internal/control/commerce"
	"claudam/internal/control/mockpay"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"claudam/internal/control/api"
	"claudam/internal/control/credential"
	"claudam/internal/control/ctltest"
	"claudam/internal/control/mailer"
	"claudam/internal/control/portal"
	"claudam/internal/control/portalenv"
	"claudam/internal/control/tenants"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

type inbox struct {
	mu    sync.Mutex
	mails []mailer.Mail
}

func (i *inbox) Send(_ context.Context, m mailer.Mail) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.mails = append(i.mails, m)
	return nil
}

// site is both APIs behind one listener, as in the control plane.
type site struct {
	t      *testing.T
	e      *ctltest.Env
	url    string
	portal *portal.Server
	inbox  inbox
	cookie string
}

const origin = "https://claudam.example"

func (x *site) send(host, method, path string, body any, header map[string]string) (int, []byte, http.Header) {
	x.t.Helper()
	var b []byte
	if body != nil {
		b, _ = json.Marshal(body)
	}
	r, err := http.NewRequest(method, x.url+path, bytes.NewReader(b))
	if err != nil {
		x.t.Fatal(err)
	}
	r.Host = host
	r.Header.Set("Idempotency-Key", "test-order-1")
	r.Header.Set("Content-Type", "application/json")
	for k, v := range header {
		r.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		x.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	out, _ := io.ReadAll(res.Body)
	return res.StatusCode, out, res.Header
}

func object(b []byte) map[string]any {
	var v map[string]any
	_ = json.Unmarshal(b, &v)
	return v
}

// user is a request of the user's browser; code is the error code and
// reason it must give ("" for none).
func (x *site) user(method, path string, body any, status int, code string) map[string]any {
	x.t.Helper()
	if body == nil && method != "GET" {
		body = map[string]any{}
	}
	st, out, h := x.send("claudam.example", method, portal.Prefix+path, body, map[string]string{"Origin": origin, "Cookie": x.cookie})
	v := object(out)
	got := ""
	if e, ok := v["error"].(map[string]any); ok {
		got = fmt.Sprint(e["code"])
		if d, ok := e["details"].(map[string]any); ok && d["reason"] != nil {
			got += "/" + fmt.Sprint(d["reason"])
		}
	}
	if st != status || got != code {
		x.t.Fatalf("%s %s: %d %s, want %d %s", method, path, st, out, status, code)
	}
	if c, _, ok := strings.Cut(h.Get("Set-Cookie"), ";"); ok {
		x.cookie = c
	}
	return v
}

func (x *site) admin(method, path string, body any, status int) map[string]any {
	x.t.Helper()
	st, out, _ := x.send("127.0.0.1:7080", method, "/api/v1"+path, body, map[string]string{"Authorization": "Bearer " + x.e.Keys.Token})
	if st != status {
		x.t.Fatalf("%s %s: %d %s, want %d", method, path, st, out, status)
	}
	return object(out)
}

// mail sends what is waiting, which must be one mail, and returns its text.
func (x *site) mail(subject string) string {
	x.t.Helper()
	// It looks when it starts, and then every now and then.
	ctx, cancel := context.WithCancel(x.t.Context())
	done := make(chan struct{})
	go func() { defer close(done); x.portal.Run(ctx) }()
	defer func() { cancel(); <-done }()
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		x.inbox.mu.Lock()
		if len(x.inbox.mails) > 0 {
			m := x.inbox.mails[0]
			x.inbox.mails = x.inbox.mails[1:]
			x.inbox.mu.Unlock()
			if !strings.Contains(m.Subject, subject) || m.To != someone {
				x.t.Fatalf("mail %+v, want one about %s", m, subject)
			}
			return m.Text
		}
		x.inbox.mu.Unlock()
	}
	x.t.Fatalf("no mail about %s", subject)
	return ""
}

var someone = "someone" + "@example.com"

// The whole way (06 M14): register, buy, pay, get it, look at the
// login key and change it, be refused to leave, and leave once everything
// is gone.
func TestWholeWay(t *testing.T) {
	const host = "metal-a"
	e := ctltest.New(t, 3, 4)
	e.AddHost(host, 1, ctltest.Capacity{Cores: 300, MemMiB: 512000, DiskGiB: 10000})
	e.CreateAccessPoint(host, 1)
	e.AddProxies(10, 2)
	e.Exec(`UPDATE portal_settings SET smtp_host = 'smtp.claudam.example', registration_open = true`)
	x := &site{t: t, e: e}
	var log syncBuffer
	logger := slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	admin := &api.Server{DB: e.DB, Keys: e.Keys, Sched: e.Sched, Tenants: e.Tenants, Status: e.Status, Now: e.Now, Log: logger}
	m, err := mockpay.New(e.Ctx, e.DB, e.Now)
	if err != nil {
		t.Fatal(err)
	}
	store := &commerce.Service{DB: e.DB, Sched: e.Sched, Tenants: e.Tenants, Now: e.Now, Providers: commerce.Only{Provider: m}}
	admin.Commerce = store
	p, err := portal.New(&portal.Server{Store: store, TestCheckout: m.Checkout(store), DB: e.DB, Origin: origin, Log: logger, Now: e.Now, Mail: &x.inbox, ReadOnly: admin.ReadOnly,
		PasswordParams: credential.Params{Memory: 64, Time: 1, Threads: 1},
		Environments:   &portalenv.Service{DB: e.DB, Vault: e.Vault, Tenants: e.Tenants}})
	if err != nil {
		t.Fatal(err)
	}
	admin.Portal, admin.PortalHost, admin.PortalForget = p, p.Host(), p.Forget
	srv := httptest.NewServer(api.New(admin).Handler())
	defer srv.Close()
	x.url, x.portal = srv.URL, p

	// Register.
	x.user("POST", "/registrations", map[string]any{"email": someone, "termsVersion": portal.TermsVersion}, 202, "")
	token := regexp.MustCompile(`#([\w-]{43})`).FindStringSubmatch(x.mail("注册"))
	if token == nil {
		t.Fatal("no link in the mail")
	}
	const password = "a long enough password"
	me := x.user("POST", "/registrations/complete", map[string]any{"token": token[1], "password": password}, 201, "")["user"].(map[string]any)

	// Publish a plan, reserve an order and pay in the simulated checkout.
	x.admin("PUT", "/payments/settings", map[string]any{"payments": true, "sales": true, "cleanup": true, "confirm": "payments"}, 200)
	product := x.admin("POST", "/products", map[string]any{"name": "Test", "description": "Sample", "months": 1, "currency": "USD", "amount": 1500, "position": 1, "published": true, "allowNew": true, "allowRenew": true}, 201)
	order := x.user("POST", "/orders", map[string]any{"productId": product["id"], "productVersion": 1, "kind": "New"}, 201, "")["order"].(map[string]any)
	oid := order["id"].(string)
	leave := map[string]any{"confirm": someone}
	x.user("DELETE", "/me", leave, 409, "Conflict/OwnsTenants")
	if len(x.user("GET", "/environments", nil, 200, "")["items"].([]any)) != 0 {
		t.Fatal("early delivery")
	}
	paid := x.user("POST", "/mock-checkout/"+oid, map[string]any{"outcome": "Paid"}, 200, "")
	if paid["state"] != "Paid" || paid["environmentId"] == nil {
		t.Fatal(paid)
	}
	id := paid["environmentId"].(string)
	env := "/environments/" + id
	if v := x.user("GET", env, nil, 200, ""); v["state"] != "Preparing" {
		t.Fatal(v)
	}
	if text := x.mail("付款成功"); !strings.Contains(text, oid) {
		t.Fatal("wrong order in payment notice")
	}
	// Deliver.
	e.Deliver(host)
	spec, gen := e.Spec(id), e.Gen(id)
	key, err := tenants.NewAccessHostKey(id)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Join(strings.Fields(key.PublicLine)[:2], " ")
	e.ReportStatus(host, resources.KindTenant, id, gen, resources.TenantReady, resources.TenantStatus{
		CommonStatus: resources.CommonStatus{ObservedGeneration: gen, Phase: resources.TenantReady, Conditions: []resources.Condition{}},
		EverReady:    true, EgressIP: "198.51.100.77",
		Work: &resources.WorkStatus{Incarnation: spec.Work.Incarnation, Power: "running", SSHHostKeys: []string{line},
			Software: []resources.SoftwareProgress{{Name: "nodejs", State: resources.SoftwareDone}}}})
	e.Deliver(host)
	e.ReportAccessPoint(host, resources.AccessPointStatus{CommonStatus: resources.CommonStatus{Phase: "Ready"},
		Accounts: []resources.AccessAccountState{{Tenant: id, State: resources.AccountActive}}})
	if text := x.mail("准备好了"); !strings.Contains(text, id) || strings.Contains(text, "ssh") {
		t.Fatalf("the mail says %q", text)
	}
	v := x.user("GET", env, nil, 200, "")
	access := v["access"].(map[string]any)
	if v["state"] != "Ready" || v["power"] != "Running" || access["state"] != "Connectable" || fmt.Sprint(v["software"]) != "[nodejs]" {
		t.Fatalf("%v", v)
	}

	// Look at the login key, then change it, each after proving who asks.
	inAccount := func() string {
		t.Helper()
		ap := e.AccessPoint(host)
		a, ok := tenants.Account(&ap, id)
		if !ok {
			t.Fatal("no account on the access point")
		}
		return tenants.KeyFingerprint(a.AuthorizedKeys[0])
	}
	shown := x.user("POST", env+"/credentials/access-key/reveal", nil, 200, "")
	signer, err := ssh.ParsePrivateKey([]byte(shown["privateKey"].(string)))
	if err != nil {
		t.Fatal(err)
	}
	if fp := ssh.FingerprintSHA256(signer.PublicKey()); fp != shown["fingerprint"] || fp != access["keyFingerprint"] || fp != inAccount() {
		t.Fatalf("%s, shown %v, %v, in the account %s", fp, shown["fingerprint"], access, inAccount())
	}
	e.Exec(`UPDATE user_sessions SET verified_at = verified_at - interval '10 minutes'`)
	own := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
	x.user("PUT", env+"/access-key", map[string]any{"publicKey": own}, 403, "Forbidden/ReauthRequired")
	x.user("POST", "/reauth", map[string]any{"password": password}, 200, "")
	if a := x.user("POST", env+"/actions/generate-access-key", nil, 200, "")["access"].(map[string]any); a["keyFingerprint"] == access["keyFingerprint"] || a["keyFingerprint"] != inAccount() {
		t.Fatalf("%v", a)
	}
	if a := x.user("PUT", env+"/access-key", map[string]any{"publicKey": own + " my laptop"}, 200, "")["access"].(map[string]any); a["keySource"] != "own" || a["privateKeyStored"] != false || inAccount() != shown["fingerprint"] {
		t.Fatalf("%v", a)
	}
	x.user("POST", env+"/credentials/access-key/reveal", nil, 404, "NotFound/NoStoredKey")
	x.user("POST", env+"/actions/stop", nil, 403, "Forbidden/ViewOnly")

	// The payment is disputed. The operator cannot settle the order before
	// the provider has decided, and the service goes on either way.
	attention := func(want float64) {
		t.Helper()
		if v := x.admin("GET", "/status/brief", nil, 200)["portal"].(map[string]any); v["issues"] != want {
			t.Fatalf("%v, want %v issues", v, want)
		}
	}
	closing := func(body map[string]any, status int, reason string) map[string]any {
		t.Helper()
		v := x.admin("POST", "/orders/"+oid+"/close", body, status)
		if reason != "" {
			if d := v["error"].(map[string]any)["details"].(map[string]any); d["reason"] != reason {
				t.Fatalf("%v, want %s", v, reason)
			}
		}
		return v
	}
	why := map[string]any{"reason": "checked at the provider"}
	attention(0)
	closing(why, 409, "NothingToSettle")
	e.Exec(`UPDATE mock_sessions SET adjustment='Disputed'`)
	x.admin("POST", "/orders/"+oid+"/reconcile", map[string]any{}, 200)
	attention(1)
	closing(why, 409, "AdjustmentPending")
	e.Exec(`UPDATE mock_sessions SET adjustment='DisputeLost'`)
	x.admin("POST", "/orders/"+oid+"/reconcile", map[string]any{}, 200)
	closing(map[string]any{"reason": " "}, 400, "")
	if v := closing(why, 200, ""); v["held"] != false || v["state"] != "Paid" || v["progress"] != "Delivered" {
		t.Fatal(v)
	}
	attention(0)
	if n := e.Count(`SELECT count(*) FROM audit_log WHERE path LIKE '%/close' AND result_status=200 AND target_name=$1 AND request_summary->>'reason'=$2`, oid, why["reason"]); n != 1 {
		t.Fatalf("%d audit records of the settlement", n)
	}

	// A restored control plane: turning a switch does not end the
	// protection, ending it turns no switch on.
	settings := map[string]any{"payments": true, "sales": true, "cleanup": false, "confirm": "payments"}
	e.Exec(pg.HoldCommerce)
	if v := x.admin("PUT", "/payments/settings", settings, 409)["error"].(map[string]any)["details"].(map[string]any); v["reason"] != "RecoveryActive" {
		t.Fatal(v)
	}
	x.admin("POST", "/payments/end-recovery", map[string]any{"reason": "compared", "confirm": "payments"}, 400)
	if v := x.admin("POST", "/payments/end-recovery", map[string]any{"reason": "compared", "confirm": "recovery"}, 200); v["recovery"] != false || v["payments"] != false || v["cleanup"] != false {
		t.Fatal(v)
	}
	e.Exec(`UPDATE commerce_settings SET cleanup_off='ScanGap'`)
	if v := x.admin("GET", "/status/brief", nil, 200)["portal"].(map[string]any); v["cleanupOff"] != "ScanGap" {
		t.Fatal(v)
	}
	if v := x.admin("PUT", "/payments/settings", settings, 200); v["payments"] != true || v["cleanupOff"] != nil {
		t.Fatal(v)
	}
	x.admin("POST", "/orders/"+oid+"/hold", map[string]any{"reason": "too late"}, 409)

	// Not while there is an environment, whatever happens to it.
	x.user("DELETE", "/me", leave, 409, "Conflict/OwnsTenants")
	x.admin("DELETE", "/tenants/"+id+"?grace=3600&confirm="+id, nil, 200)
	if v := x.user("GET", env, nil, 200, ""); v["state"] != "Closing" || v["deleteAfter"] == nil {
		t.Fatalf("%v", v)
	}
	x.user("DELETE", "/me", leave, 409, "Conflict/OwnsTenants")
	e.Advance(2 * time.Hour)
	if err := e.Tenants.ExpireDeletions(e.Ctx); err != nil {
		t.Fatal(err)
	}
	if v := x.user("GET", env, nil, 200, ""); v["state"] != "Deleting" {
		t.Fatalf("%v", v)
	}
	x.user("POST", "/reauth", map[string]any{"password": password}, 200, "")
	x.user("DELETE", "/me", leave, 409, "Conflict/OwnsTenants")
	e.Deliver(host)
	e.ReportTenant(id, ctltest.Report{Phase: resources.TenantDeleted})
	x.user("GET", env, nil, 404, "NotFound")
	if err := e.Status.OnPurged(e.Ctx, host, resources.KindTenant, id); err != nil {
		t.Fatal(err)
	}

	// Leave.
	e.Exec(`INSERT INTO announcements (id, title, body, starts_at, created_at, updated_at) VALUES ('ann_1', 't', 'b', now(), now(), now())`)
	e.Exec(`INSERT INTO mail_outbox (user_id, kind, data, next_at, created_at) VALUES ($1, 'announcement', '{"announcement":"ann_1"}', $2, $2)`, me["id"], e.Now().Add(time.Hour))
	x.user("DELETE", "/me", leave, 204, "")
	x.user("GET", "/me", nil, 401, "Unauthorized")
	for what, n := range map[string]int{
		"accounts":                  e.Count(`SELECT count(*) FROM users`),
		"sessions":                  e.Count(`SELECT count(*) FROM user_sessions`),
		"mails waiting":             e.Count(`SELECT count(*) FROM mail_outbox`),
		"requests with their words": e.Count(`SELECT count(*) FROM environment_requests WHERE user_id IS NOT NULL OR purpose <> ''`),
		"tenants of the account":    e.Count(`SELECT count(*) FROM tenants WHERE owner_user_id IS NOT NULL`),
	} {
		if n != 0 {
			t.Errorf("%d %s left", n, what)
		}
	}
	if n := e.Count(`SELECT count(*) FROM orders WHERE state='Paid' AND user_id IS NULL AND tenant_id=$1`, id); n != 1 {
		t.Errorf("%d orders kept", n)
	}

	// No secret went where it does not belong (06 M14).
	audit := e.Count(`SELECT count(*) FROM audit_log WHERE request_summary::text ~ 'PRIVATE KEY' OR strpos(request_summary::text, $1) > 0`, password)
	body := strings.Split(shown["privateKey"].(string), "\n")[2]
	for _, secret := range []string{password, token[1], body, own} {
		if strings.Contains(log.String(), secret) {
			t.Errorf("%q is in the log", secret)
		}
	}
	if audit != 0 {
		t.Errorf("%d audit records with a secret", audit)
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}
