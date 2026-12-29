package api

import (
	"context"
	"crypto/rand"
	"net/netip"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"claudam/internal/control/proxies"
)

func TestProxyManagement(t *testing.T) {
	x := newSessEnv(t)
	x.setCredential()
	tok, read := x.loginOK("operate"), x.loginOK("read")
	ids := x.e.AddProxies(10, 2)
	id := strconv.FormatInt(ids[0], 10)
	path := "/api/v1/proxies/" + id
	remove := path + "?confirm=" + id
	pw := rand.Text()
	x.exec(`UPDATE proxies SET state = 'Used' WHERE id = $1`, ids[0])
	x.s.Resolve = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("1.2.3.99")}, nil
	}
	for _, op := range []struct{ method, path string }{
		{"POST", path + "/test"}, {"POST", path + "/quality"}, {"PATCH", path}, {"DELETE", remove},
	} {
		if r := x.do(op.method, op.path, read, "", nil); r.code != 403 {
			t.Errorf("%s %s: read session got %d", op.method, op.path, r.code)
		}
	}
	for _, tc := range []struct {
		body string
		code int
	}{
		{`{"address":"127.0.0.1"}`, 400},
		{`{"address":"10.1.2.3"}`, 400},
		{`{"port":65536}`, 400},
		{`{"username":""}`, 400},
		{`{"state":"Used"}`, 400},
		{`{"state":"Free"}`, 409},
		{`{"port":1081}`, 400},
		{`{"address":"1.2.3.11","password":"` + pw + `"}`, 409},
		{`{"address":"proxy.example.com","port":1081,"username":"next","password":"` + pw + `","note":"edited"}`, 200},
		{`{"note":"changed"}`, 200},
	} {
		r := x.do("PATCH", path, tok, tc.body, jsonCT)
		if r.code != tc.code || strings.Contains(r.raw, pw) {
			t.Errorf("PATCH status %d, wanted %d, leaked: %v", r.code, tc.code, strings.Contains(r.raw, pw))
		}
	}
	p := x.e.Proxy(ids[0])
	if p.State != proxies.Used || p.Address != "1.2.3.99" || p.Port != 1081 || p.Username != "next" || p.Note != "changed" || p.OriginalHost == nil || *p.OriginalHost != "proxy.example.com" {
		t.Fatalf("edited: %+v", p)
	}
	if err := x.e.DB.Tx(x.e.Ctx, func(tx pgx.Tx) error {
		plain, err := proxies.Password(x.e.Ctx, tx, x.e.Vault, ids[0])
		if plain != pw {
			t.Error("saved password differs")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	x.noTokens(pw)
	x.exec(`UPDATE proxies SET state = 'Assigned' WHERE id = $1`, ids[0])
	if r := x.do("PATCH", path, tok, `{"username":"blocked"}`, jsonCT); r.code != 409 {
		t.Fatalf("edited an assigned proxy: %d", r.code)
	}
	if r := x.do("DELETE", remove, tok, "", nil); r.code != 409 {
		t.Fatalf("deleted an assigned proxy: %d", r.code)
	}
	// A breaker can leave a proxy with an active tenant but state Suspect.
	x.exec(`UPDATE proxies SET state = 'Suspect' WHERE id = $1`, ids[0])
	x.exec(`INSERT INTO tenants (id, phase, proxy_id) VALUES ('aB3xQ9', 'Blocked', $1)`, ids[0])
	if r := x.do("PATCH", path, tok, `{"note":"in use"}`, jsonCT); r.code != 200 || r.body["inUse"] != true {
		t.Fatalf("note: %d %v", r.code, r.body)
	}
	if r := x.do("PATCH", path, tok, `{"state":"Free"}`, jsonCT); r.code != 409 {
		t.Fatalf("freed a proxy still in use: %d", r.code)
	}
	if r := x.do("DELETE", remove, tok, "", nil); r.code != 409 {
		t.Fatalf("deleted a proxy still in use: %d", r.code)
	}
	x.exec(`UPDATE tenants SET purged_at = now() WHERE proxy_id = $1`, ids[0])
	if r := x.do("DELETE", path, tok, "", nil); r.code != 400 {
		t.Fatalf("missing confirmation: %d", r.code)
	}
	if r := x.do("DELETE", remove, tok, "", nil); r.code != 204 {
		t.Fatalf("delete: %d %v", r.code, r.body)
	}
	if x.count(`SELECT count(*) FROM proxy_history WHERE proxy_id = $1`, ids[0]) != 0 || x.count(`SELECT count(*) FROM proxies`) != 1 {
		t.Fatal("deletion scope")
	}
	// Even invalid legacy rows do not let a check reach a local service.
	x.exec(`UPDATE proxies SET address = '127.0.0.1' WHERE id = $1`, ids[1])
	for _, route := range []string{"/test", "/quality"} {
		if r := x.do("POST", "/api/v1/proxies/"+strconv.FormatInt(ids[1], 10)+route, tok, "", nil); r.code != 400 || r.field() != "address" {
			t.Errorf("non-public proxy: %d", r.code)
		}
		if r := x.do("POST", path+route, tok, "", nil); r.code != 404 {
			t.Errorf("checking deleted proxy: %d", r.code)
		}
		if r := x.do("POST", path+route, tok, `{"target":"invalid"}`, jsonCT); r.code != 400 {
			t.Errorf("custom target: %d", r.code)
		}
	}
}

func TestProxyAvailabilityExcludesLegacyReferences(t *testing.T) {
	x := newSessEnv(t)
	ids := x.e.AddProxies(10, 3)
	x.exec(`UPDATE proxies SET state = 'Used' WHERE id <> $1`, ids[0])
	x.exec(`INSERT INTO tenants (id, phase, proxy_id) VALUES ('aB3xQ9', 'Blocked', $1), ('hG7kP2', 'Blocked', $2)`, ids[0], ids[1])
	r := x.do("GET", "/api/v1/status", x.e.Keys.Token, "", nil)
	pool, ok := r.body["proxies"].(map[string]any)
	if r.code != 200 || !ok || pool["available"] != float64(0) || pool["reusable"] != float64(1) {
		t.Fatalf("availability: %d %v", r.code, pool)
	}
	if counts := pool["byState"].(map[string]any); counts["Free"] != float64(1) || counts["Used"] != float64(2) {
		t.Fatalf("raw state counts changed: %v", counts)
	}
}
