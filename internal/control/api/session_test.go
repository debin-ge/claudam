package api

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"claudam/internal/control/credential"
	"claudam/internal/control/ctltest"
	ccsync "claudam/internal/control/sync"
	"claudam/internal/resources"
)

// The Host names of the test servers: the local one takes the admin token,
// the public one only sessions (03 §4.1).
const (
	localHost  = "127.0.0.1:7080"
	publicHost = "claudam.example"
)

// testParams keep argon2 cheap under -race; the real parameters are
// checked in the credential package (06 M12 "密码").
var testParams = credential.Params{Memory: 64, Time: 1, Threads: 1}

// sessEnv is a server with a wall clock and a monotonic clock the test
// moves, and the web admin's credential once a test logs in.
type sessEnv struct {
	t   *testing.T
	e   *ctltest.Env
	s   *Server
	srv *httptest.Server
	log *lockedBuffer
	// hashes counts the argon2 comparisons.
	hashes atomic.Int64

	mu   sync.Mutex
	wall time.Time
	mono time.Duration

	// password and secret are the credential in use, made at run time.
	password string
	secret   []byte
}

func newSessEnv(t *testing.T) *sessEnv {
	t.Helper()
	x := &sessEnv{t: t, e: ctltest.New(t, 3, 4), wall: time.Now().UTC(), log: &lockedBuffer{}}
	x.start()
	return x
}

