package api

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"claudam/internal/control/ctltest"
)

// ids reads the items' ids of a list answer (numbers or strings).
func ids(t *testing.T, r resp) []string {
	t.Helper()
	if r.code != 200 {
		t.Fatalf("list %d %v", r.code, r.body)
	}
	items, ok := r.body["items"].([]any)
	if !ok {
		t.Fatalf("items is not a list: %v", r.body)
	}
	out := []string{}
	for _, it := range items {
		out = append(out, fmt.Sprint(it.(map[string]any)["id"]))
	}
	return out
}

func item(t *testing.T, r resp, i int) map[string]any {
	t.Helper()
	return r.body["items"].([]any)[i].(map[string]any)
}

func (x *sessEnv) exec(q string, args ...any) {
	x.t.Helper()
	if _, err := x.e.DB.Pool.Exec(x.e.Ctx, q, args...); err != nil {
		x.t.Fatal(err)
	}
}

// pages walks a list by nextBefore and returns every id in order.
func (x *sessEnv) pages(path, tok string, limit int) []string {
	x.t.Helper()
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	var all []string
	before := ""
	for i := 0; i < 20; i++ {
		q := path + sep + "limit=" + strconv.Itoa(limit)
		if before != "" {
			q += "&before=" + before
		}
		r := x.do("GET", q, tok, "", nil)
		got := ids(x.t, r)
		all = append(all, got...)
		next := r.body["nextBefore"]
		if next == nil {
			if len(got) == limit {
				x.t.Fatalf("%s: a full page with no nextBefore", q)
			}
			return all
		}
		if len(got) != limit || fmt.Sprint(next) != got[len(got)-1] {
			x.t.Fatalf("%s: nextBefore %v after %v", q, next, got)
		}
		before = fmt.Sprint(next)
	}
	x.t.Fatal("too many pages")
	return nil
}

// badPaging: limit and before outside what 03 §4.9 takes are 400.
func (x *sessEnv) badPaging(path, tok string, before ...string) {
	x.t.Helper()
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	qs := []string{"limit=0", "limit=201", "limit=x"}
	for _, b := range before {
		qs = append(qs, "before="+b)
	}
	for _, q := range qs {
		if r := x.do("GET", path+sep+q, tok, "", nil); r.code != 400 {
			x.t.Fatalf("%s%s%s: %d", path, sep, q, r.code)
		}
	}
}

func TestAuditList(t *testing.T) {
	x := newSessEnv(t)
	tok := x.e.Keys.Token
	base := time.Date(2026, 12, 17, 8, 0, 0, 0, time.UTC)
	for i := 0; i < 5; i++ {
		kind, name, actor := "Tenant", "aB3xQ"+strconv.Itoa(i%2), "token"
		if i == 4 {
			kind, name, actor = "", "", "session:s-1"
		}
		x.exec(`INSERT INTO audit_log (at, method, path, target_kind, target_name, request_digest, request_summary, result_status, error_code, actor)
			VALUES ($1, 'POST', '/api/v1/x', $2, $3, $4, $5, $6, $7, $8)`,
			base.Add(time.Duration(i)*time.Minute), kind, name, "d"+strconv.Itoa(i), `{"n":`+strconv.Itoa(i)+`}`, 200+i, map[bool]any{true: "Conflict", false: nil}[i == 3], actor)
	}
	read := x.loginOK("read")
	all := x.pages("/api/v1/audit", read, 2)
	// The login itself is audited after the five rows.
	if len(all) != 6 {
		t.Fatalf("audit ids %v", all)
	}
	for i := 1; i < len(all); i++ {
		a, _ := strconv.Atoi(all[i-1])
		b, _ := strconv.Atoi(all[i])
		if a <= b {
			t.Fatalf("not newest first %v", all)
		}
	}
	r := x.do("GET", "/api/v1/audit?target=aB3xQ1", read, "", nil)
	if got := ids(t, r); len(got) != 2 {
		t.Fatalf("by target %v", got)
	}
	a := item(t, r, 0)
	if a["method"] != "POST" || a["path"] != "/api/v1/x" || a["status"] != 203.0 || a["errorCode"] != "Conflict" || a["digest"] != "d3" ||
		a["actor"] != "token" || a["at"] != base.Add(3*time.Minute).Format(time.RFC3339) {
		t.Fatalf("audit item %v", a)
	}
	if tg, _ := a["target"].(map[string]any); tg["kind"] != "Tenant" || tg["name"] != "aB3xQ1" {
		t.Fatalf("target %v", a["target"])
	}
	if s, _ := a["summary"].(map[string]any); s["n"] != 3.0 {
		t.Fatalf("summary %v", a["summary"])
	}
	r = x.do("GET", "/api/v1/audit?actor=session:s-1", read, "", nil)
	if got := ids(t, r); len(got) != 1 || item(t, r, 0)["target"] != nil || item(t, r, 0)["errorCode"] != nil {
		t.Fatalf("by actor %v", r.body)
	}
	// Exact match only.
	if got := ids(t, x.do("GET", "/api/v1/audit?actor=session", tok, "", nil)); len(got) != 0 {
		t.Fatalf("actor prefix matched %v", got)
	}
	x.badPaging("/api/v1/audit", read, "x", "0", "-1")
}

