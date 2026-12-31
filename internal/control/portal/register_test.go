package portal

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"claudam/internal/control/mailer"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
	"claudam/test/fakesmtp"
)

// post is a fake Mailer: it keeps the mails, or fails.
type post struct {
	sent []mailer.Mail
	fail error
}

func (p *post) Send(_ context.Context, m mailer.Mail) error {
	if p.fail != nil {
		return p.fail
	}
	p.sent = append(p.sent, m)
	return nil
}

// withMail configures mail and registration and serves the portal again.
func (x *env) withMail(open bool) *post {
	x.t.Helper()
	p := &post{}
	x.mail = p
	x.exec(`UPDATE portal_settings SET smtp_host = 'smtp.claudam.example', registration_open = $1`, open)
	x.start()
	return p
}

// take sends what is due and returns the mails sent since the last call.
func (x *env) take(p *post) []mailer.Mail {
	x.t.Helper()
	x.s.deliver(x.e.Ctx)
	m := p.sent
	p.sent = nil
	return m
}

var linkRe = regexp.MustCompile(`https://claudam\.example(/[a-z/]+)#([A-Za-z0-9_-]{43})\n`)

// link takes the token out of the only mail.
func link(t testing.TB, mails []mailer.Mail, to, page string) string {
	t.Helper()
	if len(mails) != 1 || mails[0].To != to {
		t.Fatalf("mails %+v, want one to %s", mails, to)
	}
	m := linkRe.FindStringSubmatch(mails[0].Text)
	if m == nil || m[1] != page {
		t.Fatalf("no link to %s in %q", page, mails[0].Text)
	}
	return m[2]
}

func (b *browser) register(email string) *answer {
	b.x.t.Helper()
	return b.do("POST", "/registrations", map[string]any{"email": email, "termsVersion": TermsVersion})
}

func (b *browser) complete(what, token, password string) *answer {
	b.x.t.Helper()
	return b.do("POST", "/"+what+"/complete", map[string]any{"token": token, "password": password})
}

const newPassword = "another long password"

func TestRegister(t *testing.T) {
	x := newEnv(t)
	p := x.withMail(true)
	b := x.browser()
	if o := b.do("GET", "/options", nil).want(200, "", "").object(); o["registrationOpen"] != true || o["emailEnabled"] != true || o["pilotEnabled"] != false {
		t.Fatalf("options %v", o)
	} else if v, ok := o["contact"]; !ok || v != nil {
		t.Fatalf("contact %v without a setting", v)
	}
	x.s.Contact = "help" + "@example.com"
	if o := b.do("GET", "/options", nil).object(); o["contact"] != x.s.Contact {
		t.Fatalf("contact %v", o["contact"])
	}
	b.register("Bob@Example.com").want(202, "", "")
	token := link(t, x.take(p), "Bob@Example.com", "/register/complete")
	if n := x.count(`SELECT count(*) FROM users`); n != 0 {
		t.Fatalf("%d accounts before the link was used", n)
	}

	// A refused password leaves the link working.
	b.complete("registrations", token, "short").field("password")
	b.complete("registrations", "wrong"+token[5:], newPassword).field("token")
	u := b.complete("registrations", token, newPassword).want(201, "", "").object()["user"].(map[string]any)
	if u["email"] != "Bob@Example.com" || u["hasPassword"] != true || u["termsVersion"] != TermsVersion || u["tenantLimit"] != 1.0 {
		t.Fatalf("user %v", u)
	}
	if me := b.do("GET", "/me", nil).want(200, "", "").object(); me["id"] != u["id"] {
		t.Fatalf("logged in as %v", me)
	}
	b.complete("registrations", token, newPassword).field("token")
	x.browser().logIn("bob@example.com", newPassword)
	if n := x.count(`SELECT count(*) FROM audit_log WHERE actor = $1 AND path LIKE '%/registrations/complete' AND result_status = 201`,
		Actor(u["id"].(string))); n != 1 {
		t.Errorf("%d audit records of the new account", n)
	}
	x.nowhere(token, newPassword)
}

