package api

import (
	"net/http"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	apidoc "claudam/api"
	"claudam/internal/control/credential"
	"claudam/internal/control/portal"
)

const userHost = "user.claudam.example"

// portalRoutes lists "METHOD /path" of api/user/openapi.yaml with the path
// parameters filled in, and whether the route needs a login.
func portalRoutes(t *testing.T) map[string]bool {
	t.Helper()
	var doc struct {
		Paths map[string]map[string]yaml.Node `yaml:"paths"`
	}
	if err := yaml.Unmarshal(apidoc.User, &doc); err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for path, ops := range doc.Paths {
		for method, op := range ops {
			var o struct {
				Security *[]any `yaml:"security"`
			}
			if err := op.Decode(&o); err != nil {
				t.Fatal(err)
			}
			p := path
			for name, values := range pathEnums(t, op, nil) {
				p = strings.ReplaceAll(p, "{"+name+"}", values[0])
			}
			out[strings.ToUpper(method)+" "+portal.Prefix+anyParam.ReplaceAllString(p, "x")] = o.Security == nil
		}
	}
	return out
}

var anyParam = regexp.MustCompile(`\{[^}]+\}`)

// Each API answers on its own host names only, and takes only its own
// credentials there (12 §2.2, 06 M14 "路由隔离").
func TestPortalIsolation(t *testing.T) {
	x := newSessEnv(t)
	admin := x.e.Keys.Token
	session := x.loginOK("")
	portalSide := portalRoutes(t)
	var adminSide []string
	for _, p := range x.s.patterns {
		adminSide = append(adminSide, anyParam.ReplaceAllString(p, "x"))
	}
	if len(portalSide) == 0 || len(adminSide) == 0 {
		t.Fatal("no routes")
	}
	hdr := map[string]string{"Content-Type": "application/json", "Origin": "https://" + userHost}
	call := func(host, route, tok, cookie string) resp {
		t.Helper()
		method, path, _ := strings.Cut(route, " ")
		h := map[string]string{}
		for k, v := range hdr {
			h[k] = v
		}
		if cookie != "" {
			h["Cookie"] = "__Host-claudam_user=" + cookie
		}
		return x.doOn(host, method, path, tok, "{}", h)
	}

	// While the portal is off, its name is unknown and its routes are
	// nowhere.
	for r := range portalSide {
		if a := call(userHost, r, admin, ""); a.code != 403 {
			t.Errorf("portal off: %s on its name: %d", r, a.code)
		}
		if a := call(localHost, r, admin, ""); a.code != 404 {
			t.Errorf("portal off: %s on the local name: %d", r, a.code)
		}
	}

	// Every request is a second later, so the portal's limit on requests
	// per source does not come into it.
	var tick atomic.Int64
	p, err := portal.New(&portal.Server{DB: x.e.DB, Origin: "https://" + userHost, PasswordParams: testParams, ReadOnly: x.s.ReadOnly,
		Now: x.now, Mono: func() time.Duration { return time.Duration(tick.Add(1)) * time.Second }})
	if err != nil {
		t.Fatal(err)
	}
	x.s.Portal, x.s.PortalHost = p, p.Host()

	hash, err := credential.Hash("correct horse battery", testParams)
	if err != nil {
		t.Fatal(err)
	}
	x.exec(`INSERT INTO users (id, email, email_key, password_hash, terms_version, terms_at) VALUES ('usr_a', 'a@example.com', 'a@example.com', $1, $2, now())`,
		hash, portal.TermsVersion)
	r := x.doOn(userHost, "POST", portal.Prefix+"/session", "", `{"email":"a@example.com","password":"correct horse battery"}`, hdr)
	if r.code != 200 {
		t.Fatalf("portal login %d %s", r.code, r.raw)
	}
	user, _, _ := strings.Cut(strings.TrimPrefix(r.hdr.Get("Set-Cookie"), "__Host-claudam_user="), ";")
	if a := call(strings.ToUpper(userHost), "GET "+portal.Prefix+"/me", "", user); a.code != 200 {
		t.Fatalf("me %d %s", a.code, a.raw)
	}

	for r, login := range portalSide {
		for _, host := range []string{localHost, publicHost} {
			for _, tok := range []string{admin, session, ""} {
				if a := call(host, r, tok, user); a.code != 404 {
					t.Errorf("%s on %s: %d", r, host, a.code)
				}
			}
		}
		if a := call("evil.example", r, "", user); a.code != 403 {
			t.Errorf("%s on an unknown name: %d", r, a.code)
		}
		if !login {
			continue
		}
		for name, a := range map[string]resp{"the admin token": call(userHost, r, admin, ""), "an admin session": call(userHost, r, session, ""),
			"the admin token as cookie": call(userHost, r, "", admin), "an admin session as cookie": call(userHost, r, "", session),
			"a user session in the header": call(userHost, r, user, "")} {
			if a.code != http.StatusUnauthorized {
				t.Errorf("%s with %s: %d", r, name, a.code)
			}
		}
	}

	open := map[string]bool{"POST /api/v1/session": true, "GET /api/v1/session/login-options": true}
	for _, r := range append(adminSide, "GET /internal/service-route") {
		for _, tok := range []string{admin, session, ""} {
			if a := call(userHost, r, tok, user); a.code != 404 {
				t.Errorf("%s on the portal's name: %d", r, a.code)
			}
		}
		if a := call("evil.example", r, admin, ""); a.code != 403 {
			t.Errorf("%s on an unknown name: %d", r, a.code)
		}
		if open[r] || strings.HasPrefix(r, "GET /internal/") {
			continue
		}
		for _, host := range []string{localHost, publicHost} {
			if a := call(host, r, "", user); a.code != 401 {
				t.Errorf("%s on %s with a user's cookie: %d", r, host, a.code)
			}
			if a := call(host, r, user, ""); a.code != 401 {
				t.Errorf("%s on %s with a user's token: %d", r, host, a.code)
			}
		}
	}
}

// Whatever happens on the portal's login page, the operator logs in as
// before (12 §5): no shared count, no pause for everyone, no shared gate.
func TestPortalLoginDoesNotLockOperator(t *testing.T) {
	x := newSessEnv(t)
	x.setCredential()
	p, err := portal.New(&portal.Server{DB: x.e.DB, Origin: "https://" + userHost, PasswordParams: testParams, Now: x.now})
	if err != nil {
		t.Fatal(err)
	}
	x.s.Portal, x.s.PortalHost = p, p.Host()
	for i := 0; i < globalFailures+10; i++ {
		x.doOn(userHost, "POST", portal.Prefix+"/session", "", `{"email":"a@example.com","password":"wrong wrong wrong"}`,
			map[string]string{"Content-Type": "application/json", "Origin": "https://" + userHost, "X-Forwarded-For": "198.51.100.7"})
	}
	code := x.code()
	r := x.doOn(publicHost, "POST", "/api/v1/session", "", loginBody(x.password, code), from("198.51.100.7"))
	if r.code != 200 {
		t.Fatalf("operator login %d %s", r.code, r.raw)
	}
	if n := x.count(`SELECT count(*) FROM events WHERE code IN ('CP_LOGIN_PAUSED', 'CP_LOGIN_FAILED')`); n != 0 {
		t.Fatalf("%d login events", n)
	}
}