func TestBackupsList(t *testing.T) {
	x := newSessEnv(t)
	tok := x.e.Keys.Token
	at := time.Date(2026, 12, 17, 3, 0, 0, 0, time.UTC)
	x.exec(`INSERT INTO backups (at, path, sha256, size_bytes, result, epoch) VALUES ($1, '/var/lib/claudam/backups/claudam-backup-1.tar.age', 'aa', 10, 'ok', 5)`, at)
	x.exec(`INSERT INTO backups (at, path, sha256, size_bytes, result, epoch) VALUES ($1, '', '', 0, 'pg_dump: failed', 5)`, at.Add(time.Hour))
	x.exec(`INSERT INTO backups (at, path, sha256, size_bytes, result, epoch, remote_at, remote_result) VALUES ($1, '/var/lib/claudam/backups/claudam-backup-3.tar.age', 'cc', 30, 'ok', 6, $2, 'ok')`,
		at.Add(2*time.Hour), at.Add(2*time.Hour+time.Minute))
	all := x.pages("/api/v1/system/backups", tok, 2)
	if len(all) != 3 || all[0] <= all[2] {
		t.Fatalf("backups %v", all)
	}
	r := x.do("GET", "/api/v1/system/backups", tok, "", nil)
	b := item(t, r, 0)
	rem, _ := b["remote"].(map[string]any)
	if b["file"] != "claudam-backup-3.tar.age" || b["sizeBytes"] != 30.0 || b["sha256"] != "cc" || b["result"] != "ok" || b["epoch"] != 6.0 ||
		rem["result"] != "ok" || rem["at"] != at.Add(2*time.Hour+time.Minute).Format(time.RFC3339) {
		t.Fatalf("backup %v", b)
	}
	if b := item(t, r, 1); b["file"] != "" || b["result"] != "pg_dump: failed" || b["remote"] != nil {
		t.Fatalf("failed backup %v", b)
	}
	if b := item(t, r, 2); b["file"] != "claudam-backup-1.tar.age" || b["remote"] != nil {
		t.Fatalf("old backup %v", b)
	}
	for k := range b {
		if !slices.Contains([]string{"id", "at", "file", "sizeBytes", "sha256", "result", "epoch", "remote"}, k) {
			t.Fatalf("backup field %s", k)
		}
	}
	x.badPaging("/api/v1/system/backups", tok, "x")
}

