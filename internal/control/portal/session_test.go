package portal

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"claudam/internal/store/pg"
)

const (
	alice    = "alice@example.com"
	password = "correct horse battery"
)

// The portal reaches nothing that holds power over hosts, not even through
// another package (12 §2.2).
func TestImports(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", "claudam/internal/control/portal").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range strings.Fields(string(out)) {
		name, ours := strings.CutPrefix(p, "claudam/internal/control/")
		if !ours {
			continue
		}
		switch name {
		case "keys", "secrets", "portalcfg", "agentclient", "proxies", "tenants", "enroll", "fwconfirm", "backup", "meridian", "sync", "scheduler", "api", "status":
			t.Errorf("internal/control/portal depends on %s", p)
		}
	}
}

// The control plane and the pages agree on which version of the terms is
// current (12 §8.2).
func TestTermsVersionMatchesPages(t *testing.T) {
	b, err := os.ReadFile("../../../web/tenant/src/lib/terms.ts")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`TERMS_VERSION = "([^"]+)"`).FindSubmatch(b)
	if m == nil || string(m[1]) != TermsVersion {
		t.Fatalf("web/tenant has terms %q, the control plane %q", m, TermsVersion)
	}
}

func TestParseOrigin(t *testing.T) {
	for origin, host := range map[string]string{"https://claudam.example": "claudam.example", "https://claudam.example:8443": "claudam.example:8443",
		"http://user.localhost:7089": "user.localhost:7089", "http://localhost:7089": "localhost:7089"} {
		if got, err := ParseOrigin(origin); err != nil || got != host {
			t.Errorf("%s: %q %v", origin, got, err)
		}
	}
	for _, bad := range []string{"claudam.example", "https://", "https://claudam.example/", "https://claudam.example/x", "https://claudam.example?x", "https://Claudam.example",
		"https://claudam.example:443", "http://localhost:80", "http://claudam.example", "http://localhost.example", "ftp://claudam.example", "https://u:p@claudam.example", ""} {
		if got, err := ParseOrigin(bad); err == nil {
			t.Errorf("%q accepted as %q", bad, got)
		}
	}
}

func TestLogin(t *testing.T) {
	x := newEnv(t)
	u := x.addUser("Alice@Example.com", password)
	x.addUser("google@example.com", "")
	b := x.browser()

	// Wrong password, no such account, no password set: the same answer,
	// and each costs one computation.
	var bodies []string
	for _, c := range [][2]string{{alice, "not the password"}, {"nobody@example.com", password}, {"google@example.com", password}} {
		before := x.hashes.Load()
		b.source = "198.51.100." + fmt.Sprint(10+len(bodies))
		a := b.do("POST", "/session", map[string]any{"email": c[0], "password": c[1]}).want(401, "Unauthorized", "")
		bodies = append(bodies, string(a.body))
		if x.hashes.Load() != before+1 {
			t.Errorf("%s: %d computations", c[0], x.hashes.Load()-before)
		}
	}
	if bodies[0] != bodies[1] || bodies[0] != bodies[2] {
		t.Errorf("the answers differ: %q", bodies)
	}
	b.do("GET", "/me", nil).want(401, "Unauthorized", "")

	a := b.do("POST", "/session", map[string]any{"email": alice, "password": password}).want(200, "", "")
	k := a.header.Get("Set-Cookie")
	for _, part := range []string{"__Host-claudam_user=clu_", "Path=/", "Max-Age=2592000", "HttpOnly", "Secure", "SameSite=Strict"} {
		if !strings.Contains(k, part) {
			t.Errorf("cookie %q lacks %s", k, part)
		}
	}
	if strings.Contains(k, "Domain") {
		t.Errorf("cookie %q has a domain", k)
	}
	first := b.cookies["__Host-claudam_user"]
	x.nowhere(first, password)
	if got := b.do("GET", "/me", nil).want(200, "", "").object(); got["id"] != u.ID || got["email"] != "Alice@Example.com" || got["hasPassword"] != true {
		t.Errorf("me: %v", got)
	}

	// Logging in again in the same browser ends the session it had.
	b.logIn("ALICE@example.com", password)
	old := x.browser()
	old.cookies["__Host-claudam_user"] = first
	old.do("GET", "/me", nil).want(401, "Unauthorized", "")

	if n := x.count(`SELECT count(*) FROM audit_log WHERE actor = $1 AND path = '/api/user/v1/session' AND result_status = 200 AND request_summary->>'result' = 'ok'`, Actor(u.ID)); n != 2 {
		t.Errorf("%d audit records of logins", n)
	}
	if n := x.count(`SELECT count(*) FROM audit_log WHERE actor = '' AND result_status = 401 AND request_summary->>'result' = 'wrongCredential'`); n != 3 {
		t.Errorf("%d audit records of failed logins", n)
	}
	if n := x.count(`SELECT count(*) FROM audit_log r WHERE r::text ILIKE '%example.com%'`); n != 0 {
		t.Errorf("%d audit records name an address", n)
	}

	// A disabled account is told so only with the right password.
	x.exec(`UPDATE users SET disabled_at = now() WHERE id = $1`, u.ID)
	b.do("GET", "/me", nil).want(401, "Unauthorized", "")
	b.do("POST", "/session", map[string]any{"email": alice, "password": "not the password"}).want(401, "Unauthorized", "")
	b.do("POST", "/session", map[string]any{"email": alice, "password": password}).want(403, "Forbidden", "AccountDisabled")
}

