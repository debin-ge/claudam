package portal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// fakeEnvironments stands in for internal/control/portalenv, which has
// tests of its own.
type fakeEnvironments struct {
	x    *env
	mu   sync.Mutex
	list []Environment
	// err is what every key operation answers.
	err   error
	calls []string

	meridian      Meridian
	subscriptions Subscriptions
	keys          []APIKey
}

const (
	fakeKeyPEM   = "-----BEGIN OPENSSH PRIVATE KEY-----\nnot-a-key-7f3a91\n-----END OPENSSH PRIVATE KEY-----\n"
	fakeKeyPrint = "SHA256:fingerprint-of-the-key"
)

func (f *fakeEnvironments) Environments(context.Context, string) ([]Environment, error) {
	return f.list, nil
}

func (f *fakeEnvironments) Environment(_ context.Context, _, id string) (Environment, error) {
	for _, e := range f.list {
		if e.ID == id {
			return e, nil
		}
	}
	return Environment{}, pg.ErrNotFound
}

func (f *fakeEnvironments) change(ctx context.Context, what, id string, by KeyChange) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, what+" "+id+" "+by.UserID)
	if by.Session == "" {
		return errors.New("no session")
	}
	record := by.Audit(fakeKeyPrint)
	if f.err != nil {
		return f.err
	}
	_, err := f.x.e.DB.AddAudit(ctx, record)
	return err
}

func (f *fakeEnvironments) SetLoginKey(ctx context.Context, id string, by KeyChange, key string) error {
	return f.change(ctx, "set "+key, id, by)
}

func (f *fakeEnvironments) GenerateLoginKey(ctx context.Context, id string, by KeyChange) error {
	return f.change(ctx, "generate", id, by)
}

func (f *fakeEnvironments) RevokeLoginKey(ctx context.Context, id string, by KeyChange) error {
	return f.change(ctx, "revoke", id, by)
}

func (f *fakeEnvironments) ForgetPrivateKey(ctx context.Context, id string, by KeyChange) error {
	return f.change(ctx, "forget", id, by)
}

func (f *fakeEnvironments) PrivateKey(ctx context.Context, id string, by KeyChange) (LoginKey, error) {
	if err := f.change(ctx, "show", id, by); err != nil {
		return LoginKey{}, err
	}
	return LoginKey{Fingerprint: fakeKeyPrint, PEM: []byte(fakeKeyPEM)}, nil
}

const (
	fakeValue = "cm_not-a-key-91be20"
	fakeKeyID = "mk_0123"
)

func (f *fakeEnvironments) Meridian(context.Context, string, string) (Meridian, error) {
	return f.meridian, f.err
}

func (f *fakeEnvironments) Subscriptions(context.Context, string, string) (Subscriptions, error) {
	return f.subscriptions, f.err
}

func (f *fakeEnvironments) APIKeys(context.Context, string, string) ([]APIKey, error) {
	return f.keys, f.err
}

func (f *fakeEnvironments) CreateAPIKey(ctx context.Context, id string, by KeyChange, name string) (APIKey, string, error) {
	return f.apiKey(ctx, "create "+name, id, by)
}

func (f *fakeEnvironments) RotateAPIKey(ctx context.Context, id string, by KeyChange, keyID string) (APIKey, string, error) {
	return f.apiKey(ctx, "rotate "+keyID, id, by)
}

func (f *fakeEnvironments) RevealAPIKey(ctx context.Context, id string, by KeyChange, keyID string) (APIKey, string, error) {
	return f.apiKey(ctx, "show "+keyID, id, by)
}

func (f *fakeEnvironments) DeleteAPIKey(ctx context.Context, id string, by KeyChange, keyID string) error {
	return f.change(ctx, "delete "+keyID, id, by)
}

func (f *fakeEnvironments) apiKey(ctx context.Context, what, id string, by KeyChange) (APIKey, string, error) {
	if err := f.change(ctx, what, id, by); err != nil {
		return APIKey{}, "", err
	}
	return APIKey{ID: fakeKeyID, Name: "k", Suffix: "be20", CreatedAt: time.Unix(0, 0).UTC()}, fakeValue, nil
}

func (x *env) withEnvironments(list ...Environment) *fakeEnvironments {
	x.t.Helper()
	f := &fakeEnvironments{x: x, list: list}
	x.environments = f
	x.start()
	return f
}

