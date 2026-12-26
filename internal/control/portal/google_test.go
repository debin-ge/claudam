package portal

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"claudam/internal/control/googleid"
	"claudam/internal/store/pg"
	"claudam/test/fakegoogle"
)

// client is a GoogleClient that knows its secret.
type client struct{ e googleid.Endpoints }

func (client) ClientID(context.Context) (string, error) { return fakegoogle.ClientID, nil }
func (g client) URL(r googleid.Request) string          { return g.e.URL(r) }
func (g client) Exchange(ctx context.Context, grant googleid.Grant) (string, error) {
	return g.e.Exchange(ctx, grant, fakegoogle.ClientSecret)
}

func (x *env) withGoogle() *fakegoogle.Server {
	x.t.Helper()
	g := fakegoogle.New(x.t, x.now)
	x.google = client{googleid.Endpoints{Auth: g.AuthURL(), Token: g.TokenURL()}}
	x.exec(`UPDATE portal_settings SET google_client_id = $1`, fakegoogle.ClientID)
	x.start()
	return g
}

// person is who is signed in at Google.
func person(sub, email string) map[string]any {
	return map[string]any{"sub": sub, "email": email, "email_verified": true}
}

// toGoogle clicks the button and returns the address the browser goes to.
func (b *browser) toGoogle(purpose string) string {
	b.x.t.Helper()
	return b.do("POST", "/google/start", map[string]any{"purpose": purpose}).want(200, "", "").object()["url"].(string)
}

// back follows Google's redirect to the callback. It comes from another
// site, so the browser leaves out its Strict cookies. It returns the page
// and the word after #google=.
func (b *browser) back(u *url.URL) (page, result string) {
	b.x.t.Helper()
	a := b.do("GET", strings.TrimPrefix(u.Path, Prefix)+"?"+u.RawQuery, nil, func(r *http.Request) {
		r.Header.Del("Cookie")
		if v := b.cookies["__Host-"+oauthCookie]; v != "" {
			r.AddCookie(&http.Cookie{Name: "__Host-" + oauthCookie, Value: v})
		}
	})
	loc := a.header.Get("Location")
	page, result, ok := strings.Cut(strings.TrimPrefix(loc, testOrigin), "#google=")
	if a.status != 303 || !ok || !strings.HasPrefix(loc, testOrigin+"/") || a.header.Get("Referrer-Policy") != "no-referrer" {
		b.x.t.Fatalf("callback %d %v", a.status, a.header)
	}
	return page, result
}

// sign signs in with Google and returns the callback's word.
func (b *browser) sign(g *fakegoogle.Server, who map[string]any) string {
	b.x.t.Helper()
	page, result := b.back(g.SignIn(b.toGoogle("login"), who))
	if page != "/login" {
		b.x.t.Fatalf("back on %s", page)
	}
	return result
}

func (b *browser) finish(body map[string]any) *answer {
	b.x.t.Helper()
	if body == nil {
		body = map[string]any{}
	}
	return b.do("POST", "/google/complete", body)
}

func (x *env) code(p *post, to string) string {
	x.t.Helper()
	mails := x.take(p)
	if len(mails) != 1 || mails[0].To != to || codeRe.FindStringSubmatch(mails[0].Text) == nil {
		x.t.Fatalf("mails %+v, want a code for %s", mails, to)
	}
	return codeRe.FindStringSubmatch(mails[0].Text)[1]
}

func (x *env) users() int { x.t.Helper(); return x.count(`SELECT count(*) FROM users`) }

const gmailUser = "carol" + "@gmail.com"