func TestLoginRequests(t *testing.T) {
	x := newEnv(t)
	b := x.browser()
	for _, bad := range []string{"", "alice", "alice@example", "Alice <alice@example.com>", "a@example.com, b@example.com", "alice@example.com\r\nBcc: x@example.com",
		"álice@example.com", "alice@[192.0.2.1]", strings.Repeat("a", 250) + "@example.com"} {
		b.do("POST", "/session", map[string]any{"email": bad, "password": password}).want(400, "SchemaInvalidValue", "").field("email")
	}
	b.do("POST", "/session", map[string]any{"email": alice, "password": password, "extra": 1}).want(400, "SchemaUnknownField", "")
	b.do("POST", "/session", []byte(`{"email":"a@example.com","password":"`+strings.Repeat("x", MaxBody)+`"}`)).want(400, "SchemaInvalidValue", "")
	if x.hashes.Load() != 0 {
		t.Error("a password was computed for a request that is wrong")
	}
}

// A change must come from the portal's own pages, whatever cookie comes
// with it (12 §3.5): a tenant's service page is the same site.
func TestOrigin(t *testing.T) {
	x := newEnv(t)
	x.addUser(alice, password)
	b := x.browser().logIn(alice, password)
	n := x.count(`SELECT count(*) FROM audit_log`)
	for name, edit := range map[string]func(*http.Request){
		"none":       func(r *http.Request) { r.Header.Del("Origin") },
		"null":       func(r *http.Request) { r.Header.Set("Origin", "null") },
		"service":    func(r *http.Request) { r.Header.Set("Origin", "https://k7mq2x-8080.claudam.example") },
		"http":       func(r *http.Request) { r.Header.Set("Origin", "http://claudam.example") },
		"port":       func(r *http.Request) { r.Header.Set("Origin", testOrigin+":8443") },
		"twice":      func(r *http.Request) { r.Header.Add("Origin", testOrigin) },
		"with slash": func(r *http.Request) { r.Header.Set("Origin", testOrigin+"/") },
	} {
		if a := b.do("DELETE", "/session", nil, edit); a.status != 403 || !strings.Contains(string(a.body), "OriginMismatch") {
			t.Errorf("%s: %d %s", name, a.status, a.body)
		}
	}
	for _, ct := range []string{"", "text/plain", "application/x-www-form-urlencoded", "multipart/form-data"} {
		b.do("DELETE", "/session", nil, func(r *http.Request) { r.Header.Set("Content-Type", ct) }).field("Content-Type")
	}
	b.do("GET", "/me", nil).want(200, "", "")
	if x.count(`SELECT count(*) FROM audit_log`) != n {
		t.Error("requests that are not a user's doing were recorded")
	}
	b.do("DELETE", "/session", nil, func(r *http.Request) { r.Header.Set("Content-Type", "application/json; charset=utf-8") }).want(204, "", "")
	b.do("GET", "/me", nil).want(401, "Unauthorized", "")
}

