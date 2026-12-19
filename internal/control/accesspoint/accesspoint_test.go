package accesspoint_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/ssh"

	"claudam/internal/control/accesspoint"
	"claudam/internal/control/ctltest"
	"claudam/internal/control/scheduler"
	"claudam/internal/control/tenants"
	"claudam/internal/core"
	"claudam/internal/resources"
	"claudam/internal/resources/fixture"
	"claudam/internal/store/pg"
	"claudam/internal/store/pg/pgtest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Stop()
	os.Exit(code)
}

const host = "metal-a"

var big = ctltest.Capacity{Cores: 300, MemMiB: 512000, DiskGiB: 10000}

func setup(t *testing.T) *ctltest.Env {
	e := ctltest.New(t, 3, 4)
	e.AddHost(host, 1, big)
	e.AddProxies(10, 4)
	return e
}

func patch(e *ctltest.Env, body string) (accesspoint.Result, error) {
	return e.AccessPoints.Patch(e.Ctx, host, []byte(body), ctltest.MergeTop)
}

func wantErr(t *testing.T, err error, code, field string) {
	t.Helper()
	var re *resources.Error
	if !errors.As(err, &re) || re.Code != code {
		t.Fatalf("got %v, want %s", err, code)
	}
	if field != "" && re.Details["field"] != field {
		t.Fatalf("field %v, want %s (%v)", re.Details["field"], field, err)
	}
}

func edLine(t *testing.T) string {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	k, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k)))
}

// The first PATCH fills in everything (03 §4.8); later ones change the
// three settings and keep the rest.
func TestPatch(t *testing.T) {
	e := setup(t)
	_, err := patch(e, `{}`)
	wantErr(t, err, resources.CodeSchemaMissingField, "template")
	_, err = patch(e, `{"template":"ap-none"}`)
	wantErr(t, err, resources.CodeSchemaInvalidValue, "template")
	if _, err := tenants.LiveAccessPoint(e.Ctx, e.DB.Pool, host); !errors.Is(err, pg.ErrNotFound) {
		t.Fatalf("refused PATCH left an access point: %v", err)
	}

	e.AddAccessTemplate(host, fixture.AccessTemplateName, 1)
	res, err := patch(e, `{"template":"`+fixture.AccessTemplateName+`"}`)
	if err != nil {
		t.Fatal(err)
	}
	want := resources.AccessPointSpec{State: resources.StatePresent, Template: fixture.AccessTemplateName, VMID: core.PlatformVMID(1), Incarnation: 1,
		Storage: "local", Address: core.AccessPointAddress(1), Sizes: accesspoint.DefaultSizes,
		Exposure: resources.ExposureSpec{BasePort: core.AccessBasePortDefault}, Accounts: []resources.AccessAccount{}}
	if res.Name != "ap-1" || res.Generation != 1 || mustJSON(res.Spec["accounts"]) != `{"count":0,"tenants":[]}` || res.Spec["vmid"] != float64(core.PlatformVMID(1)) {
		t.Fatalf("first PATCH %+v %+v", res, res.Spec)
	}
	if res.Endpoint == nil || res.Endpoint.Address != "203.0.113.121" || res.Endpoint.Ports != "20001:20240" {
		t.Fatalf("endpoint %+v", res.Endpoint)
	}
	ap := e.AccessPoint(host)
	if !sameSpec(t, ap.Spec, want) || ap.MinSchemaRevision != resources.RevisionAccessPoint {
		t.Fatalf("stored %+v rev %d", ap.Spec, ap.MinSchemaRevision)
	}

	// The same settings again change nothing.
	if res, err := patch(e, `{"template":"`+fixture.AccessTemplateName+`"}`); err != nil || res.Generation != 1 {
		t.Fatalf("%v %+v", err, res)
	}
	res, err = patch(e, `{"exposure":{"basePort":21000},"sizes":{"cores":1,"memoryMiB":1024,"diskGiB":4}}`)
	if err != nil || res.Name != "ap-1" || res.Generation != 2 || res.Endpoint.Ports != "21001:21240" {
		t.Fatalf("%v %+v", err, res)
	}
	want.Exposure.BasePort, want.Sizes = 21000, resources.Sizes{Cores: 1, MemoryMiB: 1024, DiskGiB: 4}
	if ap := e.AccessPoint(host); !sameSpec(t, ap.Spec, want) {
		t.Fatalf("after second PATCH %+v", ap.Spec)
	}
}