// A new account with an address Google answers for: terms, then in. The
// next time the subject alone logs in, whatever the address became.
func TestGoogleNewAccount(t *testing.T) {
	x := newEnv(t)
	x.withMail(true)
	g := x.withGoogle()
	b := x.browser()
	if o := b.do("GET", "/options", nil).object(); o["googleEnabled"] != true {
		t.Fatalf("options %v", o)
	}
	b.do("GET", "/google/pending", nil).want(404, "NotFound", "")
	if r := b.sign(g, person("g-1", gmailUser)); r != googleTerms {
		t.Fatal(r)
	}
	if x.users() != 0 || b.cookies["__Host-"+sessionCookie] != "" {
		t.Fatal("something was made before the terms")
	}
	if p := b.do("GET", "/google/pending", nil).want(200, "", "").object(); p["step"] != "terms" || p["email"] != gmailUser || p["codeAvailable"] != false {
		t.Fatalf("pending %v", p)
	}
	b.finish(nil).field("termsVersion")
	b.finish(map[string]any{"termsVersion": "2020-01-01"}).field("termsVersion")
	b.finish(map[string]any{"sendCode": true}).want(409, "Conflict", "NotAvailable")
	x.readOnly.Store(true)
	b.finish(map[string]any{"termsVersion": TermsVersion}).want(503, "ReadOnly", "")
	x.readOnly.Store(false)
	u := b.finish(map[string]any{"termsVersion": TermsVersion}).want(200, "", "").object()["user"].(map[string]any)
	if u["email"] != gmailUser || u["googleLinked"] != true || u["hasPassword"] != false {
		t.Fatalf("user %v", u)
	}
	b.do("GET", "/me", nil).want(200, "", "")
	b.finish(map[string]any{"termsVersion": TermsVersion}).field("pending")

	// Also while the control plane is read-only and registration closed.
	x.exec(`UPDATE portal_settings SET registration_open = false`)
	x.readOnly.Store(true)
	again := x.browser()
	if r := again.sign(g, map[string]any{"sub": "g-1", "email": "new" + "@example.com", "email_verified": false}); r != googleOK {
		t.Fatal(r)
	}
	if me := again.do("GET", "/me", nil).want(200, "", "").object(); me["id"] != u["id"] || me["email"] != gmailUser {
		t.Fatalf("logged in as %v", me)
	}
	if n := x.count(`SELECT count(*) FROM audit_log WHERE actor = $1 AND path LIKE '%/google/callback'`, Actor(u["id"].(string))); n != 1 {
		t.Errorf("%d audit records of the login", n)
	}
	if got := again.texts(); !slices.Equal(got, []string{"用 Google 登录", "用 Google 登录"}) {
		t.Errorf("the activity page says %q", got)
	}
	x.nowhere(append(g.Secrets(), fakegoogle.ClientSecret)...)
}

// An address Google does not answer for is proven by a mailed code first.
func TestGoogleCode(t *testing.T) {
	x := newEnv(t)
	p := x.withMail(true)
	g := x.withGoogle()
	b := x.browser()
	if r := b.sign(g, person("g-2", alice)); r != googleCode {
		t.Fatal(r)
	}
	if m := x.take(p); len(m) != 0 {
		t.Fatalf("the callback mailed %+v", m)
	}
	b.finish(map[string]any{"termsVersion": TermsVersion}).field("code")
	b.finish(map[string]any{"termsVersion": TermsVersion, "code": "123456"}).field("code")
	b.finish(map[string]any{"sendCode": true}).want(202, "", "")
	old := x.code(p, alice)
	b.finish(map[string]any{"sendCode": true}).want(202, "", "")
	code := x.code(p, alice)
	if old != code {
		b.finish(map[string]any{"termsVersion": TermsVersion, "code": old}).field("code")
	}
	b.finish(map[string]any{"code": code}).field("termsVersion")
	if x.users() != 0 {
		t.Fatal("an account without the code")
	}

	// Another browser's sign-in does not take this code.
	other := x.browser()
	other.source = "198.51.100.9"
	if r := other.sign(g, person("g-3", alice)); r != googleCode {
		t.Fatal(r)
	}
	other.finish(map[string]any{"termsVersion": TermsVersion, "code": code}).field("code")
	b.finish(map[string]any{"termsVersion": TermsVersion, "code": code}).want(200, "", "")
	if x.users() != 1 {
		t.Fatalf("%d accounts", x.users())
	}

	// A new code does not make the sign-in last longer.
	late := x.browser()
	late.source = "198.51.100.10"
	if r := late.sign(g, person("g-4", "dave"+"@example.com")); r != googleCode {
		t.Fatal(r)
	}
	x.advance(googleLife - time.Minute)
	late.finish(map[string]any{"sendCode": true}).want(202, "", "")
	code = x.code(p, "dave"+"@example.com")
	x.advance(time.Minute)
	late.finish(map[string]any{"termsVersion": TermsVersion, "code": code}).field("pending")
}

