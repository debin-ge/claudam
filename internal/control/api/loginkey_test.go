package api

import (
	"encoding/json"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"claudam/internal/control/ctltest"
)

// The login key routes of 03 §4.6 (08 rule 5.18, 06 M10 "登录密钥"):
// generated at scheduling, read with the confirmation, never in the open
// answer, the audit, any other table or the log.
func TestLoginKeyRoutes(t *testing.T) {
	x := newSessEnv(t)
	x.e.AddHost("metal-a", 1, ctltest.Capacity{Cores: 300, MemMiB: 512000, DiskGiB: 10000})
	x.e.AddProxies(10, 2)
	admin := x.e.Keys.Token

	open := x.do("POST", "/api/v1/tenants", admin, `{"count":1}`, map[string]string{"Idempotency-Key": "lk-1"})
	if open.code != 201 {
		t.Fatalf("open %d %v", open.code, open.body)
	}
	id := open.body["tenants"].([]any)[0].(map[string]any)["id"].(string)
	x.e.Deliver("metal-a") // what the agent gets is in the tables scanned below

	det := x.do("GET", "/api/v1/tenants/"+id, admin, "", nil)
	key, _ := det.body["access"].(map[string]any)["key"].(map[string]any)
	if key["source"] != "generated" || key["privateKeyStored"] != true || key["comment"] != "claudam-"+id {
		t.Fatalf("access.key %v", key)
	}

	path := "/api/v1/tenants/" + id + "/credentials/access-key"
	if r := x.do("GET", path, admin, "", nil); r.code != 400 || r.errCode() != "ConfirmationRequired" {
		t.Fatalf("without confirm %d %v", r.code, r.body)
	}
	if r := x.do("GET", path+"?confirm=nope", admin, "", nil); r.code != 400 {
		t.Fatalf("wrong confirm %d", r.code)
	}
	if r := x.do("GET", "/api/v1/tenants/zzzzzz/credentials/access-key?confirm=zzzzzz", admin, "", nil); r.code != 404 || r.reason() != "" {
		t.Fatalf("no tenant %d %v", r.code, r.body)
	}
	r := x.do("GET", path+"?confirm="+id, admin, "", nil)
	if r.code != 200 || r.hdr.Get("Cache-Control") != "no-store" || r.body["fileName"] != "claudam-"+id || r.body["fingerprint"] != key["fingerprint"] {
		t.Fatalf("read %d %v", r.code, r.hdr)
	}
	pemText, _ := r.body["privateKey"].(string)
	signer, err := ssh.ParsePrivateKey([]byte(pemText))
	if err != nil || ssh.FingerprintSHA256(signer.PublicKey()) != key["fingerprint"] {
		t.Fatalf("private key does not match: %v", err)
	}
	// A line from the middle of the key's base64: if it is anywhere, the
	// key is.
	lines := strings.Split(strings.TrimSpace(pemText), "\n")
	secretLine := lines[len(lines)/2]

	// Sessions: an operate session reads it (tier 2 is open), a read
	// session gets 403 ReadScope.
	op := x.loginOK("operate")
	if r := x.do("GET", path+"?confirm="+id, op, "", nil); r.code != 200 {
		t.Fatalf("operate session %d", r.code)
	}
	rd := x.loginOK("read")
	if r := x.do("GET", path+"?confirm="+id, rd, "", nil); r.code != 403 || r.reason() != "ReadScope" {
		t.Fatalf("read session %d %v", r.code, r.body)
	}
	if r := x.do("POST", "/api/v1/tenants/"+id+"/actions/generate-access-key", rd, `{"confirm":"`+id+`"}`, jsonCT); r.code != 403 {
		t.Fatalf("read session generates %d", r.code)
	}

	// Every read is audited with the fixed summary and the fingerprint.
	var sums []string
	rows, err := x.e.DB.Pool.Query(x.e.Ctx, `SELECT request_summary::text FROM audit_log WHERE path = $1 ORDER BY id`, path)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		sums = append(sums, s)
	}
	rows.Close()
	if len(sums) != 4 { // without confirm, wrong confirm, admin, operate session
		t.Fatalf("audited %d reads: %v", len(sums), sums)
	}
	var last map[string]any
	_ = json.Unmarshal([]byte(sums[len(sums)-1]), &last)
	if last["credentials"] != "accessKey" || last["fingerprint"] != key["fingerprint"] || len(last) != 2 {
		t.Fatalf("audit summary %v", last)
	}

	// Generate: a new key, {access} without the private key.
	gpath := "/api/v1/tenants/" + id + "/actions/generate-access-key"
	if r := x.do("POST", gpath, admin, `{}`, jsonCT); r.code != 400 {
		t.Fatalf("generate without confirm %d", r.code)
	}
	g := x.do("POST", gpath, admin, `{"confirm":"`+id+`"}`, jsonCT)
	gk, _ := g.body["access"].(map[string]any)["key"].(map[string]any)
	if g.code != 200 || gk["fingerprint"] == key["fingerprint"] || gk["source"] != "generated" {
		t.Fatalf("generate %d %v", g.code, g.body)
	}
	if b, _ := json.Marshal(g.body); strings.Contains(string(b), "PRIVATE KEY") {
		t.Fatal("generate answered the private key")
	}
	r2 := x.do("GET", path+"?confirm="+id, admin, "", nil)
	pem2, _ := r2.body["privateKey"].(string)
	if r2.code != 200 || pem2 == pemText {
		t.Fatalf("after generate %d", r2.code)
	}
	l2 := strings.Split(strings.TrimSpace(pem2), "\n")
	secretLine2 := l2[len(l2)/2]
	var gsum string
	_ = x.e.DB.Pool.QueryRow(x.e.Ctx, `SELECT request_summary::text FROM audit_log WHERE path = $1 ORDER BY id DESC LIMIT 1`, gpath).Scan(&gsum)
	if !strings.Contains(gsum, gk["fingerprint"].(string)) {
		t.Fatalf("generate audit %s", gsum)
	}

	// Drop: 204, then 404 NoStoredKey; the key stays registered.
	if r := x.do("DELETE", path, admin, "", nil); r.code != 400 {
		t.Fatalf("drop without confirm %d", r.code)
	}
	if r := x.do("DELETE", path+"?confirm="+id, admin, "", nil); r.code != 204 {
		t.Fatalf("drop %d", r.code)
	}
	if r := x.do("DELETE", path+"?confirm="+id, admin, "", nil); r.code != 204 {
		t.Fatalf("drop again %d", r.code)
	}
	if r := x.do("GET", path+"?confirm="+id, admin, "", nil); r.code != 404 || r.reason() != "NoStoredKey" {
		t.Fatalf("after drop %d %v", r.code, r.body)
	}
	det = x.do("GET", "/api/v1/tenants/"+id, admin, "", nil)
	key, _ = det.body["access"].(map[string]any)["key"].(map[string]any)
	if key["privateKeyStored"] != false || key["source"] != "generated" {
		t.Fatalf("after drop %v", key)
	}

	// The private keys are nowhere: no table holds a line of them (the
	// sealed column is bytea), and neither does the log.
	x.noTokens(secretLine, secretLine2)
	if n := x.count(`SELECT count(*) FROM audit_log a WHERE a::text LIKE '%PRIVATE KEY%'`); n != 0 {
		t.Fatal("the audit log mentions a private key")
	}
	if strings.Contains(x.log.String(), "PRIVATE KEY") {
		t.Fatal("the log mentions a private key")
	}
}