func sameSpec(t *testing.T, a, b resources.AccessPointSpec) bool {
	t.Helper()
	ab, err := resources.Canonicalize(a)
	if err != nil {
		t.Fatal(err)
	}
	bb, err := resources.Canonicalize(b)
	if err != nil {
		t.Fatal(err)
	}
	return string(ab) == string(bb)
}

// Each rule of 03 §4.8 refuses with the field it is about.
func TestPatchValidation(t *testing.T) {
	e := setup(t)
	e.AddAccessTemplate(host, fixture.AccessTemplateName, 1)
	// A Gateway template, and an Access template with another disk.
	gw := fixture.GatewayTemplateSpec()
	big := fixture.AccessTemplateSpec()
	big.VMID, big.Sizes.DiskGiB = 19004, 8
	for name, spec := range map[string]resources.TemplateSpec{"gw-x": gw, "ap-2026.12.2": big} {
		b, err := resources.Canonicalize(spec)
		if err != nil {
			t.Fatal(err)
		}
		if err := e.DB.Tx(e.Ctx, func(tx pgx.Tx) error {
			_, _, err := pg.PutResource(e.Ctx, tx, host, resources.KindTemplate, name, b, nil)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	tpl := `"template":"` + fixture.AccessTemplateName + `"`
	cases := []struct {
		name, body, code, field string
	}{
		{"base port too low", `{` + tpl + `,"exposure":{"basePort":100}}`, resources.CodeSchemaInvalidValue, "exposure.basePort"},
		{"base port too high", `{` + tpl + `,"exposure":{"basePort":32600}}`, resources.CodeSchemaInvalidValue, "exposure.basePort"},
		{"range holds 2222", `{` + tpl + `,"exposure":{"basePort":2000}}`, resources.CodeSchemaInvalidValue, "exposure.basePort"},
		{"range holds 8006", `{` + tpl + `,"exposure":{"basePort":7900}}`, resources.CodeSchemaInvalidValue, "exposure.basePort"},
		{"gateway template", `{"template":"gw-x"}`, resources.CodeSchemaInvalidValue, "template"},
		{"cores over the reserve", `{` + tpl + `,"sizes":{"cores":5,"memoryMiB":2048,"diskGiB":4}}`, resources.CodeSchemaInvalidValue, "sizes.cores"},
		{"no cores", `{` + tpl + `,"sizes":{"cores":0,"memoryMiB":2048,"diskGiB":4}}`, resources.CodeSchemaInvalidValue, "sizes.cores"},
		{"memory over the reserve", `{` + tpl + `,"sizes":{"cores":2,"memoryMiB":8193,"diskGiB":4}}`, resources.CodeSchemaInvalidValue, "sizes.memoryMiB"},
		{"disk not the template's", `{` + tpl + `,"sizes":{"cores":2,"memoryMiB":2048,"diskGiB":5}}`, resources.CodeSchemaInvalidValue, "sizes.diskGiB"},
		{"disk over the reserve", `{"template":"ap-2026.12.2","sizes":{"cores":2,"memoryMiB":2048,"diskGiB":51}}`, resources.CodeSchemaInvalidValue, "sizes.diskGiB"},
		{"unknown field", `{` + tpl + `,"vmid":5}`, resources.CodeSchemaUnknownField, ""},
		{"not JSON", `{`, resources.CodeSchemaInvalidValue, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := patch(e, c.body)
			wantErr(t, err, c.code, c.field)
		})
	}
	// A template with a bigger disk works with matching sizes.
	if res, err := patch(e, `{"template":"ap-2026.12.2","sizes":{"cores":2,"memoryMiB":2048,"diskGiB":8}}`); err != nil || res.Name != "ap-1" {
		t.Fatalf("%v %+v", err, res)
	}

	// A port the host's extra firewall rules allow may not be in the range.
	hc := fixture.HostConfigSpec()
	hc.Identity.Node, hc.Identity.HostNumber = host, 1
	hc.Firewall.ExtraRules = append(hc.Firewall.ExtraRules, resources.FirewallRule{Iface: "vmbr0", Proto: "tcp", Dport: 20100, Comment: "web"})
	b, err := resources.Canonicalize(hc)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.DB.Tx(e.Ctx, func(tx pgx.Tx) error {
		_, _, err := pg.PutResource(e.Ctx, tx, host, resources.KindHostConfig, host, b, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_, err = patch(e, `{"exposure":{"basePort":20000}}`)
	wantErr(t, err, resources.CodeSchemaInvalidValue, "exposure.basePort")
	if _, err := patch(e, `{"exposure":{"basePort":20200}}`); err != nil {
		t.Fatal(err)
	}
}

// PATCH needs an enrolled host with a HostConfig and no deletion under
// way (409).
func TestPatchConflicts(t *testing.T) {
	e := setup(t)
	e.AddAccessTemplate(host, fixture.AccessTemplateName, 1)
	body := `{"template":"` + fixture.AccessTemplateName + `"}`
	exec := func(sql string) {
		t.Helper()
		if _, err := e.DB.Pool.Exec(e.Ctx, sql, host); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE hosts SET phase = 'Enrolling' WHERE name = $1`)
	_, err := patch(e, body)
	wantErr(t, err, resources.CodeConflict, "")
	exec(`UPDATE hosts SET phase = 'Ready' WHERE name = $1`)
	exec(`UPDATE resources SET deleted_at = now() WHERE host = $1 AND kind = 'HostConfig'`)
	_, err = patch(e, body)
	wantErr(t, err, resources.CodeConflict, "")
	exec(`UPDATE resources SET deleted_at = NULL WHERE host = $1 AND kind = 'HostConfig'`)
	if _, err := patch(e, body); err != nil {
		t.Fatal(err)
	}
	if _, err := e.AccessPoints.Delete(e.Ctx, host); err != nil {
		t.Fatal(err)
	}
	_, err = patch(e, body)
	wantErr(t, err, resources.CodeConflict, "")
	_, err = e.AccessPoints.Rebuild(e.Ctx, host, "")
	wantErr(t, err, resources.CodeConflict, "")
	if _, err := e.AccessPoints.Patch(e.Ctx, "metal-none", []byte(body), ctltest.MergeTop); !errors.Is(err, pg.ErrNotFound) {
		t.Fatalf("unknown host: %v", err)
	}
}

// Rebuild raises the incarnation and may switch to a template with the
// same disk; delete is idempotent; after the purge the next PATCH sets up
// the next name.
func TestRebuildDelete(t *testing.T) {
	e := setup(t)
	_, err := e.AccessPoints.Rebuild(e.Ctx, host, "")
	wantErr(t, err, resources.CodeNotFound, "")
	_, err = e.AccessPoints.Delete(e.Ctx, host)
	wantErr(t, err, resources.CodeNotFound, "")

	ap := e.CreateAccessPoint(host, 1)
	res, err := e.AccessPoints.Rebuild(e.Ctx, host, "")
	if err != nil || res.Generation != ap.Generation+1 || e.AccessPoint(host).Spec.Incarnation != 2 {
		t.Fatalf("%v %+v", err, res)
	}
	other := fixture.AccessTemplateSpec()
	other.VMID = 19005
	b, _ := resources.Canonicalize(other)
	if err := e.DB.Tx(e.Ctx, func(tx pgx.Tx) error {
		_, _, err := pg.PutResource(e.Ctx, tx, host, resources.KindTemplate, "ap-2027.1.1", b, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.AccessPoints.Rebuild(e.Ctx, host, "ap-2027.1.1"); err != nil {
		t.Fatal(err)
	}
	if got := e.AccessPoint(host).Spec; got.Incarnation != 3 || got.Template != "ap-2027.1.1" {
		t.Fatalf("%+v", got)
	}
	_, err = e.AccessPoints.Rebuild(e.Ctx, host, "ap-none")
	wantErr(t, err, resources.CodeSchemaInvalidValue, "template")

	d1, err := e.AccessPoints.Delete(e.Ctx, host)
	if err != nil {
		t.Fatal(err)
	}
	d2, err := e.AccessPoints.Delete(e.Ctx, host)
	if err != nil || d2.Name != d1.Name || d2.Generation != d1.Generation || e.AccessPoint(host).Spec.State != resources.StateAbsent {
		t.Fatalf("%v %+v %+v", err, d1, d2)
	}
	if _, err := e.DB.Pool.Exec(e.Ctx, `UPDATE resources SET deleted_at = now() WHERE host = $1 AND kind = 'AccessPoint'`, host); err != nil {
		t.Fatal(err)
	}
	if ap := e.CreateAccessPoint(host, 1); ap.Name != "ap-2" || ap.Spec.Incarnation != 1 {
		t.Fatalf("%+v", ap)
	}
}

// withActive sets up a tenant with an account the agent reports Active on
// port, the access point's forward done.
func withActive(t *testing.T, e *ctltest.Env, n int) []string {
	t.Helper()
	r, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k-" + t.Name(), Count: n})
	if err != nil || r.Unschedulable != 0 {
		t.Fatalf("%v %+v", err, r)
	}
	e.Deliver(host)
	var ids []string
	for _, tn := range r.Tenants {
		ep := e.Proxy(*e.Tenant(tn.ID).ProxyID).Endpoint()
		e.ReportTenant(tn.ID, ctltest.Report{Phase: resources.TenantReady, EverReady: true,
			ProxyVerified: ctltest.ProxyCond(true, "Pass", ep, "1.2.3.240"), WorkHostKeys: []string{edLine(t)}})
		ids = append(ids, tn.ID)
	}
	e.CreateAccessPoint(host, 1)
	for _, id := range ids {
		k, err := tenants.ParseAccessKey(edLine(t))
		if err != nil {
			t.Fatal(err)
		}
		if err := e.Tenants.SetAccessKey(e.Ctx, id, k); err != nil {
			t.Fatal(err)
		}
	}
	e.Deliver(host)
	return ids
}

func port(e *ctltest.Env, id string) int {
	return core.AccessPort(e.AccessPoint(host).Spec.Exposure.BasePort, *e.Tenant(id).Slot)
}

func reportAccounts(e *ctltest.Env, forwarded bool, states map[string]string) {
	st := resources.AccessPointStatus{CommonStatus: resources.CommonStatus{Phase: resources.TenantReady}}
	ap := e.AccessPoint(host)
	if forwarded {
		st.Conditions = []resources.Condition{{Type: resources.CondAccessPointForwarded, Status: "True", Class: resources.ClassStep,
			ObservedGeneration: ap.Generation}}
	}
	for _, a := range ap.Spec.Accounts {
		if s, ok := states[a.Tenant]; ok {
			st.Accounts = append(st.Accounts, resources.AccessAccountState{Tenant: a.Tenant, State: s, Port: port(e, a.Tenant)})
		}
	}
	e.ReportAccessPoint(host, st)
}

// The view never shows key material; the summary counts accounts and sums
// up the external check (03 §4.2, §4.8).
func TestViewAndSummary(t *testing.T) {
	e := setup(t)
	if s, err := accesspoint.GetSummary(e.Ctx, e.DB, host); err != nil || s != nil {
		t.Fatalf("summary without access point %+v %v", s, err)
	}
	if _, err := accesspoint.GetView(e.Ctx, e.DB, host); !errors.Is(err, pg.ErrNotFound) {
		t.Fatalf("view without access point: %v", err)
	}
	ids := withActive(t, e, 3)
	a, b, c := ids[0], ids[1], ids[2]
	v, err := accesspoint.GetView(e.Ctx, e.DB, host)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(v)
	for _, acct := range e.AccessPoint(host).Spec.Accounts {
		if strings.Contains(string(raw), strings.Fields(acct.AuthorizedKeys[0])[1]) || strings.Contains(string(raw), strings.Fields(acct.WorkHostKey)[1]) {
			t.Fatal("view carries key material")
		}
	}
	accts, _ := json.Marshal(v.Spec["accounts"])
	if string(accts) != `{"count":3,"tenants":`+mustJSON(sortedIDs(ids))+`}` || string(v.Status) != "null" || v.ExternalCheck != nil {
		t.Fatalf("view %s %s %+v", accts, v.Status, v.ExternalCheck)
	}
	if v.Endpoint.Address != "203.0.113.121" || v.Endpoint.Ports != "20001:20240" {
		t.Fatalf("endpoint %+v", v.Endpoint)
	}
	s, err := accesspoint.GetSummary(e.Ctx, e.DB, host)
	if err != nil || s.Phase != "" || s.ExternalCheck != nil || s.Accounts["active"] != 0 {
		t.Fatalf("%+v %v", s, err)
	}

	reportAccounts(e, true, map[string]string{a: resources.AccountActive, b: resources.AccountActive, c: resources.AccountFailed})
	check := func(results map[string]string) {
		t.Helper()
		b, _ := json.Marshal(tenants.ExternalCheck{At: e.Now(), Accounts: results})
		if _, err := e.DB.Pool.Exec(e.Ctx, `UPDATE hosts SET ap_external_check = $2 WHERE name = $1`, host, b); err != nil {
			t.Fatal(err)
		}
	}
	check(map[string]string{a: accesspoint.ResultPass, b: accesspoint.ResultPass})
	s, _ = accesspoint.GetSummary(e.Ctx, e.DB, host)
	if s.Phase != resources.TenantReady || s.Accounts["active"] != 2 || s.Accounts["failed"] != 1 || s.ExternalCheck.Result != accesspoint.SummaryPass || len(s.ExternalCheck.Failed) != 0 {
		t.Fatalf("%+v %+v", s, s.ExternalCheck)
	}
	check(map[string]string{a: accesspoint.ResultPass, b: accesspoint.ResultInconclusive})
	if s, _ = accesspoint.GetSummary(e.Ctx, e.DB, host); s.ExternalCheck.Result != accesspoint.SummaryInconclusive {
		t.Fatalf("%+v", s.ExternalCheck)
	}
	check(map[string]string{a: accesspoint.ResultHostKeyMismatch, b: accesspoint.ResultInconclusive})
	if s, _ = accesspoint.GetSummary(e.Ctx, e.DB, host); s.ExternalCheck.Result != accesspoint.SummaryFailed || strings.Join(s.ExternalCheck.Failed, ",") != a {
		t.Fatalf("%+v", s.ExternalCheck)
	}
	v, _ = accesspoint.GetView(e.Ctx, e.DB, host)
	if v.ExternalCheck == nil || len(v.ExternalCheck.Accounts) != 2 || string(v.Status) == "null" {
		t.Fatalf("%+v", v)
	}
	for _, ca := range v.ExternalCheck.Accounts {
		if ca.Port == nil || *ca.Port != port(e, ca.Tenant) {
			t.Fatalf("%+v", ca)
		}
	}
}

func sortedIDs(ids []string) []string {
	out := slices.Clone(ids)
	slices.Sort(out)
	return out
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