// The forms answer the same and set off one mail each, account or not.
func TestFormsDoNotTell(t *testing.T) {
	x := newEnv(t)
	p := x.withMail(true)
	x.addUser(alice, password)
	x.addUser("disabled@example.com", password)
	x.exec(`UPDATE users SET disabled_at = now() WHERE email = 'disabled@example.com'`)
	for _, form := range []string{"/registrations", "/password-resets"} {
		var first string
		subjects := map[string]bool{}
		for _, email := range []string{alice, "nobody@example.com", "disabled@example.com"} {
			body := map[string]any{"email": email}
			if form == "/registrations" {
				body["termsVersion"] = TermsVersion
			}
			a := x.browser().do("POST", form, body).want(202, "", "")
			got := fmt.Sprint(a.status, a.header, string(a.body))
			if first == "" {
				first = got
			} else if got != first {
				t.Errorf("%s for %s: %s, before %s", form, email, got, first)
			}
			mails := x.take(p)
			if len(mails) != 1 || mails[0].To != email {
				t.Fatalf("%s for %s: mails %+v", form, email, mails)
			}
			subjects[mails[0].Subject] = true
			if email != alice && form == "/password-resets" && linkRe.MatchString(mails[0].Text) {
				t.Errorf("a link to set a password went to %s", email)
			}
		}
		if len(subjects) < 2 {
			t.Errorf("%s: subjects %v", form, subjects)
		}
	}
	if n := x.count(`SELECT count(*) FROM audit_log WHERE request_summary::text LIKE '%example.com%'`); n != 0 {
		t.Errorf("%d audit records hold an address", n)
	}
}

func TestLinksEnd(t *testing.T) {
	x := newEnv(t)
	p := x.withMail(true)
	b := x.browser()

	b.register("a@example.com").want(202, "", "")
	late := link(t, x.take(p), "a@example.com", "/register/complete")
	x.advance(linkLife - time.Second)
	x.setBack(time.Hour)
	b.complete("registrations", late, "short").field("password")
	x.advance(time.Second)
	b.complete("registrations", late, newPassword).field("token")

	b.register("a@example.com").want(202, "", "")
	before := link(t, x.take(p), "a@example.com", "/register/complete")
	x.start()
	b.complete("registrations", before, newPassword).field("token")

	// Two links, one account: the second link has nothing left to do.
	b.register("a@example.com").want(202, "", "")
	one := link(t, x.take(p), "a@example.com", "/register/complete")
	other := x.browser()
	other.source = "198.51.100.8"
	other.register("a@example.com").want(202, "", "")
	two := link(t, x.take(p), "a@example.com", "/register/complete")
	b.complete("registrations", one, newPassword).want(201, "", "")
	other.complete("registrations", two, newPassword).field("token")

	// A registration link does not reset a password, nor the other way.
	other.do("POST", "/password-resets", map[string]any{"email": "a@example.com"}).want(202, "", "")
	x.advance(time.Hour)
	other.do("POST", "/password-resets", map[string]any{"email": "a@example.com"}).want(202, "", "")
	r := link(t, x.take(p), "a@example.com", "/reset")
	other.complete("registrations", r, newPassword).field("token")
	other.complete("password-resets", r, newPassword).want(204, "", "")
	if n := x.count(`SELECT count(*) FROM users`); n != 1 {
		t.Errorf("%d accounts", n)
	}
}

// Closing registration also stops links mailed before (03 §4.12), and so
// does a change of the terms.
func TestRegistrationCloses(t *testing.T) {
	x := newEnv(t)
	p := x.withMail(true)
	b := x.browser()
	b.register("a@example.com").want(202, "", "")
	token := link(t, x.take(p), "a@example.com", "/register/complete")
	x.exec(`UPDATE portal_settings SET registration_open = false`)
	b.complete("registrations", token, newPassword).want(409, "Conflict", "RegistrationClosed")
	b.register("a@example.com").want(409, "Conflict", "RegistrationClosed")
	x.exec(`UPDATE portal_settings SET registration_open = true`)
	b.do("POST", "/registrations", map[string]any{"email": "a@example.com", "termsVersion": "2020-01-01"}).field("termsVersion")
	x.s.registrations.put("old terms", registration{email: "a@example.com", termsVersion: "2020-01-01"}, "", x.monotonic())
	b.complete("registrations", "old terms", newPassword).field("token")
	b.do("POST", "/registrations", map[string]any{"email": "not an address", "termsVersion": TermsVersion}).field("email")

	x.readOnly.Store(true)
	b.register("a@example.com").want(503, "ReadOnly", "")
	b.do("POST", "/password-resets", map[string]any{"email": "a@example.com"}).want(503, "ReadOnly", "")
	x.readOnly.Store(false)

	x.exec(`UPDATE portal_settings SET smtp_host = NULL`)
	b.register("a@example.com").want(409, "Conflict", "NotAvailable")
	b.do("POST", "/password-resets", map[string]any{"email": "a@example.com"}).want(409, "Conflict", "NotAvailable")
	if n := x.count(`SELECT count(*) FROM users`); n != 0 {
		t.Errorf("%d accounts", n)
	}
	if m := x.take(p); len(m) != 0 {
		t.Errorf("mails %+v", m)
	}
}