func TestActionsList(t *testing.T) {
	x := newSessEnv(t)
	x.e.AddHost("metal-a", 1, ctltest.Capacity{Cores: 300, MemMiB: 512000, DiskGiB: 10000})
	x.e.AddHost("metal-b", 2, ctltest.Capacity{Cores: 300, MemMiB: 512000, DiskGiB: 10000})
	at := time.Date(2026, 12, 17, 3, 0, 0, 0, time.UTC)
	add := func(id, host, kind, target, state string, finished bool) {
		var fin any
		var result any
		if finished {
			fin, result = at.Add(time.Minute), `{"ok":true}`
		}
		x.exec(`INSERT INTO actions (id, host, kind, target_kind, target_name, body, state, reason, result, issued_at, expires_at, finished_at)
			VALUES ($1, $2, $3, 'Tenant', $4, '{}', $5, '', $6, $7, $8, $9)`, id, host, kind, target, state, result, at, at.Add(time.Hour), fin)
	}
	add("01JFA0000000000000000000A1", "metal-a", "Verify", "aB3xQ1", "Succeeded", true)
	add("01JFA0000000000000000000A2", "metal-a", "RestartGatewayServices", "aB3xQ1", "Pending", false)
	add("01JFA0000000000000000000A3", "metal-b", "Verify", "cD4yR2", "Succeeded", true)
	add("01JFA0000000000000000000A4", "metal-a", "Verify", "cD4yR2", "Failed", true)
	read := x.loginOK("read")
	all := x.pages("/api/v1/actions", read, 3)
	if !slices.Equal(all, []string{"01JFA0000000000000000000A4", "01JFA0000000000000000000A3", "01JFA0000000000000000000A2", "01JFA0000000000000000000A1"}) {
		t.Fatalf("actions %v", all)
	}
	for q, want := range map[string][]string{
		"host=metal-a":                {"01JFA0000000000000000000A4", "01JFA0000000000000000000A2", "01JFA0000000000000000000A1"},
		"target=aB3xQ1":               {"01JFA0000000000000000000A2", "01JFA0000000000000000000A1"},
		"kind=Verify&state=Succeeded": {"01JFA0000000000000000000A3", "01JFA0000000000000000000A1"},
		"host=metal-a&before=01JFA0000000000000000000A4": {"01JFA0000000000000000000A2", "01JFA0000000000000000000A1"},
	} {
		if got := ids(t, x.do("GET", "/api/v1/actions?"+q, read, "", nil)); !slices.Equal(got, want) {
			t.Fatalf("%s: %v, want %v", q, got, want)
		}
	}
	r := x.do("GET", "/api/v1/actions?target=aB3xQ1", read, "", nil)
	pending, done := item(t, r, 0), item(t, r, 1)
	if pending["finishedAt"] != nil || pending["result"] != nil || pending["issuedAt"] != at.Format(time.RFC3339) ||
		pending["expiresAt"] != at.Add(time.Hour).Format(time.RFC3339) || pending["kind"] != "RestartGatewayServices" || pending["host"] != "metal-a" {
		t.Fatalf("pending action %v", pending)
	}
	if tg, _ := pending["target"].(map[string]any); tg["kind"] != "Tenant" || tg["name"] != "aB3xQ1" {
		t.Fatalf("target %v", pending["target"])
	}
	if res, _ := done["result"].(map[string]any); res["ok"] != true || done["finishedAt"] != at.Add(time.Minute).Format(time.RFC3339) {
		t.Fatalf("finished action %v", done)
	}
	// The same fields as GET /actions/{id}, plus the two times.
	one := x.do("GET", "/api/v1/actions/01JFA0000000000000000000A1", read, "", nil)
	for k := range one.body {
		if _, ok := done[k]; !ok {
			t.Fatalf("list item lacks %s", k)
		}
	}
	if len(done) != len(one.body)+2 {
		t.Fatalf("list item %v, one %v", done, one.body)
	}
	x.badPaging("/api/v1/actions", read)
}