// An address that has an account: the owner proves it, by password or by
// mail, and only then is the Google account linked.
func TestGoogleProve(t *testing.T) {
	x := newEnv(t)
	p := x.withMail(false)
	g := x.withGoogle()
	u := x.addUser(alice, password)
	links := func() int { return x.count(`SELECT count(*) FROM user_identities WHERE user_id = $1`, u.ID) }
	b := x.browser()
	if r := b.sign(g, person("g-1", strings.ToUpper(alice))); r != googleProve || links() != 0 || b.cookies["__Host-"+sessionCookie] != "" {
		t.Fatalf("%s, %d links", r, links())
	}
	if p := b.do("GET", "/google/pending", nil).object(); p["step"] != "prove" || p["email"] != alice || p["passwordAvailable"] != true || p["codeAvailable"] != true {
		t.Fatalf("pending %v", p)
	}
	b.finish(nil).field("password")
	b.finish(map[string]any{"password": password, "code": "1"}).field("password")
	b.finish(map[string]any{"password": "wrong password"}).want(401, "Unauthorized", "")
	b.finish(map[string]any{"password": password}).want(200, "", "")
	if links() != 1 {
		t.Fatal("not linked")
	}
	if r := x.browser().sign(g, person("g-1", alice)); r != googleOK {
		t.Fatal(r)
	}
	// Another Google account with the same address stays out.
	if r := x.browser().sign(g, person("g-other", alice)); r != googleInUse {
		t.Fatal(r)
	}

	// By code; and the password that was right at first no longer is.
	bob := x.addUser("bob"+"@example.com", password)
	b = x.browser()
	b.source = "198.51.100.8"
	if r := b.sign(g, person("g-5", bob.Email)); r != googleProve {
		t.Fatal(r)
	}
	b.finish(map[string]any{"sendCode": true}).want(202, "", "")
	b.finish(map[string]any{"code": x.code(p, bob.Email)}).want(200, "", "")

	// Wrong passwords count for the address, as at the login (12 §5).
	dan := x.addUser("dan"+"@example.com", password)
	for i := range accountFailures {
		b = x.browser()
		b.source = fmt.Sprintf("203.0.113.%d", i+1)
		if i%2 == 0 {
			if r := b.sign(g, person(fmt.Sprintf("g-dan-%d", i), dan.Email)); r != googleProve {
				t.Fatal(r)
			}
			b.finish(map[string]any{"password": "wrong password"}).want(401, "Unauthorized", "")
		} else {
			b.do("POST", "/session", map[string]any{"email": dan.Email, "password": "wrong password"}).want(401, "Unauthorized", "")
		}
	}
	b = x.browser()
	if r := b.sign(g, person("g-dan", dan.Email)); r != googleProve {
		t.Fatal(r)
	}
	b.finish(map[string]any{"password": password}).want(429, "RateLimited", "")
}

