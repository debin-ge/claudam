package api_test

import (
	"bytes"
	"crypto/rand"
	"encoding/base32"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"claudam/internal/control/api"
	"claudam/internal/control/credential"
	"claudam/internal/control/ctltest"
	"claudam/internal/control/tenants"
	"claudam/internal/store/pg/pgtest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Stop()
	os.Exit(code)
}

type client struct {
	t   *testing.T
	srv *httptest.Server
	tok string
}

func (c *client) do(method, path string, body string, hdr map[string]string) (int, map[string]any) {
	c.t.Helper()
	req, _ := http.NewRequest(method, c.srv.URL+path, bytes.NewBufferString(body))
	req.Host = "127.0.0.1:7080"
	req.Header.Set("Authorization", "Bearer "+c.tok)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := c.srv.Client().Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func setup(t *testing.T) (*ctltest.Env, *client) {
	e := ctltest.New(t, 3, 4)
	e.AddHost("metal-a", 1, ctltest.Capacity{Cores: 300, MemMiB: 512000, DiskGiB: 10000})
	s := api.New(&api.Server{DB: e.DB, Keys: e.Keys, Sched: e.Sched, Tenants: e.Tenants, Status: e.Status, DeleteGrace: time.Hour,
		PublicHosts: []string{publicName}, PasswordParams: credential.Params{Memory: 64, Time: 1, Threads: 1}})
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return e, &client{t: t, srv: srv, tok: e.Keys.Token}
}

// publicName is the web admin's Host name in these tests.
const publicName = "claudam.example"

// operateSession sets the web admin's password and authenticator with the
// admin token and logs in with them on the public name (03 §4.9).
func (c *client) operateSession() (tok, id string) {
	c.t.Helper()
	jsonCT := map[string]string{"Content-Type": "application/json"}
	pw := "pw-" + rand.Text()
	code, out := c.do("PUT", "/api/v1/system/admin-credential", `{"password":"`+pw+`"}`, jsonCT)
	uri, _ := out["otpauthUri"].(string)
	u, err := url.Parse(uri)
	if code != 200 || err != nil {
		c.t.Fatalf("set credential %d %v", code, err)
	}
	secret, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(u.Query().Get("secret"))
	if err != nil {
		c.t.Fatal(err)
	}
	step := credential.Step(time.Now())
	if code, _ := c.do("POST", "/api/v1/system/admin-credential/confirm", `{"code":"`+credential.Code(secret, step)+`"}`, jsonCT); code != 200 {
		c.t.Fatalf("confirm %d", code)
	}
	// The confirming code's time step is used; the next one is in the window.
	body, _ := json.Marshal(map[string]string{"password": pw, "code": credential.Code(secret, step+1)})
	req, _ := http.NewRequest("POST", c.srv.URL+"/api/v1/session", bytes.NewReader(body))
	req.Host = publicName
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.srv.Client().Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	var login struct {
		SessionToken string `json:"sessionToken"`
		Session      struct {
			ID string `json:"id"`
		} `json:"session"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&login); err != nil || resp.StatusCode != 200 || login.SessionToken == "" {
		c.t.Fatalf("login %d %v", resp.StatusCode, err)
	}
	return login.SessionToken, login.Session.ID
}

func auditCount(e *ctltest.Env, path string) int {
	var n int
	_ = e.DB.Pool.QueryRow(e.Ctx, `SELECT count(*) FROM audit_log WHERE path = $1`, path).Scan(&n)
	return n
}

func TestTenantRoutes(t *testing.T) {
	e, c := setup(t)
	csv := "1.2.3.10,1080,u,pw-import-1\n1.2.3.11,1080,u,pw-import-2\n10.0.0.1,1080,u,pw-import-3\n"
	code, out := c.do("POST", "/api/v1/proxies/import", csv, map[string]string{"Content-Type": "text/csv"})
	if code != 200 || out["imported"].(float64) != 2 {
		t.Fatalf("import %d %v", code, out)
	}
	var leaked int
	_ = e.DB.Pool.QueryRow(e.Ctx, `SELECT count(*) FROM audit_log WHERE request_summary::text LIKE '%pw-import%'`).Scan(&leaked)
	if leaked != 0 {
		t.Fatal("the audit log holds an imported password")
	}

	if code, _ := c.do("POST", "/api/v1/tenants", `{"count":1}`, nil); code != 400 {
		t.Fatalf("without Idempotency-Key: %d", code)
	}
	key := map[string]string{"Idempotency-Key": "req-1"}
	code, out = c.do("POST", "/api/v1/tenants", `{"count":2}`, key)
	if code != 201 || len(out["tenants"].([]any)) != 2 {
		t.Fatalf("provision %d %v", code, out)
	}
	id := out["tenants"].([]any)[0].(map[string]any)["id"].(string)
	if code, again := c.do("POST", "/api/v1/tenants", `{"count":2}`, key); code != 201 || again["tenants"].([]any)[0].(map[string]any)["id"] != id {
		t.Fatalf("replay %d %v", code, again)
	}
	if code, out := c.do("POST", "/api/v1/tenants", `{"count":3}`, key); code != 422 {
		t.Fatalf("reused key %d %v", code, out)
	}

	code, out = c.do("GET", "/api/v1/tenants?host=metal-a", "", nil)
	if code != 200 || len(out["tenants"].([]any)) != 2 {
		t.Fatalf("list %d %v", code, out)
	}
	code, out = c.do("GET", "/api/v1/tenants/"+id, "", nil)
	if code != 200 || out["phase"] != tenants.Scheduled || out["proxy"] == nil || out["spec"] == nil {
		t.Fatalf("get %d %v", code, out)
	}
	b, _ := json.Marshal(out)
	if strings.Contains(string(b), "pw-import") {
		t.Fatal("tenant view holds the proxy password")
	}

	// Credentials need the confirmation and are audited without the answer.
	path := "/api/v1/tenants/" + id + "/credentials"
	if code, _ := c.do("GET", path, "", nil); code != 400 {
		t.Fatalf("credentials without confirm: %d", code)
	}
	code, out = c.do("GET", path+"?confirm="+id, "", nil)
	pw, _ := out["password"].(string)
	if code != 200 || len(pw) != 20 {
		t.Fatalf("credentials %d", code)
	}
	if auditCount(e, path) != 2 {
		t.Fatalf("credential reads audited %d times", auditCount(e, path))
	}
	var withPw int
	_ = e.DB.Pool.QueryRow(e.Ctx, `SELECT count(*) FROM audit_log WHERE request_summary::text LIKE '%' || $1 || '%'`, pw).Scan(&withPw)
	if withPw != 0 {
		t.Fatal("the audit log holds the root password")
	}
	// Each read says who made it (05 §2.5): the admin token, then a session.
	actors := func() []string {
		rows, err := e.DB.Pool.Query(e.Ctx, `SELECT actor FROM audit_log WHERE path = $1 ORDER BY id`, path)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var a string
			if err := rows.Scan(&a); err != nil {
				t.Fatal(err)
			}
			out = append(out, a)
		}
		return out
	}
	if a := actors(); len(a) != 2 || a[0] != "token" || a[1] != "token" {
		t.Fatalf("credential reads by the admin token audited as %q", a)
	}
	sessTok, sessID := c.operateSession()
	sc := &client{t: t, srv: c.srv, tok: sessTok}
	if code, _ := sc.do("GET", path+"?confirm="+id, "", nil); code != 200 {
		t.Fatalf("credentials by a session %d", code)
	}
	if code, _ := sc.do("GET", path, "", nil); code != 400 {
		t.Fatalf("credentials by a session without confirm %d", code)
	}
	if a := actors(); len(a) != 4 || a[2] != "session:"+sessID || a[3] != "session:"+sessID {
		t.Fatalf("credential reads by a session audited as %q", a)
	}
	if code, _ := sc.do("DELETE", "/api/v1/session", "", nil); code != 204 {
		t.Fatalf("logout %d", code)
	}

	// Patch, agent actions, delete and undelete.
	if code, out := c.do("PATCH", "/api/v1/tenants/"+id, `{"limits":{"maxConnections":4096,"newTcpPerSecond":200,"newUdpPerSecond":100}}`, nil); code != 200 {
		t.Fatalf("patch %d %v", code, out)
	}
	if code, out := c.do("PATCH", "/api/v1/tenants/"+id, `{"proxy":"manual"}`, nil); code != 400 {
		t.Fatalf("bad proxy %d %v", code, out)
	}
	if code, out := c.do("POST", "/api/v1/tenants/"+id+"/actions/verify", `{"includeWork":true}`, nil); code != 202 || out["actionId"] == "" {
		t.Fatalf("verify %d %v", code, out)
	}
	if code, out := c.do("POST", "/api/v1/tenants/"+id+"/actions/retry", `{"scope":"Bogus"}`, nil); code != 400 {
		t.Fatalf("retry scope %d %v", code, out)
	}
	if code, _ := c.do("DELETE", "/api/v1/tenants/"+id, "", nil); code != 400 {
		t.Fatalf("delete without confirm %d", code)
	}
	code, out = c.do("DELETE", "/api/v1/tenants/"+id+"?confirm="+id, "", nil)
	if code != 200 || out["phase"] != tenants.PendingDeletion {
		t.Fatalf("delete %d %v", code, out)
	}
	code, out = c.do("POST", "/api/v1/tenants/"+id+"/actions/undelete", "", nil)
	if code != 200 || out["phase"] == tenants.PendingDeletion {
		t.Fatalf("undelete %d %v", code, out)
	}

	// The host view shows schedulability and capacity.
	code, out = c.do("GET", "/api/v1/hosts/metal-a", "", nil)
	if code != 200 || out["schedulable"] != true || out["capacity"] == nil {
		t.Fatalf("host %d %v", code, out)
	}
}

// 03 §4.6, §4.2; 04 §4.1: a tenant waiting past the overdue limit on
// someone else's task or lock needs the operator: attention in the list
// and in /status, with the agent's message as the reason.
// A stuck delete stays Deleting with a Delete/ reason and needs the
// operator (01 §5.6, 03 §4.6); a delete still running does not.
func TestAttentionForStuckDelete(t *testing.T) {
	e, c := setup(t)
	if code, out := c.do("POST", "/api/v1/proxies/import", "198.51.100.208,1080,u,pw-1\n1.2.3.11,1080,u,pw-2\n", map[string]string{"Content-Type": "text/csv"}); code != 200 {
		t.Fatalf("import %d %v", code, out)
	}
	code, out := c.do("POST", "/api/v1/tenants", `{"count":2}`, map[string]string{"Idempotency-Key": "req-d"})
	if code != 201 {
		t.Fatalf("provision %d %v", code, out)
	}
	ids := []string{}
	for _, x := range out["tenants"].([]any) {
		ids = append(ids, x.(map[string]any)["id"].(string))
	}
	set := func(id, reason string) {
		if _, err := e.DB.Pool.Exec(e.Ctx, `UPDATE tenants SET phase = 'Deleting', phase_reason = $2 WHERE id = $1`, id, reason); err != nil {
			t.Fatal(err)
		}
	}
	set(ids[0], "Delete/ApplyFailed")
	set(ids[1], "") // still deleting: no attention

	_, out = c.do("GET", "/api/v1/tenants?host=metal-a", "", nil)
	for _, x := range out["tenants"].([]any) {
		m := x.(map[string]any)
		want := m["id"] == ids[0]
		if m["attention"] != want || (want && m["reason"] != "Delete/ApplyFailed") {
			t.Fatalf("list entry %v", m)
		}
	}
	_, out = c.do("GET", "/api/v1/status", "", nil)
	att := out["tenants"].(map[string]any)["attention"].([]any)
	if len(att) != 1 || att[0].(map[string]any)["id"] != ids[0] || att[0].(map[string]any)["reason"] != "Delete/ApplyFailed" {
		t.Fatalf("status attention %v", att)
	}
}

func TestAttentionForOverdueWait(t *testing.T) {
	e, c := setup(t)
	if code, out := c.do("POST", "/api/v1/proxies/import", "1.2.3.10,1080,u,pw-1\n1.2.3.11,1080,u,pw-2\n", map[string]string{"Content-Type": "text/csv"}); code != 200 {
		t.Fatalf("import %d %v", code, out)
	}
	code, out := c.do("POST", "/api/v1/tenants", `{"count":2}`, map[string]string{"Idempotency-Key": "req-w"})
	if code != 201 {
		t.Fatalf("provision %d %v", code, out)
	}
	ids := []string{}
	for _, x := range out["tenants"].([]any) {
		ids = append(ids, x.(map[string]any)["id"].(string))
	}
	msg := "VM 11001 has an active task vncproxy by root@pam since 13:46:10Z (a console is open; close it)"
	put := func(id string, overdue bool) {
		st := map[string]any{"observedGeneration": 1, "phase": "Updating", "waiting": map[string]any{"step": "WorkCreated", "vmid": 11001,
			"tasks": []any{map[string]any{"type": "vncproxy", "user": "root@pam", "since": "2026-12-13T13:46:10Z"}}, "foreign": true,
			"since": "2026-12-13T13:46:12Z", "overdue": overdue, "message": msg}}
		b, _ := json.Marshal(st)
		if _, err := e.DB.Pool.Exec(e.Ctx, `INSERT INTO resource_status (host, kind, name, observed_generation, phase, status, status_seq)
			VALUES ('metal-a', 'Tenant', $1, 1, 'Updating', $2, 1)
			ON CONFLICT (host, kind, name) DO UPDATE SET status = EXCLUDED.status`, id, b); err != nil {
			t.Fatal(err)
		}
	}
	put(ids[0], true)
	put(ids[1], false) // still within the limit: no attention

	_, out = c.do("GET", "/api/v1/tenants?host=metal-a", "", nil)
	for _, x := range out["tenants"].([]any) {
		m := x.(map[string]any)
		want := m["id"] == ids[0]
		if m["attention"] != want || (want && m["reason"] != msg) {
			t.Fatalf("list entry %v", m)
		}
	}
	_, out = c.do("GET", "/api/v1/status", "", nil)
	att := out["tenants"].(map[string]any)["attention"].([]any)
	if len(att) != 1 || att[0].(map[string]any)["id"] != ids[0] || att[0].(map[string]any)["reason"] != msg {
		t.Fatalf("status attention %v", att)
	}
}
