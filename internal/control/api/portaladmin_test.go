package api_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"claudam/internal/control/api"
	"claudam/internal/control/ctltest"
	"claudam/internal/control/googleid"
	"claudam/internal/control/mailer"
	"claudam/internal/control/portalcfg"
	"claudam/test/fakegoogle"
	"claudam/test/fakesmtp"
)

const (
	mailPath         = "/api/v1/system/mail"
	registrationPath = "/api/v1/system/registration"
)

// The SMTP account: write-only password, audited without it, kept only for
// the same login on the same server, tested without being stored (03
// §4.13).
func TestPortalMailRoutes(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	smtp := fakesmtp.New(t, mailer.SecurityTLS)
	settings := &portalcfg.Settings{DB: e.DB, Vault: e.Keys.Master, Sender: &mailer.Sender{Roots: smtp.Roots}}
	srv := httptest.NewServer(api.New(&api.Server{DB: e.DB, Keys: e.Keys, PortalSettings: settings}).Handler())
	t.Cleanup(srv.Close)
	c := &client{t: t, srv: srv, tok: e.Keys.Token}
	body := func(change map[string]any) string {
		m := map[string]any{"host": "127.0.0.1", "port": smtp.Port, "security": "tls", "username": fakesmtp.Username, "password": fakesmtp.Password,
			"from": "no-reply" + "@claudam.example", "fromName": "claudam"}
		for k, v := range change {
			if v == nil {
				delete(m, k)
			} else {
				m[k] = v
			}
		}
		b, _ := json.Marshal(m)
		return string(b)
	}
	to := "owner" + "@example.com"

	if code, out := c.do("GET", mailPath, "", nil); code != 200 || out != nil {
		t.Fatalf("unconfigured %d %v", code, out)
	}
	if code, _ := c.do("PUT", mailPath, body(map[string]any{"password": nil}), nil); code != 400 {
		t.Fatalf("no password the first time: %d", code)
	}
	for name, change := range map[string]map[string]any{
		"port 25": {"port": 25}, "port 0": {"port": 0}, "plain": {"security": "none"}, "host with a port": {"host": "smtp.example.com:465"},
		"url": {"host": "https://smtp.example.com"}, "empty host": {"host": ""}, "from with a name": {"from": "A <" + to + ">"},
		"name with a line break": {"fromName": "a\r\nBcc: " + to}, "empty password": {"password": ""}, "no user": {"username": ""},
		"password with a line break": {"password": "a\nb"}, "unknown field": {"extra": 1},
	} {
		if code, out := c.do("PUT", mailPath, body(change), nil); code != 400 {
			t.Errorf("%s: %d %v", name, code, out)
		}
	}

	// The test sends and stores nothing.
	test := func(change map[string]any) (int, map[string]any) {
		m := map[string]any{"to": to}
		for k, v := range change {
			m[k] = v
		}
		return c.do("POST", mailPath+"/test", body(m), nil)
	}
	if code, out := test(nil); code != 200 || out["result"] != "ok" || len(smtp.Take()) != 1 {
		t.Fatalf("test %d %v", code, out)
	}
	if code, out := test(map[string]any{"password": "wrong"}); code != 200 || out["result"] != "AuthFailed" || out["code"] != 535.0 {
		t.Fatalf("test with a wrong password %d %v", code, out)
	}
	if code, _ := test(map[string]any{"to": "a" + "@example.com, " + to}); code != 400 {
		t.Fatalf("test to two addresses %d", code)
	}
	if code, out := c.do("GET", mailPath, "", nil); code != 200 || out != nil {
		t.Fatalf("the test stored something: %d %v", code, out)
	}

	code, out := c.do("PUT", mailPath, body(nil), nil)
	if code != 200 || out["passwordSet"] != true || out["host"] != "127.0.0.1" || out["password"] != nil {
		t.Fatalf("PUT %d %v", code, out)
	}
	if code, out := c.do("PUT", mailPath, body(map[string]any{"password": nil, "fromName": "平台"}), nil); code != 200 || out["fromName"] != "平台" {
		t.Fatalf("PUT keeping the password %d %v", code, out)
	}
	if err := settings.Send(t.Context(), mailer.Mail{To: to, Subject: "s", Text: "t"}); err != nil || len(smtp.Take()) != 1 {
		t.Fatalf("sending with the stored account: %v", err)
	}
	if code, out := test(map[string]any{"password": nil}); code != 200 || out["result"] != "ok" {
		t.Fatalf("test with the stored password %d %v", code, out)
	}
	// Another server or user name must not get the stored password.
	for _, change := range []map[string]any{{"password": nil, "host": "localhost"}, {"password": nil, "username": "someone"}} {
		if code, _ := c.do("PUT", mailPath, body(change), nil); code != 400 {
			t.Errorf("PUT %v: %d", change, code)
		}
		if code, _ := test(change); code != 400 {
			t.Errorf("test %v: %d", change, code)
		}
	}
	if auditHolds(t, e, fakesmtp.Password) {
		t.Error("the password is in the audit log")
	}
	var plain bool
	if err := e.DB.Pool.QueryRow(e.Ctx, `SELECT strpos(p::text, $1) > 0 OR strpos(p::text, encode($2::bytea, 'hex')) > 0 FROM portal_settings p`,
		fakesmtp.Password, []byte(fakesmtp.Password)).Scan(&plain); err != nil || plain {
		t.Errorf("the password is readable in the database: %v %v", plain, err)
	}

	reason := "restored from backup"
	if err := e.DB.SetReadOnly(e.Ctx, &reason); err != nil {
		t.Fatal(err)
	}
	for _, r := range [][2]string{{"PUT", mailPath}, {"DELETE", mailPath + "?confirm=mail"}, {"PUT", registrationPath}} {
		if code, out := c.do(r[0], r[1], body(nil), nil); code != 503 || !strings.Contains(fmt.Sprint(out), "ReadOnly") {
			t.Errorf("read-only %s %s: %d %v", r[0], r[1], code, out)
		}
	}
	if err := e.DB.SetReadOnly(e.Ctx, nil); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]int{mailPath: 400, mailPath + "?confirm=smtp": 400} {
		if code, _ := c.do("DELETE", path, "", nil); code != want {
			t.Errorf("DELETE %s: %d", path, code)
		}
	}
	for _, want := range []int{200, 404} {
		if code, _ := c.do("DELETE", mailPath+"?confirm=mail", "", nil); code != want {
			t.Errorf("DELETE: %d, want %d", code, want)
		}
	}
	if err := settings.Send(t.Context(), mailer.Mail{To: to, Subject: "s", Text: "t"}); err != mailer.ErrNotConfigured {
		t.Errorf("sending without an account: %v", err)
	}
}