// The rows of 12 §3.4 that lead nowhere, and what the user did at Google.
func TestGoogleRefusals(t *testing.T) {
	x := newEnv(t)
	x.withMail(true)
	g := x.withGoogle()
	u := x.addUser(alice, password)
	x.exec(`INSERT INTO user_identities (provider, subject, user_id, created_at) VALUES ('google', 'g-alice', $1, now())`, u.ID)
	want := func(who map[string]any, result string) {
		t.Helper()
		b := x.browser()
		if r := b.sign(g, who); r != result {
			t.Errorf("%v: %s, want %s", who, r, result)
		}
		if b.cookies["__Host-"+sessionCookie] != "" || b.cookies["__Host-"+oauthCookie] != "" {
			t.Errorf("%v: cookies %v", who, b.cookies)
		}
	}
	unverified := person("g-9", gmailUser)
	unverified["email_verified"] = false
	want(unverified, googleUnverified)
	want(map[string]any{"sub": "g-9", "email_verified": true}, googleUnverified)
	want(person("g-9", "two"+"@gmail.com, "+gmailUser), googleUnverified)
	x.exec(`UPDATE users SET disabled_at = now()`)
	want(person("g-alice", alice), googleDisabled)
	x.exec(`DELETE FROM user_identities`)
	want(person("g-alice", alice), googleDisabled)
	x.exec(`UPDATE users SET disabled_at = NULL, password_hash = NULL`)
	x.exec(`UPDATE portal_settings SET smtp_host = NULL`)
	want(person("g-alice", alice), googleNoMail)
	want(person("g-9", "bob"+"@example.com"), googleNoMail)
	x.exec(`UPDATE portal_settings SET registration_open = false`)
	want(person("g-9", gmailUser), googleClosed)
	want(person("g-9", "bob"+"@example.com"), googleClosed)

	for query, result := range map[string]string{"error=access_denied": googleCancelled, "error=server_error": googleFailed, "": googleFailed} {
		b := x.browser()
		to, _ := url.Parse(b.toGoogle("login"))
		q := "state=" + to.Query().Get("state") + "&" + query
		if _, r := b.back(&url.URL{Path: Prefix + callbackPath, RawQuery: q}); r != result {
			t.Errorf("%s: %s", query, r)
		}
	}
	if x.users() != 1 {
		t.Errorf("%d accounts", x.users())
	}
	x.exec(`UPDATE portal_settings SET google_client_id = NULL`)
	x.google = nil
	x.start()
	x.browser().do("POST", "/google/start", map[string]any{"purpose": "login"}).want(409, "Conflict", "NotAvailable")
	x.browser().do("POST", "/google/start", map[string]any{"purpose": "other"}).field("purpose")
}

// Every way a callback can be wrong ends without a login or an account.
func TestGoogleCallbackChecks(t *testing.T) {
	x := newEnv(t)
	x.withMail(true)
	g := x.withGoogle()
	b := x.browser()
	who := person("g-1", gmailUser)

	back := func(u *url.URL, result string) {
		t.Helper()
		if _, r := b.back(u); r != result {
			t.Errorf("%s, want %s", r, result)
		}
	}
	u := g.SignIn(b.toGoogle("login"), who)
	q := u.Query()
	q.Set("state", "another")
	forged := *u
	forged.RawQuery = q.Encode()
	back(&forged, googleExpired)
	mine := b.cookies["__Host-"+oauthCookie]
	b.cookies["__Host-"+oauthCookie] = "of another browser"
	back(u, googleExpired)
	delete(b.cookies, "__Host-"+oauthCookie)
	back(u, googleExpired)
	// None of that used the login up; the real way back does.
	b.cookies["__Host-"+oauthCookie] = mine
	back(u, googleTerms)
	b.cookies["__Host-"+oauthCookie] = mine
	back(u, googleExpired)

	// A second click ends the first login.
	first := g.SignIn(b.toGoogle("login"), who)
	b.toGoogle("login")
	back(first, googleExpired)
	b.do("GET", "/google/pending", nil).want(404, "NotFound", "")

	u = g.SignIn(b.toGoogle("login"), who)
	x.advance(googleLife)
	back(u, googleExpired)
	u = g.SignIn(b.toGoogle("login"), who)
	x.start()
	back(u, googleExpired)

	for name, change := range map[string]func(c map[string]any){
		"nonce": func(c map[string]any) { c["nonce"] = "x" }, "client": func(c map[string]any) { c["aud"] = "x" },
		"issuer": func(c map[string]any) { c["iss"] = "https://example.com" }, "expired": func(c map[string]any) { c["exp"] = x.now().Unix() },
	} {
		g.Change(change)
		if _, r := b.back(g.SignIn(b.toGoogle("login"), who)); r != googleFailed {
			t.Errorf("%s: %s", name, r)
		}
	}
	g.Change(nil)
	g.Answer(func(w http.ResponseWriter) bool { w.WriteHeader(500); return true })
	back(g.SignIn(b.toGoogle("login"), who), googleFailed)
	if x.users() != 0 || x.count(`SELECT count(*) FROM user_sessions`) != 0 {
		t.Error("something was made")
	}
}