func TestProxyHistoryRoute(t *testing.T) {
	x := newSessEnv(t)
	tok := x.e.Keys.Token
	r := x.do("POST", "/api/v1/proxies/import", tok, "1.2.3.10,1080,u,pw-secret-71\n", map[string]string{"Content-Type": "text/csv"})
	if r.code != 200 {
		t.Fatalf("import %d %v", r.code, r.body)
	}
	var id int64
	if err := x.e.DB.Pool.QueryRow(x.e.Ctx, `SELECT id FROM proxies`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		x.exec(`INSERT INTO proxy_history (proxy_id, from_state, to_state, tenant_id, reason, details) VALUES ($1, 'Available', 'Assigned', 'aB3xQ1', 'Assigned', '{"generation":3}')`, id)
	}
	path := "/api/v1/proxies/" + strconv.FormatInt(id, 10) + "/history"
	read := x.loginOK("read")
	all := x.pages(path, read, 2)
	if len(all) < 4 {
		t.Fatalf("history %v", all)
	}
	r = x.do("GET", path, read, "", nil)
	h := item(t, r, 0)
	if h["from"] != "Available" || h["to"] != "Assigned" || h["tenant"] != "aB3xQ1" || h["reason"] != "Assigned" || h["at"] == nil {
		t.Fatalf("history item %v", h)
	}
	if d, _ := h["details"].(map[string]any); d["generation"] != 3.0 {
		t.Fatalf("details %v", h["details"])
	}
	if last := item(t, r, len(r.body["items"].([]any))-1); last["tenant"] != nil {
		t.Fatalf("import row %v", last)
	}
	raw, _ := json.Marshal(r.body)
	if strings.Contains(string(raw), "pw-secret-71") {
		t.Fatal("history holds the password")
	}
	for _, p := range []string{"/api/v1/proxies/999999/history", "/api/v1/proxies/abc/history", "/api/v1/proxies/0/history"} {
		if r := x.do("GET", p, read, "", nil); r.code != 404 {
			t.Fatalf("%s: %d", p, r.code)
		}
	}
	x.badPaging(path, read, "x")
}

