//go:build weblab

package weblab

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// portalTitle is the user portal's page; adminTitle the web admin's.
const (
	portalTitle = "<title>claudam 工作环境</title>"
	adminTitle  = "<title>claudam 管理界面</title>"
)

// composePortal is the user portal under Compose (12 §2.1, 06 M14 "隔离"):
// a site of its own in the web container, which reaches the portal's API
// and nothing of the web admin's, and the other way round.
func composePortal(t *testing.T, l *lab, admin, session string) {
	index := fetch(t, "GET", userAddr, userHost, "/", "", nil)
	js := regexp.MustCompile(`/assets/[^"]+\.js`).Find(index.body)
	if js == nil || !strings.Contains(string(index.body), portalTitle) {
		t.Fatalf("the portal's page: %d %s", index.code, index.body)
	}
	for _, c := range []struct {
		path, cache string
		code        int
	}{
		{"/", "no-cache", 200},
		{"/environments/tn0001", "no-cache", 200},
		{string(js), "public, max-age=31536000, immutable", 200},
		{"/assets/missing-0000.js", "no-store", 404},
	} {
		a := fetch(t, "GET", userAddr, userHost, c.path, "", nil)
		if a.code != c.code || a.hdr.Get("Cache-Control") != c.cache {
			t.Errorf("%s: %d %q", c.path, a.code, a.hdr.Get("Cache-Control"))
		}
		for k, v := range staticHeaders {
			if got := a.hdr.Get(k); got != v {
				t.Errorf("%s: %s = %q", c.path, k, got)
			}
		}
	}
	if a := fetch(t, "GET", webAddr, webHost, "/", "", nil); !strings.Contains(string(a.body), adminTitle) {
		t.Errorf("the web admin's page: %d %s", a.code, a.body)
	}

	if a := fetch(t, "GET", userAddr, userHost, "/api/user/v1/options", "", nil); a.code != 200 || !strings.Contains(string(a.body), `"registrationOpen":false`) ||
		a.hdr.Get("Cache-Control") != "no-store" {
		t.Errorf("the portal's API: %d %v %s", a.code, a.hdr, a.body)
	}
	// Each name has its own API only, whatever comes with the request.
	for _, c := range []struct{ addr, host, path, auth string }{
		{userAddr, userHost, "/api/v1/status", ""},
		{userAddr, userHost, "/api/v1/status", admin},
		{userAddr, userHost, "/api/v1/status/brief", session},
		{userAddr, userHost, "/api/v1/session/login-options", ""},
		{webAddr, webHost, "/api/user/v1/options", ""},
		{apiAddr, apiAddr, "/api/user/v1/options", ""},
	} {
		if a := fetch(t, "GET", c.addr, c.host, c.path, c.auth, nil); a.code != 404 {
			t.Errorf("%s on %s: %d %s", c.path, c.host, a.code, a.body)
		}
	}
	// The portal's port with another name does not get further either.
	for _, host := range []string{webHost, apiAddr} {
		if a := fetch(t, "GET", userAddr, host, "/api/user/v1/options", "", nil); a.code != 404 {
			t.Errorf("Host %s on the portal's port: %d %s", host, a.code, a.body)
		}
	}
	callback(t, func(path string) answer { return fetch(t, "GET", userAddr, userHost, path, "", nil) },
		func() string { return l.mustCompose("logs", "--no-color", "web", "claudam-control") })
}

// callback comes back from Google with a made-up code: refused, and the
// code is in no log (12 §2.1).
func callback(t *testing.T, get func(path string) answer, logs func() string) {
	t.Helper()
	code, state := "code-"+randomHex(8), "state-"+randomHex(8)
	a := get("/api/user/v1/google/callback?code=" + code + "&state=" + state)
	if a.code != 303 && a.code != 200 {
		t.Errorf("the callback: %d %s", a.code, a.body)
	}
	time.Sleep(time.Second)
	out := logs()
	if !strings.Contains(out, "/api/user/v1/google/callback") {
		t.Errorf("the callback is not in the access log; the check below proves nothing:\n%s", out)
	}
	if strings.Contains(out, code) || strings.Contains(out, state) {
		t.Errorf("Google's code or state is in a log")
	}
}

// portalOnMain starts claudam-control again as `claudam-deploy portal-on`
// leaves it (09 §16.3): the main domain is the portal's, the web admin has
// admin.<domain> only.
func portalOnMain(t *testing.T, l *lab) {
	t.Helper()
	path := filepath.Join(l.tmp, "override.yaml")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for old, now := range map[string]string{
		"CLAUDAM_USER_ORIGIN: http://" + userHost:                             "CLAUDAM_USER_ORIGIN: https://" + domain,
		"CLAUDAM_PUBLIC_HOSTS: " + webHost + "," + domain + "," + adminDomain: "CLAUDAM_PUBLIC_HOSTS: " + webHost + "," + adminDomain,
	} {
		if strings.Count(s, old) != 1 {
			t.Fatalf("not once in the override: %s", old)
		}
		s = strings.Replace(s, old, now, 1)
	}
	if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
	l.mustCompose("up", "-d", "--no-build", "--no-deps", "--wait", "--wait-timeout", "120", "claudam-control")
	deadline := time.Now().Add(60 * time.Second)
	for {
		if res, err := http.Get("http://" + apiAddr + "/"); err == nil {
			_ = res.Body.Close()
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("claudam-control did not come back")
		}
		time.Sleep(time.Second)
	}
}

