package api

import (
	"encoding/base32"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"claudam/internal/control/credential"
	"claudam/internal/control/ctltest"
	"claudam/internal/control/fwconfirm"
	"claudam/internal/control/reqmeta"
	"claudam/internal/resources"
)

// The source address (03 §4.1, 06 M12 "来源地址"): X-Forwarded-For only
// from the loopback on a public name, its last entry; "local" on a local
// name.
func TestSourceAddress(t *testing.T) {
	for _, c := range []struct {
		class  hostClass
		remote string
		xff    []string
		want   string
	}{
		{hostLocal, "127.0.0.1:5000", []string{"198.51.100.7"}, "local"},
		{hostLocal, "192.0.2.1:5000", nil, "local"},
		{hostPublic, "127.0.0.1:5000", nil, "127.0.0.1"},
		{hostPublic, "127.0.0.1:5000", []string{"198.51.100.7"}, "198.51.100.7"},
		{hostPublic, "127.0.0.1:5000", []string{"10.0.0.1, 198.51.100.7"}, "198.51.100.7"},
		{hostPublic, "127.0.0.1:5000", []string{"10.0.0.1", "192.0.2.9,198.51.100.8"}, "198.51.100.8"},
		{hostPublic, "[::1]:5000", []string{"2001:db8::1"}, "2001:db8::1"},
		{hostPublic, "127.0.0.1:5000", []string{"::ffff:198.51.100.7"}, "198.51.100.7"},
		{hostPublic, "127.0.0.1:5000", []string{"198.51.100.7, not-an-address"}, "127.0.0.1"},
		{hostPublic, "127.0.0.1:5000", []string{"198.51.100.7:4000"}, "127.0.0.1"},
		// Not from the loopback: the header came from outside.
		{hostPublic, "192.0.2.1:5000", []string{"198.51.100.7"}, "192.0.2.1"},
		{hostPublic, "[2001:db8::5]:443", []string{"198.51.100.7"}, "2001:db8::5"},
	} {
		r := httptest.NewRequest("GET", "/api/v1/status", nil)
		r.RemoteAddr = c.remote
		for _, v := range c.xff {
			r.Header.Add("X-Forwarded-For", v)
		}
		if got := source(r, c.class); got != c.want {
			t.Errorf("%v %s %q: %q, want %q", c.class, c.remote, c.xff, got, c.want)
		}
	}
	for src, want := range map[string]string{
		"198.51.100.7": "198.51.100.7", "local": "local", "": "",
		"2001:db8:1:2:3:4:5:6": "2001:db8:1:2::/64", "2001:db8:1:2::1": "2001:db8:1:2::/64", "2001:db8:1:3::1": "2001:db8:1:3::/64",
	} {
		if got := reqmeta.LimitKey(src); got != want {
			t.Errorf("LimitKey(%q) = %q, want %q", src, got, want)
		}
	}
}

