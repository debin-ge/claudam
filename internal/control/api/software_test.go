package api

import (
	"encoding/json"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	apidoc "claudam/api"
	"claudam/internal/control/ctltest"
	"claudam/internal/control/software"
	"claudam/internal/resources"
)

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func details(r resp) map[string]any {
	e, _ := r.body["error"].(map[string]any)
	d, _ := e["details"].(map[string]any)
	return d
}

// auditHas counts audit rows whose summary contains s.
func (x *sessEnv) auditHas(s string) int {
	return x.count(`SELECT count(*) FROM audit_log WHERE request_summary::text LIKE '%' || $1 || '%'`, s)
}

// The SoftwareItem schema lists what the list and PUT answers carry; the
// single read adds script.
func TestSoftwareSchemaMatchesView(t *testing.T) {
	var doc struct {
		Components struct {
			Schemas map[string]schemaNode `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(apidoc.Public, &doc); err != nil {
		t.Fatal(err)
	}
	got := doc.Components.Schemas["SoftwareItem"].props(doc.Components.Schemas)
	want := slices.DeleteFunc(jsonFields(reflect.TypeOf(software.View{})), func(s string) bool { return s == "script" })
	if !slices.Equal(got, want) {
		t.Fatalf("schema has %v, view has %v", got, want)
	}
}

// The routes of one item (03 §4.10): list without scripts, one with its script,
// revisions, the secret patterns, delete with confirm; the audit keeps
// name, revision and digest, never the script.
func TestSoftwareRoutes(t *testing.T) {
	x := newSessEnv(t)
	tok := x.e.Keys.Token

	r := x.do("GET", "/api/v1/software", tok, "", nil)
	items, _ := r.body["items"].([]any)
	if r.code != 200 || len(items) != 2 {
		t.Fatalf("list %d %v", r.code, r.body)
	}
	first := items[1].(map[string]any) // behind the nodejs it requires
	if first["name"] != "meridian" || first["usedBy"] != 0.0 || first["timeoutSeconds"] != 900.0 ||
		!slices.Equal(first["requires"].([]any), []any{"nodejs"}) {
		t.Fatalf("first %v", first)
	}
	if _, has := first["script"]; has {
		t.Fatal("list carries scripts")
	}
	r = x.do("GET", "/api/v1/software/nodejs", tok, "", nil)
	if r.code != 200 || !strings.HasPrefix(r.body["script"].(string), "set -eu\n") || r.body["verify"] != "node --version && npm --version" {
		t.Fatalf("one %d %v", r.code, r.body)
	}
	if r = x.do("GET", "/api/v1/software/nope", tok, "", nil); r.code != 404 || r.errCode() != resources.CodeNotFound {
		t.Fatalf("missing %d %v", r.code, r.body)
	}

	const marker = "echo marker-7f3a\n"
	body := func(script, desc string) string {
		b, _ := json.Marshal(map[string]any{"description": desc, "script": script, "verify": "true"})
		return string(b)
	}
	r = x.do("PUT", "/api/v1/software/tool", tok, body(marker, "工具"), nil)
	if r.code != 201 || r.body["revision"] != 1.0 || r.body["timeoutSeconds"] != 600.0 || r.body["description"] != "工具" ||
		r.body["scriptSha256"] != resources.SoftwareScriptSHA256(marker) {
		t.Fatalf("create %d %v", r.code, r.body)
	}
	if _, has := r.body["script"]; has {
		t.Fatal("PUT answer carries the script")
	}
	if r = x.do("PUT", "/api/v1/software/tool", tok, body(marker, "工具"), nil); r.code != 200 || r.body["revision"] != 1.0 {
		t.Fatalf("same %d %v", r.code, r.body)
	}
	if r = x.do("PUT", "/api/v1/software/tool", tok, body(marker, "tool"), nil); r.code != 200 || r.body["revision"] != 1.0 ||
		r.body["description"] != "tool" {
		t.Fatalf("description %d %v", r.code, r.body)
	}
	if r = x.do("PUT", "/api/v1/software/tool", tok, body(marker+"echo 2\n", "tool"), nil); r.code != 200 || r.body["revision"] != 2.0 {
		t.Fatalf("revise %d %v", r.code, r.body)
	}

	// Refusals never repeat the text.
	const secret = "sk-ant-api03-SECRETVALUE"
	r = x.do("PUT", "/api/v1/software/tool", tok, body("export K="+secret+"\n", ""), nil)
	if d := details(r); r.code != 400 || d["field"] != "script" || d["pattern"] != "AnthropicKey" {
		t.Fatalf("secret %d %v", r.code, r.body)
	}
	raw, _ := json.Marshal(r.body)
	if strings.Contains(string(raw), "SECRETVALUE") {
		t.Fatalf("answer repeats the script: %s", raw)
	}
	if r = x.do("PUT", "/api/v1/software/tool", tok, `{"script":"x","verify":"true","extra":1}`, nil); r.code != 400 {
		t.Fatalf("unknown field %d", r.code)
	}
	if r = x.do("PUT", "/api/v1/software/tool", tok, `{"verify":"true"}`, nil); r.code != 400 {
		t.Fatalf("no script %d", r.code)
	}
	if r = x.do("PUT", "/api/v1/software/Tool", tok, body("x", ""), nil); r.code != 400 || details(r)["field"] != "name" {
		t.Fatalf("bad name %d %v", r.code, r.body)
	}

	if r = x.do("DELETE", "/api/v1/software/tool", tok, "", nil); r.code != 400 || r.errCode() != resources.CodeConfirmationRequired {
		t.Fatalf("delete without confirm %d", r.code)
	}
	for range 2 {
		if r = x.do("DELETE", "/api/v1/software/tool?confirm=tool", tok, "", nil); r.code != 204 {
			t.Fatalf("delete %d %v", r.code, r.body)
		}
	}
	if r = x.do("PUT", "/api/v1/software/tool", tok, body(marker, ""), nil); r.code != 201 || r.body["revision"] != 3.0 {
		t.Fatalf("recreate %d %v", r.code, r.body)
	}

	if n := x.auditHas("marker-7f3a"); n != 0 {
		t.Fatalf("%d audit rows hold a script", n)
	}
	if n := x.auditHas("SECRETVALUE"); n != 0 {
		t.Fatalf("%d audit rows hold the secret", n)
	}
	if n := x.count(`SELECT count(*) FROM audit_log WHERE path = '/api/v1/software/tool' AND method = 'PUT'
		AND request_summary->>'scriptSha256' = $1 AND (request_summary->>'revision')::int = 3`, resources.SoftwareScriptSHA256(marker)); n != 1 {
		t.Fatalf("audit of the last PUT: %d rows", n)
	}
}

// Reads are open to every session, read-only ones included; PUT and
// DELETE are tier 2. A PUT refused before its handler is audited without
// its script (03 §4.10).
func TestSoftwareSessions(t *testing.T) {
	x := newSessEnv(t)
	read := x.loginOK("read")
	if r := x.do("GET", "/api/v1/software", read, "", nil); r.code != 200 {
		t.Fatalf("read session list %d", r.code)
	}
	if r := x.do("GET", "/api/v1/software/meridian", read, "", nil); r.code != 200 || r.body["script"] == nil {
		t.Fatalf("read session item %d", r.code)
	}
	put := `{"description":"d","script":"echo marker-91c2\n","verify":"true"}`
	r := x.do("PUT", "/api/v1/software/tool", read, put, nil)
	if r.code != 403 || r.reason() != "ReadScope" {
		t.Fatalf("read session PUT %d %v", r.code, r.body)
	}
	if n := x.auditHas("marker-91c2"); n != 0 {
		t.Fatalf("refused PUT audited with its script (%d rows)", n)
	}
	if n := x.count(`SELECT count(*) FROM audit_log WHERE path = '/api/v1/software/tool' AND result_status = 403`); n != 1 {
		t.Fatalf("refused PUT audited %d times", n)
	}
	// Whatever path audits a body, a field named script is dropped; the
	// description stays.
	var red map[string]any
	if err := json.Unmarshal(Redacted([]byte(put)), &red); err != nil || red["script"] != "[redacted]" || red["description"] != "d" {
		t.Fatalf("redacted %v %v", err, red)
	}
	op := x.loginOK("")
	if r := x.do("PUT", "/api/v1/software/tool", op, put, nil); r.code != 201 {
		t.Fatalf("operate session PUT %d %v", r.code, r.body)
	}
	if r := x.do("DELETE", "/api/v1/software/tool?confirm=tool", op, "", nil); r.code != 204 {
		t.Fatalf("operate session DELETE %d", r.code)
	}
	if n := x.auditHas("marker-91c2"); n != 0 {
		t.Fatal("audit holds the script")
	}
}

// Install items at POST, the tenant detail (scripts replaced by digests),
// PATCH and reset-work (03 §4.6).
func TestTenantSoftwareRoutes(t *testing.T) {
	x := newSessEnv(t)
	x.e.AddHost("metal-a", 1, ctltest.Capacity{Cores: 300, MemMiB: 512000, DiskGiB: 10000})
	x.e.AddProxies(10, 4)
	tok := x.e.Keys.Token
	key := func(k string) map[string]string { return map[string]string{"Idempotency-Key": k} }

	// Every tenant gets all items; there is no saying which (08 rule 5.24).
	r := x.do("POST", "/api/v1/tenants", tok, `{"count":1,"software":["nodejs"]}`, key("k1"))
	if r.code != 400 {
		t.Fatalf("a list at opening %d %v", r.code, r.body)
	}
	r = x.do("POST", "/api/v1/tenants", tok, `{"count":1}`, key("k1"))
	if r.code != 201 || r.body["unschedulable"] != 0.0 {
		t.Fatalf("provision %d %v", r.code, r.body)
	}
	id := r.body["tenants"].([]any)[0].(map[string]any)["id"].(string)

	r = x.do("GET", "/api/v1/tenants/"+id, tok, "", nil)
	if r.code != 200 || !slices.Equal(r.body["software"].([]any), []any{"nodejs", "meridian"}) {
		t.Fatalf("detail %d %v", r.code, r.body["software"])
	}
	sw := r.body["spec"].(map[string]any)["work"].(map[string]any)["software"].([]any)
	it := sw[0].(map[string]any)
	if len(sw) != 2 || it["name"] != "nodejs" || it["revision"] != 1.0 || it["verify"] != "node --version && npm --version" ||
		it["timeoutSeconds"] != 600.0 || len(it["scriptSha256"].(string)) != 64 {
		t.Fatalf("spec software %v", sw)
	}
	if got := sortedKeys(it); !slices.Equal(got, []string{"name", "revision", "scriptSha256", "timeoutSeconds", "verify"}) {
		t.Fatalf("item keys %v", got)
	}
	raw, _ := json.Marshal(r.body)
	if strings.Contains(string(raw), "SHASUMS256") || strings.Contains(string(raw), "rynfar") {
		t.Fatal("detail carries a script")
	}
	// The rest of the declaration is untouched.
	spec := r.body["spec"].(map[string]any)
	if spec["slot"] == nil || spec["work"].(map[string]any)["platformPublicKey"] == nil {
		t.Fatalf("spec lost fields: %v", sortedKeys(spec))
	}

	r = x.do("PATCH", "/api/v1/tenants/"+id, tok, `{"software":[]}`, nil)
	if r.code != 200 || r.body["generation"] != 2.0 {
		t.Fatalf("patch %d %v", r.code, r.body)
	}
	if r = x.do("GET", "/api/v1/tenants/"+id, tok, "", nil); len(r.body["software"].([]any)) != 0 ||
		r.body["spec"].(map[string]any)["work"].(map[string]any)["software"] != nil {
		t.Fatalf("after patch %v", r.body["software"])
	}
	if r = x.do("POST", "/api/v1/tenants/"+id+"/actions/reset-work", tok, `{"confirm":"`+id+`","software":[]}`, nil); r.code != 400 {
		t.Fatalf("a list at a reset %d %v", r.code, r.body)
	}
	if r = x.do("PATCH", "/api/v1/tenants/"+id, tok, `{"software":["nodejs","nope"]}`, nil); r.code != 400 ||
		!slices.Equal(details(r)["unknown"].([]any), []any{"nope"}) {
		t.Fatalf("patch unknown %d %v", r.code, r.body)
	}
	x.e.SetAgentRevision("metal-a", resources.RevisionAccessPoint)
	if r = x.do("PATCH", "/api/v1/tenants/"+id, tok, `{"software":["nodejs"]}`, nil); r.code != 409 || r.reason() != "AgentTooOld" {
		t.Fatalf("old agent patch %d %v", r.code, r.body)
	}
	if r = x.do("POST", "/api/v1/tenants/"+id+"/actions/reset-work", tok, `{"confirm":"`+id+`"}`, nil); r.code != 409 ||
		r.reason() != "AgentTooOld" {
		t.Fatalf("old agent reset %d %v", r.code, r.body)
	}
	x.e.NoSoftware()
	if r = x.do("POST", "/api/v1/tenants/"+id+"/actions/reset-work", tok, `{"confirm":"`+id+`"}`, nil); r.code != 200 {
		t.Fatalf("reset without items on an old agent %d %v", r.code, r.body)
	}

	// A tenant without items shows its declaration byte for byte.
	r = x.do("POST", "/api/v1/tenants", tok, `{"count":1}`, key("k2"))
	plain := r.body["tenants"].([]any)[0].(map[string]any)["id"].(string)
	res, err := x.e.DB.GetResource(x.e.Ctx, "metal-a", resources.KindTenant, plain)
	if err != nil {
		t.Fatal(err)
	}
	view, err := specView(res.SpecBytes)
	if err != nil || string(view) != string(res.SpecBytes) {
		t.Fatalf("plain spec changed: %v", err)
	}
}

// requires over the API (03 §4.10): stored without a new revision and
// audited; a bad one is 400; a required item is not deleted.
func TestSoftwareRequiresRoutes(t *testing.T) {
	x := newSessEnv(t)
	tok := x.e.Keys.Token
	const items = "/a" + "pi/v1/software/"
	body := func(requires string) string { return `{"script":"x","verify":"true","requires":` + requires + `}` }

	r := x.do("PUT", items+"tool", tok, `{"script":"x","verify":"true"}`, nil)
	if got, ok := r.body["requires"].([]any); r.code != 201 || !ok || len(got) != 0 {
		t.Fatalf("left out %d %v", r.code, r.body)
	}
	r = x.do("PUT", items+"tool", tok, body(`["nodejs"]`), nil)
	if r.code != 200 || r.body["revision"] != 1.0 || !slices.Equal(r.body["requires"].([]any), []any{"nodejs"}) {
		t.Fatalf("set %d %v", r.code, r.body)
	}
	if n := x.count(`SELECT count(*) FROM audit_log WHERE request_summary->>'name' = 'tool' AND request_summary->'requires' = '["nodejs"]'::jsonb`); n != 1 {
		t.Fatalf("audited %d times", n)
	}
	for _, c := range []struct{ name, requires, detail string }{
		{"tool", `["nope"]`, "unknown"},
		{"nodejs", `["meridian"]`, "behind"},
		{"tool", `["tool"]`, ""},
		{"tool", `["nodejs","nodejs"]`, ""},
	} {
		r := x.do("PUT", items+c.name, tok, body(c.requires), nil)
		if d := details(r); r.code != 400 || d["field"] != "requires" || (c.detail != "" && d[c.detail] == nil) {
			t.Errorf("%s %s: %d %v", c.name, c.requires, r.code, r.body)
		}
	}
	r = x.do("DELETE", items+"nodejs?confirm=nodejs", tok, "", nil)
	if r.code != 409 || r.reason() != software.ReasonRequiredByOthers || !slices.Equal(details(r)["requiredBy"].([]any), []any{"meridian", "tool"}) {
		t.Fatalf("delete %d %v", r.code, r.body)
	}
}

// The order (03 §4.10): answered with the list; a bad one is 400 and
// changes nothing; a tier 1 route, so not for read-only sessions; audited
// with the names.
func TestSoftwareOrderRoute(t *testing.T) {
	x := newSessEnv(t)
	op, read := x.loginOK(""), x.loginOK("read")
	const items = "/a" + "pi/v1/software"
	names := func(r resp) string {
		var out []string
		for _, i := range r.body["items"].([]any) {
			out = append(out, i.(map[string]any)["name"].(string))
		}
		return strings.Join(out, ",")
	}
	if r := x.do("PUT", items+"/tool", op, `{"script":"x","verify":"true"}`, nil); r.code != 201 {
		t.Fatalf("%d %v", r.code, r.body)
	}
	r := x.do("PUT", items, op, `{"order":["tool","nodejs","meridian"]}`, nil)
	if r.code != 200 || names(r) != "tool,nodejs,meridian" {
		t.Fatalf("%d %v", r.code, r.body)
	}
	if n := x.count(`SELECT count(*) FROM audit_log WHERE method = 'PUT' AND request_summary->'order' = '["tool","nodejs","meridian"]'::jsonb`); n != 1 {
		t.Fatalf("audited %d times", n)
	}
	for body, detail := range map[string]string{
		`{"order":["meridian","nodejs","tool"]}`:         "requires",
		`{"order":["nodejs","meridian"]}`:                "missing",
		`{"order":["nodejs","meridian","tool","other"]}`: "unknown",
	} {
		if r := x.do("PUT", items, op, body, nil); r.code != 400 || details(r)["field"] != "order" || details(r)[detail] == nil {
			t.Errorf("%s: %d %v", body, r.code, r.body)
		}
	}
	if r := x.do("PUT", items, op, `{}`, nil); r.code != 400 {
		t.Errorf("no order: %d", r.code)
	}
	if r := x.do("PUT", items, read, `{"order":["nodejs","meridian","tool"]}`, nil); r.code != 403 {
		t.Errorf("read session: %d", r.code)
	}
	if r := x.do("GET", items, read, "", nil); names(r) != "tool,nodejs,meridian" {
		t.Fatalf("after refusals %v", r.body)
	}
}
