package api_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"claudam/internal/control/ctltest"
	"claudam/internal/control/scheduler"
	"claudam/internal/control/tenants"
	"claudam/internal/guest/apapi"
	"claudam/internal/guest/gwapi"
	"claudam/internal/resources"
	"claudam/internal/resources/fixture"
)

func pubLine(t *testing.T, pub any) string {
	t.Helper()
	k, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k)))
}

func edPub(t *testing.T) string {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return pubLine(t, pub)
}

func readyTenant(t *testing.T, e *ctltest.Env) string {
	t.Helper()
	r, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k-" + t.Name(), Count: 1})
	if err != nil || r.Unschedulable != 0 {
		t.Fatalf("%v %+v", err, r)
	}
	id := r.Tenants[0].ID
	e.Deliver("metal-a")
	ep := e.Proxy(*e.Tenant(id).ProxyID).Endpoint()
	e.ReportTenant(id, ctltest.Report{Phase: resources.TenantReady, EverReady: true,
		ProxyVerified: ctltest.ProxyCond(true, "Pass", ep, "1.2.3.240"), WorkHostKeys: []string{edPub(t)}})
	return id
}

func jsonOf(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func errField(out map[string]any) (code, field string) {
	e, _ := out["error"].(map[string]any)
	code, _ = e["code"].(string)
	if d, ok := e["details"].(map[string]any); ok {
		field, _ = d["field"].(string)
	}
	return code, field
}

func auditHolds(t *testing.T, e *ctltest.Env, s string) bool {
	t.Helper()
	var n int
	if err := e.DB.Pool.QueryRow(e.Ctx, `SELECT count(*) FROM audit_log WHERE request_summary::text LIKE '%' || $1 || '%'`, s).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n > 0
}

// Registering and revoking a tenant's key (03 §4.6); the audit records
// its type and fingerprint, never the key.
func TestAccessKeyRoutes(t *testing.T) {
	e, c := setup(t)
	e.AddProxies(10, 4)
	id := readyTenant(t, e)
	path := "/api/v1/tenants/" + id + "/access-key"

	key := edPub(t)
	blob := strings.Fields(key)[1]
	code, out := c.do("PUT", path, `{"publicKey":"`+key+` alice@laptop"}`, nil)
	if code != 200 {
		t.Fatalf("put %d %v", code, out)
	}
	acc := out["access"].(map[string]any)
	k := acc["key"].(map[string]any)
	if acc["state"] != tenants.AccessNoAccessPoint || k["type"] != "ssh-ed25519" || k["fingerprint"] != tenants.KeyFingerprint(key) || k["comment"] != "alice@laptop" {
		t.Fatalf("access %v", acc)
	}
	if strings.Contains(jsonOf(out), blob) {
		t.Fatal("the answer holds the key")
	}
	if auditHolds(t, e, blob) || !auditHolds(t, e, tenants.KeyFingerprint(key)) {
		t.Fatal("audit holds the key or lacks the fingerprint")
	}

	// A refused key is not recorded either.
	rk, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	rsaLine := pubLine(t, &rk.PublicKey)
	code, out = c.do("PUT", path, `{"publicKey":"`+rsaLine+`"}`, nil)
	if cd, f := errField(out); code != 400 || cd != resources.CodeSchemaInvalidValue || f != "publicKey" {
		t.Fatalf("rsa %d %v", code, out)
	}
	if auditHolds(t, e, strings.Fields(rsaLine)[1][:40]) {
		t.Fatal("audit holds a refused key")
	}
	if code, out := c.do("PUT", path, `{"publicKey":"`+key+`","extra":1}`, nil); code != 400 {
		t.Fatalf("unknown field %d %v", code, out)
	}
	if code, _ := c.do("PUT", "/api/v1/tenants/nobody/access-key", `{"publicKey":"`+key+`"}`, nil); code != 404 {
		t.Fatalf("unknown tenant %d", code)
	}

	// The tenant's details carry the same object.
	code, out = c.do("GET", "/api/v1/tenants/"+id, "", nil)
	if code != 200 || out["access"].(map[string]any)["state"] != tenants.AccessNoAccessPoint || strings.Contains(jsonOf(out), blob) {
		t.Fatalf("get %d %v", code, out["access"])
	}

	for range 2 {
		if code, out := c.do("DELETE", path, "", nil); code != 204 {
			t.Fatalf("delete %d %v", code, out)
		}
	}
	if _, out = c.do("GET", "/api/v1/tenants/"+id, "", nil); out["access"].(map[string]any)["state"] != tenants.AccessNoKey || out["access"].(map[string]any)["key"] != nil {
		t.Fatalf("after delete %v", out["access"])
	}

	// No key changes on a tenant on its way out.
	if _, err := e.Tenants.Destroy(e.Ctx, id, time.Hour); err != nil {
		t.Fatal(err)
	}
	if code, out := c.do("PUT", path, `{"publicKey":"`+key+`"}`, nil); code != 409 {
		t.Fatalf("pending deletion %d %v", code, out)
	}
}

// The access point routes (03 §4.8), the tenant's endpoint, the host's
// tooOldFor (§4.3), the status summary (§4.2) and the template in use
// (§4.4).
func TestAccessPointRoutes(t *testing.T) {
	e, c := setup(t)
	e.AddProxies(10, 4)
	id := readyTenant(t, e)
	key := edPub(t)
	if code, out := c.do("PUT", "/api/v1/tenants/"+id+"/access-key", `{"publicKey":"`+key+`"}`, nil); code != 200 {
		t.Fatalf("put key %d %v", code, out)
	}
	ap := "/api/v1/hosts/metal-a/access-point"
	if code, _ := c.do("GET", ap, "", nil); code != 404 {
		t.Fatalf("get before PATCH %d", code)
	}
	if code, _ := c.do("GET", "/api/v1/hosts/nope/access-point", "", nil); code != 404 {
		t.Fatalf("unknown host %d", code)
	}
	code, out := c.do("PATCH", ap, `{"template":"ap-2026.12.1"}`, nil)
	if cd, f := errField(out); code != 400 || cd != resources.CodeSchemaInvalidValue || f != "template" {
		t.Fatalf("no template %d %v", code, out)
	}
	e.AddAccessTemplate("metal-a", fixture.AccessTemplateName, 1)
	code, out = c.do("PATCH", ap, `{"template":"`+fixture.AccessTemplateName+`","exposure":{"basePort":"x"}}`, nil)
	if code != 400 {
		t.Fatalf("bad basePort type %d %v", code, out)
	}
	code, out = c.do("PATCH", ap, `{"template":"`+fixture.AccessTemplateName+`"}`, nil)
	if code != 200 || out["name"] != "ap-1" || out["endpoint"].(map[string]any)["ports"] != "20001:20240" {
		t.Fatalf("patch %d %v", code, out)
	}
	// The answer's spec shows the account without its keys.
	if jsonOf(out["spec"].(map[string]any)["accounts"]) != `{"count":1,"tenants":["`+id+`"]}` || strings.Contains(jsonOf(out), strings.Fields(key)[1]) {
		t.Fatalf("patch answer %v", out["spec"])
	}
	code, out = c.do("PATCH", ap, `{"sizes":{"cores":3}}`, nil)
	if code != 200 || out["spec"].(map[string]any)["sizes"].(map[string]any)["cores"] != float64(3) {
		t.Fatalf("partial merge %d %v", code, out)
	}

	code, out = c.do("GET", ap, "", nil)
	if code != 200 || jsonOf(out["spec"].(map[string]any)["accounts"]) != `{"count":1,"tenants":["`+id+`"]}` || strings.Contains(jsonOf(out), strings.Fields(key)[1]) {
		t.Fatalf("get %d %v", code, out)
	}
	code, out = c.do("GET", "/api/v1/tenants/"+id, "", nil)
	acc := out["access"].(map[string]any)
	if code != 200 || acc["state"] != resources.AccountPending || acc["port"] == nil || !strings.HasPrefix(acc["knownHosts"].(string), "[203.0.113.121]:") {
		t.Fatalf("tenant access %v", acc)
	}

	// An agent too old for the access point.
	code, out = c.do("GET", "/api/v1/hosts/metal-a", "", nil)
	if code != 200 || jsonOf(out["agent"].(map[string]any)["tooOldFor"]) != `[]` {
		t.Fatalf("host %d %v", code, out["agent"])
	}
	e.SetAgentRevision("metal-a", resources.RevisionBase)
	_, out = c.do("GET", "/api/v1/hosts/metal-a", "", nil)
	if got := jsonOf(out["agent"].(map[string]any)["tooOldFor"]); got != `[{"kind":"AccessPoint","minSchemaRevision":2,"name":"ap-1"}]` {
		t.Fatalf("tooOldFor %s", got)
	}
	_, out = c.do("GET", "/api/v1/tenants/"+id, "", nil)
	if acc := out["access"].(map[string]any); acc["state"] != resources.AccountPending || acc["reason"] != tenants.AccessAgentTooOld {
		t.Fatalf("old agent access %v", acc)
	}
	e.SetAgentRevision("metal-a", resources.RevisionAccessPoint)

	_, out = c.do("GET", "/api/v1/status", "", nil)
	h := out["hosts"].([]any)[0].(map[string]any)
	if s := h["accessPoint"].(map[string]any); s["externalCheck"] != nil || jsonOf(s["accounts"]) != `{"active":0,"failed":0,"inactive":0,"pending":0}` {
		t.Fatalf("status %v", s)
	}

	// The template is in use.
	code, out = c.do("DELETE", "/api/v1/templates/"+fixture.AccessTemplateName+"?host=metal-a", "", nil)
	if cd, _ := errField(out); code != 409 || cd != resources.CodeTemplateInUse || out["error"].(map[string]any)["details"].(map[string]any)["accessPoint"] != "ap-1" {
		t.Fatalf("delete template %d %v", code, out)
	}

	// No private key in the clear anywhere the control plane writes (06
	// M8 「密钥不落地」): the account's two key secrets exist sealed only.
	var sealed int
	if err := e.DB.Pool.QueryRow(e.Ctx, `SELECT count(*) FROM secrets WHERE type = 'SSHPrivateKey' AND purged_at IS NULL`).Scan(&sealed); err != nil || sealed != 2 {
		t.Fatalf("%d key secrets %v", sealed, err)
	}
	for _, q := range []string{
		`SELECT count(*) FROM events WHERE message LIKE '%PRIVATE KEY%' OR details::text LIKE '%PRIVATE KEY%'`,
		`SELECT count(*) FROM audit_log WHERE request_summary::text LIKE '%PRIVATE KEY%'`,
		`SELECT count(*) FROM resources WHERE position('PRIVATE KEY'::bytea IN spec_bytes) > 0`,
		`SELECT count(*) FROM resource_status WHERE status::text LIKE '%PRIVATE KEY%'`,
		`SELECT count(*) FROM secrets WHERE position('PRIVATE KEY'::bytea IN ciphertext) > 0`,
		`SELECT count(*) FROM tenants WHERE position('PRIVATE KEY'::bytea IN COALESCE(platform_key_ct, ''::bytea)) > 0
			OR position('PRIVATE KEY'::bytea IN COALESCE(ap_host_key_ct, ''::bytea)) > 0`,
	} {
		var n int
		if err := e.DB.Pool.QueryRow(e.Ctx, q).Scan(&n); err != nil || n != 0 {
			t.Fatalf("%s: %d %v", q, n, err)
		}
	}

	// Rebuild and retry.
	code, out = c.do("POST", ap+"/actions/rebuild", `{}`, nil)
	if code != 200 || out["name"] != "ap-1" || e.AccessPoint("metal-a").Spec.Incarnation != 2 {
		t.Fatalf("rebuild %d %v", code, out)
	}
	if code, out := c.do("POST", ap+"/actions/retry", ``, nil); code != 202 || out["actionId"] == "" {
		t.Fatalf("retry %d %v", code, out)
	}
	if code, out := c.do("POST", ap+"/actions/retry", `{"scope":"Bogus"}`, nil); code != 400 {
		t.Fatalf("retry scope %d %v", code, out)
	}
	var target string
	if err := e.DB.Pool.QueryRow(e.Ctx, `SELECT target_kind || '/' || target_name FROM actions ORDER BY issued_at DESC LIMIT 1`).Scan(&target); err != nil || target != "AccessPoint/ap-1" {
		t.Fatalf("action target %q %v", target, err)
	}

	// Delete: confirmed, idempotent; afterwards PATCH is a conflict.
	if code, _ := c.do("DELETE", ap, "", nil); code != 400 {
		t.Fatalf("delete without confirm %d", code)
	}
	code, d1 := c.do("DELETE", ap+"?confirm=metal-a", "", nil)
	code2, d2 := c.do("DELETE", ap+"?confirm=metal-a", "", nil)
	if code != 200 || code2 != 200 || d1["name"] != "ap-1" || d1["generation"] != d2["generation"] {
		t.Fatalf("delete %d %v / %d %v", code, d1, code2, d2)
	}
	if code, out := c.do("PATCH", ap, `{"sizes":{"cores":2}}`, nil); code != 409 {
		t.Fatalf("patch while deleting %d %v", code, out)
	}
	_, out = c.do("GET", "/api/v1/tenants/"+id, "", nil)
	if acc := out["access"].(map[string]any); acc["state"] != tenants.AccessNoAccessPoint {
		t.Fatalf("access after delete %v", acc)
	}
}

// An Access template is declared with claudam-ap's recipe and its own sizes
// (03 §4.4).
func TestAccessTemplateRoute(t *testing.T) {
	_, c := setup(t)
	img := `"image":{"url":"https://dl-cdn.alpinelinux.org/alpine/v3.22/releases/cloud/generic_alpine-3.22.1-x86_64-bios-cloudinit-r0.qcow2"`
	code, out := c.do("POST", "/api/v1/templates", `{"host":"metal-a","role":"Access",`+img+`}}`, nil)
	if _, f := errField(out); code != 400 || f != "image.checksum" {
		t.Fatalf("no checksum %d %v", code, out)
	}
	code, out = c.do("POST", "/api/v1/templates", `{"host":"metal-a","role":"Access",`+img+`,"checksum":"sha512:`+strings.Repeat("ab", 64)+`"},"singBox":{"url":"https://x/y","checksum":"sha256:00"}}`, nil)
	if _, f := errField(out); code != 400 || f != "singBox" {
		t.Fatalf("sing-box %d %v", code, out)
	}
	code, out = c.do("POST", "/api/v1/templates", `{"host":"metal-a","role":"Access",`+img+`,"checksum":"sha512:`+strings.Repeat("ab", 64)+`"}}`, nil)
	if code != 201 || !strings.HasPrefix(out["name"].(string), "ap-") {
		t.Fatalf("post %d %v", code, out)
	}
	spec := out["spec"].(map[string]any)
	if spec["role"] != resources.RoleAccess || spec["recipe"].(map[string]any)["version"] != float64(apapi.RecipeVersion) ||
		jsonOf(spec["sizes"]) != `{"cores":1,"diskGiB":4,"memoryMiB":512}` {
		t.Fatalf("spec %v", spec)
	}
	if code, out := c.do("POST", "/api/v1/templates", `{"host":"metal-a","role":"Bogus",`+img+`}}`, nil); code != 400 {
		t.Fatalf("bad role %d %v", code, out)
	}
}

// Each role is declared with its own recipe: the work recipe stays at its
// version when the gateway and access point recipes move on (04 §8.6).
func TestTemplateRecipePerRole(t *testing.T) {
	_, c := setup(t)
	img := `"image":{"url":"https://dl-cdn.alpinelinux.org/alpine/v3.22/releases/cloud/generic_alpine-3.22.1-x86_64-bios-cloudinit-r0.qcow2","checksum":"sha512:` + strings.Repeat("ab", 64) + `"}`
	for _, tc := range []struct {
		role, extra string
		want        int
	}{
		{resources.RoleWork, "", 1},
		{resources.RoleGateway, `,"singBox":{"url":"https://x/y","checksum":"sha256:` + strings.Repeat("cd", 32) + `"}`, gwapi.RecipeVersion},
		{resources.RoleAccess, "", apapi.RecipeVersion},
	} {
		code, out := c.do("POST", "/api/v1/templates", `{"host":"metal-a","role":"`+tc.role+`",`+img+tc.extra+`}`, nil)
		if code != 201 {
			t.Fatalf("%s: post %d %v", tc.role, code, out)
		}
		if v := out["spec"].(map[string]any)["recipe"].(map[string]any)["version"]; v != float64(tc.want) {
			t.Fatalf("%s: recipe version %v, want %d", tc.role, v, tc.want)
		}
	}
}