// During a restricted trial only the listed addresses get a link, and the
// answer does not say which they are (09 §16.3).
func TestPilot(t *testing.T) {
	x := newEnv(t)
	p := x.withMail(false)
	x.pilotOnly, x.pilot = true, []string{"tester@example.com"}
	x.start()
	b := x.browser()
	if o := b.do("GET", "/options", nil).object(); o["registrationOpen"] != false || o["pilotEnabled"] != true {
		t.Fatalf("options %v", o)
	}
	in := b.register("Tester@Example.com").want(202, "", "")
	token := link(t, x.take(p), "Tester@Example.com", "/register/complete")
	out := b.register("stranger@example.com").want(202, "", "")
	if m := x.take(p); len(m) != 0 || fmt.Sprint(in.header, string(in.body)) != fmt.Sprint(out.header, string(out.body)) {
		t.Fatalf("mails %+v; answers %v and %v", m, in, out)
	}
	b.complete("registrations", token, newPassword).want(201, "", "")

	// Even with the switch on, the list decides; and an unusable list lets
	// nobody in, while accounts still log in.
	x.exec(`UPDATE portal_settings SET registration_open = true`)
	x.s.registrations.put("stranger", registration{email: "stranger@example.com", termsVersion: TermsVersion}, "", x.monotonic())
	b.complete("registrations", "stranger", newPassword).want(409, "Conflict", "RegistrationClosed")
	x.pilot = nil
	x.start()
	if o := b.do("GET", "/options", nil).object(); o["registrationOpen"] != false || o["pilotEnabled"] != false {
		t.Fatalf("options with an unusable list %v", o)
	}
	b.register("other@example.com").want(409, "Conflict", "RegistrationClosed")
	x.browser().logIn("tester@example.com", newPassword)
}

func TestParsePilotEmails(t *testing.T) {
	got, err := ParsePilotEmails([]byte("ann@example.com\r\n\n  bob@example.com  \n"))
	if err != nil || fmt.Sprint(got) != "[ann@example.com bob@example.com]" {
		t.Fatalf("%v %v", got, err)
	}
	for _, bad := range []string{"", "\n\n", "ann@example.com\nsecret-person\n", "ann@example.com, bob@example.com", "\xff\xfe", "# comment\nann@example.com",
		strings.Repeat("ann@example.com\n", maxPilotEmails+1), strings.Repeat("x", 100000)} {
		if got, err := ParsePilotEmails([]byte(bad)); err == nil || strings.Contains(err.Error(), "secret-person") {
			t.Errorf("%.40q: %v %v", bad, got, err)
		}
	}
}

func TestPasswordReset(t *testing.T) {
	x := newEnv(t)
	p := x.withMail(false)
	u := x.addUser(alice, password)
	b, elsewhere := x.browser().logIn(alice, password), x.browser().logIn(alice, password)
	stranger := x.browser()
	stranger.source = "203.0.113.50"

	// Someone keeps getting the password wrong: the login is paused, and a
	// reset opens it again (12 §5).
	for i := range accountFailures {
		stranger.source = fmt.Sprintf("203.0.113.%d", 50+i)
		stranger.do("POST", "/session", map[string]any{"email": alice, "password": "wrong password"}).want(401, "Unauthorized", "")
	}
	x.browser().do("POST", "/session", map[string]any{"email": alice, "password": password}).want(429, "RateLimited", "")

	ask := func() string {
		t.Helper()
		stranger.do("POST", "/password-resets", map[string]any{"email": strings.ToUpper(alice)}).want(202, "", "")
		return link(t, x.take(p), alice, "/reset")
	}
	first, second := ask(), ask()
	stranger.complete("password-resets", first, "short").field("password")
	a := stranger.complete("password-resets", first, newPassword).want(204, "", "")
	if len(a.header.Values("Set-Cookie")) != 0 {
		t.Error("the reset logged in")
	}
	b.do("GET", "/me", nil).want(401, "Unauthorized", "")
	elsewhere.do("GET", "/me", nil).want(401, "Unauthorized", "")
	stranger.complete("password-resets", second, "yet another password").field("token")
	x.browser().logIn(alice, newPassword)

	// Disabled between the mail and the click.
	x.advance(time.Hour)
	third := ask()
	x.exec(`UPDATE users SET disabled_at = now() WHERE id = $1`, u.ID)
	stranger.complete("password-resets", third, "yet another password").want(403, "Forbidden", "AccountDisabled")
	x.nowhere(first, second, third, newPassword)
}