func TestEventsAck(t *testing.T) {
	x := newSessEnv(t)
	tok := x.e.Keys.Token
	base := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	var ev []int64
	for i := 0; i < 3; i++ {
		var id int64
		if err := x.e.DB.Pool.QueryRow(x.e.Ctx, `INSERT INTO events (time, level, code, message) VALUES ($1, 'Critical', 'CP_HOST_OFFLINE', $2) RETURNING id`,
			base.Add(time.Duration(i)*time.Minute), "m"+strconv.Itoa(i)).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ev = append(ev, id)
	}
	events := func(q string) []string {
		t.Helper()
		r := x.do("GET", "/api/v1/events?"+q, tok, "", nil)
		if r.code != 200 {
			t.Fatalf("%s: %d %v", q, r.code, r.body)
		}
		var out []string
		for _, it := range r.body["items"].([]any) {
			m := it.(map[string]any)
			if _, ok := m["acknowledgedAt"]; !ok {
				t.Fatalf("no acknowledgedAt in %v", m)
			}
			out = append(out, m["message"].(string))
		}
		return out
	}
	if got := events("acknowledged=false"); !slices.Equal(got, []string{"m0", "m1", "m2"}) {
		t.Fatalf("unacknowledged %v", got)
	}
	op := x.loginOK("")
	body := fmt.Sprintf(`{"ids":[%d,%d,999999]}`, ev[0], ev[1])
	r0 := x.do("POST", "/api/v1/events/ack", op, body, nil)
	if r0.code != 200 || r0.body["acknowledged"] != 2.0 {
		t.Fatalf("ack %d %v", r0.code, r0.body)
	}
	var at1 time.Time
	if err := x.e.DB.Pool.QueryRow(x.e.Ctx, `SELECT acknowledged_at FROM events WHERE id = $1`, ev[0]).Scan(&at1); err != nil {
		t.Fatal(err)
	}
	x.advance(20*time.Minute, 20*time.Minute)
	// Already marked: the time stays.
	if r := x.do("POST", "/api/v1/events/ack", op, fmt.Sprintf(`{"ids":[%d]}`, ev[0]), nil); r.code != 200 || r.body["acknowledged"] != 0.0 {
		t.Fatalf("ack again %d %v", r.code, r.body)
	}
	var at2 time.Time
	_ = x.e.DB.Pool.QueryRow(x.e.Ctx, `SELECT acknowledged_at FROM events WHERE id = $1`, ev[0]).Scan(&at2)
	if !at1.Equal(at2) {
		t.Fatalf("acknowledged_at moved %v → %v", at1, at2)
	}
	// The answer's at is the time written, as the event list shows it.
	if r0.body["at"] != at1.UTC().Format(time.RFC3339) {
		t.Fatalf("at %v, stored %v", r0.body["at"], at1)
	}
	if got := events("acknowledged=false"); !slices.Equal(got, []string{"m2"}) {
		t.Fatalf("unacknowledged after ack %v", got)
	}
	if got := events("acknowledged=true&order=desc"); !slices.Equal(got, []string{"m1", "m0"}) {
		t.Fatalf("acknowledged desc %v", got)
	}
	if got := events("acknowledged=false&order=desc&level=Critical"); !slices.Equal(got, []string{"m2"}) {
		t.Fatalf("unacknowledged critical %v", got)
	}
	r := x.do("GET", "/api/v1/events?acknowledged=true", tok, "", nil)
	if a, _ := r.body["items"].([]any)[0].(map[string]any)["acknowledgedAt"].(string); a != at1.UTC().Format(time.RFC3339) {
		t.Fatalf("acknowledgedAt %q, want %s", a, at1.UTC().Format(time.RFC3339))
	}
	if r := x.do("GET", "/api/v1/events?acknowledged=maybe", tok, "", nil); r.code != 400 {
		t.Fatalf("acknowledged=maybe %d", r.code)
	}
	many := make([]string, 201)
	for i := range many {
		many[i] = strconv.Itoa(i + 1)
	}
	for _, b := range []string{`{"ids":[]}`, `{}`, `{"ids":[` + strings.Join(many, ",") + `]}`, `{"ids":["a"]}`, `{"ids":[1],"x":1}`} {
		r := x.do("POST", "/api/v1/events/ack", op, b, nil)
		if r.code != 400 {
			t.Fatalf("%.40s: %d %v", b, r.code, r.body)
		}
	}
	if r := x.do("POST", "/api/v1/events/ack", op, `{"ids":[]}`, nil); r.errCode() != "SchemaInvalidValue" {
		t.Fatalf("empty ids %v", r.body)
	}
	read := x.loginOK("read")
	if r := x.do("POST", "/api/v1/events/ack", read, fmt.Sprintf(`{"ids":[%d]}`, ev[2]), nil); r.code != 403 || r.reason() != "ReadScope" {
		t.Fatalf("read session ack %d %v", r.code, r.body)
	}
	if r := x.do("POST", "/api/v1/events/ack", tok, fmt.Sprintf(`{"ids":[%d]}`, ev[2]), nil); r.code != 200 || r.body["acknowledged"] != 1.0 {
		t.Fatalf("token ack %d %v", r.code, r.body)
	}
}

