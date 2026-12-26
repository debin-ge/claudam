package api_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"claudam/internal/control/api"
	"claudam/internal/control/ctltest"
	"claudam/internal/control/proxies"
	"claudam/internal/control/tenants"
	"claudam/internal/resources"
	"claudam/internal/resources/fixture"
	"claudam/internal/store/pg"
)

var updateMeta = flag.Bool("update-meta", false, "rewrite web/admin/src/fixtures/meta.json")

// metaFile is the frontend's copy of GET /api/v1/meta (11 §8.2).
var metaFile = filepath.Join("..", "..", "..", "web", "admin", "src", "fixtures", "meta.json")

// raw is do with the response headers.
func (c *client) raw(method, path, body string, hdr map[string]string) (int, http.Header, map[string]any) {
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
	return resp.StatusCode, resp.Header, out
}

// GET /api/v1/meta is the tables of internal/resources, item by item, and
// the committed meta.json is the same (06 M9 "表不另抄").
func TestMeta(t *testing.T) {
	_, c := setup(t)
	code, out := c.do("GET", "/api/v1/meta", "", nil)
	if code != 200 {
		t.Fatalf("meta %d", code)
	}
	want, _ := json.Marshal(api.BuildMeta())
	got, _ := json.Marshal(out)
	var a, b any
	_ = json.Unmarshal(want, &a)
	_ = json.Unmarshal(got, &b)
	if !bytes.Equal(mustJSON(a), mustJSON(b)) {
		t.Fatal("GET /api/v1/meta differs from BuildMeta")
	}

	m := api.BuildMeta()
	if len(m.Resources) != 4 {
		t.Fatalf("kinds %v", m.Resources)
	}
	for kind, k := range m.Resources {
		if !slices.Equal(k.Phases, resources.PhasesFor(kind)) {
			t.Errorf("%s phases %v", kind, k.Phases)
		}
		defs := resources.ConditionsFor(kind)
		if len(defs) != len(k.Conditions) {
			t.Fatalf("%s: %d conditions, want %d", kind, len(k.Conditions), len(defs))
		}
		for i, d := range defs {
			got := k.Conditions[i]
			if got.Type != d.Type || got.Class != d.Class || !slices.Equal(got.Reasons, nonNilList(d.Reasons)) {
				t.Errorf("%s condition %d: %+v, want %+v", kind, i, got, d)
			}
		}
	}
	if !slices.Equal(m.Resources[resources.KindTenant].BlockedReasons, resources.BlockedReasons) ||
		!slices.Equal(m.Resources[resources.KindAccessPoint].BlockedReasons, resources.AccessPointBlockedReasons) ||
		len(m.Resources[resources.KindHostConfig].BlockedReasons) != 0 {
		t.Error("blocked reasons")
	}
	if !slices.Equal(m.Resources[resources.KindTenant].ControlPhases, tenants.Phases) ||
		!slices.Contains(m.Resources[resources.KindHostConfig].ControlPhases, "EnrollFailed") ||
		!slices.Contains(m.Resources[resources.KindHostConfig].ControlPhases, resources.HostMaintenance) ||
		m.Resources[resources.KindTemplate].ControlPhases != nil {
		t.Error("control phases")
	}
	if !slices.Equal(m.GenericStepReasons, resources.GenericStepReasons) || !slices.Equal(m.ProxyStates, proxies.States) {
		t.Error("generic reasons or proxy states")
	}
	if len(m.Events) != len(resources.EventLevels) || m.Events[resources.EvCPLoginFailed] != resources.LevelWarning {
		t.Error("events")
	}

	file, _ := json.MarshalIndent(m, "", "  ")
	file = append(file, '\n')
	if *updateMeta {
		if err := os.MkdirAll(filepath.Dir(metaFile), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(metaFile, file, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	have, err := os.ReadFile(metaFile)
	if err != nil || !bytes.Equal(have, file) {
		t.Fatalf("%s is out of date (go test ./internal/control/api -run TestMeta -update-meta): %v", metaFile, err)
	}
}

func mustJSON(v any) []byte { b, _ := json.Marshal(v); return b }

func nonNilList(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// status: attention includes Unschedulable and is capped at 100 with a
// total; hosts carry the tenant count, capacity, write block and proxy
// swap breaker; backup has the last good one; status/brief (03 §4.9).
func TestStatusFirstBatch(t *testing.T) {
	e, c := setup(t)
	code, out := c.do("POST", "/api/v1/tenants", `{"count":1}`, map[string]string{"Idempotency-Key": "no-proxy"})
	if code != 201 {
		t.Fatalf("provision %d %v", code, out)
	}
	id := out["tenants"].([]any)[0].(map[string]any)["id"].(string)
	if e.Tenant(id).Phase != tenants.Unschedulable {
		t.Fatalf("phase %s", e.Tenant(id).Phase)
	}
	_, out = c.do("GET", "/api/v1/status", "", nil)
	tn := out["tenants"].(map[string]any)
	att := tn["attention"].([]any)
	if len(att) != 1 || att[0].(map[string]any)["id"] != id || att[0].(map[string]any)["phase"] != "Unschedulable" || tn["attentionTotal"] != 1.0 {
		t.Fatalf("attention %v total %v", att, tn["attentionTotal"])
	}
	// The same rule as the list.
	_, list := c.do("GET", "/api/v1/tenants", "", nil)
	if row := list["tenants"].([]any)[0].(map[string]any); row["attention"] != true {
		t.Fatalf("list %v", row)
	}
	// More than 100.
	if _, err := e.DB.Pool.Exec(e.Ctx, `INSERT INTO tenants (id, phase) SELECT 'cc9' || lpad(g::text, 3, '0'), 'Failed' FROM generate_series(1, 120) g`); err != nil {
		t.Fatal(err)
	}
	_, out = c.do("GET", "/api/v1/status", "", nil)
	tn = out["tenants"].(map[string]any)
	if len(tn["attention"].([]any)) != 100 || tn["attentionTotal"] != 121.0 {
		t.Fatalf("capped attention %d total %v", len(tn["attention"].([]any)), tn["attentionTotal"])
	}

	host := out["hosts"].([]any)[0].(map[string]any)
	capy := host["capacity"].(map[string]any)
	if host["tenants"] != 0.0 || host["writeBlocked"] != nil || capy["slotsFree"] == nil || capy["tenantsFit"] == nil ||
		host["proxySwap"].(map[string]any)["suspended"] != false || host["proxySwap"].(map[string]any)["failStreak"] != 0.0 {
		t.Fatalf("host %v", host)
	}
	if _, err := e.DB.Pool.Exec(e.Ctx, `UPDATE agents SET write_blocked_reason = 'conflict on Tenant cc0001' WHERE host = 'metal-a'`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.DB.Pool.Exec(e.Ctx, `UPDATE hosts SET proxy_swap_suspended = true, proxy_fail_streak = 4 WHERE name = 'metal-a'`); err != nil {
		t.Fatal(err)
	}
	_, out = c.do("GET", "/api/v1/status", "", nil)
	host = out["hosts"].([]any)[0].(map[string]any)
	if host["writeBlocked"] != "conflict on Tenant cc0001" || host["proxySwap"].(map[string]any)["suspended"] != true ||
		host["proxySwap"].(map[string]any)["failStreak"] != 4.0 {
		t.Fatalf("host after %v", host)
	}

	// Backups: lastAt is the newest, lastOkAt the newest good one.
	okAt := time.Date(2026, 12, 15, 3, 0, 0, 0, time.UTC)
	if _, err := e.DB.Pool.Exec(e.Ctx, `INSERT INTO backups (at, path, result, epoch) VALUES ($1, 'a', 'ok', 1), ($2, 'b', 'pg_dump: failed', 1)`,
		okAt, okAt.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	_, out = c.do("GET", "/api/v1/status", "", nil)
	bk := out["backup"].(map[string]any)
	if bk["lastOkAt"] != okAt.Format(time.RFC3339) || bk["lastAt"] != okAt.Add(24*time.Hour).Format(time.RFC3339) {
		t.Fatalf("backup %v", bk)
	}
	code, out = c.do("GET", "/api/v1/status/brief", "", nil)
	ctl := out["controller"].(map[string]any)
	if code != 200 || out["backup"].(map[string]any)["lastOkAt"] != okAt.Format(time.RFC3339) || ctl["epoch"] != 1.0 ||
		ctl["readOnly"] != nil || ctl["epochLabel"] == "" || ctl["id"] == "" || out["portal"] == nil || len(out) != 3 {
		t.Fatalf("brief %d %v", code, out)
	}
}

// Hosts: write block, proxy swap breaker, the in-memory flows, facts only
// on request, ETag; PATCH config with If-Match (03 §4.9, 08 rule 7.21).
func TestHostsFirstBatch(t *testing.T) {
	e, c := setup(t)
	if _, err := e.DB.Pool.Exec(e.Ctx, `UPDATE hosts SET proxy_fail_streak = 2 WHERE name = 'metal-a'`); err != nil {
		t.Fatal(err)
	}
	_, out := c.do("GET", "/api/v1/hosts", "", nil)
	h := out["hosts"].([]any)[0].(map[string]any)
	if h["writeBlocked"] != nil || h["proxySwap"].(map[string]any)["failStreak"] != 2.0 ||
		h["firewallConfirm"].(map[string]any)["running"] != false || h["firewallConfirm"].(map[string]any)["attempt"] != 0.0 ||
		h["firewallConfirm"].(map[string]any)["confirmedBy"] != "external" ||
		h["agentUpgrade"].(map[string]any)["running"] != false || h["agentUpgrade"].(map[string]any)["version"] != nil {
		t.Fatalf("list %v", h)
	}
	code, hdr, out := c.raw("GET", "/api/v1/hosts/metal-a", "", nil)
	gen := int64(out["config"].(map[string]any)["generation"].(float64))
	if code != 200 || hdr.Get("ETag") != fmt.Sprintf(`"%d"`, gen) || out["facts"] != nil {
		t.Fatalf("detail %d %v %v", code, hdr, out["facts"])
	}

	path := "/api/v1/hosts/metal-a/config"
	stale := fmt.Sprintf(`"%d"`, gen+1)
	code, _, out = c.raw("PATCH", path, `{"kernel":{"smt":"On"}}`, map[string]string{"If-Match": stale})
	errObj, _ := out["error"].(map[string]any)
	if code != 412 || errObj["code"] != resources.CodePreconditionFailed || errObj["details"].(map[string]any)["generation"] != float64(gen) {
		t.Fatalf("stale If-Match %d %v", code, out)
	}
	code, hdr, out = c.raw("PATCH", path, `{"kernel":{"smt":"On"}}`, map[string]string{"If-Match": fmt.Sprintf(`"%d"`, gen)})
	if code != 200 || out["generation"] != float64(gen+1) || hdr.Get("ETag") != fmt.Sprintf(`"%d"`, gen+1) {
		t.Fatalf("matching If-Match %d %v %v", code, out, hdr)
	}
	if code, _, _ := c.raw("PATCH", path, `{"kernel":{"smt":"Off"}}`, map[string]string{"If-Match": fmt.Sprintf(`"%d"`, gen)}); code != 412 {
		t.Fatalf("second writer %d", code)
	}
	for _, bad := range []string{`W/"1"`, `1`, `"x"`, `"-1"`} {
		if code, _, _ := c.raw("PATCH", path, `{"kernel":{"smt":"Off"}}`, map[string]string{"If-Match": bad}); code != 400 {
			t.Fatalf("If-Match %s: %d", bad, code)
		}
	}
	// No header: as before.
	if code, _, out := c.raw("PATCH", path, `{"kernel":{"smt":"Off"}}`, nil); code != 200 || out["generation"] != float64(gen+2) {
		t.Fatalf("unconditional %d %v", code, out)
	}
	if code, hdr, _ := c.raw("GET", "/api/v1/hosts/metal-a", "", nil); code != 200 || hdr.Get("ETag") != fmt.Sprintf(`"%d"`, gen+2) {
		t.Fatalf("ETag after %v", hdr)
	}
}

// Events newest first by event time with a cursor, and the code and since
// filters in both orders (03 §4.9).
func TestEventsDescending(t *testing.T) {
	e, c := setup(t)
	base := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	// Ids do not follow time: an agent's batch arrives after newer events.
	for i, off := range []int{50, 10, 40, 20, 30, 30} {
		code := "CP_HOST_ONLINE"
		if i%2 == 1 {
			code = "CP_HOST_OFFLINE"
		}
		if _, err := e.DB.Pool.Exec(e.Ctx, `INSERT INTO events (time, level, code, message) VALUES ($1, 'Info', $2, $3)`,
			base.Add(time.Duration(off)*time.Minute), code, "m"+strconv.Itoa(i)); err != nil {
			t.Fatal(err)
		}
	}
	page := func(q string) ([]string, any) {
		t.Helper()
		code, out := c.do("GET", "/api/v1/events?"+q, "", nil)
		if code != 200 {
			t.Fatalf("%s: %d %v", q, code, out)
		}
		var msgs []string
		for _, it := range out["items"].([]any) {
			msgs = append(msgs, it.(map[string]any)["message"].(string))
		}
		return msgs, out["nextCursor"]
	}
	var all []string
	cursor := ""
	for i := 0; i < 5; i++ {
		q := "order=desc&limit=2"
		if cursor != "" {
			q += "&cursor=" + cursor
		}
		msgs, next := page(q)
		all = append(all, msgs...)
		if next == nil {
			break
		}
		cursor = next.(string)
	}
	// By time newest first; equal times by id, newest first.
	if want := []string{"m0", "m2", "m5", "m4", "m3", "m1"}; !slices.Equal(all, want) {
		t.Fatalf("desc %v, want %v", all, want)
	}
	if msgs, _ := page("order=desc&code=CP_HOST_OFFLINE"); !slices.Equal(msgs, []string{"m5", "m3", "m1"}) {
		t.Fatalf("desc by code %v", msgs)
	}
	since := base.Add(25 * time.Minute).Format(time.RFC3339)
	if msgs, _ := page("order=desc&since=" + since); !slices.Equal(msgs, []string{"m0", "m2", "m5", "m4"}) {
		t.Fatalf("desc since %v", msgs)
	}
	if msgs, _ := page("code=CP_HOST_ONLINE&since=" + since); !slices.Equal(msgs, []string{"m0", "m2", "m4"}) {
		t.Fatalf("asc by code since %v", msgs)
	}
	_, out := c.do("GET", "/api/v1/events?limit=3", "", nil)
	if out["lastId"] == nil || out["nextCursor"] != nil {
		t.Fatalf("ascending keeps its shape %v", out)
	}
	for _, q := range []string{"order=up", "cursor=abc", "order=desc&after=3", "order=desc&cursor=!!!", "order=desc&cursor=bm90LWEtY3Vyc29y", "since=yesterday"} {
		if code, _ := c.do("GET", "/api/v1/events?"+q, "", nil); code != 400 {
			t.Fatalf("%s: %d", q, code)
		}
	}
}

// The tenant list's five new fields, and the history: the latest 20 in
// the detail, older ones paged newest first (03 §4.9).
func TestTenantsFirstBatch(t *testing.T) {
	e, c := setup(t)
	if code, out := c.do("POST", "/api/v1/proxies/import", "1.2.3.10,1080,u,pw-1\n", map[string]string{"Content-Type": "text/csv"}); code != 200 {
		t.Fatalf("import %d %v", code, out)
	}
	code, out := c.do("POST", "/api/v1/tenants", `{"count":1}`, map[string]string{"Idempotency-Key": "fb"})
	if code != 201 {
		t.Fatalf("provision %d %v", code, out)
	}
	id := out["tenants"].([]any)[0].(map[string]any)["id"].(string)
	if _, err := e.DB.Pool.Exec(e.Ctx, `UPDATE tenants SET note = 'customer A' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	row := func() map[string]any {
		_, out := c.do("GET", "/api/v1/tenants", "", nil)
		return out["tenants"].([]any)[0].(map[string]any)
	}
	r := row()
	if r["note"] != "customer A" || r["createdAt"] == nil || r["accessState"] != tenants.AccessNoAccessPoint || r["generation"] != 1.0 || r["observedGeneration"] != nil {
		t.Fatalf("row %v", r)
	}
	e.ReportTenant(id, ctltest.Report{Phase: resources.TenantProvisioning})
	if r := row(); r["observedGeneration"] != 1.0 {
		t.Fatalf("observed %v", r)
	}
	_, det := c.do("GET", "/api/v1/tenants/"+id, "", nil)
	if r := row(); r["accessState"] != det["access"].(map[string]any)["state"] {
		t.Fatalf("list %v, detail %v", r["accessState"], det["access"])
	}

	var before int
	_ = e.DB.Pool.QueryRow(e.Ctx, `SELECT count(*) FROM tenant_history WHERE tenant_id = $1`, id).Scan(&before)
	if _, err := e.DB.Pool.Exec(e.Ctx, `INSERT INTO tenant_history (tenant_id, from_phase, to_phase, reason)
		SELECT $1, 'Ready', 'Degraded', 'r' || g FROM generate_series(1, 30) g`, id); err != nil {
		t.Fatal(err)
	}
	total := before + 30
	_, det = c.do("GET", "/api/v1/tenants/"+id, "", nil)
	hist := det["history"].([]any)
	if len(hist) != 20 || det["historyTotal"] != float64(total) || hist[19].(map[string]any)["reason"] != "r30" || hist[0].(map[string]any)["reason"] != "r11" {
		t.Fatalf("detail history %d total %v last %v", len(hist), det["historyTotal"], hist[len(hist)-1])
	}
	var seen []string
	cursor := ""
	for {
		q := "/api/v1/tenants/" + id + "/history?limit=7"
		if cursor != "" {
			q += "&before=" + cursor
		}
		code, out := c.do("GET", q, "", nil)
		if code != 200 || out["total"] != float64(total) {
			t.Fatalf("history %d %v", code, out)
		}
		items := out["items"].([]any)
		for _, it := range items {
			seen = append(seen, it.(map[string]any)["reason"].(string))
		}
		if len(items) < 7 {
			break
		}
		cursor = strconv.FormatInt(int64(items[len(items)-1].(map[string]any)["id"].(float64)), 10)
	}
	if len(seen) != total || seen[0] != "r30" || seen[29] != "r1" {
		t.Fatalf("paged history %d %v", len(seen), seen[:3])
	}
	for _, q := range []string{"?limit=201", "?limit=0", "?before=0", "?before=x"} {
		if code, _ := c.do("GET", "/api/v1/tenants/"+id+"/history"+q, "", nil); code != 400 {
			t.Fatalf("%s: %d", q, code)
		}
	}
	if code, _ := c.do("GET", "/api/v1/tenants/nobody/history", "", nil); code != 404 {
		t.Fatalf("unknown tenant %d", code)
	}
}

// usedBy counts the Present tenants naming a template and names the access
// point using it, by the rule of DELETE (03 §4.4, §4.9).
func TestTemplatesUsedBy(t *testing.T) {
	e, c := setup(t)
	if code, out := c.do("POST", "/api/v1/proxies/import", "1.2.3.10,1080,u,pw-1\n1.2.3.11,1080,u,pw-2\n", map[string]string{"Content-Type": "text/csv"}); code != 200 {
		t.Fatalf("import %d %v", code, out)
	}
	if code, out := c.do("POST", "/api/v1/tenants", `{"count":2}`, map[string]string{"Idempotency-Key": "tu"}); code != 201 {
		t.Fatalf("provision %d %v", code, out)
	}
	for name, spec := range map[string]resources.TemplateSpec{"gw-2026.12.1": fixture.GatewayTemplateSpec(), "work-2026.12.1": fixture.WorkTemplateSpec()} {
		b, _ := resources.Canonicalize(spec)
		if err := e.DB.Tx(e.Ctx, func(tx pgx.Tx) error {
			_, _, err := pg.PutResource(e.Ctx, tx, "metal-a", resources.KindTemplate, name, b, nil)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	ap := e.CreateAccessPoint("metal-a", 1)
	used := map[string]map[string]any{}
	_, out := c.do("GET", "/api/v1/templates", "", nil)
	for _, x := range out["templates"].([]any) {
		m := x.(map[string]any)
		used[m["name"].(string)] = m["usedBy"].(map[string]any)
	}
	if u := used["gw-2026.12.1"]; u == nil || u["tenants"] != 2.0 || u["accessPoint"] != nil {
		t.Fatalf("gateway %v (all %v)", u, used)
	}
	if u := used["work-2026.12.1"]; u == nil || u["tenants"] != 2.0 {
		t.Fatalf("work %v", u)
	}
	if u := used[fixture.AccessTemplateName]; u == nil || u["tenants"] != 0.0 || u["accessPoint"] != ap.Name {
		t.Fatalf("access %v", u)
	}
	// DELETE refuses by the same rule.
	if code, out := c.do("DELETE", "/api/v1/templates/"+fixture.AccessTemplateName+"?host=metal-a", "", nil); code != 409 ||
		out["error"].(map[string]any)["details"].(map[string]any)["accessPoint"] != ap.Name {
		t.Fatalf("delete used %d %v", code, out)
	}
	// Not a default any more, still used by the tenants: 409 TemplateInUse.
	if err := e.DB.SetDefaultTemplates(e.Ctx, "metal-a", "gw-other", "work-other"); err != nil {
		t.Fatal(err)
	}
	if code, out := c.do("DELETE", "/api/v1/templates/gw-2026.12.1?host=metal-a", "", nil); code != 409 ||
		out["error"].(map[string]any)["code"] != resources.CodeTemplateInUse {
		t.Fatalf("delete used by tenants %d %v", code, out)
	}
	// Unused and not a default: usedBy says so and DELETE works.
	spare := fixture.GatewayTemplateSpec()
	spare.VMID++
	b, _ := resources.Canonicalize(spare)
	if err := e.DB.Tx(e.Ctx, func(tx pgx.Tx) error {
		_, _, err := pg.PutResource(e.Ctx, tx, "metal-a", resources.KindTemplate, "gw-2026.12.2", b, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_, out = c.do("GET", "/api/v1/templates", "", nil)
	for _, x := range out["templates"].([]any) {
		if m := x.(map[string]any); m["name"] == "gw-2026.12.2" {
			if u := m["usedBy"].(map[string]any); u["tenants"] != 0.0 || u["accessPoint"] != nil || m["default"] != false {
				t.Fatalf("spare %v", m)
			}
		}
	}
	if code, out := c.do("DELETE", "/api/v1/templates/gw-2026.12.2?host=metal-a", "", nil); code != 200 {
		t.Fatalf("delete unused %d %v", code, out)
	}
	if !strings.HasPrefix(ap.Name, "ap-") {
		t.Fatal(ap.Name)
	}
}