// An account made with Google sets its first password this way.
func TestFirstPassword(t *testing.T) {
	x := newEnv(t)
	p := x.withMail(false)
	x.addUser(alice, "")
	b := x.browser()
	b.do("POST", "/password-resets", map[string]any{"email": alice}).want(202, "", "")
	b.complete("password-resets", link(t, x.take(p), alice, "/reset"), newPassword).want(204, "", "")
	b.logIn(alice, newPassword)
}

func TestSetPassword(t *testing.T) {
	x := newEnv(t)
	x.addUser(alice, password)
	b, elsewhere := x.browser().logIn(alice, password), x.browser().logIn(alice, password)
	b.do("PUT", "/me/password", map[string]any{"password": "short"}).field("password")
	b.do("PUT", "/me/password", map[string]any{"password": newPassword}).want(200, "", "")
	b.do("GET", "/me", nil).want(200, "", "")
	elsewhere.do("GET", "/me", nil).want(401, "Unauthorized", "")
	x.browser().do("POST", "/session", map[string]any{"email": alice, "password": password}).want(401, "Unauthorized", "")
	x.advance(VerifyWindow)
	b.do("PUT", "/me/password", map[string]any{"password": password}).want(403, "Forbidden", "ReauthRequired")
	x.nowhere(newPassword)
}

var codeRe = regexp.MustCompile(`\n    ([0-9]{6})\n`)

// login gives a browser a session without a password, as Google does.
func (b *browser) session(u pg.User) *browser {
	b.x.t.Helper()
	tok, _ := randomToken(sessionTokenPrefix)
	id, _ := randomID("")
	now := b.x.now()
	if err := b.x.e.DB.LogIn(b.x.e.Ctx, pg.Login{Session: pg.UserSession{ID: id, TokenSHA256: digest(tok), UserID: u.ID, CreatedAt: now,
		ExpiresAt: now.Add(DefaultSessionMax)}}); err != nil {
		b.x.t.Fatal(err)
	}
	b.cookies["__Host-"+sessionCookie] = tok
	return b
}

// An account without a password proves itself with a mailed code, bound to
// the session that asked (12 §3.6).
func TestReauthCode(t *testing.T) {
	x := newEnv(t)
	p := x.withMail(false)
	u := x.addUser(alice, "")
	b, other := x.browser().session(u), x.browser().session(u)
	verify := func(b *browser, code string) *answer {
		return b.do("POST", "/reauth", map[string]any{"code": code})
	}
	ask := func() string {
		t.Helper()
		b.do("POST", "/reauth/code", nil).want(202, "", "")
		mails := x.take(p)
		if len(mails) != 1 || mails[0].To != alice || codeRe.FindStringSubmatch(mails[0].Text) == nil {
			t.Fatalf("mails %+v", mails)
		}
		return codeRe.FindStringSubmatch(mails[0].Text)[1]
	}
	x.advance(VerifyWindow)
	b.do("PUT", "/me/password", map[string]any{"password": newPassword}).want(403, "Forbidden", "ReauthRequired")
	old := ask()
	code := ask()
	if old != code {
		verify(b, old).want(401, "Unauthorized", "WrongCredential")
	}
	verify(other, code).want(401, "Unauthorized", "WrongCredential")
	x.readOnly.Store(true)
	verify(b, code).want(200, "", "")
	x.readOnly.Store(false)
	verify(b, code).want(401, "Unauthorized", "WrongCredential")
	x.nowhere("验证码 " + code)

	// Five wrong answers end a code; so do ten minutes.
	x.advance(time.Hour)
	x.s.logins = newSourceLocks()
	code = ask()
	wrong := "000000"
	if code == wrong {
		wrong = "000001"
	}
	for i := range codeTries {
		b.source = fmt.Sprintf("203.0.113.%d", i)
		verify(b, wrong).want(401, "Unauthorized", "WrongCredential")
	}
	verify(b, code).want(401, "Unauthorized", "WrongCredential")
	code = ask()
	x.advance(codeLife)
	verify(b, code).want(401, "Unauthorized", "WrongCredential")

	b.do("POST", "/reauth", map[string]any{"code": code, "password": "x"}).field("password")
	b.do("POST", "/reauth", nil).field("password")
	x.exec(`UPDATE portal_settings SET smtp_host = NULL`)
	b.do("POST", "/reauth/code", nil).want(409, "Conflict", "NotAvailable")
	x.exec(`UPDATE portal_settings SET smtp_host = 'x'`)
	x.addUser("bob@example.com", password)
	x.browser().logIn("bob@example.com", password).do("POST", "/reauth/code", nil).want(409, "Conflict", "NotAvailable")
}