func TestSessionDeadlines(t *testing.T) {
	x := newEnv(t)
	x.addUser(alice, password)
	idle := x.browser().logIn(alice, password)
	x.advance(DefaultSessionIdle - time.Minute)
	idle.do("GET", "/me", nil).want(200, "", "")
	x.advance(DefaultSessionIdle)
	idle.do("GET", "/me", nil).want(401, "Unauthorized", "")

	long := x.browser().logIn(alice, password)
	for i := 0; i < 4; i++ {
		x.advance(DefaultSessionIdle - time.Hour)
		long.do("GET", "/me", nil).want(200, "", "")
	}
	x.advance(DefaultSessionMax - 4*(DefaultSessionIdle-time.Hour))
	long.do("GET", "/me", nil).want(401, "Unauthorized", "")

	// Setting the wall clock back does not keep a session alive, nor does
	// a restart bring it back afterwards.
	back := x.browser().logIn(alice, password)
	x.advance(DefaultSessionIdle)
	x.setBack(DefaultSessionIdle)
	back.do("GET", "/me", nil).want(401, "Unauthorized", "")
	x.start()
	back.do("GET", "/me", nil).want(401, "Unauthorized", "")

	// A session outlives a restart; the dead ones are deleted in time.
	kept := x.browser().logIn(alice, password)
	x.start()
	kept.do("GET", "/me", nil).want(200, "", "")
	x.advance(SessionRetention + time.Hour)
	fresh := x.browser().logIn(alice, password)
	if err := x.s.PruneSessions(x.e.Ctx); err != nil {
		t.Fatal(err)
	}
	if n := x.count(`SELECT count(*) FROM user_sessions`); n != 2 { // kept: its idle limit ended less than 30 days ago
		t.Errorf("%d sessions left", n)
	}
	fresh.do("GET", "/me", nil).want(200, "", "")
}

func TestDevices(t *testing.T) {
	x := newEnv(t)
	x.addUser(alice, password)
	x.addUser("bob@example.com", password)
	mac := x.browser().logIn(alice, password)
	x.advance(pg.SessionTouchEvery / 2) // looking at the list does not make this one the last used
	phone := x.browser()
	phone.agent = "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Mobile/15E148 Safari/604.1"
	phone.source = "2001:db8::7"
	phone.logIn(alice, password)
	bob := x.browser().logIn("bob@example.com", password)

	list := mac.do("GET", "/sessions", nil).want(200, "", "").items()
	if len(list) != 2 || list[0]["client"] != "Safari · iOS" || list[0]["address"] != "2001:db8::7" || list[0]["current"] != false ||
		list[1]["client"] != "Chrome · macOS" || list[1]["current"] != true {
		t.Fatalf("devices: %v", list)
	}
	id := list[0]["id"].(string)
	bob.do("DELETE", "/sessions/"+id, nil).want(404, "NotFound", "")
	mac.do("DELETE", "/sessions/"+id, nil).want(204, "", "")
	mac.do("DELETE", "/sessions/"+id, nil).want(404, "NotFound", "")
	phone.do("GET", "/me", nil).want(401, "Unauthorized", "")
	a := mac.do("DELETE", "/sessions/"+list[1]["id"].(string), nil).want(204, "", "")
	if a.header.Get("Clear-Site-Data") == "" || len(mac.cookies) != 0 {
		t.Error("ending this browser's own session left it something")
	}
	mac.do("GET", "/me", nil).want(401, "Unauthorized", "")
}

func TestClientName(t *testing.T) {
	for ua, want := range map[string]string{
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/141.0 Safari/537.36 Edg/141.0": "Edge · Windows",
		"Mozilla/5.0 (X11; Linux x86_64; rv:142.0) Gecko/20100101 Firefox/142.0":                                                "Firefox · Linux",
		"Mozilla/5.0 (Linux; Android 15) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/141.0 Mobile Safari/537.36":              "Chrome · Android",
		"curl/8.7.1": "未知设备", "": "未知设备", "Firefox/1": "Firefox · 未知系统",
	} {
		if got := clientName(ua); got != want {
			t.Errorf("%q: %q, want %q", ua, got, want)
		}
	}
}