func TestRegistrationRoutes(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	settings := &portalcfg.Settings{DB: e.DB, Vault: e.Keys.Master, Sender: &mailer.Sender{}}
	srv := httptest.NewServer(api.New(&api.Server{DB: e.DB, Keys: e.Keys, PortalSettings: settings}).Handler())
	t.Cleanup(srv.Close)
	c := &client{t: t, srv: srv, tok: e.Keys.Token}
	want := func(method, body string, code int, open, pilot any) {
		t.Helper()
		got, out := c.do(method, registrationPath, body, nil)
		if got != code || (code == 200 && (out["open"] != open || out["pilotEnabled"] != pilot)) || (code == 409 && !strings.Contains(fmt.Sprint(out), "NotAvailable")) {
			t.Fatalf("%s %s: %d %v", method, body, got, out)
		}
	}
	want("GET", "", 200, false, false)
	want("PUT", `{"open":true}`, 200, true, false)
	want("PUT", `{"open":true}`, 200, true, false)
	want("GET", "", 200, true, false)
	want("PUT", `{}`, 400, nil, nil)

	// A trial closes it to everybody else, whether or not its list is
	// usable.
	settings.PilotConfigured = true
	want("GET", "", 200, false, false)
	settings.PilotEnabled = true
	want("GET", "", 200, false, true)
	want("PUT", `{"open":true}`, 409, nil, nil)
	want("PUT", `{"open":false}`, 200, false, true)
	settings.PilotConfigured, settings.PilotEnabled = false, false
	want("GET", "", 200, false, false)
}