// Between the callback and the last step things change; the step looks
// again (06 M14 "受限注册", "登录中途状态").
func TestGoogleChangesInBetween(t *testing.T) {
	x := newEnv(t)
	x.withMail(true)
	g := x.withGoogle()
	terms := map[string]any{"termsVersion": TermsVersion}
	pend := func(who map[string]any, result string) *browser {
		t.Helper()
		b := x.browser()
		if r := b.sign(g, who); r != result {
			t.Fatalf("%s, want %s", r, result)
		}
		return b
	}
	b := pend(person("g-1", gmailUser), googleTerms)
	x.exec(`UPDATE portal_settings SET registration_open = false`)
	b.finish(terms).want(409, "Conflict", "RegistrationClosed")
	x.exec(`UPDATE portal_settings SET registration_open = true`)
	b.finish(terms).field("pending")

	b = pend(person("g-1", gmailUser), googleTerms)
	b.finish(map[string]any{"cancel": true}).want(204, "", "")
	b.finish(terms).field("pending")
	b.finish(map[string]any{"cancel": true}).want(204, "", "")

	b = pend(person("g-1", gmailUser), googleTerms)
	x.start()
	b.finish(terms).field("pending")

	// Two browsers of the same person: one account.
	b, other := pend(person("g-1", gmailUser), googleTerms), pend(person("g-1", gmailUser), googleTerms)
	b.finish(terms).want(200, "", "")
	other.finish(terms).field("pending")

	u := x.addUser(alice, password)
	b = pend(person("g-2", alice), googleProve)
	x.exec(`UPDATE users SET disabled_at = now() WHERE id = $1`, u.ID)
	b.finish(map[string]any{"password": password}).want(403, "Forbidden", "AccountDisabled")
	x.exec(`UPDATE users SET disabled_at = NULL WHERE id = $1`, u.ID)
	b.finish(map[string]any{"password": password}).field("pending")

	b = pend(person("g-2", alice), googleProve)
	x.exec(`INSERT INTO user_identities (provider, subject, user_id, created_at) VALUES ('google', 'g-3', $1, now())`, u.ID)
	b.finish(map[string]any{"password": password}).want(409, "Conflict", "IdentityInUse")

	// A trial's list also counts for Google, at both ends.
	x.pilotOnly, x.pilot = true, []string{"tester" + "@gmail.com"}
	x.start()
	pend(person("g-7", "stranger"+"@gmail.com"), googleClosed)
	b = pend(person("g-8", "tester"+"@gmail.com"), googleTerms)
	x.s.pilot = map[string]bool{}
	b.finish(terms).want(409, "Conflict", "RegistrationClosed")
}

