package portal

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"claudam/internal/control/credential"
	"claudam/internal/control/ctltest"
	"claudam/internal/store/pg"
	"claudam/internal/store/pg/pgtest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Stop()
	os.Exit(code)
}

const testOrigin = "https://claudam.example"

var testParams = credential.Params{Memory: 64, Time: 1, Threads: 1}

// env is a portal on a throwaway control plane, with clocks the test moves.
type env struct {
	t   *testing.T
	e   *ctltest.Env
	s   *Server
	log *lockedBuffer
	// hashes counts the password comparisons.
	hashes   atomic.Int64
	readOnly atomic.Bool
	// What the next start is configured with.
	mail      Mailer
	google    GoogleClient
	pilotOnly bool
	pilot     []string
	// environments is what the portal reaches tenants with.
	environments Environments

	mu   sync.Mutex
	mono time.Duration
	skew time.Duration
}

func newEnv(t *testing.T) *env {
	t.Helper()
	x := &env{t: t, e: ctltest.New(t, 3, 4), log: &lockedBuffer{}}
	x.start()
	return x
}

// start serves a new portal on the same database: a restart.
func (x *env) start() {
	x.t.Helper()
	s, err := New(x.config())
	if err != nil {
		x.t.Fatal(err)
	}
	s.hashHook = func() { x.hashes.Add(1) }
	x.s = s
}