func (x *env) askReset(source, email string) *answer {
	b := x.browser()
	b.source = source
	return b.do("POST", "/password-resets", map[string]any{"email": email})
}

// The limits on mails, each at its edge (12 §5).
func TestMailLimits(t *testing.T) {
	x := newEnv(t)
	p := x.withMail(true)
	x.addUser(alice, password)
	n := 0
	source := func() string { n++; return fmt.Sprintf("198.51.%d.%d", n/250, 1+n%250) }

	// Per address: accepted, but not sent, in the same words.
	for range mailsPerAddress {
		x.askReset(source(), alice).want(202, "", "")
	}
	if m := x.take(p); len(m) != mailsPerAddress {
		t.Fatalf("%d mails", len(m))
	}
	x.askReset(source(), strings.ToUpper(alice)).want(202, "", "")
	if m := x.take(p); len(m) != 0 {
		t.Fatalf("mails over the limit of an address: %+v", m)
	}
	for sent := mailsPerAddress; sent < mailsPerAddressDay; {
		x.advance(time.Hour)
		x.askReset(source(), alice).want(202, "", "")
		x.askReset(source(), alice).want(202, "", "")
		x.askReset(source(), alice).want(202, "", "")
		sent += len(x.take(p))
	}
	x.advance(time.Hour)
	x.askReset(source(), alice).want(202, "", "")
	if m := x.take(p); len(m) != 0 {
		t.Fatal("an address got more than its mails for a day")
	}

	// Per source.
	x.advance(25 * time.Hour)
	for i := range mailsPerSource {
		x.askReset("203.0.113.9", fmt.Sprintf("source%d@example.com", i)).want(202, "", "")
	}
	a := x.askReset("203.0.113.9", "last@example.com").want(429, "RateLimited", "")
	if a.header.Get("Retry-After") != "3600" {
		t.Errorf("Retry-After %s", a.header.Get("Retry-After"))
	}
	x.take(p)
}

