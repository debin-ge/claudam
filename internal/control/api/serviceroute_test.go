package api

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"claudam/internal/control/ctltest"
	"claudam/internal/control/scheduler"
	ccsync "claudam/internal/control/sync"
	"claudam/internal/control/tenants"
	"claudam/internal/core"
	"claudam/internal/resources"
)

// svcTenant is a delivered tenant that can open ports.
func (x *sessEnv) svcTenant() string {
	x.t.Helper()
	e := x.e
	e.AddHost("metal-a", 1, ctltest.Capacity{Cores: 300, MemMiB: 512000, DiskGiB: 10000})
	e.AddProxies(10, 4)
	e.AddGatewayTemplate("metal-a", ctltest.GatewayTemplate, 1, 4)
	r, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k-svc", Count: 1})
	if err != nil || r.Unschedulable != 0 {
		x.t.Fatalf("%v %+v", err, r)
	}
	id := r.Tenants[0].ID
	e.Deliver("metal-a")
	e.ReportTenant(id, ctltest.Report{Phase: resources.TenantReady, EverReady: true,
		ProxyVerified: ctltest.ProxyCond(true, "Pass", e.Proxy(*e.Tenant(id).ProxyID).Endpoint(), "1.2.3.240")})
	e.WantPhase(id, tenants.Ready, "")
	return id
}

