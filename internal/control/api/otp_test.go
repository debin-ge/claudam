package api

import (
	"encoding/base32"
	"net/url"
	"testing"
	"time"

	"claudam/internal/resources"
)

// The one-time code switch and the authenticator link (03 §4.9, 08 rule
// 8.11 as of 2026-12-20; 06 M12 "一次性码的开关").
func TestOTPSwitch(t *testing.T) {
	x := newSessEnv(t)
	admin := x.e.Keys.Token
	const otpPath = "/api/v1/system/admin-credential/otp"
	const linkPath = "/api/v1/system/admin-credential/otpauth"
	options := func() any {
		t.Helper()
		r := x.doOn(publicHost, "GET", "/api/v1/session/login-options", "", "", nil)
		if r.code != 200 || len(r.body) != 1 {
			t.Fatalf("login-options %d %v", r.code, r.body)
		}
		return r.body["otpRequired"]
	}
	events := func() int {
		return x.count(`SELECT count(*) FROM events WHERE code = $1 AND level = 'Warning'`, resources.EvCPLoginOTPChanged)
	}

	// Nothing set: the code is on, and the switch has nothing to switch.
	if options() != true {
		t.Fatal("login-options before anything is set")
	}
	if r := x.do("PUT", otpPath, admin, `{"required":false,"confirm":"otp"}`, jsonCT); r.code != 409 || r.errCode() != resources.CodeConflict {
		t.Fatalf("switch before the credential %d %v", r.code, r.body)
	}
	x.setCredential()
	if options() != true {
		t.Fatal("login-options after the credential is set")
	}

	tok := x.loginOK("")
	other := x.loginOK("")
	ro := x.loginOK("read")

	// The body: required is a boolean, confirm is "otp".
	for _, bad := range []struct{ body, code string }{
		{`{"required":false}`, resources.CodeSchemaMissingField},
		{`{"required":false,"confirm":"yes"}`, resources.CodeConfirmationRequired},
		{`{"confirm":"otp"}`, resources.CodeSchemaMissingField},
		{`{"required":"no","confirm":"otp"}`, resources.CodeSchemaInvalidValue},
	} {
		if r := x.do("PUT", otpPath, tok, bad.body, jsonCT); r.code != 400 || r.errCode() != bad.code {
			t.Fatalf("%s: %d %v", bad.body, r.code, r.body)
		}
	}
	// A read session: neither the switch nor the link.
	if r := x.do("PUT", otpPath, ro, `{"required":false,"confirm":"otp"}`, jsonCT); r.code != 403 || r.reason() != "ReadScope" {
		t.Fatalf("read session switches: %d %v", r.code, r.body)
	}
	if r := x.do("GET", linkPath, ro, "", nil); r.code != 403 || r.reason() != "ReadScope" {
		t.Fatalf("read session reads the link: %d %v", r.code, r.body)
	}

	// The link: tier 2 with reauthentication, like the root password.
	r := x.do("GET", linkPath, tok, "", nil)
	link, _ := r.body["otpauthUri"].(string)
	u, err := url.Parse(link)
	if r.code != 200 || len(r.body) != 1 || err != nil {
		t.Fatalf("link %d %v", r.code, r.body)
	}
	secret, _ := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(u.Query().Get("secret"))
	if string(secret) != string(x.secret) {
		t.Fatal("the link is not the authenticator in use")
	}
	if x.count(`SELECT count(*) FROM audit_log WHERE path = $1 AND request_summary = '{"otpauth":"read"}' AND result_status = 200 AND actor LIKE 'session:%' AND source = 'local'`, linkPath) != 1 {
		t.Fatal("reading the link is not audited")
	}
	x.noTokens(u.Query().Get("secret"))

	// Past 5 minutes the link and the switch want a fresh code.
	x.advance(6*time.Minute, 6*time.Minute)
	if r := x.do("GET", linkPath, tok, "", nil); r.code != 403 || r.reason() != "ReauthRequired" {
		t.Fatalf("stale link %d %v", r.code, r.body)
	}
	if r := x.do("PUT", otpPath, tok, `{"required":false,"confirm":"otp"}`, jsonCT); r.code != 403 || r.reason() != "ReauthRequired" {
		t.Fatalf("stale switch %d %v", r.code, r.body)
	}
	if r := x.do("POST", "/api/v1/session/reauth", tok, `{"code":"`+x.code()+`"}`, jsonCT); r.code != 200 {
		t.Fatalf("reauth %d %v", r.code, r.body)
	}
	// Unchanged: nothing revoked, no event.
	if r := x.do("PUT", otpPath, tok, `{"required":true,"confirm":"otp"}`, jsonCT); r.code != 200 || r.body["otpRequired"] != true || r.body["revokedSessions"] != float64(0) {
		t.Fatalf("unchanged %d %v", r.code, r.body)
	}
	if events() != 0 {
		t.Fatal("an unchanged switch made an event")
	}

	// Off: every other session ends, this one stays; one Warning event.
	r = x.do("PUT", otpPath, tok, `{"required":false,"confirm":"otp"}`, jsonCT)
	if r.code != 200 || r.body["otpRequired"] != false || r.body["revokedSessions"] != float64(2) {
		t.Fatalf("off %d %v", r.code, r.body)
	}
	if events() != 1 || x.count(`SELECT count(*) FROM audit_log WHERE path = $1 AND request_summary = '{"result":"ok","required":false}'`, otpPath) != 1 {
		t.Fatal("turning it off is not recorded")
	}
	for _, gone := range []string{other, ro} {
		if r := x.do("GET", "/api/v1/status", gone, "", nil); r.code != 401 {
			t.Fatalf("another session after the switch %d", r.code)
		}
	}
	if r := x.do("GET", "/api/v1/status", tok, "", nil); r.code != 200 {
		t.Fatalf("the switching session %d", r.code)
	}
	if options() != false {
		t.Fatal("login-options while off")
	}
	if g := x.do("GET", "/api/v1/system/admin-credential", tok, "", nil); g.body["otpRequired"] != false {
		t.Fatalf("state while off %v", g.body)
	}

	// While off: the password alone logs in, a code is not looked at; a
	// wrong password is still refused and counted.
	for _, body := range []string{`{"password":"` + x.password + `"}`, loginBody(x.password, "000000"), loginBody(x.password, "")} {
		if r := x.login(body); r.code != 200 {
			t.Fatalf("login while off %d %v", r.code, r.body)
		}
	}
	if r := x.login(`{"password":"wrong-password-123"}`); r.code != 401 {
		t.Fatalf("wrong password while off %d", r.code)
	}
	// No reauthentication: the routes that want one reach their handlers
	// long after the login; reauth itself has nothing to take.
	x.advance(20*time.Minute, 20*time.Minute)
	if r := x.do("GET", "/api/v1/tenants/cc0001/credentials?confirm=cc0001", tok, "", nil); r.code != 404 {
		t.Fatalf("root password while off %d %v", r.code, r.body)
	}
	if r := x.do("POST", "/api/v1/hosts/nope/actions/reboot", tok, `{"confirm":"nope"}`, jsonCT); r.code != 404 {
		t.Fatalf("tier 3 while off %d %v", r.code, r.body)
	}
	if r := x.do("POST", "/api/v1/session/reauth", tok, `{"code":"`+x.code()+`"}`, jsonCT); r.code != 409 {
		t.Fatalf("reauth while off %d %v", r.code, r.body)
	}
	if r := x.do("GET", linkPath, tok, "", nil); r.code != 409 {
		t.Fatalf("link while off %d %v", r.code, r.body)
	}

	// On again, by the admin token (the deployer): every session ends,
	// the same authenticator works, a missing code is a wrong one.
	if r := x.do("PUT", otpPath, admin, `{"required":true,"confirm":"otp"}`, jsonCT); r.code != 200 || r.body["otpRequired"] != true {
		t.Fatalf("on %d %v", r.code, r.body)
	}
	if events() != 2 {
		t.Fatal("turning it on made no event")
	}
	if r := x.do("GET", "/api/v1/status", tok, "", nil); r.code != 401 {
		t.Fatalf("a session after the admin token switched %d", r.code)
	}
	if r := x.login(`{"password":"` + x.password + `"}`); r.code != 401 {
		t.Fatalf("login without a code while on %d", r.code)
	}
	tok = x.loginOK("")
	x.advance(6*time.Minute, 6*time.Minute)
	if r := x.do("GET", "/api/v1/tenants/cc0001/credentials?confirm=cc0001", tok, "", nil); r.code != 403 || r.reason() != "ReauthRequired" {
		t.Fatalf("root password while on again %d %v", r.code, r.body)
	}
	x.noTokens(x.password)
}