// The checks run in the order of 03 §4.12: each request below is wrong in
// everything from some step on, and the first of them answers.
func TestOrderOfChecks(t *testing.T) {
	x := newEnv(t)
	u := x.addUser(alice, password)
	x.addTenant("abc123", u.ID, "Ready")
	x.addTenant("other1", "", "Ready")
	b := x.browser().logIn(alice, password)
	x.advance(VerifyWindow)
	x.readOnly.Store(true)
	badBody := []byte("{")
	path := "/environments/abc123/actions/stop"

	x.browser().do("POST", path, badBody).want(401, "Unauthorized", "")
	x.exec(`UPDATE users SET terms_version = 'old'`)
	b.do("POST", "/environments/other1/actions/stop", badBody).want(403, "Forbidden", "TermsNotAccepted")
	x.exec(`UPDATE users SET terms_version = $1`, TermsVersion)
	b.do("POST", "/environments/other1/actions/stop", badBody).want(404, "NotFound", "")
	// Not open comes before the proof of identity: nobody is asked for a
	// password for nothing.
	b.do("POST", path, badBody).want(403, "Forbidden", "ViewOnly")

	// Open, wanting a proof: made up here, the real ones come later.
	x.s.handle(route{pattern: "POST /environments/{id}/test", env: true, verify: true, run: func(c *call) error {
		var v struct{}
		if err := c.decode(&v); err != nil {
			return err
		}
		return c.empty(204)
	}})
	probe := func(body []byte) *answer {
		r := httptest.NewRequest("POST", testOrigin+Prefix+"/environments/abc123/test", strings.NewReader(string(body)))
		r.Header.Set("Origin", testOrigin)
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(&http.Cookie{Name: "__Host-claudam_user", Value: b.cookies["__Host-claudam_user"]})
		w := httptest.NewRecorder()
		x.s.ServeHTTP(w, r)
		return &answer{t: t, status: w.Code, body: w.Body.Bytes()}
	}
	probe(badBody).want(403, "Forbidden", "ReauthRequired")
	b.do("POST", "/reauth", map[string]any{"password": password}).want(200, "", "")
	probe(badBody).want(503, "ReadOnly", "")
	x.readOnly.Store(false)
	probe(badBody).want(400, "SchemaInvalidValue", "")
	probe([]byte("{}")).want(204, "", "")
}

// Whatever is wrong with an environment, the answer is the same to the
// byte (12 §2.2); the features not open yet change nothing.
func TestOwnership(t *testing.T) {
	x := newEnv(t)
	u := x.addUser(alice, password)
	bob := x.addUser("bob@example.com", password)
	x.addTenant("mine01", u.ID, "Ready")
	x.addTenant("bobs01", bob.ID, "Ready")
	x.addTenant("none01", "", "Ready")
	x.addTenant("dead01", u.ID, "Deleted")
	x.addTenant("gone01", u.ID, "Purged")
	x.addTenant("move01", u.ID, "Ready")
	x.exec(`UPDATE tenants SET ownership_state = 'Transferring' WHERE id = 'move01'`)
	b := x.browser().logIn(alice, password)

	n := 0
	for _, r := range specRoutes() {
		p, ok := strings.CutPrefix(r.path, Prefix+"/environments/{id}")
		if !ok {
			continue
		}
		n++
		p = pathParam.ReplaceAllString(p, "x")
		var want string
		for i, id := range []string{"nothere", "bobs01", "none01", "dead01", "gone01", "move01", "MINE01"} {
			a := b.do(r.method, "/environments/"+id+p, nil).want(404, "NotFound", "")
			if i == 0 {
				want = string(a.body)
			} else if string(a.body) != want {
				t.Errorf("%s %s: %s answers %q, an unknown id %q", r.method, r.path, id, a.body, want)
			}
		}
	}
	if n == 0 {
		t.Fatal("no routes with an environment")
	}

	x.advance(time.Minute) // past the limit on requests
	before := x.count(`SELECT count(*) FROM resource_history`)
	for _, p := range [][2]string{{"POST", "/actions/start"}, {"POST", "/actions/stop"}, {"POST", "/actions/reset"}, {"PUT", "/services"}} {
		b.do(p[0], "/environments/mine01"+p[1], map[string]any{"confirm": "mine01"}).want(403, "Forbidden", "ViewOnly")
	}
	if x.count(`SELECT count(*) FROM resource_history`) != before {
		t.Error("a refused action changed something")
	}
	// Changing hands takes effect at once.
	x.exec(`UPDATE tenants SET owner_user_id = $1 WHERE id = 'mine01'`, bob.ID)
	b.do("POST", "/environments/mine01/actions/stop", nil).want(404, "NotFound", "")
}