func (x *env) config() *Server {
	return &Server{DB: x.e.DB, Origin: testOrigin, Log: slog.New(slog.NewTextHandler(x.log, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Mail: x.mail, Google: x.google, Environments: x.environments, PilotOnly: x.pilotOnly, PilotEmails: x.pilot, ReadOnly: x.isReadOnly, PasswordParams: testParams, Now: x.now, Mono: x.monotonic}
}

func (x *env) isReadOnly(context.Context) (bool, error) { return x.readOnly.Load(), nil }

func (x *env) now() time.Time {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.e.Now().Add(x.skew)
}

func (x *env) monotonic() time.Duration {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.mono
}

// advance moves both clocks.
func (x *env) advance(d time.Duration) {
	x.e.Advance(d)
	x.mu.Lock()
	x.mono += d
	x.mu.Unlock()
}

// setBack moves the wall clock back and leaves the monotonic one.
func (x *env) setBack(d time.Duration) {
	x.mu.Lock()
	x.skew -= d
	x.mu.Unlock()
}

func (x *env) exec(sql string, args ...any) {
	x.t.Helper()
	if _, err := x.e.DB.Pool.Exec(x.e.Ctx, sql, args...); err != nil {
		x.t.Fatal(err)
	}
}

func (x *env) count(sql string, args ...any) int {
	x.t.Helper()
	var n int
	if err := x.e.DB.Pool.QueryRow(x.e.Ctx, sql, args...).Scan(&n); err != nil {
		x.t.Fatal(err)
	}
	return n
}

// addUser makes an account; an empty password makes one without.
func (x *env) addUser(email, password string) pg.User {
	x.t.Helper()
	id, err := randomID("usr_")
	if err != nil {
		x.t.Fatal(err)
	}
	var hash *string
	if password != "" {
		h, err := credential.Hash(password, testParams)
		if err != nil {
			x.t.Fatal(err)
		}
		hash = &h
	}
	x.exec(`INSERT INTO users (id, email, email_key, password_hash, terms_version, terms_at, created_at) VALUES ($1, $2, $3, $4, $5, $6, $6)`,
		id, email, pg.EmailKey(email), hash, TermsVersion, x.now())
	u, err := x.e.DB.UserByID(x.e.Ctx, id)
	if err != nil {
		x.t.Fatal(err)
	}
	return u
}

// addTenant makes a tenants row owned by a user (empty: nobody), without
// anything behind it.
func (x *env) addTenant(id, owner, phase string) {
	x.t.Helper()
	x.exec(`INSERT INTO id_registry (id_lower, id) VALUES (lower($1), $1)`, id)
	x.exec(`INSERT INTO tenants (id, phase) VALUES ($1, $2)`, id, phase)
	if owner != "" {
		x.exec(`UPDATE tenants SET owner_user_id = $2, ownership_state = 'Assigned', owner_version = 1 WHERE id = $1`, id, owner)
	}
}

// browser keeps cookies as one would.
type browser struct {
	x       *env
	cookies map[string]string
	source  string
	agent   string
}

func (x *env) browser() *browser {
	return &browser{x: x, cookies: map[string]string{}, source: "198.51.100.7",
		agent: "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/141.0 Safari/537.36"}
}

type answer struct {
	t      testing.TB
	status int
	header http.Header
	body   []byte
}

// do sends a request as the portal's pages do; edit changes it first.
// Every answer is checked against the OpenAPI file.
func (b *browser) do(method, path string, body any, edit ...func(*http.Request)) *answer {
	b.x.t.Helper()
	var rd io.Reader = http.NoBody
	if method != http.MethodGet {
		if body == nil {
			body = map[string]any{}
		}
		raw, ok := body.([]byte)
		if !ok {
			raw, _ = json.Marshal(body)
		}
		rd = bytes.NewReader(raw)
	}
	r := httptest.NewRequest(method, testOrigin+Prefix+path, rd)
	r.RemoteAddr = "127.0.0.1:5000"
	r.Header.Set("X-Forwarded-For", b.source)
	r.Header.Set("User-Agent", b.agent)
	if method != http.MethodGet {
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", testOrigin)
	}
	for k, v := range b.cookies {
		r.AddCookie(&http.Cookie{Name: k, Value: v})
	}
	for _, f := range edit {
		f(r)
	}
	w := httptest.NewRecorder()
	b.x.s.ServeHTTP(w, r)
	res := w.Result()
	for _, k := range res.Cookies() {
		if k.MaxAge < 0 {
			delete(b.cookies, k.Name)
		} else {
			b.cookies[k.Name] = k.Value
		}
	}
	a := &answer{t: b.x.t, status: res.StatusCode, header: res.Header, body: w.Body.Bytes()}
	if a.header.Get("Cache-Control") != "no-store" {
		b.x.t.Errorf("%s %s: Cache-Control %q", method, path, a.header.Get("Cache-Control"))
	}
	p, _, _ := strings.Cut(path, "?")
	checkAnswer(b.x.t, method, Prefix+p, a.status, a.body)
	return a
}

// logIn logs in with a password and fails the test if that does not work.
func (b *browser) logIn(email, password string) *browser {
	b.x.t.Helper()
	b.do("POST", "/session", map[string]any{"email": email, "password": password}).want(200, "", "")
	return b
}

// want checks the status, the error code and details.reason.
func (a *answer) want(status int, code, reason string) *answer {
	a.t.Helper()
	var e struct {
		Error struct {
			Code    string         `json:"code"`
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	if a.status >= 400 {
		_ = json.Unmarshal(a.body, &e)
	}
	got, _ := e.Error.Details["reason"].(string)
	if a.status != status || e.Error.Code != code || got != reason {
		a.t.Fatalf("answered %d %s, want %d %s %s", a.status, a.body, status, code, reason)
	}
	return a
}

// field checks details.field of a 400.
func (a *answer) field(name string) *answer {
	a.t.Helper()
	var e struct {
		Error struct {
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	_ = json.Unmarshal(a.body, &e)
	if a.status != 400 || e.Error.Details["field"] != name {
		a.t.Fatalf("answered %d %s, want 400 about %s", a.status, a.body, name)
	}
	return a
}

func (a *answer) into(v any) {
	a.t.Helper()
	if err := json.Unmarshal(a.body, v); err != nil {
		a.t.Fatal(err)
	}
}

func (a *answer) object() map[string]any {
	a.t.Helper()
	var v map[string]any
	a.into(&v)
	return v
}

func (a *answer) items() []map[string]any {
	a.t.Helper()
	var v struct {
		Items []map[string]any `json:"items"`
	}
	a.into(&v)
	return v.Items
}

// nowhere checks that none of the strings is in any table or in the log
// (06 M14 "密钥不落地").
func (x *env) nowhere(secrets ...string) {
	x.t.Helper()
	rows, err := x.e.DB.Pool.Query(x.e.Ctx, `SELECT tablename FROM pg_tables WHERE schemaname = 'public'`)
	if err != nil {
		x.t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		x.t.Fatal(err)
	}
	log := x.log.String()
	for _, sec := range secrets {
		if sec == "" {
			x.t.Fatal("an empty secret is everywhere")
		}
		if strings.Contains(log, sec) {
			x.t.Errorf("%q is in the log", sec)
		}
		for _, tb := range tables {
			if n := x.count(`SELECT count(*) FROM "`+tb+`" r WHERE strpos(r::text, $1) > 0`, sec); n > 0 {
				x.t.Errorf("%q is in table %s", sec, tb)
			}
		}
	}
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