// The Google client: write-only secret, kept only for the same client; the
// callback address is shown so the operator can register it (09 §16.4).
func TestGoogleLoginRoutes(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	google := fakegoogle.New(t, time.Now)
	settings := &portalcfg.Settings{DB: e.DB, Vault: e.Keys.Master, RedirectURI: "https://claudam.example/callback",
		Google: googleid.Endpoints{Auth: google.AuthURL(), Token: google.TokenURL()}}
	srv := httptest.NewServer(api.New(&api.Server{DB: e.DB, Keys: e.Keys, PortalSettings: settings}).Handler())
	t.Cleanup(srv.Close)
	c := &client{t: t, srv: srv, tok: e.Keys.Token}
	path := strings.TrimSuffix(mailPath, "mail") + "google-login"
	shows := func(when string, id any, set bool) {
		t.Helper()
		code, out := c.do("GET", path, "", nil)
		if code != 200 || out["clientId"] != id || out["secretSet"] != set || out["redirectUri"] != settings.RedirectURI || len(out) != 3 {
			t.Fatalf("%s: %d %v", when, code, out)
		}
	}
	put := func(id string, secret any) int {
		t.Helper()
		m := map[string]any{"clientId": id}
		if secret != nil {
			m["clientSecret"] = secret
		}
		b, _ := json.Marshal(m)
		code, out := c.do("PUT", path, string(b), nil)
		if strings.Contains(fmt.Sprint(out), fakegoogle.ClientSecret) {
			t.Errorf("the answer has the secret: %v", out)
		}
		return code
	}
	g := portalcfg.GoogleClient{Settings: settings}
	exchange := func(clientID string) error {
		u := google.SignIn(g.URL(googleid.Request{ClientID: fakegoogle.ClientID, RedirectURI: settings.RedirectURI, State: strings.Repeat("s", 43),
			Nonce: strings.Repeat("n", 43), Verifier: "v"}), map[string]any{"sub": "1"})
		_, err := g.Exchange(t.Context(), googleid.Grant{ClientID: clientID, RedirectURI: settings.RedirectURI, Code: u.Query().Get("code"), Verifier: "v"})
		return err
	}

	shows("unconfigured", nil, false)
	if id, err := g.ClientID(t.Context()); id != "" || err != nil {
		t.Fatalf("%q %v", id, err)
	}
	if err := exchange(fakegoogle.ClientID); !errors.Is(err, googleid.ErrNotConfigured) {
		t.Fatal(err)
	}
	for name, code := range map[string]int{
		"no secret the first time": put(fakegoogle.ClientID, nil), "empty secret": put(fakegoogle.ClientID, ""), "secret with a space": put(fakegoogle.ClientID, "a b"),
		"empty client": put("", "x"), "client with a slash": put("https://example.com", "x"), "secret of another type": put(fakegoogle.ClientID, 1),
	} {
		if code != 400 {
			t.Errorf("%s: %d", name, code)
		}
	}
	shows("after refusals", nil, false)
	if code := put(fakegoogle.ClientID, fakegoogle.ClientSecret); code != 200 {
		t.Fatal(code)
	}
	shows("saved", fakegoogle.ClientID, true)
	if err := exchange(fakegoogle.ClientID); err != nil {
		t.Fatal(err)
	}
	// A login that started with another client ends.
	if err := exchange("another"); !errors.Is(err, googleid.ErrNotConfigured) {
		t.Fatal(err)
	}
	if code := put(fakegoogle.ClientID, nil); code != 200 {
		t.Fatalf("saving again without the secret: %d", code)
	}
	if code := put("another", nil); code != 400 {
		t.Fatalf("another client with the old secret: %d", code)
	}
	if err := exchange(fakegoogle.ClientID); err != nil {
		t.Fatal(err)
	}

	var audit string
	if err := e.DB.Pool.QueryRow(t.Context(), `SELECT string_agg(to_jsonb(a)::text, ' ') FROM audit_log a WHERE path LIKE '%google-login'`).Scan(&audit); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(audit, fakegoogle.ClientID) || strings.Contains(audit, fakegoogle.ClientSecret) {
		t.Errorf("audit %s", audit)
	}

	if code, _ := c.do("DELETE", path, "", nil); code != 400 {
		t.Fatalf("delete without confirm %d", code)
	}
	if code, _ := c.do("DELETE", path+"?confirm=google-login", "", nil); code != 200 {
		t.Fatalf("delete %d", code)
	}
	shows("deleted", nil, false)
	if code, _ := c.do("DELETE", path+"?confirm=google-login", "", nil); code != 404 {
		t.Fatalf("second delete %d", code)
	}
}
