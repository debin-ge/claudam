package api

import (
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"claudam/internal/control/ctltest"
	"claudam/internal/control/scheduler"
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
		`"blocked":null,"plainHttpAvailable":false}}`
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
	if r := x.do("GET", wait, tok, "", nil); r.code != 200 || !strings.Contains(r.raw, `"services":{"ports":[],"blocked":{"reason":"NotDelivered"},"plainHttpAvailable":false}`) {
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
	if _, err := x.e.Tenants.SetServicePorts(x.e.Ctx, id, []tenants.ServicePort{{Port: 3456, Protocol: "http"}, {Port: 8443, Protocol: "https"}, {Port: 50051, Protocol: "h2c"}}); err != nil {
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
	if _, err := x.e.Tenants.SetServicePorts(x.e.Ctx, id, []tenants.ServicePort{{Port: 3456, Protocol: "http"}}); err != nil {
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