func TestTerms(t *testing.T) {
	x := newEnv(t)
	x.addUser(alice, password)
	x.exec(`UPDATE users SET terms_version = 'old'`)
	b := x.browser().logIn(alice, password)
	if v := b.do("GET", "/me", nil).want(200, "", "").object()["termsVersion"]; v != "old" {
		t.Errorf("me gives terms %v", v)
	}
	b.do("GET", "/options", nil).want(200, "", "")
	b.do("GET", "/sessions", nil).want(403, "Forbidden", "TermsNotAccepted")
	b.do("PUT", "/me/terms", map[string]any{"termsVersion": "old"}).field("termsVersion")
	x.readOnly.Store(true)
	b.do("PUT", "/me/terms", map[string]any{"termsVersion": TermsVersion}).want(503, "ReadOnly", "")
	x.readOnly.Store(false)
	b.do("PUT", "/me/terms", map[string]any{"termsVersion": TermsVersion}).want(200, "", "")
	b.do("GET", "/sessions", nil).want(200, "", "")
	x.exec(`UPDATE users SET terms_version = 'old'`)
	b.do("DELETE", "/session", nil).want(204, "", "")
}

func TestReauth(t *testing.T) {
	x := newEnv(t)
	x.addUser(alice, password)
	b := x.browser().logIn(alice, password)
	other := x.browser().logIn(alice, password)
	fresh := func(b *browser) bool {
		sess, _, err := x.e.DB.UserSessionByHash(x.e.Ctx, digest(b.cookies["__Host-claudam_user"]))
		if err != nil {
			t.Fatal(err)
		}
		b.do("GET", "/me", nil).want(200, "", "")
		return x.s.verified(&sess)
	}
	if !fresh(b) {
		t.Fatal("the login does not count as a proof")
	}
	x.advance(VerifyWindow)
	if fresh(b) {
		t.Fatal("the proof does not run out")
	}
	b.do("POST", "/reauth", map[string]any{"password": "not the password"}).want(401, "Unauthorized", "WrongCredential")
	b.do("POST", "/reauth", nil).field("password")
	b.do("POST", "/reauth", map[string]any{"password": password}).want(200, "", "")
	if !fresh(b) || fresh(other) {
		t.Fatal("a proof counts for the session it was given in, and only there")
	}
	x.advance(VerifyWindow - time.Second)
	x.setBack(time.Hour)
	if !fresh(b) {
		t.Fatal("the proof ran out early")
	}
	x.advance(time.Second)
	if fresh(b) {
		t.Fatal("setting the wall clock back keeps the proof alive")
	}
}

func TestLimits(t *testing.T) {
	x := newEnv(t)
	x.addUser(alice, password)
	wrong := func(b *browser, email string) *answer {
		return b.do("POST", "/session", map[string]any{"email": email, "password": "not the password"})
	}
	// Five in a row from one source: 60 s, then doubling up to 15 minutes.
	b := x.browser()
	for i := 0; i < 5; i++ {
		wrong(b, fmt.Sprintf("u%d@example.com", i)).want(401, "Unauthorized", "")
	}
	for _, lock := range []int{60, 120, 240, 480, 900, 900} {
		n := x.hashes.Load()
		a := b.do("POST", "/session", map[string]any{"email": alice, "password": password}).want(429, "RateLimited", "")
		if a.header.Get("Retry-After") != fmt.Sprint(lock) || x.hashes.Load() != n {
			t.Fatalf("Retry-After %s, want %d; %d computations", a.header.Get("Retry-After"), lock, x.hashes.Load()-n)
		}
		x.advance(time.Duration(lock) * time.Second)
		wrong(b, "u9@example.com").want(401, "Unauthorized", "")
	}
	// Another source is not affected, however many failed; success clears.
	b.source = "2001:db8:1:1::1"
	b.logIn(alice, password)
	for i := 0; i < 4; i++ {
		wrong(b, alice).want(401, "Unauthorized", "")
	}
	b.source = "2001:db8:1:1::2" // the same /64
	wrong(b, alice).want(401, "Unauthorized", "")
	wrong(b, alice).want(429, "RateLimited", "")

	// Ten for one address within an hour, from anywhere: its password
	// login pauses, and an address without an account behaves the same.
	x.advance(accountWindow)
	for i, email := range []string{alice, "nobody@example.com"} {
		for n := 0; n < accountFailures; n++ {
			b.source = fmt.Sprintf("203.0.113.%d", 10+20*i+n)
			wrong(b, email).want(401, "Unauthorized", "")
		}
		b.source = fmt.Sprintf("203.0.113.%d", 200+i)
		a := b.do("POST", "/session", map[string]any{"email": strings.ToUpper(email), "password": password}).want(429, "RateLimited", "")
		if a.header.Get("Retry-After") != "900" {
			t.Errorf("%s: Retry-After %s", email, a.header.Get("Retry-After"))
		}
	}
	x.s.accounts.clear(pg.EmailKey(alice))
	b.logIn(alice, password)

	// None of this is the operator's business (12 §5).
	if n := x.count(`SELECT count(*) FROM events`); n != 0 {
		t.Errorf("%d events", n)
	}
	// What was refused for the limit is not recorded: the audit does not
	// grow with it.
	if n := x.count(`SELECT count(*) FROM audit_log WHERE result_status = 429`); n != 0 {
		t.Errorf("%d audit records of refused requests", n)
	}
}