// Whatever strangers type, 80 mails a day are left for accounts; and at
// 200 it ends for everybody.
func TestMailLimitsForSite(t *testing.T) {
	x := newEnv(t)
	p := x.withMail(true)
	x.addUser(alice, password)
	events := func(limit string) int {
		return x.count(`SELECT count(*) FROM events WHERE code = $1 AND level = 'Warning' AND details->>'limit' = $2`, resources.EvCPMailLimitReached, limit)
	}
	n := 0
	source := func() string { n++; return fmt.Sprintf("198.51.%d.%d", n/250, 1+n%250) }
	form := func(i int) *answer {
		b := x.browser()
		b.source = source()
		return b.register(fmt.Sprintf("form%d@example.com", i))
	}
	for i := range mailsPerForm {
		if i%2 == 0 {
			form(i).want(202, "", "")
		} else {
			x.askReset(source(), fmt.Sprintf("reset%d@example.com", i)).want(202, "", "")
		}
	}
	if m := x.take(p); len(m) != mailsPerForm || events("registration") != 1 {
		t.Fatalf("%d mails, %d events", len(m), events("registration"))
	}
	form(1000).want(429, "RateLimited", "")
	b := x.browser()
	b.source = source()
	b.register(alice).want(429, "RateLimited", "")
	// A reset answers as always, and only the account gets a mail.
	x.askReset(source(), "late@example.com").want(202, "", "")
	x.askReset(source(), alice).want(202, "", "")
	if m := x.take(p); len(m) != 1 || m[0].To != alice {
		t.Fatalf("mails %+v", m)
	}
	for i := mailsPerForm + 1; i < mailsPerSite; i++ {
		email := fmt.Sprintf("user%d@example.com", i)
		x.addUser(email, "")
		x.askReset(source(), email).want(202, "", "")
	}
	if m := x.take(p); len(m) != mailsPerSite-mailsPerForm-1 || events("total") != 1 {
		t.Fatalf("%d mails, %d events", len(m), events("total"))
	}
	for _, email := range []string{alice, "late@example.com"} {
		x.askReset(source(), email).want(429, "RateLimited", "")
	}
	if events("registration") != 1 || events("total") != 1 {
		t.Error("a limit was recorded again")
	}
	x.advance(24 * time.Hour)
	form(2000).want(202, "", "")
}

// A mail with a link is tried three times, never after the link ended, and
// only the first failure in a row is an event, in fixed words.
func TestLetterRetries(t *testing.T) {
	x := newEnv(t)
	p := x.withMail(true)
	failures := func() int { return x.count(`SELECT count(*) FROM events WHERE code = $1`, resources.EvCPMailFailed) }
	p.fail = &mailer.Error{Class: mailer.ClassRefused, Code: 550}
	b := x.browser()
	b.register("a@example.com").want(202, "", "")
	if d := x.s.deliver(x.e.Ctx); d != letterRetries[0] || failures() != 1 {
		t.Fatalf("next try in %v, %d events", d, failures())
	}
	var details string
	if err := x.e.DB.Pool.QueryRow(x.e.Ctx, `SELECT details::text FROM events WHERE code = $1`, resources.EvCPMailFailed).Scan(&details); err != nil ||
		details != `{"code": 550, "class": "Refused"}` {
		t.Fatalf("details %s %v", details, err)
	}
	x.advance(letterRetries[0])
	if d := x.s.deliver(x.e.Ctx); d != letterRetries[1] {
		t.Fatalf("next try in %v", d)
	}
	p.fail = nil
	x.advance(letterRetries[1])
	link(t, x.take(p), "a@example.com", "/register/complete")

	p.fail = errors.New("the stored password does not open")
	b.register("bob@example.com").want(202, "", "")
	for range 3 {
		x.s.deliver(x.e.Ctx)
		x.advance(time.Minute)
	}
	p.fail = nil
	if m := x.take(p); len(m) != 0 || failures() != 2 {
		t.Fatalf("a fourth try, or %d events: %+v", failures(), m)
	}
	b.register("carol@example.com").want(202, "", "")
	x.advance(linkLife)
	if m := x.take(p); len(m) != 0 {
		t.Fatalf("a mail with a dead link: %+v", m)
	}
}

func (x *env) notice(userID, kind string, d pg.NoticeData) {
	x.t.Helper()
	if err := x.e.DB.Tx(x.e.Ctx, func(tx pgx.Tx) error { return pg.QueueNotice(x.e.Ctx, tx, userID, kind, d, x.now()) }); err != nil {
		x.t.Fatal(err)
	}
}