// PATCH note (03 §4.9): first tier, the control plane only, taken while
// the host's writes are stopped.
func TestTenantNote(t *testing.T) {
	x := newSessEnv(t)
	tok := x.e.Keys.Token
	x.e.AddHost("metal-a", 1, ctltest.Capacity{Cores: 300, MemMiB: 512000, DiskGiB: 10000})
	x.e.AddProxies(10, 2)
	r := x.do("POST", "/api/v1/tenants", tok, `{"count":1}`, map[string]string{"Idempotency-Key": "note"})
	if r.code != 201 {
		t.Fatalf("provision %d %v", r.code, r.body)
	}
	id := r.body["tenants"].([]any)[0].(map[string]any)["id"].(string)
	path := "/api/v1/tenants/" + id
	gen := x.e.Gen(id)
	note := func() string {
		t.Helper()
		return x.e.Tenant(id).Note
	}
	op := x.loginOK("")
	if r := x.do("PATCH", path, op, `{"note":"customer B"}`, nil); r.code != 200 || r.body["note"] != "customer B" || r.body["generation"] != float64(gen) {
		t.Fatalf("note %d %v", r.code, r.body)
	}
	if note() != "customer B" || x.e.Gen(id) != gen {
		t.Fatalf("note %q gen %d (was %d)", note(), x.e.Gen(id), gen)
	}
	if r := x.do("GET", path, op, "", nil); r.body["note"] != "customer B" {
		t.Fatalf("detail note %v", r.body["note"])
	}
	// 200 characters, not bytes.
	long := strings.Repeat("界", 200)
	if r := x.do("PATCH", path, op, `{"note":"`+long+`"}`, nil); r.code != 200 {
		t.Fatalf("200 characters %d %v", r.code, r.body)
	}
	for _, bad := range []string{strings.Repeat("界", 201), "a\\nb", "tab\\there", "del\\u007f"} {
		r := x.do("PATCH", path, op, `{"note":"`+bad+`"}`, nil)
		e, _ := r.body["error"].(map[string]any)
		d, _ := e["details"].(map[string]any)
		if r.code != 400 || r.errCode() != "SchemaInvalidValue" || d["field"] != "note" {
			t.Fatalf("note %.20q: %d %v", bad, r.code, r.body)
		}
	}
	if note() != long {
		t.Fatal("a refused note changed it")
	}
	if r := x.do("PATCH", path, op, `{"note":""}`, nil); r.code != 200 || note() != "" {
		t.Fatalf("clear %d %v %q", r.code, r.body, note())
	}

	// With another field: the other first, then the note.
	r = x.do("PATCH", path, op, `{"work":{"power":"Stopped"},"note":"off for now"}`, nil)
	if r.code != 200 || r.body["note"] != "off for now" || r.body["generation"] != float64(gen+1) || note() != "off for now" {
		t.Fatalf("power and note %d %v", r.code, r.body)
	}
	if r := x.do("PATCH", path, op, `{"work":{"power":"Sideways"},"note":"nope"}`, nil); r.code != 400 || note() != "off for now" {
		t.Fatalf("bad power with note %d %v %q", r.code, r.body, note())
	}

	// Writes stopped on the host: the note alone goes, a change does not.
	x.exec(`UPDATE agents SET write_blocked_reason = 'conflict' WHERE host = 'metal-a'`)
	if r := x.do("PATCH", path, op, `{"note":"while blocked"}`, nil); r.code != 200 || note() != "while blocked" {
		t.Fatalf("note while blocked %d %v", r.code, r.body)
	}
	if r := x.do("PATCH", path, op, `{"work":{"power":"Running"},"note":"x"}`, nil); r.code != 409 || r.errCode() != "HostWriteBlocked" || note() != "while blocked" {
		t.Fatalf("change while blocked %d %v %q", r.code, r.body, note())
	}
	// proxy null is no proxy: still the note alone.
	if r := x.do("PATCH", path, op, `{"note":"null proxy","proxy":null}`, nil); r.code != 200 || note() != "null proxy" {
		t.Fatalf("note with proxy null while blocked %d %v", r.code, r.body)
	}
	// 03 §4.9 order: the body before the host's state.
	if r := x.do("PATCH", path, op, `{"work":{"power":"Running"},"note":"a\u0001"}`, nil); r.code != 400 {
		t.Fatalf("bad note while blocked %d %v", r.code, r.body)
	}
	x.exec(`UPDATE agents SET write_blocked_reason = NULL WHERE host = 'metal-a'`)

	read := x.loginOK("read")
	if r := x.do("PATCH", path, read, `{"note":"r"}`, nil); r.code != 403 || r.reason() != "ReadScope" {
		t.Fatalf("read session %d %v", r.code, r.body)
	}
	// An unknown tenant is 404 before the body is looked at.
	for _, b := range []string{`{"note":"r"}`, `{"note":"a\u0001"}`, `{"bogus":1}`} {
		if r := x.do("PATCH", "/api/v1/tenants/zz9zz9", op, b, nil); r.code != 404 {
			t.Fatalf("unknown tenant %s: %d", b, r.code)
		}
	}
	// A change Apply refuses leaves the note as it was: one transaction.
	before := note()
	if r := x.do("PATCH", path, op, `{"proxy":{"id":999999},"note":"not this"}`, nil); r.code < 400 || note() != before {
		t.Fatalf("refused proxy with note %d %v %q", r.code, r.body, note())
	}
	// The same rule at provisioning.
	for _, b := range []string{`{"count":1,"note":"` + strings.Repeat("界", 201) + `"}`, `{"count":1,"note":"a\nb"}`} {
		r := x.do("POST", "/api/v1/tenants", tok, b, map[string]string{"Idempotency-Key": "bad-note"})
		e, _ := r.body["error"].(map[string]any)
		d, _ := e["details"].(map[string]any)
		if r.code != 400 || d["field"] != "note" {
			t.Fatalf("provision with bad note %d %v", r.code, r.body)
		}
	}
	if r := x.do("POST", "/api/v1/tenants", tok, `{"count":1,"note":"`+strings.Repeat("界", 200)+`"}`, map[string]string{"Idempotency-Key": "ok-note"}); r.code != 201 {
		t.Fatalf("provision with a 200-character note %d %v", r.code, r.body)
	}
	x.exec(`UPDATE tenants SET purged_at = now() WHERE id = $1`, id)
	if r := x.do("PATCH", path, op, `{"note":"gone"}`, nil); r.code != 409 {
		t.Fatalf("purged %d %v", r.code, r.body)
	}
}