func TestRequestLimits(t *testing.T) {
	x := newEnv(t)
	x.addUser(alice, password)
	b := x.browser().logIn(alice, password)
	for i := 0; i < sessionRequests; i++ {
		b.source = fmt.Sprintf("198.51.100.%d", 1+i%100)
		b.do("GET", "/me", nil).want(200, "", "")
	}
	b.do("GET", "/me", nil).want(429, "RateLimited", "")
	x.advance(time.Minute)
	b.do("GET", "/me", nil).want(200, "", "")

	// Everything on the host name counts per source, unknown paths too.
	c := x.browser()
	c.source = "203.0.113.9"
	for i := 0; i < sourceRequests; i++ {
		c.do("GET", "/nothing", nil).want(404, "NotFound", "")
	}
	if a := c.do("GET", "/options", nil).want(429, "RateLimited", ""); a.header.Get("Retry-After") != "60" {
		t.Errorf("Retry-After %s", a.header.Get("Retry-After"))
	}
	b.do("GET", "/options", nil).want(200, "", "")
}

// 20 logins at once: at most 2 compute and 8 wait, the rest are told to
// come back, which is not a failed login (12 §5).
func TestHashingGate(t *testing.T) {
	x := newEnv(t)
	x.addUser(alice, password)
	var mu sync.Mutex
	running, most := 0, 0
	release := make(chan struct{})
	x.s.hashHook = func() {
		mu.Lock()
		running++
		most = max(most, running)
		mu.Unlock()
		<-release
		mu.Lock()
		running--
		mu.Unlock()
	}
	answers := make(chan *answer, 20)
	for i := 0; i < 20; i++ {
		b := x.browser()
		b.source = fmt.Sprintf("203.0.113.%d", i+1)
		go func() { answers <- b.do("POST", "/session", map[string]any{"email": alice, "password": password}) }()
	}
	for i := 0; i < 10; i++ {
		if a := <-answers; a.want(503, "Unavailable", "").header.Get("Retry-After") == "" {
			t.Error("no Retry-After")
		}
	}
	close(release)
	for i := 0; i < 10; i++ {
		(<-answers).want(200, "", "")
	}
	if most != 2 {
		t.Errorf("%d computed at once", most)
	}
	if len(x.s.logins.m) != 0 || len(x.s.accounts.m) != 0 {
		t.Error("a busy answer counted as a failed login")
	}
	if n := x.count(`SELECT count(*) FROM audit_log WHERE request_summary->>'result' = 'busy'`); n != 10 {
		t.Errorf("%d audit records say busy", n)
	}
}

// While the control plane is read-only users can still log in, look and
// log out.
func TestReadOnly(t *testing.T) {
	x := newEnv(t)
	x.addUser(alice, password)
	x.readOnly.Store(true)
	b := x.browser().logIn(alice, password)
	b.do("GET", "/me", nil).want(200, "", "")
	b.do("GET", "/sessions", nil).want(200, "", "")
	b.do("POST", "/reauth", map[string]any{"password": password}).want(200, "", "")
	b.do("DELETE", "/session", nil).want(204, "", "")
}
