package proxies_test

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"strings"
	"testing"

	"claudam/internal/control/ctltest"
	"claudam/internal/control/proxies"
	"claudam/internal/store/pg/pgtest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Stop()
	os.Exit(code)
}

func resolver(_ context.Context, host string) ([]netip.Addr, error) {
	switch host {
	case "proxy.example.net":
		return []netip.Addr{netip.MustParseAddr("1.2.3.77")}, nil
	case "internal.example.net":
		return []netip.Addr{netip.MustParseAddr("10.1.2.3")}, nil
	}
	return nil, errors.New("no such host")
}

func TestParseCSV(t *testing.T) {
	body := strings.Join([]string{
		"1.2.3.10,1080,user,pw-secret-1",
		"proxy.example.net, 1081, user, pw-secret-2",
		"",
		"10.0.0.5,1080,user,pw-secret-3", // private
		"internal.example.net,1080,user,pw-secret-4", // resolves to private
		"1.2.3.10,1080,user,pw-secret-5",          // duplicate
		"1.2.3.11,70000,user,pw-secret-6",         // port
		"1.2.3.12,1080,,pw-secret-7",              // no user
		"1.2.3.13,1080,user",                      // fields
		"nowhere.invalid,1080,user,pw-secret-8",      // unresolvable
		"2001:db8::1,1080,user,pw-secret-9",          // IPv6
		"1.2.3.14,1080,user,pw-secret-\xff",       // not UTF-8
		"1.2.3.15,1080,usér,pw-secret-中",          // any characters
	}, "\n")
	out, skips, err := proxies.Parse(context.Background(), []byte(body), "text/csv; charset=utf-8", resolver)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 3 || out[0].Address != "1.2.3.10" || out[1].Address != "1.2.3.77" || out[1].Port != 1081 || out[1].OriginalHost != "proxy.example.net" ||
		out[2].Username != "usér" || out[2].Password != "pw-secret-中" {
		t.Fatalf("entries %+v", out)
	}
	if len(skips) != 9 || skips[8].Reason != "username or password is not valid UTF-8" {
		t.Fatalf("skips %+v", skips)
	}
	for _, s := range skips {
		if strings.Contains(s.Reason, "pw-secret") {
			t.Fatalf("a skip reason holds the password: %+v", s)
		}
	}
}

func TestParseJSON(t *testing.T) {
	out, skips, err := proxies.Parse(context.Background(), []byte(`[{"address":"1.2.3.10","port":1080,"username":"u","password":"p"}]`), "application/json", resolver)
	if err != nil || len(out) != 1 || len(skips) != 0 {
		t.Fatalf("%v %+v %+v", err, out, skips)
	}
	if _, _, err := proxies.Parse(context.Background(), []byte(`[{"address":"1.2.3.10","extra":1}]`), "application/json", resolver); err == nil {
		t.Fatal("unknown field accepted")
	}
	if _, _, err := proxies.Parse(context.Background(), []byte(`x`), "application/xml", resolver); err == nil {
		t.Fatal("unknown content type accepted")
	}
}

// Import seals passwords, skips pairs already in the pool and records
// history; the operator can disable a Free proxy and put a Bad one back,
// but not disable an assigned one.
func TestImportAndPatch(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	ids := e.AddProxies(10, 2)
	n, skips, err := proxies.Import(e.Ctx, e.DB, e.Vault, []proxies.Entry{{Line: 1, Address: "1.2.3.10", Port: 1080, Username: "u", Password: "p"},
		{Line: 2, Address: "1.2.3.30", Port: 1080, Username: "u", Password: "p"}})
	if err != nil || n != 1 || len(skips) != 1 {
		t.Fatalf("%v %d %+v", err, n, skips)
	}
	var plain int
	if err := e.DB.Pool.QueryRow(e.Ctx, `SELECT count(*) FROM proxies WHERE position(convert_to('p-test', 'UTF8') in password_ct) > 0`).Scan(&plain); err != nil {
		t.Fatal(err)
	}
	if plain != 0 {
		t.Fatal("a password is stored in clear")
	}
	dis, free := proxies.Disabled, proxies.Free
	if p, err := proxies.Patch(e.Ctx, e.DB, ids[0], &dis, nil); err != nil || p.State != proxies.Disabled {
		t.Fatalf("%v %+v", err, p)
	}
	if p, err := proxies.Patch(e.Ctx, e.DB, ids[0], &free, nil); err != nil || p.State != proxies.Free {
		t.Fatalf("%v %+v", err, p)
	}
	used := proxies.Used
	if _, err := proxies.Patch(e.Ctx, e.DB, ids[0], &used, nil); err == nil {
		t.Fatal("state Used accepted")
	}
	list, err := proxies.List(e.Ctx, e.DB, proxies.Free, 0, 0)
	if err != nil || len(list) != 3 {
		t.Fatalf("%v %d", err, len(list))
	}
}