func TestSessionsListAndRevoke(t *testing.T) {
	x := newSessEnv(t)
	sid := func(tok string) string {
		t.Helper()
		r := x.do("GET", "/api/v1/session", tok, "", nil)
		s, _ := r.body["session"].(map[string]any)
		id, _ := s["id"].(string)
		if id == "" {
			t.Fatalf("whoami %v", r.body)
		}
		return id
	}
	a := x.loginOK("")
	x.advance(time.Minute, time.Minute)
	b := x.loginOK("")
	x.advance(time.Minute, time.Minute)
	read := x.loginOK("read")
	x.advance(time.Minute, time.Minute)
	ida, idb, idr := sid(a), sid(b), sid(read)
	// One revoked and one issued under an old admin token are not listed.
	x.advance(time.Minute, time.Minute)
	gone := x.loginOK("")
	x.exec(`UPDATE sessions SET revoked_at = now() WHERE id = $1`, sid(gone))
	x.exec(`INSERT INTO sessions (id, token_sha256, admin_token_fp, scope, actor, expires_at) VALUES ('old-token', '\x01', '\x02', 'operate', 'admin', now() + interval '1 day')`)

	r := x.do("GET", "/api/v1/sessions", a, "", nil)
	if got := ids(t, r); !slices.Equal(got, []string{idr, idb, ida}) {
		t.Fatalf("sessions %v, want %v", got, []string{idr, idb, ida})
	}
	want := []string{"id", "scope", "label", "actor", "createdAt", "lastUsedAt", "expiresAt", "idleExpiresAt", "userAgent", "current"}
	for i := range 3 {
		s := item(t, r, i)
		if len(s) != len(want) {
			t.Fatalf("session fields %v", s)
		}
		for _, k := range want {
			if _, ok := s[k]; !ok {
				t.Fatalf("session lacks %s: %v", k, s)
			}
		}
		if s["current"] != (s["id"] == ida) {
			t.Fatalf("current %v", s)
		}
	}
	if s := item(t, r, 0); s["scope"] != "read" {
		t.Fatalf("read session %v", s)
	}
	raw, _ := json.Marshal(r.body)
	for _, tok := range []string{a, b, read} {
		if strings.Contains(string(raw), tok) {
			t.Fatal("the list holds a session token")
		}
	}
	if strings.Contains(strings.ToLower(string(raw)), "sha256") {
		t.Fatal("the list holds a digest")
	}
	// With the admin token none is current.
	r = x.do("GET", "/api/v1/sessions", x.e.Keys.Token, "", nil)
	for i := range 3 {
		if item(t, r, i)["current"] != false {
			t.Fatalf("current with the token %v", r.body)
		}
	}
	if got := ids(t, x.do("GET", "/api/v1/sessions", read, "", nil)); len(got) != 3 {
		t.Fatalf("read session list %v", got)
	}

	if r := x.do("DELETE", "/api/v1/sessions/"+ida, a, "", nil); r.code != 409 {
		t.Fatalf("revoke self %d %v", r.code, r.body)
	}
	if r := x.do("DELETE", "/api/v1/sessions/"+idb, read, "", nil); r.code != 403 || r.reason() != "ReadScope" {
		t.Fatalf("read session revokes %d %v", r.code, r.body)
	}
	// Allowed while read-only, like logout.
	reason := "restored from backup"
	if err := x.e.DB.SetReadOnly(x.e.Ctx, &reason); err != nil {
		t.Fatal(err)
	}
	if r := x.do("DELETE", "/api/v1/sessions/"+idb, a, "", nil); r.code != 204 {
		t.Fatalf("revoke %d %v", r.code, r.body)
	}
	if err := x.e.DB.SetReadOnly(x.e.Ctx, nil); err != nil {
		t.Fatal(err)
	}
	if r := x.do("GET", "/api/v1/session", b, "", nil); r.code != 401 {
		t.Fatalf("revoked session still works: %d", r.code)
	}
	if got := ids(t, x.do("GET", "/api/v1/sessions", a, "", nil)); !slices.Equal(got, []string{idr, ida}) {
		t.Fatalf("after revoke %v", got)
	}
	// Revoked at once by several requests: one does it, the rest are 404.
	c := x.loginOK("")
	idc := sid(c)
	codes := make(chan int, 5)
	for range 5 {
		go func() { codes <- x.do("DELETE", "/api/v1/sessions/"+idc, a, "", nil).code }()
	}
	got := map[int]int{}
	for range 5 {
		got[<-codes]++
	}
	if got[204] != 1 || got[404] != 4 {
		t.Fatalf("concurrent revokes %v", got)
	}
	for _, id := range []string{idb, "old-token", "nope"} {
		if r := x.do("DELETE", "/api/v1/sessions/"+id, a, "", nil); r.code != 404 {
			t.Fatalf("revoke %s: %d", id, r.code)
		}
	}
	if n := x.count(`SELECT count(*) FROM audit_log WHERE method = 'DELETE' AND target_kind = 'Session' AND target_name = $1 AND result_status = 204`, idb); n != 1 {
		t.Fatalf("revocation audited %d times", n)
	}
	// Past the idle limit a session drops out of the list: the read
	// session's is the longer one.
	x.advance(x.s.ReadSessionIdle+time.Hour, 0)
	if got := ids(t, x.do("GET", "/api/v1/sessions", x.e.Keys.Token, "", nil)); len(got) != 0 {
		t.Fatalf("idle sessions listed %v", got)
	}
	x.noTokens(a, b, read)
}