// Notifications are tried after 1, 5 and 30 minutes and then every two
// hours, survive a restart, and are given up after a day (12 §4).
func TestNotices(t *testing.T) {
	x := newEnv(t)
	p := x.withMail(false)
	u := x.addUser(alice, password)
	left := func() int { return x.count(`SELECT count(*) FROM mail_outbox`) }

	x.exec(`INSERT INTO announcements (id, title, body, starts_at, created_at, updated_at) VALUES ('ann_1', '今晚维护', '今晚维护半小时', now(), now(), now())`)
	for _, c := range []struct {
		kind, want string
		data       pg.NoticeData
	}{
		{"RequestsClosed", "原申请已关闭", pg.NoticeData{}},
		{"PaymentReceived", "ord_1", pg.NoticeData{Order: "ord_1"}},
		{pg.NoticeDelivered, "k7m2", pg.NoticeData{Environment: "k7m2"}},
		{pg.NoticeAnnouncement, "今晚维护半小时", pg.NoticeData{Announcement: "ann_1"}},
	} {
		x.notice(u.ID, c.kind, c.data)
		m := x.take(p)
		if len(m) != 1 || m[0].To != alice || m[0].Subject == "" || !strings.Contains(m[0].Text, c.want) || left() != 0 {
			t.Fatalf("%s: %+v, %d left", c.kind, m, left())
		}
	}
	// The announcement was taken back before its mail went out.
	x.notice(u.ID, pg.NoticeAnnouncement, pg.NoticeData{Announcement: "ann_2"})
	if m := x.take(p); len(m) != 0 || left() != 0 {
		t.Fatalf("an announcement that is gone: %+v, %d left", m, left())
	}

	p.fail = &mailer.Error{Class: mailer.ClassUnreachable}
	x.notice(u.ID, pg.NoticeDelivered, pg.NoticeData{Environment: "k7m2"})
	x.take(p)
	for i, d := range []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute, 2 * time.Hour, 2 * time.Hour} {
		x.advance(d - time.Second)
		x.take(p)
		if n := x.count(`SELECT attempts FROM mail_outbox`); n != i+1 {
			t.Fatalf("%d attempts just before number %d", n, i+2)
		}
		if i == 2 {
			x.start()
		}
		x.advance(time.Second)
		x.take(p)
		if n := x.count(`SELECT attempts FROM mail_outbox`); n != i+2 {
			t.Fatalf("%d attempts, want %d", n, i+2)
		}
	}
	x.advance(24*time.Hour - (4*time.Hour + 36*time.Minute) - time.Second)
	x.take(p)
	if left() != 1 {
		t.Fatal("given up too early")
	}
	x.advance(time.Second)
	p.fail = nil
	if m := x.take(p); len(m) != 0 || left() != 0 {
		t.Fatalf("after a day: %+v, %d left", m, left())
	}

	// Without an account to send with they wait; for a disabled user, or
	// when they make no sense, they go.
	x.notice(u.ID, pg.NoticeDelivered, pg.NoticeData{Environment: "k7m2"})
	x.exec(`UPDATE portal_settings SET smtp_host = NULL`)
	x.take(p)
	if left() != 1 {
		t.Fatal("dropped while mail is off")
	}
	x.exec(`UPDATE portal_settings SET smtp_host = 'x'`)
	x.exec(`UPDATE users SET disabled_at = now()`)
	if m := x.take(p); len(m) != 0 || left() != 0 {
		t.Fatalf("to a disabled user: %+v, %d left", m, left())
	}
	x.exec(`UPDATE users SET disabled_at = NULL`)
	x.notice(u.ID, "Nonsense", pg.NoticeData{})
	if m := x.take(p); len(m) != 0 || left() != 0 {
		t.Fatalf("unknown kind: %+v, %d left", m, left())
	}
}