func (x *sessEnv) auditSources(path string) []string {
	x.t.Helper()
	rows, err := x.e.DB.Pool.Query(x.e.Ctx, `SELECT source FROM audit_log WHERE path = $1 ORDER BY id`, path)
	if err != nil {
		x.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			x.t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

// The two classes of Host names (03 §4.1, 06 M12 "两类主机名").
func TestHostClasses(t *testing.T) {
	x := newSessEnv(t)
	admin := x.e.Keys.Token
	tok := x.loginOK("")

	// The admin token on the public name: 401, audited with the source,
	// reads too.
	for _, c := range []struct{ method, path string }{
		{"GET", "/api/v1/status"}, {"POST", "/api/v1/hosts/nope/actions/cordon"}, {"POST", "/api/v1/session/read"},
		{"GET", "/api/v1/system/admin-credential"}, {"PUT", "/api/v1/system/admin-credential"},
	} {
		r := x.doOn(publicHost, c.method, c.path, admin, `{}`, from("198.51.100.7"))
		if r.code != 401 || r.errCode() != resources.CodeUnauthorized {
			t.Fatalf("admin token on the public name %s %s: %d %v", c.method, c.path, r.code, r.body)
		}
	}
	if x.count(`SELECT count(*) FROM audit_log WHERE request_summary->>'result' = 'adminTokenOnPublicHost' AND source = '198.51.100.7'`) != 5 {
		t.Fatal("adminTokenOnPublicHost not audited with the source")
	}
	// The Host name compares without case; a port makes another name.
	if r := x.doOn(strings.ToUpper(publicHost), "GET", "/api/v1/status", tok, "", nil); r.code != 200 {
		t.Fatalf("upper case public name %d", r.code)
	}
	if r := x.doOn(publicHost+":443", "GET", "/api/v1/status", tok, "", nil); r.code != 403 {
		t.Fatalf("public name with a port %d", r.code)
	}
	// On a local name both the admin token and sessions work.
	for _, cred := range []string{admin, tok} {
		if r := x.do("GET", "/api/v1/status", cred, "", nil); r.code != 200 {
			t.Fatalf("local name %d", r.code)
		}
		if r := x.doOn("LOCALHOST:7080", "GET", "/api/v1/status", cred, "", nil); r.code != 200 {
			t.Fatalf("localhost %d", r.code)
		}
	}
	// Neither class: 403 before anything, not audited.
	for _, h := range []string{"evil.example", "127.0.0.1", "localhost", "127.0.0.1:7088", "203.0.113.121"} {
		if r := x.doOn(h, "POST", "/api/v1/hosts/nope/actions/cordon", admin, "", nil); r.code != 403 || r.errCode() != resources.CodeForbidden || r.reason() != "" {
			t.Fatalf("%s: %d %v", h, r.code, r.body)
		}
	}
	// session/read is the admin token's, so only on a local name; a
	// session gets 403 for it on either.
	if r := x.doOn(publicHost, "POST", "/api/v1/session/read", tok, `{}`, jsonCT); r.code != 403 || r.reason() != "NotOpenToSessions" {
		t.Fatalf("session/read with a session %d %v", r.code, r.body)
	}
	r := x.do("POST", "/api/v1/session/read", admin, `{"label":"web-dev"}`, jsonCT)
	ro := r.body["session"].(map[string]any)
	if r.code != 200 || ro["scope"] != "read" || ro["auth"] != "token" || ro["reauthUntil"] != nil || ro["label"] != "web-dev" {
		t.Fatalf("session/read %d %v", r.code, r.body)
	}
	exp, _ := time.Parse(time.RFC3339Nano, ro["expiresAt"].(string))
	idle, _ := time.Parse(time.RFC3339Nano, ro["idleExpiresAt"].(string))
	if d := exp.Sub(x.now()) - 30*24*time.Hour; d < -time.Millisecond || d > time.Millisecond {
		t.Fatalf("read session expiresAt %v", exp)
	}
	if d := idle.Sub(x.now()) - 7*24*time.Hour; d < -time.Millisecond || d > time.Millisecond {
		t.Fatalf("read session idleExpiresAt %v", idle)
	}
	// The read session works on the public name too.
	if r := x.doOn(publicHost, "GET", "/api/v1/tenants", r.body["sessionToken"].(string), "", nil); r.code != 200 {
		t.Fatalf("read session on the public name %d", r.code)
	}

	// The audit source: the last forwarded address on the public name, a
	// forwarded header on a local name is ignored.
	path := "/api/v1/hosts/none/actions/cordon"
	x.doOn(publicHost, "POST", path, tok, "", from("10.9.9.9, 198.51.100.9"))
	x.do("POST", path, tok, "", from("198.51.100.10"))
	x.do("POST", path, admin, "", from("198.51.100.11"))
	if got := x.auditSources(path); len(got) != 3 || got[0] != "198.51.100.9" || got[1] != "local" || got[2] != "local" {
		t.Fatalf("audit sources %v", got)
	}
	// The audit list carries it.
	r = x.do("GET", "/api/v1/audit?limit=1", admin, "", nil)
	if r.code != 200 || item(t, r, 0)["source"] != "local" {
		t.Fatalf("audit list %d %v", r.code, r.body)
	}
}

// The per-source rate limit (03 §4.9, 06 M12 "限速").
func TestLoginRateLimit(t *testing.T) {
	x := newSessEnv(t)
	x.setCredential()
	src := "198.51.100.7"
	wrong := func(addr string) resp {
		return x.doOn(publicHost, "POST", "/api/v1/session", "", loginBody("pw-wrong-wrong", "000000"), from(addr))
	}
	right := func(addr string) resp {
		return x.doOn(publicHost, "POST", "/api/v1/session", "", loginBody(x.password, x.code()), from(addr))
	}
	failed := func() []map[string]any {
		rows, err := x.e.DB.Pool.Query(x.e.Ctx, `SELECT level, details FROM events WHERE code = $1 ORDER BY id`, resources.EvCPLoginFailed)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []map[string]any
		for rows.Next() {
			var level string
			var d map[string]any
			if err := rows.Scan(&level, &d); err != nil {
				t.Fatal(err)
			}
			d["level"] = level
			out = append(out, d)
		}
		return out
	}
	limited := func() int {
		return x.count(`SELECT count(*) FROM audit_log WHERE path = '/api/v1/session' AND request_summary->>'result' = 'limited'`)
	}

	// Requests refused for their Host header, content type or body are
	// not counted.
	for i := 0; i < 10; i++ {
		x.doOn(publicHost, "POST", "/api/v1/session", "", `{"token":"x"}`, from(src))
		x.doOn(publicHost, "POST", "/api/v1/session", "", loginBody("x", "1"), map[string]string{"Content-Type": "text/plain", "X-Forwarded-For": src})
		x.doOn("evil.example", "POST", "/api/v1/session", "", loginBody("x", "1"), from(src))
	}
	for i := 1; i <= 4; i++ {
		if r := wrong(src); r.code != 401 {
			t.Fatalf("failure %d: %d", i, r.code)
		}
	}
	if len(failed()) != 0 {
		t.Fatal("an event before the lock")
	}
	if r := wrong(src); r.code != 401 {
		t.Fatalf("fifth failure %d", r.code)
	}
	evs := failed()
	if len(evs) != 1 || evs[0]["level"] != resources.LevelWarning || evs[0]["source"] != src || evs[0]["consecutiveFailures"] != 5.0 ||
		evs[0]["lockSeconds"] != 60.0 {
		t.Fatalf("events %v", evs)
	}
	// Locked: 429 with Retry-After; nothing is compared, the right
	// credential included; audited as limited.
	hashes := x.hashes.Load()
	r := wrong(src)
	if r.code != 429 || r.errCode() != resources.CodeRateLimited || r.hdr.Get("Retry-After") != "60" {
		t.Fatalf("locked %d %v %v", r.code, r.body, r.hdr)
	}
	if r := right(src); r.code != 429 {
		t.Fatalf("right credential while locked %d", r.code)
	}
	if x.hashes.Load() != hashes || limited() != 2 {
		t.Fatalf("compared while locked: %d hashes, %d audited", x.hashes.Load()-hashes, limited())
	}
	// Another source is not locked.
	if r := wrong("198.51.100.8"); r.code != 401 {
		t.Fatalf("other source %d", r.code)
	}
	// The wall clock moved forward does not end the lock.
	x.advance(time.Hour, 0)
	if r := wrong(src); r.code != 429 {
		t.Fatalf("wall clock ended the lock: %d", r.code)
	}
	x.advance(0, 30*time.Second)
	if r := wrong(src); r.code != 429 || r.hdr.Get("Retry-After") != "30" {
		t.Fatalf("half way %d %s", r.code, r.hdr.Get("Retry-After"))
	}
	// Each failure after the lock doubles it, up to 15 minutes; the
	// limited attempts did not count.
	x.advance(0, 31*time.Second)
	for _, want := range []string{"120", "240", "480", "900", "900"} {
		if r := wrong(src); r.code != 401 {
			t.Fatalf("after the lock: %d", r.code)
		}
		if r := wrong(src); r.code != 429 || r.hdr.Get("Retry-After") != want {
			t.Fatalf("want lock %s, got %d %s", want, r.code, r.hdr.Get("Retry-After"))
		}
		x.advance(0, 16*time.Minute)
	}
	if len(failed()) != 1 {
		t.Fatalf("CP_LOGIN_FAILED more than once: %v", failed())
	}
	// A success clears the count.
	if r := right(src); r.code != 200 {
		t.Fatalf("right after the lock %d", r.code)
	}
	for i := 1; i <= 4; i++ {
		if r := wrong(src); r.code != 401 {
			t.Fatalf("after success, failure %d: %d", i, r.code)
		}
	}
	// IPv6 sources count by their /64.
	for i := 1; i <= 5; i++ {
		if r := wrong(fmt.Sprintf("2001:db8:1:2::%x", i)); r.code != 401 {
			t.Fatalf("IPv6 failure %d: %d", i, r.code)
		}
	}
	if r := wrong("2001:db8:1:2:ffff::1"); r.code != 429 {
		t.Fatalf("same /64 %d", r.code)
	}
	if r := wrong("2001:db8:1:3::1"); r.code != 401 {
		t.Fatalf("other /64 %d", r.code)
	}
	if evs := failed(); len(evs) != 2 || evs[1]["source"] != "2001:db8:1:2::/64" {
		t.Fatalf("events %v", evs)
	}
	// A restart clears the counts (they live in memory).
	x.start()
	if r := right("2001:db8:1:2::9"); r.code != 200 {
		t.Fatalf("after a restart %d", r.code)
	}
}

// The global pause (03 §4.9, 06 M12 "限速").
func TestLoginGlobalPause(t *testing.T) {
	x := newSessEnv(t)
	x.setCredential()
	wrong := func(addr string) resp {
		return x.doOn(publicHost, "POST", "/api/v1/session", "", loginBody("pw-wrong-wrong", "000000"), from(addr))
	}
	paused := func() int { return x.count(`SELECT count(*) FROM events WHERE code = $1`, resources.EvCPLoginPaused) }
	// 49 failures from 49 sources, a minute apart: nothing yet.
	for i := 1; i <= 49; i++ {
		if r := wrong(fmt.Sprintf("198.51.100.%d", i)); r.code != 401 {
			t.Fatalf("failure %d: %d", i, r.code)
		}
		x.advance(time.Minute, time.Minute)
	}
	if paused() != 0 {
		t.Fatal("paused before 50")
	}
	// The first failure is an hour old by now and no longer counts. A
	// success does not take any away.
	x.advance(11*time.Minute, 11*time.Minute)
	tok := x.loginOK("")
	if r := wrong("198.51.100.50"); r.code != 401 || paused() != 0 {
		t.Fatalf("50th failure across more than an hour: %d, %d events", r.code, paused())
	}
	if r := wrong("198.51.100.51"); r.code != 401 {
		t.Fatalf("51st %d", r.code)
	}
	var level, details string
	if err := x.e.DB.Pool.QueryRow(x.e.Ctx, `SELECT level, details::text FROM events WHERE code = $1`, resources.EvCPLoginPaused).Scan(&level, &details); err != nil {
		t.Fatal(err)
	}
	if level != resources.LevelCritical || details != `{"pauseSeconds": 900, "failuresLastHour": 50}` {
		t.Fatalf("event %s %s", level, details)
	}
	// Every source is paused, the right credential included, and the
	// reauthentication too; nothing is compared.
	hashes := x.hashes.Load()
	r := x.doOn(publicHost, "POST", "/api/v1/session", "", loginBody(x.password, x.code()), from("192.0.2.77"))
	if r.code != 429 || r.hdr.Get("Retry-After") != "900" {
		t.Fatalf("right credential while paused %d %v", r.code, r.hdr)
	}
	if r := x.do("POST", "/api/v1/session/reauth", tok, `{"code":"`+x.code()+`"}`, jsonCT); r.code != 429 {
		t.Fatalf("reauth while paused %d", r.code)
	}
	if x.hashes.Load() != hashes {
		t.Fatal("compared while paused")
	}
	// The wall clock does not end the pause.
	x.advance(2*time.Hour, 14*time.Minute)
	if r := wrong("192.0.2.78"); r.code != 429 || r.hdr.Get("Retry-After") != "60" {
		t.Fatalf("wall clock ended the pause %d %s", r.code, r.hdr.Get("Retry-After"))
	}
	x.advance(0, time.Minute)
	if r := x.doOn(publicHost, "POST", "/api/v1/session", "", loginBody(x.password, x.code()), from("192.0.2.77")); r.code != 200 {
		t.Fatalf("after the pause %d %v", r.code, r.body)
	}
	if paused() != 1 {
		t.Fatalf("%d pause events", paused())
	}
}

// Reauthentication (03 §4.9 step 4, 06 M12 "重新验证").
func TestReauth(t *testing.T) {
	x := newSessEnv(t)
	admin := x.e.Keys.Token
	tok := x.loginOK("")
	mergeCT := map[string]string{"Content-Type": "application/merge-patch+json"}
	wants := append([]call{
		{"GET", "/api/v1/tenants/cc0001/credentials?confirm=cc0001", "", nil},
		{"GET", "/api/v1/tenants/cc0001/credentials/access-key?confirm=cc0001", "", nil},
	}, tier3Calls(mergeCT)...)
	// Other routes do not want it: tier 2, tier 1, reads.
	others := []call{
		{"DELETE", "/api/v1/tenants/cc0001?confirm=cc0001", "", nil},
		{"DELETE", "/api/v1/tenants/cc0001/credentials/access-key?confirm=cc0001", "", nil},
		{"POST", "/api/v1/hosts/nope/actions/cordon", "", nil},
		{"GET", "/api/v1/tenants/cc0001", "", nil},
	}
	reach := func(cred string, cs []call, want int, reason string) {
		t.Helper()
		for _, c := range cs {
			if r := x.do(c.method, c.path, cred, c.body, c.ct); r.code != want || r.reason() != reason {
				t.Fatalf("%s %s: %d %v, want %d %s", c.method, c.path, r.code, r.body, want, reason)
			}
		}
	}
	// Right after the login: open.
	x.advance(4*time.Minute, 4*time.Minute)
	reach(tok, wants, 404, "")
	// Five minutes after the login: 403 ReauthRequired; the rest stays open.
	x.advance(time.Minute, time.Minute)
	reach(tok, wants, 403, "ReauthRequired")
	reach(tok, others, 404, "")
	// The admin token is not subject to it.
	reach(admin, wants, 404, "")

	// A wrong code: 401, the session stays, it counts.
	r := x.do("POST", "/api/v1/session/reauth", tok, `{"code":"000000"}`, jsonCT)
	if r.code != 401 || r.errCode() != resources.CodeUnauthorized {
		t.Fatalf("wrong code %d %v", r.code, r.body)
	}
	if r := x.do("GET", "/api/v1/session", tok, "", nil); r.code != 200 {
		t.Fatalf("session after a wrong code %d", r.code)
	}
	reach(tok, wants[:1], 403, "ReauthRequired")
	// The right code: open again for 5 minutes.
	code := x.code()
	r = x.do("POST", "/api/v1/session/reauth", tok, `{"code":"`+code+`"}`, jsonCT)
	if r.code != 200 {
		t.Fatalf("reauth %d %v", r.code, r.body)
	}
	until, _ := time.Parse(time.RFC3339Nano, r.body["session"].(map[string]any)["reauthUntil"].(string))
	if d := until.Sub(x.now()) - 5*time.Minute; d < -time.Millisecond || d > time.Millisecond {
		t.Fatalf("reauthUntil %v", until)
	}
	reach(tok, wants, 404, "")
	// The same code again: refused (its time step is taken).
	if r := x.do("POST", "/api/v1/session/reauth", tok, `{"code":"`+code+`"}`, jsonCT); r.code != 401 {
		t.Fatalf("replayed code %d", r.code)
	}
	// The wall clock set back does not extend it.
	x.advance(-time.Hour, 5*time.Minute)
	reach(tok, wants[:1], 403, "ReauthRequired")
	// The wall clock moved forward ends it too.
	if r := x.do("POST", "/api/v1/session/reauth", tok, `{"code":"`+x.code()+`"}`, jsonCT); r.code != 200 {
		t.Fatalf("reauth %d", r.code)
	}
	x.advance(5*time.Minute, 0)
	reach(tok, wants[:1], 403, "ReauthRequired")
	// It outlives a restart: reauth_at is in the database.
	if r := x.do("POST", "/api/v1/session/reauth", tok, `{"code":"`+x.code()+`"}`, jsonCT); r.code != 200 {
		t.Fatalf("reauth %d", r.code)
	}
	x.start()
	reach(tok, wants[:1], 404, "")
	x.advance(5*time.Minute, 5*time.Minute)
	reach(tok, wants[:1], 403, "ReauthRequired")

	// Only password sessions reauthenticate.
	ro := x.loginOK("read")
	for _, cred := range []string{ro, admin} {
		if r := x.do("POST", "/api/v1/session/reauth", cred, `{"code":"`+x.code()+`"}`, jsonCT); r.code != 403 || r.reason() != "SessionOnly" {
			t.Fatalf("reauth with a token session or the admin token: %d %v", r.code, r.body)
		}
	}
	if r := x.do("POST", "/api/v1/session/reauth", "", `{"code":"000000"}`, jsonCT); r.code != 401 {
		t.Fatalf("reauth without a token %d", r.code)
	}
	// The body rules of the login.
	if r := x.do("POST", "/api/v1/session/reauth", tok, `{"code":"000000"}`, map[string]string{"Content-Type": "text/plain"}); r.code != 400 || r.field() != "Content-Type" {
		t.Fatalf("content type %d %v", r.code, r.body)
	}
	for _, bad := range []string{`{"code":"000000","x":1}`, `{"code":` + strings.Repeat(" ", 5000) + `"0"}`, `[]`} {
		if r := x.do("POST", "/api/v1/session/reauth", tok, bad, jsonCT); r.code != 400 {
			t.Fatalf("%.40s: %d", bad, r.code)
		}
	}

	// Wrong codes share the count with the login: five lock the source
	// for both.
	from := from("198.51.100.20")
	for i := 0; i < 5; i++ {
		if r := x.doOn(publicHost, "POST", "/api/v1/session/reauth", tok, `{"code":"000000"}`, from); r.code != 401 {
			t.Fatalf("wrong code %d: %d", i, r.code)
		}
	}
	if r := x.doOn(publicHost, "POST", "/api/v1/session/reauth", tok, `{"code":"`+x.code()+`"}`, from); r.code != 429 {
		t.Fatalf("reauth while locked %d", r.code)
	}
	if r := x.doOn(publicHost, "POST", "/api/v1/session", "", loginBody(x.password, x.code()), from); r.code != 429 {
		t.Fatalf("login while locked %d", r.code)
	}
	// The fixed audit summaries.
	// "invalid": the refused bodies and the SessionOnly refusals.
	for result, n := range map[string]int{"ok": 3, "wrongCode": 7, "limited": 1, "invalid": 6} {
		if got := x.count(`SELECT count(*) FROM audit_log WHERE path = '/api/v1/session/reauth' AND request_summary = jsonb_build_object('result', $1::text)`, result); got != n {
			t.Errorf("%d reauth audits %s, want %d", got, result, n)
		}
	}
}

// Setting the password and the authenticator (03 §4.9, 06 M12 "设密码和验证器").
func TestAdminCredential(t *testing.T) {
	x := newSessEnv(t)
	admin := x.e.Keys.Token
	path := "/api/v1/system/admin-credential"
	get := func() map[string]any {
		t.Helper()
		r := x.do("GET", path, admin, "", nil)
		if r.code != 200 {
			t.Fatalf("GET %d %v", r.code, r.body)
		}
		return r.body
	}
	put := func(pw string) resp {
		b, _ := json.Marshal(map[string]string{"password": pw})
		return x.do("PUT", path, admin, string(b), jsonCT)
	}
	confirm := func(code string) resp {
		return x.do("POST", path+"/confirm", admin, `{"code":"`+code+`"}`, jsonCT)
	}
	codeOf := func(secret []byte) string { return credential.Code(secret, credential.Step(x.now())) }
	if g := get(); g["set"] != false || g["pending"] != false || g["updatedAt"] != nil || g["otpRequired"] != true || len(g) != 4 {
		t.Fatalf("nothing set %v", g)
	}
	if r := confirm("123456"); r.code != 409 || r.errCode() != resources.CodeConflict {
		t.Fatalf("nothing pending %d %v", r.code, r.body)
	}

	// The password rules: at least 12 characters, at most 1024 bytes.
	short, long := "elevenchars", strings.Repeat("a", 1025)
	for _, pw := range []string{"", short, strings.Repeat("é", 11), long} {
		r := put(pw)
		if r.code != 400 || r.errCode() != resources.CodeSchemaInvalidValue || r.field() != "password" {
			t.Fatalf("password of %d bytes: %d %v", len(pw), r.code, r.body)
		}
		if pw != "" && strings.Contains(r.raw, pw) {
			t.Fatal("the password is in the error")
		}
	}
	if r := x.do("PUT", path, admin, `{"password":"pw-0123456789","x":1}`, jsonCT); r.code != 400 {
		t.Fatalf("unknown field %d", r.code)
	}
	if g := get(); g["pending"] != false {
		t.Fatal("a refused password is pending")
	}

	// The otpauth link, exactly as 03 §4.9 writes it.
	pw1 := "pw1-" + randomText(8)
	r := put(pw1)
	uri, _ := r.body["otpauthUri"].(string)
	if r.code != 200 || len(r.body) != 1 ||
		!regexp.MustCompile(`^otpauth://totp/claudam:admin\?secret=[A-Z2-7]{32}&issuer=claudam&algorithm=SHA1&digits=6&period=30$`).MatchString(uri) {
		t.Fatalf("PUT %d %v", r.code, r.body)
	}
	u, _ := url.Parse(uri)
	secret1, _ := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(u.Query().Get("secret"))
	if g := get(); g["set"] != false || g["pending"] != true {
		t.Fatalf("pending %v", g)
	}
	// Not in use before the confirmation.
	if r := x.login(loginBody(pw1, codeOf(secret1))); r.code != 401 {
		t.Fatalf("login before the confirmation %d", r.code)
	}
	// A wrong code: 400 field code, the pending pair stays.
	if r := confirm("000000"); r.code != 400 || r.field() != "code" {
		t.Fatalf("wrong code %d %v", r.code, r.body)
	}
	if g := get(); g["pending"] != true {
		t.Fatal("a wrong code dropped the pending pair")
	}
	ro := x.loginOK("read")
	confirmCode := codeOf(secret1)
	r = confirm(confirmCode)
	if r.code != 200 || r.body["set"] != true || r.body["updatedAt"] == nil || len(r.body) != 2 {
		t.Fatalf("confirm %d %v", r.code, r.body)
	}
	g := get()
	if g["set"] != true || g["pending"] != false || g["updatedAt"] == nil {
		t.Fatalf("after confirm %v", g)
	}
	// The confirming code does not log in; the read session is gone.
	if r := x.login(loginBody(pw1, confirmCode)); r.code != 401 {
		t.Fatalf("the confirming code logs in: %d", r.code)
	}
	if r := x.do("GET", "/api/v1/status", ro, "", nil); r.code != 401 {
		t.Fatalf("read session after confirm %d", r.code)
	}
	if r := confirm(confirmCode); r.code != 409 {
		t.Fatalf("confirm again %d", r.code)
	}
	x.password, x.secret = pw1, secret1
	tok := x.loginOK("")
	ro = x.loginOK("read")

	// A new password: the old pair works until the confirmation; a second
	// PUT replaces the pending one.
	pw2, pw3 := "pw2-"+randomText(8), "pw3-"+randomText(8)
	secret2 := x.putCredential(pw2)
	if r := x.login(loginBody(pw2, codeOf(secret2))); r.code != 401 {
		t.Fatalf("pending pair logs in %d", r.code)
	}
	tok2 := x.loginOK("")
	secret3 := x.putCredential(pw3)
	if r := confirm(codeOf(secret2)); r.code != 400 {
		t.Fatalf("the replaced pending pair confirms %d", r.code)
	}
	code3 := codeOf(secret3)
	if r := confirm(code3); r.code != 200 {
		t.Fatalf("confirm %d %v", r.code, r.body)
	}
	// Every session ends.
	for _, s := range []string{tok, tok2, ro} {
		if r := x.do("GET", "/api/v1/status", s, "", nil); r.code != 401 {
			t.Fatalf("session after a new credential %d", r.code)
		}
	}
	if n := x.count(`SELECT count(*) FROM sessions WHERE revoked_at IS NULL`); n != 0 {
		t.Fatalf("%d sessions not revoked", n)
	}
	if r := x.login(loginBody(pw1, x.code())); r.code != 401 {
		t.Fatalf("old password %d", r.code)
	}
	x.password, x.secret = pw3, secret3
	tok = x.loginOK("")

	// Sessions get 403 on setting and confirming (the state is a read
	// since 2026-12-20); the admin token on the public name 401.
	for _, c := range []struct{ method, path, body string }{
		{"PUT", path, `{"password":"pw-0123456789"}`}, {"POST", path + "/confirm", `{"code":"000000"}`},
	} {
		if r := x.do(c.method, c.path, tok, c.body, jsonCT); r.code != 403 || r.reason() != "NotOpenToSessions" {
			t.Fatalf("session %s %s: %d %v", c.method, c.path, r.code, r.body)
		}
		if r := x.doOn(publicHost, c.method, c.path, admin, c.body, jsonCT); r.code != 401 {
			t.Fatalf("admin token on the public name %s %s: %d", c.method, c.path, r.code)
		}
	}

	// The audit has only the result.
	rows, err := x.e.DB.Pool.Query(x.e.Ctx, `SELECT DISTINCT request_summary::text FROM audit_log WHERE path LIKE '/api/v1/system/admin-credential%' AND actor = 'token'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var s string
		_ = rows.Scan(&s)
		if !regexp.MustCompile(`^\{"result": "(ok|pending|invalid|wrongCode|nothingPending)"\}$`).MatchString(s) {
			t.Fatalf("audit summary %s", s)
		}
	}
	// No secret lands anywhere: passwords, the authenticator secrets in
	// any form, the links, the codes. The secrets are only in
	// admin_credential, encrypted.
	var hash string
	if err := x.e.DB.Pool.QueryRow(x.e.Ctx, `SELECT password_hash FROM admin_credential`).Scan(&hash); err != nil || !strings.HasPrefix(hash, "$argon2id$v=19$") {
		t.Fatalf("hash %.20s %v", hash, err)
	}
	var secrets []string
	for _, s := range [][]byte{secret1, secret2, secret3} {
		b32 := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(s)
		secrets = append(secrets, b32, fmt.Sprintf("%x", s), url.QueryEscape(b32))
	}
	x.noTokens(append(secrets, pw1, pw2, pw3, uri)...)
	x.noCodes(confirmCode, code3)
}

// noCodes checks that the one-time codes are not in the log, the audit
// summaries or the events.
func (x *sessEnv) noCodes(codes ...string) {
	x.t.Helper()
	for _, c := range codes {
		if regexp.MustCompile(`(^|[^0-9])` + c + `([^0-9]|$)`).MatchString(x.log.String()) {
			x.t.Fatal("a one-time code is in the log")
		}
		if x.count(`SELECT count(*) FROM audit_log WHERE request_summary::text LIKE '%' || $1 || '%' OR coalesce(error_code, '') LIKE '%' || $1 || '%'`, c) != 0 ||
			x.count(`SELECT count(*) FROM events WHERE details::text LIKE '%' || $1 || '%' OR message LIKE '%' || $1 || '%'`, c) != 0 {
			x.t.Fatal("a one-time code is stored")
		}
	}
}

// The login, the reauthentication and the session list leave no secret
// behind (06 M12 "密钥不落地").
func TestLoginSecretsNotStored(t *testing.T) {
	x := newSessEnv(t)
	x.setCredential()
	code := x.code()
	r := x.login(loginBody(x.password, code))
	if r.code != 200 {
		t.Fatalf("login %d", r.code)
	}
	tok := r.body["sessionToken"].(string)
	x.advance(6*time.Minute, 6*time.Minute)
	wrongPW := "pw-wrong-" + randomText(6)
	if r := x.login(loginBody(wrongPW, "000000")); r.code != 401 || strings.Contains(r.raw, wrongPW) {
		t.Fatalf("wrong login %d %s", r.code, r.raw)
	}
	re := x.code()
	if r := x.do("POST", "/api/v1/session/reauth", tok, `{"code":"`+re+`"}`, jsonCT); r.code != 200 || strings.Contains(r.raw, re) {
		t.Fatalf("reauth %d", r.code)
	}
	if r := x.do("GET", "/api/v1/sessions", x.e.Keys.Token, "", nil); r.code != 200 || strings.Contains(r.raw, tok) {
		t.Fatalf("sessions %d", r.code)
	}
	b32 := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(x.secret)
	x.noTokens(tok, x.password, wrongPW, b32)
	x.noCodes(code, re)
	// The login audit is only {result, label}.
	if n := x.count(`SELECT count(*) FROM audit_log WHERE path = '/api/v1/session' AND NOT (request_summary - 'result' - 'label') = '{}'::jsonb`); n != 0 {
		t.Fatalf("%d login audits with more than result and label", n)
	}
}

// The host view says how a firewall transaction is confirmed (03 §3.3,
// 06 M12 "外部确认的开关").
func TestFirewallConfirmedBy(t *testing.T) {
	x := newSessEnv(t)
	x.e.AddHost("metal-a", 1, ctltest.Capacity{Cores: 10, MemMiB: 10000, DiskGiB: 100})
	for local, want := range map[bool]string{false: "external", true: "local"} {
		x.s.Firewall = fwconfirm.New(fwconfirm.Config{Local: local})
		r := x.do("GET", "/api/v1/hosts/metal-a", x.e.Keys.Token, "", nil)
		fc, _ := r.body["firewallConfirm"].(map[string]any)
		if r.code != 200 || fc["confirmedBy"] != want {
			t.Fatalf("local %v: %d %v", local, r.code, fc)
		}
	}
}