// blank is an environment nothing is known of yet.
func blank(id string) Environment {
	return Environment{ID: id, State: "Queued", Software: []string{}, Access: EnvironmentAccess{State: "Preparing"}, Services: []EnvironmentService{}}
}

// The answers have every field of the OpenAPI file, null where nothing is
// known, and only deleteAfter may be missing (03 §4.12).
func TestEnvironmentAnswers(t *testing.T) {
	x := newEnv(t)
	u := x.addUser(alice, password)
	x.addTenant("mine01", u.ID, "Ready")
	x.addTenant("mine02", u.ID, "Ready")
	f := x.withEnvironments()
	b := x.browser().logIn(alice, password)
	if a := b.do("GET", "/environments", nil).want(200, "", ""); string(a.body) != "{\"items\":[]}\n" {
		t.Fatalf("%s", a.body)
	}

	at := time.Date(2026, 12, 25, 8, 0, 0, 0, time.UTC)
	str := func(s string) *string { return &s }
	full := Environment{ID: "mine02", State: "Closing", Power: str("Running"), EgressIP: str("1.2.3.4"), Resources: &EnvironmentResources{Cores: 2, MemoryMiB: 4096, DiskGiB: 40},
		Software: []string{"nodejs"}, DeliveredAt: &at, DeleteAfter: &at,
		Access: EnvironmentAccess{State: "Connectable", Login: str("ssh x"), KnownHosts: str("[x]:1 y"), KeyFingerprint: str(fakeKeyPrint), KeySource: str("own"), PrivateKeyStored: true},
		Services: []EnvironmentService{{Port: 3000, Protocol: "http", Note: "n", URL: str("https://mine023000.claudam.example"), Live: true},
			{Port: 3001, Protocol: "h2c"}}}
	f.list = []Environment{blank("mine01"), full}
	items := b.do("GET", "/environments", nil).want(200, "", "").items()
	if len(items) != 2 {
		t.Fatalf("%v", items)
	}
	all := loadSpec().Components.Schemas["Environment"].Properties
	for i, item := range items {
		one := b.do("GET", "/environments/"+item["id"].(string), nil).want(200, "", "").object()
		if fmt.Sprint(one) != fmt.Sprint(item) {
			t.Errorf("alone %v, in the list %v", one, item)
		}
		for name := range all {
			if _, ok := item[name]; !ok && (name != "deleteAfter" || i == 1) {
				t.Errorf("%s is not in the answer about %s", name, item["id"])
			}
		}
		if item["canManage"] != false || item["canOpenPorts"] != false {
			t.Errorf("%v", item)
		}
	}
	if items[0]["power"] != nil || items[0]["resources"] != nil || items[1]["services"].([]any)[1].(map[string]any)["url"] != nil {
		t.Errorf("%v", items)
	}
	if len(f.calls) != 0 || x.count(`SELECT count(*) FROM audit_log WHERE path LIKE '%environments%'`) != 0 {
		t.Error("reading left a trace")
	}
}