// A term that ran out under the operator's stop has no deadline to name and
// cannot be renewed; once the stop is lifted, the mail names the new one.
func TestNoticesOfStoppedTerm(t *testing.T) {
	x := newEnv(t)
	p := x.withMail(false)
	u := x.addUser(alice, password)
	x.exec(`INSERT INTO products VALUES ('prd_1',1,'x','x',1,500,'USD',true,true,true,1)`)
	x.exec(`INSERT INTO tenants (id, phase, owner_user_id, owner_version, ownership_state) VALUES ('k7m2p3', 'Ready', $1, 1, 'Assigned')`, u.ID)
	x.exec(`INSERT INTO orders (id,user_id,kind,product_id,snapshot,terms_version,request_key,tenant_id,owner_version,state,created_at,expires_at,next_check)
 VALUES ('ord_1',$1,'New','prd_1','{}','1','k','k7m2p3',1,'Paid',now(),now(),now())`, u.ID)
	until := x.now().Add(-time.Hour)
	x.exec(`INSERT INTO tenant_terms (tenant_id,purchase_id,owner_version,state,anchor,months,expires_at,retain_until,previous_power)
 VALUES ('k7m2p3','ord_1',1,'Suspended',$1,1,$1,$1,'Stopped')`, until)
	data := pg.NoticeData{Environment: "k7m2p3", Version: 1}
	x.notice(u.ID, "TermSuspended", data)
	if m := x.take(p); len(m) != 1 || !strings.Contains(m[0].Text, "管理员停机") || strings.Contains(m[0].Text, "销毁") || strings.Contains(m[0].Text, until.UTC().Format(time.RFC3339)) {
		t.Fatalf("%+v", m)
	}
	for _, kind := range []string{"RetentionEnding", "RetentionExtended"} {
		x.notice(u.ID, kind, data)
		if m := x.take(p); len(m) != 0 || x.count(`SELECT count(*) FROM mail_outbox`) != 0 {
			t.Fatalf("%s during the stop: %+v", kind, m)
		}
	}
	// The deletion is on its way: when, and who can still stop it.
	x.s.Contact = "help" + "@claudam.example"
	until = x.now().Add(24 * time.Hour)
	x.exec(`UPDATE tenant_terms SET state='Ending',previous_power='Unmanaged'`)
	x.exec(`UPDATE tenants SET delete_after=$1`, until)
	x.notice(u.ID, "DeletionScheduled", data)
	if m := x.take(p); len(m) != 1 || !strings.Contains(m[0].Text, until.UTC().Format(time.RFC3339)) || !strings.Contains(m[0].Text, x.s.Contact) {
		t.Fatalf("%+v", m)
	}
	x.exec(`UPDATE tenant_terms SET state='Suspended'`)
	x.notice(u.ID, "DeletionScheduled", data)
	if m := x.take(p); len(m) != 0 {
		t.Fatalf("taken back, but still mailed: %+v", m)
	}
	until = x.now().Add(pg.Retention)
	x.exec(`UPDATE tenant_terms SET previous_power='Unmanaged',retain_until=$1`, until)
	x.notice(u.ID, "RetentionExtended", data)
	if m := x.take(p); len(m) != 1 || !strings.Contains(m[0].Text, until.UTC().Format(time.RFC3339)) {
		t.Fatalf("%+v", m)
	}
}

// Run delivers without being asked, over a real connection.
func TestRunSends(t *testing.T) {
	x := newEnv(t)
	srv := fakesmtp.New(t, mailer.SecurityTLS)
	x.withMail(true)
	x.mail = direct{sender: &mailer.Sender{Roots: srv.Roots}, port: srv.Port, roots: srv.Roots}
	x.start()
	ctx, stop := context.WithCancel(x.e.Ctx)
	done := make(chan struct{})
	go func() { x.s.Run(ctx); close(done) }()
	x.browser().register("a@example.com").want(202, "", "")
	for deadline := time.Now().Add(20 * time.Second); len(srv.Mails()) == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no mail")
		}
	}
	stop()
	<-done
	_, subject, text := srv.Mails()[0].Parse(t)
	if subject != "设置密码，完成注册" || !linkRe.MatchString(text) {
		t.Errorf("%q: %q", subject, text)
	}
}

type direct struct {
	sender *mailer.Sender
	port   int
	roots  *x509.CertPool
}

func (d direct) Send(ctx context.Context, m mailer.Mail) error {
	return d.sender.Send(ctx, mailer.Config{Host: "127.0.0.1", Port: d.port, Security: mailer.SecurityTLS, Username: fakesmtp.Username,
		Password: fakesmtp.Password, From: "no-reply@claudam.example"}, m)
}

func TestOneTimeKeepsTheNewest(t *testing.T) {
	o := newOneTime[int](linkLife)
	for i := range oneTimeMax + 5 {
		o.put(fmt.Sprint(i), i, "a", time.Duration(i))
	}
	if len(o.m) != oneTimeMax {
		t.Fatalf("%d entries", len(o.m))
	}
	for i, want := range map[int]bool{0: false, 4: false, 5: true, oneTimeMax + 4: true} {
		if _, ok := o.peek(fmt.Sprint(i), 10_000); ok != want {
			t.Errorf("entry %d there: %v", i, ok)
		}
	}
	c := newCodes()
	for i := range oneTimeMax + 5 {
		if _, err := c.issue(fmt.Sprint(i), codeLife, time.Duration(i)); err != nil {
			t.Fatal(err)
		}
	}
	if len(c.m) != oneTimeMax || c.m["4"] != nil || c.m["5"] == nil {
		t.Errorf("%d codes", len(c.m))
	}
}