// The same last step many times at once does its work once.
func TestGoogleCompleteOnce(t *testing.T) {
	x := newEnv(t)
	x.withMail(true)
	g := x.withGoogle()
	b := x.browser()
	if r := b.sign(g, person("g-1", gmailUser)); r != googleTerms {
		t.Fatal(r)
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	got := map[int]int{}
	for range 8 {
		c := x.browser()
		c.cookies["__Host-"+pendingCookie] = b.cookies["__Host-"+pendingCookie]
		wg.Go(func() {
			a := c.finish(map[string]any{"termsVersion": TermsVersion})
			mu.Lock()
			got[a.status]++
			mu.Unlock()
		})
	}
	wg.Wait()
	if got[200] != 1 || got[400] != 7 || x.users() != 1 || x.count(`SELECT count(*) FROM user_sessions`) != 1 {
		t.Fatalf("answers %v, %d accounts", got, x.users())
	}
}

// Linking from the account page: the callback changes nothing; the session
// that started it confirms (12 §3.4).
func TestGoogleLink(t *testing.T) {
	x := newEnv(t)
	x.withMail(false)
	g := x.withGoogle()
	u, bob := x.addUser(alice, password), x.addUser("bob"+"@example.com", password)
	links := func(user pg.User) int {
		return x.count(`SELECT count(*) FROM user_identities WHERE user_id = $1`, user.ID)
	}
	start := func(b *browser) *answer { return b.do("POST", "/google/start", map[string]any{"purpose": "link"}) }
	start(x.browser()).want(401, "Unauthorized", "")
	b := x.browser().logIn(alice, password)
	link := func(sub, result string) {
		t.Helper()
		// The address does not matter here, nor whether it is verified.
		page, r := b.back(g.SignIn(b.toGoogle("link"), map[string]any{"sub": sub}))
		if page != "/account" || r != result {
			t.Fatalf("%s %s, want %s", page, r, result)
		}
	}
	link("g-1", googleConfirm)
	if links(u) != 0 {
		t.Fatal("the callback linked")
	}
	if p := b.do("GET", "/google/pending", nil).object(); p["step"] != "confirm" || p["email"] != alice {
		t.Fatalf("pending %v", p)
	}

	// Someone else logged in in this browser meanwhile; logged out; or
	// logged in again, which is another session.
	pendingValue, mine := b.cookies["__Host-"+pendingCookie], b.cookies["__Host-"+sessionCookie]
	for _, other := range []string{"", x.browser().logIn(bob.Email, password).cookies["__Host-"+sessionCookie]} {
		b.cookies["__Host-"+sessionCookie] = other
		a := b.finish(nil)
		if other == "" {
			a.want(401, "Unauthorized", "")
		} else {
			a.field("pending")
		}
	}
	b.cookies["__Host-"+sessionCookie], b.cookies["__Host-"+pendingCookie] = mine, pendingValue
	b.finish(nil).field("pending")
	link("g-1", googleConfirm)
	b.cookies["__Host-"+sessionCookie] = x.browser().logIn(alice, password).cookies["__Host-"+sessionCookie]
	b.finish(nil).field("pending")
	if links(u)+links(bob) != 0 {
		t.Fatal("linked for the wrong session")
	}

	// The proof of identity can run out on the way; after a new one the
	// same step goes through.
	x.advance(VerifyWindow - time.Minute)
	link("g-1", googleConfirm)
	x.advance(time.Minute)
	b.finish(nil).want(403, "Forbidden", "ReauthRequired")
	start(b).want(403, "Forbidden", "ReauthRequired")
	b.do("POST", "/reauth", map[string]any{"password": password}).want(200, "", "")
	link("g-1", googleConfirm)
	if r := b.finish(nil).want(200, "", "").object()["user"].(map[string]any); r["googleLinked"] != true || links(u) != 1 {
		t.Fatalf("user %v", r)
	}
	start(b).want(409, "Conflict", "IdentityInUse")

	// Someone else's Google account.
	b = x.browser().logIn(bob.Email, password)
	link("g-1", googleInUse)
	x.readOnly.Store(true)
	start(b).want(503, "ReadOnly", "")
	x.readOnly.Store(false)

	// Unlinking leaves the password; without one it is refused.
	b = x.browser().logIn(alice, password)
	b.do("DELETE", "/me/google", nil).want(200, "", "")
	b.do("DELETE", "/me/google", nil).want(404, "NotFound", "")
	link("g-1", googleConfirm)
	b.finish(nil).want(200, "", "")
	x.exec(`UPDATE users SET password_hash = NULL WHERE id = $1`, u.ID)
	b.do("DELETE", "/me/google", nil).want(409, "Conflict", "LastLoginMethod")
	x.advance(VerifyWindow)
	b.do("DELETE", "/me/google", nil).want(403, "Forbidden", "ReauthRequired")
	if got := b.texts()[:3]; !slices.Equal(got, []string{"绑定 Google 账号", "解绑 Google 账号", "登录"}) {
		t.Errorf("the activity page says %q", got)
	}
	x.nowhere(append(g.Secrets(), mine, pendingValue)...)
}

// One source that starts logins without end pushes out its own, not other
// people's.
func TestFlowsAreShared(t *testing.T) {
	x := newEnv(t)
	x.withMail(true)
	g := x.withGoogle()
	b := x.browser()
	u := g.SignIn(b.toGoogle("login"), person("g-1", gmailUser))
	noisy := x.browser()
	noisy.source = "203.0.113.66"
	for i := range oneTimeMax + 50 {
		if i%250 == 249 {
			x.advance(time.Minute)
		}
		delete(noisy.cookies, "__Host-"+oauthCookie)
		noisy.toGoogle("login")
	}
	if _, r := b.back(u); r != googleTerms {
		t.Fatal(r)
	}
}