// The operations on login keys (12 §7): each wants a proof of identity, is
// refused while read-only, and leaves exactly one record.
func TestLoginKeyRoutes(t *testing.T) {
	x := newEnv(t)
	u := x.addUser(alice, password)
	x.addTenant("mine01", u.ID, "Ready")
	f := x.withEnvironments(blank("mine01"))
	b := x.browser().logIn(alice, password)
	ops := []struct {
		method, path string
		body         any
		call         string
		status       int
	}{
		{"PUT", "/access-key", map[string]any{"publicKey": "ssh-ed25519 AAAA me"}, "set ssh-ed25519 AAAA me", 200},
		{"POST", "/actions/generate-access-key", nil, "generate", 200},
		{"POST", "/credentials/access-key/reveal", nil, "show", 200},
		{"DELETE", "/credentials/access-key", nil, "forget", 204},
		{"DELETE", "/access-key", nil, "revoke", 204},
	}
	type record struct {
		status                      int
		result, fingerprint, target string
	}
	last := func() (r record, n int) {
		t.Helper()
		if err := x.e.DB.Pool.QueryRow(x.e.Ctx, `SELECT result_status, coalesce(request_summary->>'result', ''), coalesce(request_summary->>'fingerprint', ''), target_name
			FROM audit_log WHERE actor = $1 ORDER BY id DESC LIMIT 1`, Actor(u.ID)).Scan(&r.status, &r.result, &r.fingerprint, &r.target); err != nil {
			t.Fatal(err)
		}
		return r, x.count(`SELECT count(*) FROM audit_log`)
	}
	for _, op := range ops {
		path := "/environments/mine01" + op.path
		f.calls = nil
		x.advance(VerifyWindow)
		b.do(op.method, path, op.body).want(403, "Forbidden", "ReauthRequired")
		b.do("POST", "/reauth", map[string]any{"password": password}).want(200, "", "")
		x.readOnly.Store(true)
		b.do(op.method, path, op.body).want(503, "ReadOnly", "")
		x.readOnly.Store(false)
		b.do(op.method, path, map[string]any{"more": 1}).want(400, "SchemaUnknownField", "")
		if len(f.calls) != 0 {
			t.Errorf("%s %s: %v before the checks were through", op.method, op.path, f.calls)
		}

		_, before := last()
		a := b.do(op.method, path, op.body).want(op.status, "", "")
		if want := []string{op.call + " mine01 " + u.ID}; !slices.Equal(f.calls, want) {
			t.Errorf("%s %s did %v, want %v", op.method, op.path, f.calls, want)
		}
		if r, n := last(); n != before+1 || r != (record{op.status, "ok", fakeKeyPrint, "mine01"}) {
			t.Errorf("%s %s: %d records, the last %+v", op.method, op.path, n-before, r)
		}
		switch op.call {
		case "show":
			if o := a.object(); o["privateKey"] != fakeKeyPEM || o["fingerprint"] != fakeKeyPrint {
				t.Errorf("%v", o)
			}
		case "forget", "revoke":
		default:
			if o := a.object(); o["access"].(map[string]any)["state"] != "Preparing" {
				t.Errorf("%v", o)
			}
		}

		// Refusals say no more than they must.
		for _, c := range []struct {
			err          error
			status       int
			code, reason string
		}{
			{ErrNotAvailable, 409, "Conflict", "NotAvailable"},
			{fmt.Errorf("wrapped: %w", ErrNoStoredKey), 404, "NotFound", "NoStoredKey"},
			{pg.ErrNotFound, 404, "NotFound", ""},
			{pg.ErrUserDisabled, 401, "Unauthorized", ""},
			{pg.ErrSessionEnded, 401, "Unauthorized", ""},
			{resources.Errf(resources.CodeSchemaInvalidValue, "no such key").WithDetail("field", "publicKey"), 400, "SchemaInvalidValue", ""},
			{errors.New("secret-reason on pve01"), 500, "Internal", ""},
		} {
			f.err = c.err
			_, before := last()
			if a := b.do(op.method, path, op.body).want(c.status, c.code, c.reason); strings.Contains(string(a.body), "pve01") || strings.Contains(string(a.body), "wrapped") {
				t.Errorf("%s", a.body)
			}
			if r, n := last(); n != before+1 || r != (record{c.status, "refused", "", "mine01"}) {
				t.Errorf("%s %s, %v: %d records, the last %+v", op.method, op.path, c.err, n-before, r)
			}
		}
		f.err = nil
	}
	x.nowhere("not-a-key-7f3a91", "AAAA me")
}

// ---------- the Meridian ----------