// PUT /tenants/{id}/services and the detail's services (03 §4.6): defaults,
// the errors' fields and reasons, the session tiers, and the audited body.
func TestServicesRoutes(t *testing.T) {
	x := newSessEnv(t)
	id := x.svcTenant()
	tok := x.e.Keys.Token
	path := "/api/v1/tenants/" + id + "/services"
	gen := x.e.Gen(id)

	r := x.do("PUT", path, tok, `{"ports":[{"port":8080,"protocol":"h2c","note":"grpc"},{"port":3456}]}`, jsonCT)
	name := "https://" + core.IDKey(id)
	want := `{"generation":` + itoa(gen+1) + `,"services":{"ports":[` +
		`{"port":3456,"protocol":"http","plainHttp":false,"note":"","url":"` + name + `3456.claudam.example","live":false},` +
		`{"port":8080,"protocol":"h2c","plainHttp":false,"note":"grpc","url":"` + name + `8080.claudam.example","live":false}],` +
		`"blocked":null,"plainHttpAvailable":false,"meridianKeys":null}}`
	if r.code != 200 || strings.TrimSpace(r.raw) != want {
		t.Fatalf("%d %s\nwant %s", r.code, r.raw, want)
	}
	if x.auditHas("grpc") != 1 {
		t.Fatal("the body is not in the audit")
	}
	d := x.do("GET", "/api/v1/tenants/"+id, tok, "", nil)
	if sv, _ := d.body["services"].(map[string]any); d.code != 200 || len(sv["ports"].([]any)) != 2 || !strings.Contains(d.raw, `"services":{"ports":[3456,8080]}`) {
		t.Fatalf("detail %d %s", d.code, d.raw)
	}

	for body, c := range map[string][2]string{
		`{"ports":[{"port":3456},{"port":80}]}`:                     {resources.CodeSchemaInvalidValue, "ports[1].port"},
		`{"ports":[{"port":3456,"protocol":""}]}`:                   {resources.CodeSchemaInvalidValue, "ports[0].protocol"},
		`{"ports":[{"port":3456,"protocol":"ws"}]}`:                 {resources.CodeSchemaInvalidValue, "ports[0].protocol"},
		`{"ports":[{"port":3456,"note":"a\tb"}]}`:                   {resources.CodeSchemaInvalidValue, "ports[0].note"},
		`{"ports":[{"port":3456,"url":"x"}]}`:                       {resources.CodeSchemaUnknownField, "ports[0].url"},
		`{"ports":[{"note":"x"}]}`:                                  {resources.CodeSchemaMissingField, "ports[0].port"},
		`{}`:                                                        {resources.CodeSchemaMissingField, "ports"},
		`{"ports":[{"port":3456.5}]}`:                               {resources.CodeSchemaInvalidValue, "ports[0].port"},
		`{"ports":[{"port":3456},{"port":8080},{"port":3456}]}`:     {resources.CodeSchemaInvalidValue, "ports[2].port"},
		`{"ports":[{"port":3456,"plainHttp":false}],"confirm":"x"}`: {resources.CodeSchemaUnknownField, "confirm"},
	} {
		if r := x.do("PUT", path, tok, body, jsonCT); r.code != 400 || r.errCode() != c[0] || r.field() != c[1] {
			t.Errorf("%s: %d %s", body, r.code, r.raw)
		}
	}
	if r := x.do("PUT", path, tok, `{"ports":[{"port":3456,"plainHttp":true}]}`, jsonCT); r.code != 409 || r.reason() != tenants.ReasonPlainHTTPUnavailable {
		t.Fatalf("plain: %d %s", r.code, r.raw)
	}
	if r := x.do("PUT", "/api/v1/tenants/aaaaaa/services", tok, `{"ports":[]}`, jsonCT); r.code != 404 {
		t.Fatalf("unknown tenant %d", r.code)
	}

	// Second tier: an operate session may, a read session may not.
	x.setCredential()
	if r := x.do("PUT", path, x.loginOK("read"), `{"ports":[]}`, jsonCT); r.code != 403 || r.reason() != "ReadScope" {
		t.Fatalf("read session %d %s", r.code, r.raw)
	}
	if r := x.doOn(publicHost, "PUT", path, x.loginOK(""), `{"ports":[]}`, jsonCT); r.code != 200 || len(x.e.Tenant(id).Services) != 0 {
		t.Fatalf("operate session %d %s", r.code, r.raw)
	}

	// A tenant that waits for a host: nothing to close, nothing to open.
	x.e.SetHostCapacity("metal-a", ctltest.Capacity{})
	pr, err := x.e.Sched.Provision(x.e.Ctx, scheduler.Request{Key: "k-wait", Count: 1})
	if err != nil || pr.Unschedulable != 1 {
		t.Fatalf("%v %+v", err, pr)
	}
	wait := "/api/v1/tenants/" + pr.Tenants[0].ID
	if r := x.do("PUT", wait+"/services", tok, `{"ports":[]}`, jsonCT); r.code != 200 || r.body["generation"] != nil {
		t.Fatalf("%d %s", r.code, r.raw)
	}
	if r := x.do("PUT", wait+"/services", tok, `{"ports":[{"port":3456}]}`, jsonCT); r.code != 409 || r.reason() != tenants.ReasonNotDelivered {
		t.Fatalf("%d %s", r.code, r.raw)
	}
	if r := x.do("GET", wait, tok, "", nil); r.code != 200 || !strings.Contains(r.raw, `"services":{"ports":[],"blocked":{"reason":"NotDelivered"},"plainHttpAvailable":false,"meridianKeys":null}`) {
		t.Fatalf("%d %s", r.code, r.raw)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

type routeAnswer struct {
	code   int
	hdr    http.Header
	body   string
	header string // status and every header but Date, for comparison
}

// route asks as Caddy does; the client keeps redirects.
func (x *sessEnv) route(host, svcHost, scheme, uri string) routeAnswer {
	x.t.Helper()
	req, _ := http.NewRequest("GET", x.srv.URL+"/internal/service-route", nil)
	req.Host = host
	for k, v := range map[string]string{hdrServiceHost: svcHost, hdrServiceScheme: scheme, "X-Forwarded-Uri": uri} {
		if v != "" {
			req.Header.Set(k, v)
		}
	}
	c := &http.Client{Transport: x.srv.Client().Transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := c.Do(req)
	if err != nil {
		x.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	h := res.Header.Clone()
	h.Del("Date")
	var hb strings.Builder
	_ = h.Write(&hb)
	return routeAnswer{code: res.StatusCode, hdr: res.Header, body: string(b), header: res.Status + "\n" + hb.String()}
}

// GET /internal/service-route (03 §4.11).
func TestServiceRoute(t *testing.T) {
	x := newSessEnv(t)
	id := x.svcTenant()
	key := core.IDKey(id)
	if _, err := x.e.Tenants.SetServicePorts(x.e.Ctx, id, []tenants.PortSetting{{Port: 3456, Protocol: "http"}, {Port: 8443, Protocol: "https"}, {Port: 50051, Protocol: "h2c"}}); err != nil {
		t.Fatal(err)
	}
	// plainHttp needs port 80 on the host; the table only needs the column.
	x.exec(`UPDATE tenants SET service_ports = jsonb_set(service_ports, '{1,plainHttp}', 'true') WHERE id = $1`, id)
	if err := x.e.Routes.Reload(x.e.Ctx); err != nil {
		t.Fatal(err)
	}
	audits := x.count(`SELECT count(*) FROM audit_log`)
	logged := len(x.log.String())
	name := func(port string) string { return key + port + ".claudam.example" }

	for _, c := range []struct{ host, scheme, upstream, proto string }{
		{name("3456"), "https", "10.200.1.10:3456", "http"},
		{strings.ToUpper(name("3456")) + ":443", "https", "10.200.1.10:3456", "http"},
		{name("8443"), "https", "10.200.1.10:8443", "https"},
		{name("8443"), "http", "10.200.1.10:8443", "https"},
		{name("50051"), "https", "10.200.1.10:50051", "h2c"},
	} {
		up := strings.Replace(c.upstream, "10.200.1.10", strings.TrimSuffix(x.e.Spec(id).Gateway.EgressAddress, "/24"), 1)
		if a := x.route(localHost, c.host, c.scheme, "/v1/messages?x=1"); a.code != 200 || a.hdr.Get(hdrUpstream) != up || a.hdr.Get(hdrProto) != c.proto || a.body != "" {
			t.Errorf("%s %s: %d %v", c.scheme, c.host, a.code, a.hdr)
		}
	}

	// A port that only takes HTTPS: the redirect is built from what the
	// name means, and nothing in the path can lead elsewhere.
	base := "https://" + name("3456")
	for uri, want := range map[string]string{
		"/v1/messages?beta=true&u=//x": "/v1/messages?beta=true&u=//x",
		"/":                            "/", "": "/", "//evil.example/x": "/", `/\evil.example`: "/",
		"https://evil.example/": "/", "evil.example": "/", "/a b": "/", "/%0d%0aSet-Cookie:x": "/%0d%0aSet-Cookie:x",
		"/é": "/%C3%A9", "/a//b": "/a//b", "@evil.example": "/", "/a\tb": "/",
	} {
		a := x.route(localHost, strings.ToUpper(name("3456"))+":80", "http", uri)
		if a.code != 308 || a.hdr.Get("Location") != base+want || a.hdr.Get(hdrUpstream) != "" {
			t.Errorf("%q: %d %q, want %q", uri, a.code, a.hdr.Get("Location"), base+want)
		}
	}

	// Everything else is the same 404, byte for byte.
	ref := x.route(localHost, name("9000"), "https", "/")
	if ref.code != 404 || ref.hdr.Get(hdrError) != "not_found" || ref.hdr.Get("Content-Type") != "application/json" || ref.hdr.Get("Cache-Control") != "no-store" ||
		ref.body != `{"error":{"type":"claudam","code":"not_found","message":"No service at this address."}}` {
		t.Fatalf("%s\n%s", ref.header, ref.body)
	}
	same := func(what string, a routeAnswer) {
		t.Helper()
		if a.header != ref.header || a.body != ref.body {
			t.Errorf("%s: %s\n%s", what, a.header, a.body)
		}
	}
	other := "aaaaaa"
	if key == other {
		other = "bbbbbb"
	}
	for what, h := range map[string]string{"no such tenant": other + "3456.claudam.example", "bad name": "www.claudam.example",
		"the domain": "claudam.example", "another domain": key + "3456.other.example", "one level more": "a." + name("3456"),
		"no name": "", "leading zero": name("03456")} {
		same(what, x.route(localHost, h, "https", "/"))
	}
	same("no scheme", x.route(localHost, name("3456"), "", "/"))
	same("another scheme", x.route(localHost, name("3456"), "HTTPS", "/"))

	// Only on local names; the public one does not know the path.
	if a := x.route(publicHost, name("3456"), "https", "/"); a.code != 404 || a.hdr.Get(hdrUpstream) != "" || a.hdr.Get(hdrError) != "" {
		t.Errorf("public name: %d %v", a.code, a.hdr)
	}
	if a := x.route("evil.example", name("3456"), "https", "/"); a.code != 403 {
		t.Errorf("foreign name: %d", a.code)
	}

	// Being deleted: the same 404 at once; back after undelete.
	tok := x.e.Keys.Token
	if r := x.do("DELETE", "/api/v1/tenants/"+id+"?confirm="+id, tok, "", nil); r.code != 200 {
		t.Fatalf("%d %s", r.code, r.raw)
	}
	same("being deleted", x.route(localHost, name("3456"), "https", "/"))
	same("being deleted, http", x.route(localHost, name("3456"), "http", "/"))
	if r := x.do("POST", "/api/v1/tenants/"+id+"/actions/undelete", tok, "", nil); r.code != 200 {
		t.Fatalf("%d %s", r.code, r.raw)
	}
	if a := x.route(localHost, name("3456"), "https", "/"); a.code != 200 {
		t.Fatalf("after undelete %d", a.code)
	}

	// Read-only does not stop it, and neither does a lost database.
	reason := "test"
	if err := x.e.DB.SetReadOnly(x.e.Ctx, &reason); err != nil {
		t.Fatal(err)
	}
	if a := x.route(localHost, name("3456"), "https", "/"); a.code != 200 {
		t.Fatalf("read-only %d", a.code)
	}
	if n := x.count(`SELECT count(*) FROM audit_log`); n != audits+2 { // the delete and the undelete
		t.Errorf("%d audit rows, want %d", n, audits+2)
	}
	if log := x.log.String()[logged:]; strings.Contains(log, "3456") || strings.Contains(log, "service-route") {
		t.Errorf("logged: %s", log)
	}
	x.e.DB.Pool.Close()
	start := time.Now()
	if a := x.route(localHost, name("3456"), "https", "/"); a.code != 200 || time.Since(start) > time.Second {
		t.Fatalf("without a database %d after %v", a.code, time.Since(start))
	}
	same("without a database", x.route(localHost, name("9000"), "https", "/"))
}

// Before the first read of the table, 503, which Caddy does not pass on;
// with the feature off, the usual 404.
func TestServiceRouteNotLoaded(t *testing.T) {
	x := newSessEnv(t)
	id := x.svcTenant()
	if _, err := x.e.Tenants.SetServicePorts(x.e.Ctx, id, []tenants.PortSetting{{Port: 3456, Protocol: "http"}}); err != nil {
		t.Fatal(err)
	}
	fresh := &tenants.Routes{DB: x.e.DB}
	x.e.Tenants.Routes = fresh
	name := core.IDKey(id) + "3456.claudam.example"
	if a := x.route(localHost, name, "https", "/"); a.code != 503 || a.hdr.Get(hdrUpstream) != "" {
		t.Fatalf("%d %v", a.code, a.hdr)
	}
	// A change before the first full read does not count as one.
	fresh.Refresh(x.e.Ctx, id)
	if a := x.route(localHost, name, "https", "/"); a.code != 503 {
		t.Fatalf("%d", a.code)
	}
	if err := fresh.Reload(x.e.Ctx); err != nil {
		t.Fatal(err)
	}
	if a := x.route(localHost, name, "https", "/"); a.code != 200 {
		t.Fatalf("%d", a.code)
	}
	x.e.Tenants.ServiceDomain = ""
	if a := x.route(localHost, name, "https", "/"); a.code != 404 || a.hdr.Get(hdrError) != "not_found" {
		t.Fatalf("off: %d", a.code)
	}
}

// ask puts the second question, as Caddy does for a Meridian port.
func (x *sessEnv) ask(host, svcHost string, hdr map[string]string) routeAnswer {
	x.t.Helper()
	req, _ := http.NewRequest("GET", x.srv.URL+"/internal/service-key", nil)
	req.Host = host
	req.Header.Set(hdrServiceHost, svcHost)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	res, err := x.srv.Client().Do(req)
	if err != nil {
		x.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return routeAnswer{code: res.StatusCode, hdr: res.Header, body: string(b)}
}

// meridianTenant is a tenant of user a with a Meridian on 3456, an ordinary
// port on 8080 and one key.
func (x *sessEnv) meridianTenant() (id, keyID, value string) {
	x.t.Helper()
	id = x.svcTenant()
	x.e.AddUser("a", 1)
	yes := true
	if _, err := x.e.Tenants.SetServicePorts(x.e.Ctx, id, []tenants.PortSetting{{Port: 3456, Protocol: "http", Meridian: &yes}, {Port: 8080, Protocol: "http"}}); err != nil {
		x.t.Fatal(err)
	}
	owner := "a"
	if _, err := x.e.Tenants.SetOwner(x.e.Ctx, id, &owner); err != nil {
		x.t.Fatal(err)
	}
	k, value, err := x.e.Tenants.CreateMeridianKey(x.e.Ctx, id, "k")
	if err != nil {
		x.t.Fatal(err)
	}
	return id, k.ID, value
}

// The two questions about a Meridian port (03 §4.11, docs/13 §3).
func TestServiceKey(t *testing.T) {
	x := newSessEnv(t)
	id, keyID, value := x.meridianTenant()
	name := func(port string) string { return core.IDKey(id) + port + ".claudam.example" }
	logged := len(x.log.String())
	audits := x.count(`SELECT count(*) FROM audit_log`)

	// The first: only the paths of the list, letter by letter, and the
	// answer says that a key is needed. Ordinary ports know neither.
	for _, uri := range []string{"/v1/messages", "/v1/messages?beta=true", "/v1/messages/count_tokens", "/v1/chat/completions", "/v1/responses", "/v1/models?a=/x/.."} {
		if a := x.route(localHost, name("3456"), "https", uri); a.code != 200 || a.hdr.Get(hdrAuth) != "meridian" || a.hdr.Get(hdrUpstream) == "" || a.hdr.Get(hdrProto) != "http" {
			t.Errorf("%s: %d %v", uri, a.code, a.hdr)
		}
	}
	for _, uri := range []string{"", "/", "/health", "/profiles/list", "/v1/usage/quota/all", "/v1/usage/quota/reset", "/v1", "/v1/", "/v1/messages/", "//v1/messages", "/v1//messages",
		"/v1/messages/../../profiles/list", "/v1/messages/%2e%2e/%2e%2e/profiles/list", "/v1/%6dessages", "/V1/messages", "/v1/messages;x", "/v1/messages#x", "/v1/models/claude", "v1/messages",
		"https://x.example/v1/messages"} {
		a := x.route(localHost, name("3456"), "https", uri)
		if a.code != 404 || a.hdr.Get(hdrError) != "path_not_open" || a.hdr.Get(hdrUpstream) != "" || a.hdr.Get(hdrAuth) != "" {
			t.Errorf("%q: %d %v", uri, a.code, a.hdr)
		}
	}
	if a := x.route(localHost, name("8080"), "https", "/health"); a.code != 200 || a.hdr.Values(hdrAuth) != nil {
		t.Errorf("ordinary port: %d %v", a.code, a.hdr)
	}
	if a := x.route(localHost, name("3456"), "http", "/v1/messages"); a.code != 308 {
		t.Errorf("plain HTTP: %d", a.code)
	}

	// The second.
	for what, c := range map[string]struct {
		hdr  map[string]string
		code int
	}{
		"x-api-key":        {map[string]string{"X-Api-Key": value}, 200},
		"bearer":           {map[string]string{"Authorization": "Bearer " + value}, 200},
		"bearer, any case": {map[string]string{"Authorization": "bearer  " + value}, 200},
		"one of two":       {map[string]string{"X-Api-Key": "sk-ant-x", "Authorization": "Bearer " + value}, 200},
		"none":             {nil, 401},
		"empty":            {map[string]string{"X-Api-Key": "", "Authorization": "Bearer "}, 401},
		"wrong":            {map[string]string{"X-Api-Key": value + "x"}, 401},
		"basic":            {map[string]string{"Authorization": "Basic " + value}, 401},
		"bare":             {map[string]string{"Authorization": value}, 401},
		"digest":           {map[string]string{"X-Api-Key": keyID}, 401},
	} {
		a := x.ask(localHost, name("3456"), c.hdr)
		if a.code != c.code {
			t.Errorf("%s: %d, want %d", what, a.code, c.code)
		}
		if a.code == 401 && (a.hdr.Get(hdrError) != "invalid_key" || a.hdr.Get("Content-Type") != "application/json" ||
			a.body != `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`) {
			t.Errorf("%s: %v %s", what, a.hdr, a.body)
		}
		if a.code == 200 && a.body != "" {
			t.Errorf("%s: %s", what, a.body)
		}
	}
	right := map[string]string{"X-Api-Key": value}
	for what, a := range map[string]routeAnswer{"ordinary port": x.ask(localHost, name("8080"), right), "closed port": x.ask(localHost, name("9000"), right), "no name": x.ask(localHost, "", right)} {
		if a.code != 404 || a.hdr.Get(hdrError) != "not_found" {
			t.Errorf("%s: %d %v", what, a.code, a.hdr)
		}
	}
	if a := x.ask(publicHost, name("3456"), right); a.code != 404 || a.hdr.Get(hdrError) != "" {
		t.Errorf("public name: %d %v", a.code, a.hdr)
	}
	if a := x.ask("evil.example", name("3456"), right); a.code != 403 {
		t.Errorf("foreign name: %d", a.code)
	}

	// Nothing of it is kept, and it needs no database.
	if err := x.e.Routes.SaveUses(x.e.Ctx); err != nil || x.count(`SELECT count(*) FROM meridian_keys WHERE last_used_at IS NOT NULL`) != 1 {
		t.Fatal(err)
	}
	x.noTokens(value, value[3:])
	if log := x.log.String()[logged:]; strings.Contains(log, "service-key") || strings.Contains(log, keyID) || x.count(`SELECT count(*) FROM audit_log`) != audits {
		t.Errorf("recorded: %s", log)
	}
	x.e.DB.Pool.Close()
	if a := x.ask(localHost, name("3456"), right); a.code != 200 {
		t.Fatalf("without a database: %d", a.code)
	}
	if a := x.ask(localHost, name("3456"), nil); a.code != 401 {
		t.Fatalf("without a database: %d", a.code)
	}
}

// Marking and stopping a Meridian (03 §4.6).
func TestMeridianRoutes(t *testing.T) {
	x := newSessEnv(t)
	id, _, value := x.meridianTenant()
	tok, path := x.e.Keys.Token, "/api/v1/tenants/"+id
	name, right := core.IDKey(id)+"3456.claudam.example", map[string]string{"X-Api-Key": value}
	ports := func(r resp) []any {
		t.Helper()
		sv, _ := r.body["services"].(map[string]any)
		l, _ := sv["ports"].([]any)
		if r.code != 200 || len(l) == 0 {
			t.Fatalf("%d %s", r.code, r.raw)
		}
		return l
	}

	r := x.do("GET", path, tok, "", nil)
	if p := ports(r); p[0].(map[string]any)["meridian"] != true || !strings.Contains(r.raw, `"meridianKeys":{"count":1,"lastUsedAt":null}`) || strings.Contains(r.raw, `"frozen"`) || strings.Contains(r.raw, `"held"`) {
		t.Fatalf("%s", r.raw)
	}
	for body, c := range map[string][3]string{
		`{"ports":[{"port":3456,"meridian":false}]}`:                 {"409", tenants.ReasonMeridianPort, ""},
		`{"ports":[{"port":3456},{"port":8080,"meridian":true}]}`:    {"400", "", "ports[1].meridian"},
		`{"ports":[{"port":3456,"meridian":true,"protocol":"h2c"}]}`: {"400", "", "ports[0].protocol"},
		`{"ports":[{"port":3456,"meridian":true,"plainHttp":true}]}`: {"400", "", "ports[0].plainHttp"},
		`{"ports":[{"port":3456},{"port":8080,"held":true}]}`:        {"400", "", "ports[1].held"},
		`{"ports":[{"port":3456,"meridian":true,"frozen":true}]}`:    {"400", "", "ports[0].frozen"},
	} {
		if r := x.do("PUT", path+"/services", tok, body, jsonCT); strconv.Itoa(r.code) != c[0] || r.reason() != c[1] || r.field() != c[2] {
			t.Errorf("%s: %d %s", body, r.code, r.raw)
		}
	}

	// Stopping it works while the host takes no writes, for that is when a
	// key that got out matters most.
	x.exec(`UPDATE agents SET write_blocked_reason = 'test'`)
	if r := x.do("PUT", path+"/services", tok, `{"ports":[]}`, jsonCT); r.code != 409 {
		t.Fatalf("the host takes writes: %d %s", r.code, r.raw)
	}
	r = x.do("PUT", path+"/meridian/frozen", tok, `{"frozen":true}`, jsonCT)
	if p := ports(r); p[0].(map[string]any)["frozen"] != true || !strings.Contains(r.raw, `"count":1`) {
		t.Fatalf("%s", r.raw)
	}
	if a := x.ask(localHost, name, right); a.code != 404 {
		t.Fatalf("frozen: %d", a.code)
	}
	if a := x.route(localHost, name, "https", "/v1/messages"); a.code != 404 || a.hdr.Get(hdrError) != "not_found" {
		t.Fatalf("frozen: %d %v", a.code, a.hdr)
	}
	if r = x.do("PUT", path+"/meridian/frozen", tok, `{"frozen":false}`, jsonCT); strings.Contains(r.raw, `"frozen"`) || r.code != 200 {
		t.Fatalf("%d %s", r.code, r.raw)
	}
	if a := x.ask(localHost, name, right); a.code != 200 {
		t.Fatalf("open again: %d", a.code)
	}
	for body, field := range map[string]string{`{}`: "frozen", `{"frozen":1}`: "frozen", `{"frozen":true,"x":1}`: "x"} {
		if r := x.do("PUT", path+"/meridian/frozen", tok, body, jsonCT); r.code != 400 || r.field() != field {
			t.Errorf("%s: %d %s", body, r.code, r.raw)
		}
	}
	if r := x.do("PUT", "/api/v1/tenants/aaaaaa/meridian/frozen", tok, `{"frozen":true}`, jsonCT); r.code != 404 {
		t.Fatalf("%d %s", r.code, r.raw)
	}

	// A user who is disabled: no key, no entrance, at once.
	if r := x.do("PATCH", "/api/v1/users/a", tok, `{"disabled":true}`, jsonCT); r.code != 200 {
		t.Fatalf("%d %s", r.code, r.raw)
	}
	if a := x.ask(localHost, name, right); a.code != 404 || x.count(`SELECT count(*) FROM meridian_keys`) != 0 {
		t.Fatalf("disabled: %d", a.code)
	}
	if r := x.do("PATCH", "/api/v1/users/a", tok, `{"disabled":false}`, jsonCT); r.code != 200 {
		t.Fatalf("%d %s", r.code, r.raw)
	}
	if a := x.ask(localHost, name, right); a.code != 401 {
		t.Fatalf("enabled again: %d", a.code)
	}

	// Without a marked port there is nothing to stop.
	x.exec(`UPDATE agents SET write_blocked_reason = NULL`)
	if r := x.do("PUT", path+"/services", tok, `{"ports":[{"port":8080}]}`, jsonCT); r.code != 200 || !strings.Contains(r.raw, `"meridianKeys":null`) {
		t.Fatalf("%d %s", r.code, r.raw)
	}
	if r := x.do("PUT", path+"/meridian/frozen", tok, `{"frozen":true}`, jsonCT); r.code != 409 || r.reason() != tenants.ReasonNoMeridianPort {
		t.Fatalf("%d %s", r.code, r.raw)
	}
}

// A takeover trusts neither the keys nor the ports of its database
// (docs/13 §5).
func TestTakeoverClosesEntrances(t *testing.T) {
	x := newSessEnv(t)
	x.s.Sync = ccsync.New(ccsync.Config{DB: x.e.DB, Keys: x.e.Keys})
	id, _, value := x.meridianTenant()
	name := func(port string) string { return core.IDKey(id) + port + ".claudam.example" }
	x.exec(`UPDATE hosts SET phase = 'Removed'`) // no agent answers here
	if r := x.do("POST", "/api/v1/system/takeover", x.e.Keys.Token, `{"confirm":"takeover"}`, jsonCT); r.code != 200 {
		t.Fatalf("takeover %d %s", r.code, r.raw)
	}
	if a := x.ask(localHost, name("3456"), map[string]string{"X-Api-Key": value}); a.code != 401 {
		t.Fatalf("a key from before: %d", a.code)
	}
	if a := x.route(localHost, name("8080"), "https", "/"); a.code != 404 {
		t.Fatalf("a port nobody has looked at: %d", a.code)
	}
	x.exec(`UPDATE hosts SET phase = 'Active'`)
	if r := x.do("GET", "/api/v1/tenants/"+id, x.e.Keys.Token, "", nil); !strings.Contains(r.raw, `"held":true`) {
		t.Fatalf("%d %s", r.code, r.raw)
	}
}

// The ordinary HTTP interface can never return a VM credential.
func TestMeridianOriginAuth(t *testing.T) {
	x := newSessEnv(t)
	id, _, _ := x.meridianTenant()
	x.e.PutSoftware("meridian", resources.MeridianInstaller(0), resources.MeridianVerify)
	if _, err := x.e.Tenants.ResetWork(x.e.Ctx, id, ""); err != nil {
		t.Fatal(err)
	}
	x.e.Deliver("metal-a")
	x.e.ReportTenant(id, ctltest.Report{Phase: resources.TenantReady, EverReady: true, VerifiedMeridian: true})
	_, key, err := x.e.Tenants.CreateMeridianKey(x.e.Ctx, id, "k")
	if err != nil {
		t.Fatal(err)
	}
	name := core.IDKey(id) + "3456.claudam.example"
	_, tag, origin, ok := x.e.Routes.SubscriptionTarget(id)
	if !ok || !origin.Valid() || tag == "" {
		t.Fatal("origin missing")
	}
	req := httptest.NewRequest("GET", "/internal/origin", nil)
	req.Host = localHost
	for h, v := range map[string]string{hdrServiceHost: name, hdrServiceScheme: "https", hdrOrigin: tag, "X-Forwarded-Uri": "/v1/messages", "X-Forwarded-Method": "POST", "X-Api-Key": key} {
		req.Header.Set(h, v)
	}
	first := httptest.NewRecorder()
	x.s.serviceRoute(first, req)
	if first.Code != 200 || first.Header().Get(hdrOrigin) != tag || first.Header().Get("Authorization") != "" {
		t.Fatal("bad route")
	}
	for _, handler := range []http.HandlerFunc{x.s.serviceKey, x.s.Handler().ServeHTTP} {
		w := httptest.NewRecorder()
		handler(w, req)
		if w.Code == 200 || w.Header().Get("Authorization") != "" || strings.Contains(w.Body.String(), origin.Key) {
			t.Fatal("credential disclosed on HTTP")
		}
	}
	for h, bad := range map[string]string{"": "", "X-Api-Key": "wrong", hdrOrigin: "stale", "X-Forwarded-Uri": "/profiles/list", "X-Forwarded-Method": "GET", hdrServiceHost: core.IDKey(id) + "8080.claudam.example"} {
		r := req.Clone(req.Context())
		if h != "" {
			r.Header.Set(h, bad)
		}
		w := httptest.NewRecorder()
		x.s.OriginAuth(w, r)
		if h == "" {
			if w.Code != 200 || w.Header().Get("Authorization") != "Bearer "+origin.Key {
				t.Fatal("private auth rejected")
			}
		} else if w.Code == 200 || w.Header().Get("Authorization") != "" {
			t.Errorf("authorized invalid %s", h)
		}
	}
	x.noTokens(origin.Key, key)
}