// start serves a new Server on the same database and keys: a restart.
func (x *sessEnv) start() {
	prev := x.s
	x.s = New(&Server{DB: x.e.DB, Keys: x.e.Keys, Sched: x.e.Sched, Tenants: x.e.Tenants, Status: x.e.Status, DeleteGrace: time.Hour,
		Log:         slog.New(slog.NewTextHandler(x.log, &slog.HandlerOptions{Level: slog.LevelDebug})),
		PublicHosts: []string{publicHost}, PasswordParams: testParams,
		Now:  func() time.Time { x.mu.Lock(); defer x.mu.Unlock(); return x.wall },
		Mono: func() time.Duration { x.mu.Lock(); defer x.mu.Unlock(); return x.mono }})
	x.s.hashHook = func() { x.hashes.Add(1) }
	if prev != nil {
		x.s.SessionIdle, x.s.SessionMax = prev.SessionIdle, prev.SessionMax
		x.s.ReadSessionIdle, x.s.ReadSessionMax = prev.ReadSessionIdle, prev.ReadSessionMax
	}
	x.srv = httptest.NewServer(x.s.Handler())
	x.t.Cleanup(x.srv.Close)
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// noTokens checks that none of the strings is in any table of the
// database or in the log (06 M9 "会话", 06 M12 "密钥不落地").
func (x *sessEnv) noTokens(tokens ...string) {
	x.t.Helper()
	rows, err := x.e.DB.Pool.Query(x.e.Ctx, `SELECT tablename FROM pg_tables WHERE schemaname = 'public'`)
	if err != nil {
		x.t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(tables) < 10 {
		x.t.Fatalf("tables %v %v", tables, err)
	}
	for _, tok := range tokens {
		for _, table := range tables {
			q := `SELECT count(*) FROM ` + pgx.Identifier{table}.Sanitize() + ` r WHERE r::text LIKE '%' || $1 || '%'`
			if n := x.count(q, tok); n != 0 {
				x.t.Fatalf("a secret is stored in %s", table)
			}
		}
		if strings.Contains(x.log.String(), tok) {
			x.t.Fatal("a secret is in the log")
		}
	}
}

// advance moves the wall clock and the monotonic clock.
func (x *sessEnv) advance(wall, mono time.Duration) {
	x.mu.Lock()
	x.wall, x.mono = x.wall.Add(wall), x.mono+mono
	x.mu.Unlock()
}

func (x *sessEnv) now() time.Time {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.wall
}

type resp struct {
	code int
	hdr  http.Header
	body map[string]any
	raw  string
}

func (r resp) reason() string {
	e, _ := r.body["error"].(map[string]any)
	d, _ := e["details"].(map[string]any)
	s, _ := d["reason"].(string)
	return s
}

func (r resp) errCode() string {
	e, _ := r.body["error"].(map[string]any)
	s, _ := e["code"].(string)
	return s
}

func (r resp) field() string {
	e, _ := r.body["error"].(map[string]any)
	d, _ := e["details"].(map[string]any)
	s, _ := d["field"].(string)
	return s
}

// do sends a request on the local Host name.
func (x *sessEnv) do(method, path, tok, body string, hdr map[string]string) resp {
	x.t.Helper()
	return x.doOn(localHost, method, path, tok, body, hdr)
}

// doOn sends a request with the given Host header. The test server's
// peer address is the loopback, as Caddy's is on the host.
func (x *sessEnv) doOn(host, method, path, tok, body string, hdr map[string]string) resp {
	x.t.Helper()
	req, _ := http.NewRequest(method, x.srv.URL+path, bytes.NewBufferString(body))
	req.Host = host
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	res, err := x.srv.Client().Do(req)
	if err != nil {
		x.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp{code: res.StatusCode, hdr: res.Header, body: out, raw: string(raw)}
}

var jsonCT = map[string]string{"Content-Type": "application/json"}

// from is jsonCT with an X-Forwarded-For: the source the rate limits and
// the audit see on the public name.
func from(addr string) map[string]string {
	return map[string]string{"Content-Type": "application/json", "X-Forwarded-For": addr}
}

// login posts a login body on the public name.
func (x *sessEnv) login(body string) resp {
	x.t.Helper()
	return x.doOn(publicHost, "POST", "/api/v1/session", "", body, jsonCT)
}

func loginBody(password, code string) string {
	b, _ := json.Marshal(map[string]string{"password": password, "code": code})
	return string(b)
}

func randomText(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// putCredential sets a new pending password with the admin token and
// returns the authenticator secret from the otpauth link.
func (x *sessEnv) putCredential(password string) []byte {
	x.t.Helper()
	b, _ := json.Marshal(map[string]string{"password": password})
	r := x.do("PUT", "/api/v1/system/admin-credential", x.e.Keys.Token, string(b), jsonCT)
	if r.code != 200 {
		x.t.Fatalf("PUT admin-credential %d %v", r.code, r.body)
	}
	u, err := url.Parse(r.body["otpauthUri"].(string))
	if err != nil {
		x.t.Fatal(err)
	}
	secret, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(u.Query().Get("secret"))
	if err != nil || len(secret) != 20 {
		x.t.Fatalf("secret %d %v", len(secret), err)
	}
	return secret
}

// setCredential sets and confirms a credential with a password made now.
func (x *sessEnv) setCredential() {
	x.t.Helper()
	x.password = "pw-" + randomText(12)
	secret := x.putCredential(x.password)
	code := credential.Code(secret, credential.Step(x.now()))
	if r := x.do("POST", "/api/v1/system/admin-credential/confirm", x.e.Keys.Token, `{"code":"`+code+`"}`, jsonCT); r.code != 200 {
		x.t.Fatalf("confirm %d %v", r.code, r.body)
	}
	x.secret = secret
}

// code returns a one-time code that is valid now. Outside the replay
// tests the last used time step is reset first, so codes are not used up
// by earlier logins of the same test.
func (x *sessEnv) code() string {
	x.t.Helper()
	if x.secret == nil {
		x.setCredential()
	}
	x.exec(`UPDATE admin_credential SET totp_last_step = 0`)
	return credential.Code(x.secret, credential.Step(x.now()))
}

// loginOK logs in and returns the session token: scope "" or "operate"
// with the password and a code on the public name, "read" with the admin
// token through session/read on the local name.
func (x *sessEnv) loginOK(scope string) string {
	x.t.Helper()
	var r resp
	if scope == "read" {
		r = x.do("POST", "/api/v1/session/read", x.e.Keys.Token, `{"label":"web-dev"}`, jsonCT)
	} else {
		code := x.code()
		r = x.login(loginBody(x.password, code))
	}
	if r.code != 200 {
		x.t.Fatalf("login %s %d %v", scope, r.code, r.body)
	}
	tok, _ := r.body["sessionToken"].(string)
	return tok
}

func (x *sessEnv) count(q string, args ...any) int {
	x.t.Helper()
	var n int
	if err := x.e.DB.Pool.QueryRow(x.e.Ctx, q, args...).Scan(&n); err != nil {
		x.t.Fatal(err)
	}
	return n
}

// The password login (03 §4.9, 06 M12 "密码", "两类主机名").
func TestLoginAndSessionAuth(t *testing.T) {
	x := newSessEnv(t)
	admin := x.e.Keys.Token

	// Only on the public name; neither class is refused before anything.
	if r := x.doOn(localHost, "POST", "/api/v1/session", "", loginBody("x", "123456"), jsonCT); r.code != 403 || r.reason() != "PublicHostOnly" {
		t.Fatalf("login on a local name: %d %v", r.code, r.body)
	}
	if r := x.doOn("evil.example", "POST", "/api/v1/session", "", loginBody("x", "123456"), jsonCT); r.code != 403 || r.reason() != "" {
		t.Fatalf("login on another name: %d %v", r.code, r.body)
	}
	// Only application/json, at most 4 KiB.
	r := x.doOn(publicHost, "POST", "/api/v1/session", "", loginBody("x", "123456"), map[string]string{"Content-Type": "text/plain"})
	if r.code != 400 || r.errCode() != resources.CodeSchemaInvalidValue || r.field() != "Content-Type" {
		t.Fatalf("content type: %d %v", r.code, r.body)
	}
	if r := x.login(`{"password":"x","code":"123456","label":"` + strings.Repeat("a", 5000) + `"}`); r.code != 400 {
		t.Fatalf("large body: %d", r.code)
	}
	// The admin token login of M9 is refused plainly.
	for body, field := range map[string]string{`{"token":"` + admin + `"}`: "token", `{"token":"` + admin + `","scope":"read"}`: "token",
		`{"password":"x","code":"1","scope":"operate"}`: "scope"} {
		if r := x.login(body); r.code != 400 || r.errCode() != resources.CodeSchemaInvalidValue || r.field() != field {
			t.Fatalf("%s: %d %v", body, r.code, r.body)
		}
	}
	for _, bad := range []string{`{"password":"x","code":"1","label":"a\u0007b"}`, `{"password":"x","code":"1","label":"` + strings.Repeat("é", 41) + `"}`,
		`{"password":"x","code":"1","extra":"pw-secret-extra"}`, `not json`, `{"password":1,"code":"1"}`,
		`"` + admin + `"`, `["` + admin + `"]`, `{"password":{"nested":"` + admin + `"},"code":"1"}`} {
		if r := x.login(bad); r.code != 400 {
			t.Fatalf("%s: %d", bad, r.code)
		}
	}
	if n := x.hashes.Load(); n != 0 {
		t.Fatalf("%d hashes for bodies refused before the comparison", n)
	}

	// No password set yet: the same 401 as a wrong one, after one hash.
	noCred := x.login(loginBody("pw-not-set-yet-1", "123456"))
	if noCred.code != 401 || noCred.errCode() != resources.CodeUnauthorized || x.hashes.Load() != 1 {
		t.Fatalf("no credential: %d %v, %d hashes", noCred.code, noCred.body, x.hashes.Load())
	}

	x.setCredential()
	code := credential.Code(x.secret, credential.Step(x.now())+1)
	wrongPW := x.login(loginBody(x.password+"x", code))
	wrongCode := x.login(loginBody(x.password, "000000"))
	both := x.login(loginBody("pw-wrong-wrong", "000000"))
	if x.hashes.Load() != 4 {
		t.Fatalf("%d hashes after three wrong logins", x.hashes.Load())
	}
	for _, w := range []resp{wrongPW, wrongCode, both} {
		if w.code != 401 || w.raw != noCred.raw {
			t.Fatalf("a wrong login differs: %d %s vs %s", w.code, w.raw, noCred.raw)
		}
	}

	// Right: an operate session of the password login.
	r = x.doOn(publicHost, "POST", "/api/v1/session", "", `{"password":"`+x.password+`","code":"`+code+`","label":"laptop"}`,
		map[string]string{"Content-Type": "application/json; charset=utf-8", "User-Agent": "Mozilla/5.0 " + strings.Repeat("x", 300)})
	if r.code != 200 {
		t.Fatalf("login %d %v", r.code, r.body)
	}
	tok := r.body["sessionToken"].(string)
	sess := r.body["session"].(map[string]any)
	now := x.now()
	if !strings.HasPrefix(tok, "cls_") || len(tok) != 4+43 || sess["scope"] != "operate" || sess["auth"] != "password" ||
		sess["actor"] != "admin" || sess["label"] != "laptop" {
		t.Fatalf("login answer %v", r.body)
	}
	for k, want := range map[string]time.Duration{"reauthUntil": 5 * time.Minute, "idleExpiresAt": 30 * time.Minute, "expiresAt": 12 * time.Hour} {
		got, err := time.Parse(time.RFC3339Nano, sess[k].(string))
		if d := got.Sub(now) - want; err != nil || d < -time.Millisecond || d > time.Millisecond {
			t.Fatalf("%s %v, want now + %v", k, sess[k], want)
		}
	}
	id := sess["id"].(string)
	// The same code again is refused, and so after a restart: the time
	// step is in the database (06 M12 "一次性码").
	if r := x.login(loginBody(x.password, code)); r.code != 401 {
		t.Fatalf("replayed code: %d", r.code)
	}
	x.start()
	if r := x.login(loginBody(x.password, code)); r.code != 401 {
		t.Fatalf("replayed code after a restart: %d", r.code)
	}
	// Only the SHA-256 of the token is stored, with no admin token
	// fingerprint.
	sum := sha256.Sum256([]byte(tok))
	if x.count(`SELECT count(*) FROM sessions WHERE id = $1 AND token_sha256 = $2 AND length(user_agent) = 200 AND auth = 'password'
		AND scope = 'operate' AND admin_token_fp = '' AND reauth_at IS NOT NULL`, id, sum[:]) != 1 {
		t.Fatal("session row")
	}
	// The login audit is the fixed summary with the new session as actor
	// and the source; nothing of the body beyond the label.
	var actor, summary, src string
	if err := x.e.DB.Pool.QueryRow(x.e.Ctx, `SELECT actor, request_summary::text, source FROM audit_log WHERE path = '/api/v1/session' AND result_status = 200`).
		Scan(&actor, &summary, &src); err != nil {
		t.Fatal(err)
	}
	if actor != "session:"+id || summary != `{"label": "laptop", "result": "ok"}` || src != "127.0.0.1" {
		t.Fatalf("audit %s %s %s", actor, summary, src)
	}
	if x.count(`SELECT count(*) FROM audit_log WHERE path = '/api/v1/session' AND request_summary->>'result' = 'wrongCredential'`) != 6 {
		t.Fatal("wrong logins not audited as wrongCredential")
	}

	// The session works on both names; the admin token only on the local one.
	for _, host := range []string{localHost, publicHost} {
		if r := x.doOn(host, "GET", "/api/v1/session", tok, "", nil); r.code != 200 || r.body["via"] != "session" || r.body["session"].(map[string]any)["id"] != id {
			t.Fatalf("whoami on %s: %d %v", host, r.code, r.body)
		}
	}
	if r := x.do("GET", "/api/v1/session", admin, "", nil); r.code != 200 || r.body["via"] != "token" || r.body["session"] != nil {
		t.Fatalf("whoami token %d %v", r.code, r.body)
	}
	if r := x.do("GET", "/api/v1/session", "", "", nil); r.code != 401 {
		t.Fatalf("whoami anonymous %d", r.code)
	}
	if r := x.do("GET", "/api/v1/status", "cls_"+strings.Repeat("A", 43), "", nil); r.code != 401 {
		t.Fatalf("unknown session %d", r.code)
	}

	// Reads are open; a cookie alone is nothing.
	if r := x.do("GET", "/api/v1/status", tok, "", nil); r.code != 200 {
		t.Fatalf("status %d", r.code)
	}
	if r := x.do("GET", "/api/v1/status", "", "", map[string]string{"Cookie": "claudam_session=" + tok}); r.code != 401 {
		t.Fatalf("cookie only %d", r.code)
	}
	// All three tiers are open (M9-08): admin-only routes are refused
	// without reading the body; so is a request without a valid token.
	for _, c := range []struct{ method, path, tok string }{
		{"POST", "/api/v1/hosts/metal-a/actions/probe-trial", tok}, {"POST", "/api/v1/hosts/metal-a/enroll", tok},
		{"POST", "/api/v1/system/takeover", tok},
		{"POST", "/api/v1/hosts", tok}, {"POST", "/api/v1/session/read", tok},
		{"PUT", "/api/v1/system/admin-credential", tok}, {"POST", "/api/v1/system/admin-credential/confirm", tok},
		{"POST", "/api/v1/hosts/metal-a/actions/cordon", ""}, {"POST", "/api/v1/proxies/import", "cls_unknown"},
	} {
		body := &spyBody{}
		req := httptest.NewRequest(c.method, c.path, nil)
		req.Body, req.Host = body, localHost
		if c.tok != "" {
			req.Header.Set("Authorization", "Bearer "+c.tok)
		}
		rec := httptest.NewRecorder()
		x.s.Handler().ServeHTTP(rec, req)
		want := 403
		if c.tok != tok {
			want = 401
		}
		if rec.Code != want || body.read {
			t.Fatalf("%s %s: %d, body read %v", c.method, c.path, rec.Code, body.read)
		}
		if want == 403 && !strings.Contains(rec.Body.String(), "NotOpenToSessions") {
			t.Fatalf("%s %s: %s", c.method, c.path, rec.Body.String())
		}
	}
	// Since 2026-12-20 the credential state is a read (no secret in it).
	if r := x.do("GET", "/api/v1/system/admin-credential", tok, "", nil); r.code != 200 || r.body["otpRequired"] != true || r.body["set"] != true {
		t.Fatalf("session reads the credential state: %d %v", r.code, r.body)
	}
	// Tier 2 routes, the root password among them, reach their handlers
	// with an operate session (M9-07): no such tenant or host.
	for _, c := range []struct{ method, path string }{
		{"GET", "/api/v1/tenants/cc0001/credentials?confirm=cc0001"}, {"DELETE", "/api/v1/tenants/cc0001?confirm=cc0001"},
		{"POST", "/api/v1/hosts/nope/actions/allow-bulk-delete"},
	} {
		if r := x.do(c.method, c.path, tok, `{"count":1,"validSeconds":60,"confirm":"nope"}`, jsonCT); r.code != 404 {
			t.Fatalf("session %s %s: %d %v", c.method, c.path, r.code, r.body)
		}
	}
	// Tier 3 routes reach their handlers right after the login (M9-08;
	// the login counts as a one-time code): no such host.
	mergeCT := map[string]string{"Content-Type": "application/merge-patch+json"}
	for _, c := range tier3Calls(mergeCT) {
		if r := x.do(c.method, c.path, tok, c.body, c.ct); r.code != 404 {
			t.Fatalf("session %s %s: %d %v", c.method, c.path, r.code, r.body)
		}
	}
	// A refused session call is audited with the session as actor.
	if x.count(`SELECT count(*) FROM audit_log WHERE path = '/api/v1/hosts/metal-a/actions/probe-trial' AND actor = $1 AND result_status = 403 AND source = 'local'`, "session:"+id) != 1 {
		t.Fatal("refused call not audited")
	}
	// A tier 1 route reaches its handler with an operate session.
	if r := x.do("POST", "/api/v1/hosts/nope/actions/cordon", tok, "", nil); r.code != 404 {
		t.Fatalf("session cordon %d %v", r.code, r.body)
	}
	// The admin token still calls everything on the local name, audited as token.
	if r := x.do("POST", "/api/v1/hosts/nope/actions/cordon", admin, "", nil); r.code != 404 {
		t.Fatalf("admin cordon %d", r.code)
	}
	if x.count(`SELECT count(*) FROM audit_log WHERE path = '/api/v1/hosts/nope/actions/cordon' AND actor = 'token' AND source = 'local'`) != 1 {
		t.Fatal("admin token actor")
	}

	// A read session reads, may log out, and nothing else.
	ro := x.loginOK("read")
	if r := x.do("GET", "/api/v1/tenants", ro, "", nil); r.code != 200 {
		t.Fatalf("read session list %d", r.code)
	}
	for _, c := range []struct{ method, path string }{
		{"GET", "/api/v1/tenants/cc0001/credentials?confirm=cc0001"}, {"GET", "/api/v1/tenants/cc0001/credentials/access-key?confirm=cc0001"},
		{"POST", "/api/v1/hosts/metal-a/actions/cordon"}, {"PATCH", "/api/v1/tenants/cc0001"}, {"POST", "/api/v1/system/takeover"},
	} {
		if r := x.do(c.method, c.path, ro, `{}`, jsonCT); r.code != 403 || r.reason() != "ReadScope" {
			t.Fatalf("read %s %s: %d %v", c.method, c.path, r.code, r.body)
		}
	}

	// Logging in with an old session in the header revokes it.
	tok2 := x.doOn(publicHost, "POST", "/api/v1/session", tok, loginBody(x.password, x.code()), jsonCT).body["sessionToken"].(string)
	if r := x.do("GET", "/api/v1/status", tok, "", nil); r.code != 401 {
		t.Fatalf("old session after re-login %d", r.code)
	}
	// Logout.
	r = x.do("DELETE", "/api/v1/session", tok2, "", nil)
	if r.code != 204 || r.hdr.Get("Clear-Site-Data") != `"cache", "storage"` {
		t.Fatalf("logout %d %v", r.code, r.hdr)
	}
	if r := x.do("GET", "/api/v1/session", tok2, "", nil); r.code != 401 {
		t.Fatalf("after logout %d", r.code)
	}
	if r := x.do("DELETE", "/api/v1/session", admin, "", nil); r.code != 204 || r.hdr.Get("Clear-Site-Data") != "" {
		t.Fatalf("logout via token %d", r.code)
	}
	// A read session can log out too.
	if r := x.do("DELETE", "/api/v1/session", ro, "", nil); r.code != 204 {
		t.Fatalf("read logout %d", r.code)
	}
	x.noTokens(admin, tok, tok2, ro, x.password)

	// A session outlives a restart of claudam-control.
	live := x.loginOK("")
	x.start()
	if r := x.do("GET", "/api/v1/session", live, "", nil); r.code != 200 {
		t.Fatalf("after restart %d", r.code)
	}
	x.noTokens(live)
}

type call struct {
	method, path, body string
	ct                 map[string]string
}

// tier3Calls are the six tier 3 routes on a host that does not exist.
func tier3Calls(mergeCT map[string]string) []call {
	return []call{
		{"PATCH", "/api/v1/hosts/nope/config", `{}`, mergeCT},
		{"POST", "/api/v1/hosts/nope/actions/firewall-apply", `{}`, jsonCT},
		{"POST", "/api/v1/hosts/nope/actions/upgrade-packages", `{"confirm":"nope"}`, jsonCT},
		{"POST", "/api/v1/hosts/nope/actions/reboot", `{"confirm":"nope"}`, jsonCT},
		{"PUT", "/api/v1/hosts/nope/agent-release", `{"version":"1.0.0"}`, jsonCT},
		{"POST", "/api/v1/hosts/nope/actions/reinstall-agent", `{"confirm":"nope"}`, jsonCT},
	}
}

func TestSessionWorksWhileReadOnly(t *testing.T) {
	x := newSessEnv(t)
	reason := "restored from backup"
	if err := x.e.DB.SetReadOnly(x.e.Ctx, &reason); err != nil {
		t.Fatal(err)
	}
	tok := x.loginOK("")
	ro := x.loginOK("read")
	if r := x.do("GET", "/api/v1/session", tok, "", nil); r.code != 200 {
		t.Fatalf("whoami %d", r.code)
	}
	if r := x.do("POST", "/api/v1/session/reauth", tok, `{"code":"`+x.code()+`"}`, jsonCT); r.code != 200 {
		t.Fatalf("reauth %d %v", r.code, r.body)
	}
	for _, s := range []string{tok, ro} {
		if r := x.do("DELETE", "/api/v1/session", s, "", nil); r.code != 204 {
			t.Fatalf("logout %d %v", r.code, r.body)
		}
	}
	// Setting the credential is the control plane's own record too.
	x.putCredential("pw-while-read-only")
	if r := x.do("POST", "/api/v1/system/admin-credential/confirm", x.e.Keys.Token, `{"code":"000000"}`, jsonCT); r.code != 400 {
		t.Fatalf("confirm while read-only %d %v", r.code, r.body)
	}
}

func TestSessionHeaders(t *testing.T) {
	x := newSessEnv(t)
	for _, r := range []resp{
		x.do("GET", "/api/v1/status", x.e.Keys.Token, "", nil),
		x.do("GET", "/api/v1/status", "", "", nil),
		x.do("GET", "/api/v1/nothing-here", x.e.Keys.Token, "", nil),
		x.login(loginBody("pw-wrong-wrong", "000000")),
		x.doOn(publicHost, "GET", "/api/v1/status", x.e.Keys.Token, "", nil),
	} {
		if r.hdr.Get("Cache-Control") != "no-store" || r.hdr.Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("%d headers %v", r.code, r.hdr)
		}
	}
	r := x.doOn("evil.example:7080", "GET", "/api/v1/status", x.e.Keys.Token, "", nil)
	if r.code != 403 || r.hdr.Get("Cache-Control") != "no-store" {
		t.Fatalf("Host refused %d %v", r.code, r.hdr)
	}
}

// The operate sessions of the password login idle 30 minutes and live 12
// hours; the read sessions 7 and 30 days; both on the monotonic clock too
// (06 M12 "有效期", 11 §3.5).
func TestSessionLifetime(t *testing.T) {
	x := newSessEnv(t)
	if x.s.SessionIdle != 30*time.Minute || x.s.SessionMax != 12*time.Hour || x.s.ReadSessionIdle != 7*24*time.Hour || x.s.ReadSessionMax != 30*24*time.Hour {
		t.Fatalf("defaults %v %v %v %v", x.s.SessionIdle, x.s.SessionMax, x.s.ReadSessionIdle, x.s.ReadSessionMax)
	}
	ok := func(tok string) bool { return x.do("GET", "/api/v1/status", tok, "", nil).code == 200 }

	// Operate: used every 25 minutes it lives 12 hours.
	tok := x.loginOK("")
	for i := 0; i < 30; i++ {
		x.advance(25*time.Minute, 25*time.Minute)
		if want := (i+1)*25 < 12*60; ok(tok) != want {
			t.Fatalf("used every 25 min, at %d min: want %v", (i+1)*25, want)
		}
	}
	tok = x.loginOK("")
	x.advance(31*time.Minute, 31*time.Minute)
	if ok(tok) {
		t.Fatal("idle past 30 minutes")
	}
	// Read: idle 7 days, at most 30.
	ro := x.loginOK("read")
	for i := 0; i < 6; i++ {
		x.advance(6*24*time.Hour, 6*24*time.Hour)
		if want := i < 4; ok(ro) != want {
			t.Fatalf("read session used every 6 days, at %d: want %v", i, want)
		}
	}
	ro = x.loginOK("read")
	x.advance(7*24*time.Hour+time.Minute, 7*24*time.Hour+time.Minute)
	if ok(ro) {
		t.Fatal("read session idle past 7 days")
	}

	// The wall clock set back does not extend a session this process
	// has seen: the monotonic deadline still ends it.
	tok = x.loginOK("")
	if !ok(tok) {
		t.Fatal("fresh session")
	}
	x.advance(-2*time.Hour, 31*time.Minute)
	if ok(tok) {
		t.Fatal("wall clock set back extended the idle limit")
	}
	tok = x.loginOK("")
	for i := 0; i < 30; i++ {
		x.advance(-time.Hour, 25*time.Minute)
		if want := (i+1)*25 < 12*60; ok(tok) != want {
			t.Fatalf("monotonic use at %d min: want %v", (i+1)*25, want)
		}
	}
	// The wall clock moved forward ends it as well.
	tok = x.loginOK("")
	x.advance(13*time.Hour, 0)
	if ok(tok) {
		t.Fatal("wall clock past the maximum")
	}

	// A new admin token ends the read sessions only (08 rule 8.9).
	tok, ro = x.loginOK(""), x.loginOK("read")
	old := x.e.Keys.Token
	x.e.Keys.Token = old + "-rotated"
	x.start()
	if !ok(tok) {
		t.Fatal("an operate session ended with the admin token")
	}
	if ok(ro) {
		t.Fatal("a read session survived a new admin token")
	}
	if fresh := x.loginOK("read"); !ok(fresh) {
		t.Fatal("a read session of the new admin token is refused")
	}
	if r := x.do("POST", "/api/v1/session/read", old, `{}`, jsonCT); r.code != 401 {
		t.Fatalf("old admin token gets a read session: %d", r.code)
	}
	x.e.Keys.Token = old
	x.start()

	// An operate session the admin token gave before M12 is refused.
	m9 := SessionTokenPrefix + strings.Repeat("B", 43)
	sum := sha256.Sum256([]byte(m9))
	x.exec(`INSERT INTO sessions (id, token_sha256, admin_token_fp, scope, actor, expires_at) VALUES ('m9-operate', $1, $2, 'operate', 'admin', $3)`,
		sum[:], adminTokenFP(old), x.now().Add(time.Hour))
	if ok(m9) {
		t.Fatal("an operate session of the admin token is taken")
	}

	// last_used_at is written at most once a minute.
	tok = x.loginOK("")
	sum = sha256.Sum256([]byte(tok))
	read := func() time.Time {
		var at time.Time
		_ = x.e.DB.Pool.QueryRow(x.e.Ctx, `SELECT last_used_at FROM sessions WHERE token_sha256 = $1`, sum[:]).Scan(&at)
		return at
	}
	first := read()
	x.advance(30*time.Second, 30*time.Second)
	ok(tok)
	if !read().Equal(first) {
		t.Fatal("touched within a minute")
	}
	x.advance(31*time.Second, 31*time.Second)
	ok(tok)
	if read().Equal(first) {
		t.Fatal("not touched after a minute")
	}

	// Cleanup: dead for 30 days, each kind by its own idle limit.
	x.advance(SessionRetention+31*24*time.Hour, SessionRetention+31*24*time.Hour)
	live, liveRead := x.loginOK(""), x.loginOK("read")
	x.exec(`INSERT INTO sessions (id, token_sha256, admin_token_fp, scope, actor, expires_at, last_used_at) VALUES ('read-idle-20d', '\x01', $1, 'read', 'admin', $2, $3)`,
		adminTokenFP(old), x.now().Add(10*24*time.Hour), x.now().Add(-20*24*time.Hour))
	if err := x.s.PruneSessions(x.e.Ctx); err != nil {
		t.Fatal(err)
	}
	if n := x.count(`SELECT count(*) FROM sessions`); n != 3 || !ok(live) || !ok(liveRead) {
		t.Fatalf("after cleanup %d sessions", n)
	}
	x.s.sess.mu.Lock()
	seen := len(x.s.sess.seen)
	x.s.sess.mu.Unlock()
	if seen != 2 {
		t.Fatalf("monotonic deadlines kept for %d sessions", seen)
	}
}

func TestTakeoverEndsSessionsKeepsCredential(t *testing.T) {
	x := newSessEnv(t)
	x.s.Sync = ccsync.New(ccsync.Config{DB: x.e.DB, Keys: x.e.Keys})
	tok := x.loginOK("")
	if r := x.do("POST", "/api/v1/system/takeover", x.e.Keys.Token, `{"confirm":"takeover"}`, jsonCT); r.code != 200 {
		t.Fatalf("takeover %d %v", r.code, r.body)
	}
	if n := x.count(`SELECT count(*) FROM sessions`); n != 0 {
		t.Fatalf("%d sessions after takeover", n)
	}
	if r := x.do("GET", "/api/v1/status", tok, "", nil); r.code != 401 {
		t.Fatalf("session after takeover %d", r.code)
	}
	// The credential is not cleared (05 §2.5): the same password logs in.
	if x.count(`SELECT count(*) FROM admin_credential WHERE password_hash IS NOT NULL`) != 1 {
		t.Fatal("takeover cleared the credential")
	}
	x.loginOK("")
}

func TestAllowListByBody(t *testing.T) {
	for body, want := range map[string]Tier{
		``: Tier1, `{}`: Tier1, `{"work":{"power":"Stopped"}}`: Tier1, `{"limits":{"maxConnections":100,"newTcpPerSecond":10,"newUdpPerSecond":10}}`: Tier1, `{"proxy":null}`: Tier1,
		`{"proxy":"auto"}`: Tier2, `{"proxy":{"id":3}}`: Tier2, `{"work":{"power":"Stopped"},"proxy":"auto"}`: Tier2,
		`{"Proxy":"auto"}`: Tier2, `not json`: Tier2,
	} {
		if got := patchTenantTier([]byte(body)); got != want {
			t.Errorf("PATCH tenant %s: %v, want %v", body, got, want)
		}
	}
	for body, want := range map[string]Tier{
		``: Tier1, `{"scope":"Steps"}`: Tier1, `{"scope":"Flapping"}`: Tier2, `{"scope":"DeleteQuota"}`: Tier2,
		`{"scope":"steps"}`: Tier2, `{}`: Tier2, `{"scope":"Steps","x":1}`: Tier2,
	} {
		if got := retryTier([]byte(body)); got != want {
			t.Errorf("retry %s: %v, want %v", body, got, want)
		}
	}

	// With tier 1 open and tier 2 closed (as between M9-06 and M9-07), the
	// body decides.
	x := newSessEnv(t)
	x.s.openTiers[Tier1], x.s.openTiers[Tier2], x.s.openTiers[Tier3] = true, false, false
	tok := x.loginOK("")
	if r := x.do("PATCH", "/api/v1/tenants/cc0001", tok, `{"work":{"power":"Stopped"}}`, jsonCT); r.code != 404 {
		t.Fatalf("tier 1 patch %d %v", r.code, r.body)
	}
	if r := x.do("PATCH", "/api/v1/tenants/cc0001", tok, `{"proxy":"auto"}`, jsonCT); r.code != 403 || r.reason() != "NotOpenToSessions" {
		t.Fatalf("tier 2 patch %d %v", r.code, r.body)
	}
	if r := x.do("POST", "/api/v1/hosts/nope/actions/retry", tok, `{"scope":"Steps"}`, jsonCT); r.code != 404 {
		t.Fatalf("retry Steps %d %v", r.code, r.body)
	}
	if r := x.do("POST", "/api/v1/hosts/nope/actions/retry", tok, `{"scope":"Flapping"}`, jsonCT); r.code != 403 {
		t.Fatalf("retry Flapping %d %v", r.code, r.body)
	}
	if r := x.do("POST", "/api/v1/hosts/nope/actions/cordon", tok, ``, nil); r.code != 404 {
		t.Fatalf("tier 1 cordon %d %v", r.code, r.body)
	}
	if r := x.do("POST", "/api/v1/hosts/nope/actions/reboot", tok, `{}`, jsonCT); r.code != 403 {
		t.Fatalf("tier 3 reboot %d %v", r.code, r.body)
	}

	// As shipped (all three tiers open, M9-08): the tier-2 bodies reach
	// the handlers too, and so does tier 3.
	y := newSessEnv(t)
	for tier, open := range sessionOpenTiers {
		y.s.openTiers[tier] = open
	}
	tok = y.loginOK("")
	for _, c := range []struct{ method, path, body string }{
		{"PATCH", "/api/v1/tenants/cc0001", `{"proxy":"auto"}`},
		{"PATCH", "/api/v1/tenants/cc0001", `{"proxy":{"id":3}}`},
		{"POST", "/api/v1/tenants/cc0001/actions/retry", `{"scope":"Flapping"}`},
		{"POST", "/api/v1/hosts/nope/actions/retry", `{"scope":"DeleteQuota"}`},
		{"POST", "/api/v1/hosts/nope/access-point/actions/retry", `{"scope":"Flapping"}`},
	} {
		if r := y.do(c.method, c.path, tok, c.body, jsonCT); r.code != 404 {
			t.Fatalf("tier 2 open: %s %s %s: %d %v", c.method, c.path, c.body, r.code, r.body)
		}
	}
	if r := y.do("POST", "/api/v1/hosts/nope/actions/reboot", tok, `{"confirm":"nope"}`, jsonCT); r.code != 404 {
		t.Fatalf("tier 3 reboot as shipped %d %v", r.code, r.body)
	}
	if r := y.do("POST", "/api/v1/hosts/nope/actions/probe-trial", tok, `{"confirm":"nope"}`, jsonCT); r.code != 403 || r.reason() != "NotOpenToSessions" {
		t.Fatalf("admin-only probe-trial as shipped %d %v", r.code, r.body)
	}
}

// The allow-list has a row for every route and no other, and it is the
// table of 11 §6 (03 §4.9, 08 rule 8.8), with reauthentication where 11
// §6 wants it.
func TestAllowListMatchesRoutesAndDoc(t *testing.T) {
	s := New(&Server{})
	served := map[string]bool{}
	for _, p := range s.patterns {
		served[p] = true
		if _, ok := allowList[p]; !ok {
			t.Errorf("route %s has no allow-list row", p)
		}
	}
	for p := range allowList {
		if !served[p] {
			t.Errorf("allow-list row %s is not a route", p)
		}
	}

	// 11 §6, row by row ("…" is /api/v1). Reads are open except the root
	// password, the login private key and the credential state; login,
	// reauthentication, whoami and logout are not tiered.
	doc := map[Tier][]string{
		Tier1: {
			"PUT /software",
			"POST /tenants", "PUT /tenants/{id}/access-key",
			"POST /tenants/{id}/actions/verify", "POST /tenants/{id}/actions/restart-gateway-services",
			"POST /tenants/{id}/actions/undelete",
			"POST /proxies/{id}/test", "POST /proxies/{id}/quality", "POST /proxies/import", "PATCH /proxies/{id}", "POST /hosts/{h}/actions/resume-proxy-swap",
			"POST /hosts/{h}/actions/cordon", "POST /hosts/{h}/actions/uncordon", "POST /hosts/{h}/actions/pause",
			"POST /hosts/{h}/actions/resume", "POST /hosts/{h}/actions/run-checks",
			"POST /templates/{name}/actions/retry",
			"POST /system/backup", "POST /events/ack", "DELETE /sessions/{id}", "PUT /system/registration",
			"PATCH /users/{id}", "POST /products", "PATCH /products/{id}", "POST /orders/{id}/reconcile", "POST /orders/{id}/retry",
			"POST /announcements", "PATCH /announcements/{id}", "DELETE /announcements/{id}",
		},
		Tier2: {
			"PUT /payments/settings", "PUT /payments/stripe/{mode}", "DELETE /payments/stripe/{mode}", "POST /payments/end-recovery", "POST /orders/{id}/hold", "POST /orders/{id}/release", "POST /orders/{id}/close",
			"DELETE /proxies/{id}", "DELETE /tenants/{id}", "POST /tenants/{id}/actions/reset-work", "POST /tenants/{id}/actions/rebuild-gateway",
			"DELETE /tenants/{id}/access-key", "PUT /tenants/{id}/services", "PUT /tenants/{id}/meridian/frozen", "GET /tenants/{id}/credentials", "GET /system/admin-credential/otpauth",
			"GET /tenants/{id}/credentials/access-key", "DELETE /tenants/{id}/credentials/access-key",
			"POST /tenants/{id}/actions/generate-access-key",
			"POST /templates", "PUT /hosts/{h}/default-templates", "DELETE /templates/{name}", "PATCH /hosts/{h}/access-point", "POST /hosts/{h}/access-point/actions/rebuild",
			"DELETE /hosts/{h}/access-point", "POST /hosts/{h}/actions/allow-bulk-delete",
			"PUT /software/{name}", "DELETE /software/{name}",
			"PUT /system/backup-remote", "DELETE /system/backup-remote", "POST /system/backup-remote/test",
			"PUT /system/mail", "DELETE /system/mail", "POST /system/mail/test",
			"PUT /system/google-login", "DELETE /system/google-login",
			"DELETE /users/{id}", "PUT /tenants/{id}/owner",
		},
		Tier3: {
			"PATCH /hosts/{h}/config", "POST /hosts/{h}/actions/firewall-apply", "POST /hosts/{h}/actions/upgrade-packages",
			"POST /hosts/{h}/actions/reboot", "PUT /hosts/{h}/agent-release", "POST /hosts/{h}/actions/reinstall-agent",
			"POST /hosts/{h}/migrate-layout", "POST /hosts/{h}/migrate-objects", "PUT /system/admin-credential/otp",
		},
		TierAdminOnly: {
			"POST /hosts", "POST /hosts/{h}/enroll", "POST /hosts/{h}/actions/probe-trial", "POST /system/takeover",
			"POST /hosts/{h}/resources/{kind}/{name}/held",
			"POST /session/read", "PUT /system/admin-credential", "POST /system/admin-credential/confirm",
		},
		TierSession: {"POST /session", "GET /session/login-options", "POST /session/reauth", "GET /session", "DELETE /session"},
	}
	// Reauthentication (11 §6, 03 §4.9 step 4): the root password, the
	// login private key, the backup upload settings, the accounts of the
	// portal and of the payments, and every tier 3 route.
	reauthRoutes := []string{"GET /tenants/{id}/credentials", "GET /tenants/{id}/credentials/access-key",
		"PUT /system/backup-remote", "DELETE /system/backup-remote", "POST /system/backup-remote/test",
		"PUT /system/mail", "DELETE /system/mail", "POST /system/mail/test",
		"PUT /system/google-login", "DELETE /system/google-login",
		"PUT /payments/stripe/{mode}", "DELETE /payments/stripe/{mode}",
		"GET /system/admin-credential/otpauth"}
	// Tier 1 or 2 by the body: PATCH tenant (proxy is tier 2) and the
	// retries of tenants, hosts and access points (Flapping, DeleteQuota
	// are tier 2).
	byBody := []string{"PATCH /tenants/{id}", "POST /tenants/{id}/actions/retry", "POST /hosts/{h}/actions/retry",
		"POST /hosts/{h}/access-point/actions/retry"}
	full := func(r string) string {
		m, p, _ := strings.Cut(r, " ")
		return m + " /api/v1" + p
	}
	want := map[string]Tier{}
	for tier, rows := range doc {
		for _, r := range rows {
			want[full(r)] = tier
		}
	}
	mutating := 0
	for p, row := range allowList {
		m, _, _ := strings.Cut(p, " ")
		short := strings.Replace(p, " /api/v1", " ", 1)
		if m != "GET" && row.Tier != TierSession {
			mutating++
		}
		if got, wantR := row.wantsReauth(row.Tier), slices.Contains(reauthRoutes, short) || row.Tier == Tier3; got != wantR {
			t.Errorf("%s: reauthentication %v, 11 §6 says %v", p, got, wantR)
		}
		if slices.Contains(byBody, short) {
			if row.ByBody == nil || row.Min != Tier1 || row.Tier != Tier2 || row.Reauth {
				t.Errorf("%s should be tier 1 or 2 by body", p)
			}
			continue
		}
		if row.ByBody != nil {
			t.Errorf("%s is tiered by body, not in 11 §6", p)
		}
		w, ok := want[p]
		if !ok {
			if m != "GET" {
				t.Errorf("%s: mutating route not in the 11 §6 table", p)
			} else if row.Tier != TierRead {
				t.Errorf("%s: read route is %v", p, row.Tier)
			}
			continue
		}
		if row.Tier != w {
			t.Errorf("%s: tier %v, 11 §6 says %v", p, row.Tier, w)
		}
	}
	for p := range want {
		if _, ok := allowList[p]; !ok {
			t.Errorf("11 §6 row %s missing from the allow-list", p)
		}
	}
	// 43 mutating routes (11 §6), the second batch's two (the note goes by
	// the existing PATCH), M10's two install item routes, M10-10's two
	// login key routes (generate, drop the stored private key), M11-06's
	// migrate-layout, M11-07's migrate-objects, M12's three admin-token
	// routes (read session, set and confirm the credential) and M12-11's
	// connection test, M12-12's one-time code switch, M13-06's service
	// ports, M14-05's four (the SMTP account and registration), M14-06's
	// two (the Google client), M14-07's eight (users, requests, the
	// owner of a tenant, announcements) and M14-08A's one (the entrance to
	// a Meridian) and M14-17's one (the order of the install items),
	// plus the three proxy routes (connection, quality and deletion).
	if mutating != 76-2+9+2 {
		t.Errorf("%d mutating routes, 11 §6 counts 43, the second batch's two, M10's two, M10-10's two, M11-06's one, M11-07's one, M12's three, M12-11's one, M12-12's one, M13-06's one, M14-05's four, M14-06's two, M14-07's eight, M14-08A's one and M14-17's one plus three proxy routes, replacing two approval routes with nine commerce routes and two for the Stripe keys", mutating)
	}
	// M9-06 opened tier 1, M9-07 tier 2, M9-08 tier 3 (10 M9-06 to M9-08);
	// admin-only routes never open.
	for _, tier := range []Tier{Tier1, Tier2, Tier3} {
		if !sessionOpenTiers[tier] {
			t.Errorf("tier %v is not open", tier)
		}
	}
	if sessionOpenTiers[TierAdminOnly] {
		t.Error("admin-only routes are open")
	}
}

// The admin token fingerprint is an HMAC, not the token's SHA-256 (05
// §2.5).
func TestSessionFingerprint(t *testing.T) {
	a, b := adminTokenFP("token-a-0123456789012345678901234567"), adminTokenFP("token-b-0123456789012345678901234567")
	if bytes.Equal(a, b) || len(a) != 32 {
		t.Fatal("fingerprint")
	}
	sum := sha256.Sum256([]byte("token-a-0123456789012345678901234567"))
	if bytes.Equal(a, sum[:]) {
		t.Fatal("fingerprint is the plain SHA-256 of the token")
	}
}

// spyBody records whether the handler read the request body.
type spyBody struct{ read bool }

func (b *spyBody) Read([]byte) (int, error) { b.read = true; return 0, io.EOF }
func (b *spyBody) Close() error             { return nil }