// opened is the host's Caddy with the user portal on the main domain (12
// §2.1): both names keep the certificates they had, each has its own page
// and its own API, and the web admin's old cookie goes.
func opened(t *testing.T, hostweb string, roots *x509.CertPool) {
	t.Helper()
	client := &http.Client{Timeout: 15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{Proxy: nil, TLSClientConfig: &tls.Config{RootCAs: roots}, ForceAttemptHTTP2: true,
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, httpsAddr)
			}}}
	do := func(method, name, host, path string, hdr map[string]string, body string) (answer, error) {
		t.Helper()
		req, err := http.NewRequest(method, "https://"+name+path, bytes.NewReader([]byte(body)))
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		res, err := client.Do(req)
		if err != nil {
			return answer{}, err
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return answer{res.StatusCode, res.Header, b}, nil
	}
	get := func(name, path string, hdr map[string]string) answer {
		t.Helper()
		a, err := do("GET", name, name, path, hdr, "")
		if err != nil {
			t.Fatalf("%s%s: %v", name, path, err)
		}
		return a
	}
	deadline := time.Now().Add(60 * time.Second)
	for {
		if _, err := do("GET", domain, domain, "/", nil, ""); err == nil {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("the main domain does not answer: %v", err)
		}
		time.Sleep(time.Second)
	}

	for name, title := range map[string]string{domain: portalTitle, adminDomain: adminTitle} {
		for _, path := range []string{"/", "/account"} {
			a := get(name, path, nil)
			if a.code != 200 || !strings.Contains(string(a.body), title) || a.hdr.Get("Strict-Transport-Security") != hsts || a.hdr.Get("Cache-Control") != "no-cache" {
				t.Errorf("%s%s: %d %v %s", name, path, a.code, a.hdr, a.body)
			}
			for k, v := range staticHeaders {
				if got := a.hdr.Get(k); got != v {
					t.Errorf("%s%s: %s = %q", name, path, k, got)
				}
			}
		}
	}
	for _, c := range []struct {
		name, path string
		code       int
	}{
		{domain, "/api/user/v1/options", 200},
		{domain, "/api/user/v1/me", 401},
		{domain, "/api/v1/session/login-options", 404},
		{domain, "/api/v1/status", 404},
		{adminDomain, "/api/v1/session/login-options", 200},
		{adminDomain, "/api/user/v1/options", 404},
	} {
		a := get(c.name, c.path, nil)
		if a.code != c.code || a.hdr.Get("Strict-Transport-Security") != hsts || a.hdr.Get("Cache-Control") != "no-store" {
			t.Errorf("%s%s: %d %v %s", c.name, c.path, a.code, a.hdr, a.body)
		}
	}
	// The web admin's session cookie from when it was here goes with the
	// first page; an API answer sets its own cookies only.
	old := map[string]string{"Cookie": "other=1; __Host-claudam_session=cls_old"}
	if v := get(domain, "/", old).hdr.Values("Set-Cookie"); len(v) != 1 || v[0] != "__Host-claudam_session=; Path=/; Secure; SameSite=Strict; Max-Age=0" {
		t.Errorf("the web admin's old cookie is not cleared: %q", v)
	}
	if v := get(domain, "/", nil).hdr.Values("Set-Cookie"); len(v) != 0 {
		t.Errorf("a page sets %q", v)
	}
	if v := get(domain, "/api/user/v1/options", old).hdr.Values("Set-Cookie"); len(v) != 0 {
		t.Errorf("the API's answer sets %q", v)
	}

	// admin.<domain> is the same site, so a browser sends the portal's
	// Strict cookie along; the Origin tells (12 §9).
	login := `{"email":"nobody@` + "example.com" + `","password":"not the password"}`
	for origin, want := range map[string]int{"https://" + domain: 401, "https://" + adminDomain: 403, "https://evil.example": 403, "null": 403} {
		a, err := do("POST", domain, domain, "/api/user/v1/session", map[string]string{"Origin": origin, "Content-Type": "application/json"}, login)
		if err != nil || a.code != want {
			t.Errorf("a change from %s: %d %s %v, want %d", origin, a.code, a.body, err, want)
		}
	}
	for _, c := range [][2]string{{adminDomain, domain}, {domain, adminDomain}, {domain, "127.0.0.1:7080"}} {
		if a, err := do("GET", c[0], c[1], "/api/user/v1/options", nil, ""); err != nil || a.code != 421 {
			t.Errorf("SNI %s, Host %s: %d %v", c[0], c[1], a.code, err)
		}
	}
	callback(t, func(path string) answer { return get(domain, path, nil) },
		func() string { out, _ := docker("logs", hostweb); return out })
	logs, _ := docker("logs", hostweb)
	if strings.Contains(logs, "certificate obtained successfully") {
		t.Errorf("opening the portal asked for another certificate:\n%s", logs)
	}
}