func TestMeridianAnswers(t *testing.T) {
	x := newEnv(t)
	u := x.addUser(alice, password)
	x.addTenant("mine01", u.ID, "Ready")
	f := x.withEnvironments(blank("mine01"))
	b := x.browser().logIn(alice, password)
	const env = "/environments/mine01"
	want := func(path, body string) {
		t.Helper()
		if a := b.do("GET", env+path, nil).want(200, "", ""); strings.TrimSpace(string(a.body)) != body {
			t.Errorf("%s: %s\nwant %s", path, a.body, body)
		}
	}
	at, used, url, plan := time.Date(2026, 12, 26, 8, 0, 0, 0, time.UTC), 0.25, "https://mine013456.claudam.example", "Max 20x"
	f.meridian = Meridian{State: "NotSet", MaxKeys: 10}
	want("/meridian", `{"state":"NotSet","baseUrl":null,"maxKeys":10}`)
	f.meridian = Meridian{State: "Ready", BaseURL: &url, MaxKeys: 10}
	want("/meridian", `{"state":"Ready","baseUrl":"https://mine013456.claudam.example","maxKeys":10}`)
	want("/api-keys", `{"items":[]}`)
	f.keys = []APIKey{{ID: "mk_2", Name: "b", Suffix: "wxyz", CreatedAt: at, RotatedAt: &at, LastUsedAt: &at}, {ID: "mk_1", Name: "x", Suffix: "abcd", CreatedAt: at}}
	want("/api-keys", `{"items":[{"id":"mk_2","name":"b","suffix":"wxyz","createdAt":"2026-12-26T08:00:00Z","rotatedAt":"2026-12-26T08:00:00Z","lastUsedAt":"2026-12-26T08:00:00Z"},`+
		`{"id":"mk_1","name":"x","suffix":"abcd","createdAt":"2026-12-26T08:00:00Z","rotatedAt":null,"lastUsedAt":null}]}`)
	f.subscriptions = Subscriptions{ObservedAt: at}
	want("/subscriptions", `{"observedAt":"2026-12-26T08:00:00Z","items":[]}`)
	f.subscriptions.Items = []Subscription{{ID: "s1", Name: "main", Current: true, Plan: &plan, Account: nil, Connected: true, FiveHour: &QuotaWindow{Utilization: &used, ResetsAt: &at}, SevenDay: &QuotaWindow{}}}
	want("/subscriptions", `{"observedAt":"2026-12-26T08:00:00Z","items":[{"id":"s1","name":"main","current":true,"plan":"Max 20x","account":null,"connected":true,`+
		`"fiveHour":{"utilization":0.25,"resetsAt":"2026-12-26T08:00:00Z"},"sevenDay":{"utilization":null,"resetsAt":null}}]}`)
	// Looking at them works while read-only.
	x.readOnly.Store(true)
	for _, p := range []string{"/meridian", "/api-keys", "/subscriptions"} {
		b.do("GET", env+p, nil).want(200, "", "")
	}
	x.readOnly.Store(false)
	f.err = fmt.Errorf("wrapped: %w", ErrMeridianUnavailable)
	b.do("GET", env+"/subscriptions", nil).want(503, "Unavailable", "MeridianUnavailable")
	f.err = pg.ErrNotFound
	b.do("GET", env+"/subscriptions", nil).want(404, "NotFound", "")
	if x.count(`SELECT count(*) FROM audit_log WHERE path LIKE '%environments%'`) != 0 {
		t.Error("reading left a trace")
	}
}

// The operations on API keys (13 §4): each wants a proof of identity, is
// refused while read-only, and leaves exactly one record with the key's id
// and neither its name nor its value.
func TestAPIKeyRoutes(t *testing.T) {
	x := newEnv(t)
	u := x.addUser(alice, password)
	x.addTenant("mine01", u.ID, "Ready")
	f := x.withEnvironments(blank("mine01"))
	b := x.browser().logIn(alice, password)
	last := func() (r string, n int) {
		t.Helper()
		if err := x.e.DB.Pool.QueryRow(x.e.Ctx, `SELECT concat_ws(' ', result_status, target_name, request_summary::text) FROM audit_log WHERE actor = $1 ORDER BY id DESC LIMIT 1`, Actor(u.ID)).Scan(&r); err != nil {
			t.Fatal(err)
		}
		return r, x.count(`SELECT count(*) FROM audit_log`)
	}
	for _, op := range []struct {
		method, path string
		body         any
		call         string
		status       int
	}{
		{"POST", "/api-keys", map[string]any{"name": "my own words"}, "create my own words", 201},
		{"POST", "/api-keys/mk_0123/rotate", nil, "rotate mk_0123", 200},
		{"POST", "/api-keys/mk_0123/reveal", nil, "show mk_0123", 200},
		{"DELETE", "/api-keys/mk_0123", nil, "delete mk_0123", 204},
	} {
		path := "/environments/mine01" + op.path
		f.calls = nil
		x.advance(VerifyWindow)
		b.do(op.method, path, op.body).want(403, "Forbidden", "ReauthRequired")
		b.do("POST", "/reauth", map[string]any{"password": password}).want(200, "", "")
		x.readOnly.Store(true)
		b.do(op.method, path, op.body).want(503, "ReadOnly", "")
		x.readOnly.Store(false)
		b.do(op.method, path, map[string]any{"name": "n", "more": 1}).want(400, "SchemaUnknownField", "")
		if op.status == 201 {
			b.do(op.method, path, nil).want(400, "SchemaMissingField", "")
			b.do(op.method, path, map[string]any{"name": 7}).want(400, "SchemaInvalidValue", "")
		}
		if len(f.calls) != 0 {
			t.Errorf("%s: %v before the checks were through", op.call, f.calls)
		}

		_, before := last()
		a := b.do(op.method, path, op.body).want(op.status, "", "")
		if want := []string{op.call + " mine01 " + u.ID}; !slices.Equal(f.calls, want) {
			t.Errorf("%s did %v", op.call, f.calls)
		}
		if r, n := last(); n != before+1 || r != fmt.Sprintf(`%d mine01 {"key": "%s", "result": "ok"}`, op.status, fakeKeyPrint) {
			t.Errorf("%s: %d records, the last %s", op.call, n-before, r)
		}
		if op.status != 204 {
			if o := a.object(); o["value"] != fakeValue || o["key"].(map[string]any)["id"] != fakeKeyID {
				t.Errorf("%s: %v", op.call, o)
			}
			if a.header.Get("Cache-Control") != "no-store" {
				t.Errorf("%s: Cache-Control %q", op.call, a.header.Get("Cache-Control"))
			}
		}
		for _, c := range []struct {
			err          error
			status       int
			code, reason string
		}{
			{ErrNotAvailable, 409, "Conflict", "NotAvailable"},
			{ErrKeyLimit, 409, "Conflict", "KeyLimitReached"},
			{pg.ErrNotFound, 404, "NotFound", ""},
			{pg.ErrSessionEnded, 401, "Unauthorized", ""},
			{errors.New("secret-reason on pve01"), 500, "Internal", ""},
		} {
			f.err = c.err
			_, before := last()
			if a := b.do(op.method, path, op.body).want(c.status, c.code, c.reason); strings.Contains(string(a.body), "pve01") {
				t.Errorf("%s", a.body)
			}
			if r, n := last(); n != before+1 || r != fmt.Sprintf(`%d mine01 {"result": "refused"}`, c.status) {
				t.Errorf("%s, %v: %d records, the last %s", op.call, c.err, n-before, r)
			}
		}
		f.err = nil
	}
	f.err = resources.Errf(resources.CodeSchemaInvalidValue, "no such name").WithDetail("field", "name")
	b.do("POST", "/environments/mine01/api-keys", map[string]any{"name": ""}).want(400, "SchemaInvalidValue", "").field("name")
	want := []string{"删除 API 密钥", "看 API 密钥", "轮换 API 密钥", "创建 API 密钥", "登录"}
	if got := b.texts(); !slices.Equal(got, want) {
		t.Fatalf("the page says\n%q, want\n%q", got, want)
	}
	x.nowhere(fakeValue, "not-a-key-91be20", "my own words")
}

// ---------- activity ----------

// noSentence are the open routes that change something and are not on the
// activity page, each for a reason.
var noSentence = map[string]string{
	"POST /registrations":   "nobody is logged in; the mail says it",
	"POST /password-resets": "nobody is logged in; the mail says it",
	"POST /google/start":    "only the way to Google",
	"POST /reauth/code":     "only sends a code",
	"DELETE /me":            "nobody is left to read it",
}

// Every open route that changes something has a sentence or a reason not
// to, and every sentence belongs to a route (03 §4.12).
func TestDeedsCoverRoutes(t *testing.T) {
	x := newEnv(t)
	has := map[string]bool{}
	for _, d := range deeds {
		has[d.route] = true
		if d.text == "" {
			t.Errorf("%s has an empty sentence", d.route)
		}
	}
	served := map[string]bool{}
	for _, rt := range x.s.routes {
		method, path, _ := strings.Cut(rt.pattern, " ")
		r := method + " " + strings.TrimPrefix(path, Prefix)
		served[r] = true
		if rt.closed || !rt.mutating() {
			continue
		}
		if _, silent := noSentence[r]; has[r] == silent {
			t.Errorf("%s: sentence %v, on the list of those without %v", r, has[r], silent)
		}
	}
	for r := range has {
		if !served[r] {
			t.Errorf("a sentence for %s, which is not served", r)
		}
	}
	for r := range noSentence {
		if !served[r] {
			t.Errorf("%s is on the list and not served", r)
		}
	}
}

// texts lists what the activity page says, newest first.
func (b *browser) texts() []string {
	b.x.t.Helper()
	var out []string
	for _, i := range b.do("GET", "/activity", nil).want(200, "", "").items() {
		out = append(out, i["text"].(string))
	}
	return out
}

func TestActivity(t *testing.T) {
	x := newEnv(t)
	u, other := x.addUser(alice, password), x.addUser("bob"+"@example.com", password)
	x.addTenant("mine01", u.ID, "Ready")
	x.exec(`UPDATE users SET tenant_limit = 5`)
	f := x.withEnvironments(blank("mine01"))
	b, second := x.browser().logIn(alice, password), x.browser().logIn(alice, password)
	x.browser().do("POST", "/session", map[string]any{"email": alice, "password": "wrong wrong wrong"}).want(401, "Unauthorized", "")
	x.browser().logIn("bob"+"@example.com", password).ask("bob's own words")

	b.do("POST", "/reauth", map[string]any{"password": "wrong wrong wrong"}).want(401, "Unauthorized", "WrongCredential")
	b.do("POST", "/reauth", map[string]any{"password": password}).want(200, "", "")
	r := b.ask("words for the operator").want(201, "", "").object()["id"].(string)
	b.ask("again").want(409, "Conflict", "RequestPending")
	b.do("DELETE", "/requests/"+r, nil).want(204, "", "")
	env := "/environments/mine01"
	b.do("PUT", env+"/access-key", map[string]any{"publicKey": "k"}).want(200, "", "")
	b.do("POST", env+"/actions/generate-access-key", nil).want(200, "", "")
	b.do("POST", env+"/credentials/access-key/reveal", nil).want(200, "", "")
	b.do("DELETE", env+"/credentials/access-key", nil).want(204, "", "")
	f.err = ErrNotAvailable
	b.do("DELETE", env+"/access-key", nil).want(409, "Conflict", "NotAvailable")
	f.err = nil
	b.do("DELETE", env+"/access-key", nil).want(204, "", "")
	b.do("POST", env+"/actions/stop", nil).want(403, "Forbidden", "ViewOnly")
	second.do("DELETE", "/session", nil).want(204, "", "")
	b.do("PUT", "/me/password", map[string]any{"password": newPassword}).want(200, "", "")

	want := []string{"改密码", "退出登录", "撤销登录密钥", "删掉平台存着的登录私钥", "看登录私钥", "重新生成登录密钥", "换成自己的登录公钥",
		"撤回申请", "提交申请", "确认身份时填错了", "登录", "登录"}
	if got := b.texts(); !slices.Equal(got, want) {
		t.Fatalf("the page says\n%q, want\n%q", got, want)
	}

	// No sentence tells how much goes on elsewhere, or what was asked.
	a := b.do("GET", "/activity", nil)
	seen := map[string]bool{}
	for _, i := range a.items() {
		id := i["id"].(string)
		if seen[id] {
			t.Errorf("two entries are %s", id)
		}
		seen[id] = true
		if x.count(`SELECT count(*) FROM audit_log WHERE id::text = $1`, id) != 0 {
			t.Errorf("%s is the number of a record", id)
		}
		if i["address"] != b.source {
			t.Errorf("address %v", i["address"])
		}
	}
	for _, s := range []string{"mine01", other.ID, u.ID, "words", alice, fakeKeyPrint} {
		if strings.Contains(string(a.body), s) {
			t.Errorf("the page has %q", s)
		}
	}

	// The latest hundred, however many records without a sentence lie
	// between them.
	for range 120 {
		x.exec(`INSERT INTO audit_log (method, path, result_status, actor, source, request_summary) VALUES ('POST', $1, 409, $2, '198.51.100.9', $3::jsonb)`,
			Prefix+"/requests", Actor(u.ID), string(summaryOf("refused")))
		x.exec(`INSERT INTO audit_log (method, path, result_status, actor, source, request_summary) VALUES ('POST', $1, 409, $2, '198.51.100.9', $3::jsonb)`,
			Prefix+"/requests", Actor(u.ID), string(summaryOf("invalid")))
		x.exec(`INSERT INTO audit_log (method, path, result_status, actor, source, request_summary) VALUES ('POST', $1, 201, $2, '198.51.100.9', $3::jsonb)`,
			Prefix+"/requests", Actor(u.ID), string(summaryOf("submitted")))
	}
	if got := b.texts(); len(got) != activityShown || slices.ContainsFunc(got, func(s string) bool { return s != "提交申请" }) {
		t.Fatalf("%d entries: %q", len(got), got)
	}
}

func summaryOf(result string) []byte {
	b, _ := json.Marshal(map[string]string{"result": result})
	return b
}
