//go:build weblab

// Package weblab is the web container lab (10 M9-03, M9-04, M12-06; 11
// §2.1, §9 items 2 and 3; 06 M9 "响应头", "网络", "分开", "开发环境只读",
// 06 M12 "Caddy", "来源地址"): deploy/compose.yaml started as a separate
// Compose project with its own free ports, key directory and database in a
// temporary directory, never the running control plane's. It checks the web
// container's response headers, that Caddy passes the browser's Host header
// to claudam-control, the login of 03 §4.9 through it, which containers
// reach which, and what each image holds; the host's Caddy configuration
// (deploy/host/Caddyfile) with a certificate from Pebble (hostweb_test.go)
// and with the work VM services on (services_test.go, 06 M13 "Caddy");
// web/dev.sh against the lab (devserver_test.go). Run with
// `make weblab` after `make agent` and `make web-install`; needs Docker and
// network access, not in ci.
//
// WEBLAB=<name> names the lab weblab-<name> (default weblab-lab): its
// Compose project, containers, network and image tags. Another checkout on
// this computer runs it at the same time under another name; the ports on
// 127.0.0.1 are picked free at each run.
package weblab

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

var (
	project = "weblab-" + envOr("WEBLAB", "lab")
	// version tags the lab's images and is what claudam-control reports.
	version = project
)

// The lab's addresses on 127.0.0.1, picked free in TestWebLab.
var (
	apiAddr   string // claudam-control's 7080
	webAddr   string // the web container's 8080
	webHost   string // claudam.localhost:<web port>, the Compose public name
	userAddr  string // the web container's 8081
	userHost  string // user.localhost:<that port>, the user portal
	httpsAddr string // the host Caddy's 443 (hostweb_test.go)
	httpAddr  string // its 80, once the services are on (services_test.go)
	devAddr   string // the dev server (devserver_test.go)
	devHost   string
)

// 11 §4.3, word for word.
var staticHeaders = map[string]string{
	"Content-Security-Policy":    "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; worker-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'",
	"X-Content-Type-Options":     "nosniff",
	"Referrer-Policy":            "no-referrer",
	"Cross-Origin-Opener-Policy": "same-origin",
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// freeAddr is a free TCP address on 127.0.0.1.
func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

func port(addr string) string {
	_, p, _ := net.SplitHostPort(addr)
	return p
}

type lab struct {
	t    *testing.T
	root string
	tmp  string
	args []string
	env  []string
}

func (l *lab) compose(args ...string) (string, error) {
	cmd := exec.Command("docker", append(append([]string{"compose"}, l.args...), args...)...)
	cmd.Dir = l.root
	cmd.Env = append(os.Environ(), l.env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func (l *lab) mustCompose(args ...string) string {
	l.t.Helper()
	out, err := l.compose(args...)
	if err != nil {
		l.t.Fatalf("docker compose %v: %v\n%s", args, err, out)
	}
	return out
}

// exec runs a shell command in a service's container.
func (l *lab) exec(service, script string) (string, error) {
	return l.compose("exec", "-T", service, "sh", "-c", script)
}

func docker(args ...string) (string, error) {
	out, err := exec.Command("docker", args...).CombinedOutput()
	return string(out), err
}

type answer struct {
	code int
	hdr  http.Header
	body []byte
}

func fetch(t *testing.T, method, addr, host, path, auth string, body any) answer {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, "http://"+addr+path, rd)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if auth != "" {
		req.Header.Set("Authorization", "Bearer "+auth)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return answer{res.StatusCode, res.Header, b}
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// sessionToken is the session token of a login answer.
func sessionToken(a answer) string {
	var login struct {
		SessionToken string `json:"sessionToken"`
	}
	if a.code != 200 || json.Unmarshal(a.body, &login) != nil || !strings.HasPrefix(login.SessionToken, "cls_") {
		return ""
	}
	return login.SessionToken
}

func TestWebLab(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "bin/linux-amd64/claudam-agent")); err != nil {
		t.Fatal("run `make agent` first: the claudam-control image carries bin/linux-amd64/claudam-agent")
	}
	apiAddr, webAddr, httpsAddr, httpAddr, devAddr, userAddr = freeAddr(t), freeAddr(t), freeAddr(t), freeAddr(t), freeAddr(t), freeAddr(t)
	webHost = "claudam.localhost:" + port(webAddr)
	userHost = "user.localhost:" + port(userAddr)
	devHost = "dev.localhost:" + port(devAddr)

	tmp := t.TempDir()
	for _, d := range []string{"keys", "backups", "recordings", "data/postgres"} {
		if err := os.MkdirAll(filepath.Join(tmp, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	pw := randomHex(24)
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(tmp, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("db_password", pw)
	write("db_url", "postgres://claudam:"+pw+"@db:5432/claudam?sslmode=disable")
	// The names claudam-control knows (03 §4.1): local are the API port as
	// this test calls it and 127.0.0.1:7080 (the dev server's forwarding,
	// 11 §8.1); public are the web container's address and the names the
	// host's Caddy serves (hostweb_test.go, move_test.go).
	hosts := fmt.Sprintf(`      CLAUDAM_LOCAL_HOSTS: %s,127.0.0.1:7080,localhost:7080
      CLAUDAM_PUBLIC_HOSTS: %s,%s,%s
      CLAUDAM_USER_ORIGIN: http://%s`, apiAddr, webHost, domain, adminDomain, userHost)
	// claudam-control also publishes 443 and 80 of its network namespace,
	// where the host's Caddy runs (hostweb_test.go), and carries its names as
	// aliases for Pebble's TLS-ALPN validation.
	write("override.yaml", fmt.Sprintf(`services:
  db:
    volumes: !override
      - %[1]s/data/postgres:/var/lib/postgresql/data
  claudam-control:
    ports: !override
      - "%[2]s:7080"
      - "%[4]s:443"
      - "%[7]s:80"
    networks: !override
      default:
        aliases: [%[6]s, admin.%[6]s]
      backend: {}
    environment:
%[5]s
      CLAUDAM_BACKUP_SCHEDULE: "0,14"
      CLAUDAM_SERVICE_DOMAIN: %[6]s
    volumes: !override
      - %[1]s/keys:/keys
      - %[1]s/backups:/backups
      - %[1]s/recordings:/recordings
  web:
    ports: !override
      - "%[3]s:8080"
      - "%[8]s:8081"
secrets:
  db_password:
    file: %[1]s/db_password
  db_url:
    file: %[1]s/db_url
`, tmp, apiAddr, webAddr, httpsAddr, hosts, domain, httpAddr, userAddr))

	l := &lab{t: t, root: root, tmp: tmp,
		args: []string{"-p", project, "-f", "deploy/compose.yaml", "-f", filepath.Join(tmp, "override.yaml")},
		env:  []string{"CLAUDAM_VERSION=" + version}}
	t.Cleanup(func() {
		if t.Failed() {
			// The lab's claudam-control prints its backup recovery key once on
			// the first start; it stays out of the test output.
			out, _ := l.compose("logs", "--no-color", "--tail", "60")
			t.Log(regexp.MustCompile(`AGE-SECRET-KEY-[0-9A-Z]+`).ReplaceAllString(out, "AGE-SECRET-KEY-…"))
		}
		if out, err := l.compose("down", "-v", "--remove-orphans"); err != nil {
			t.Logf("down: %v\n%s", err, out)
		}
	})
	l.mustCompose("up", "-d", "--build", "--wait", "--wait-timeout", "300")

	// claudam-control fills the empty key directory on its first start.
	var admin string
	deadline := time.Now().Add(90 * time.Second)
	for {
		b, err := os.ReadFile(filepath.Join(tmp, "keys", "admin.token"))
		if err == nil && len(bytes.TrimSpace(b)) >= 32 {
			admin = string(bytes.TrimSpace(b))
			// It listens only a while after the token is there.
			if res, err := http.Get("http://" + apiAddr + "/"); err == nil {
				_ = res.Body.Close()
				if fetch(t, "GET", apiAddr, apiAddr, "/api/v1/status", admin, nil).code == 200 {
					break
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("claudam-control did not come up")
		}
		time.Sleep(time.Second)
	}
	op := &operator{admin: admin}
	op.setCredential(t)
	// Early: claudam-control reads its service routes once a minute.
	tn := startTenant(t, l)

	t.Run("static headers", func(t *testing.T) {
		index := fetch(t, "GET", webAddr, webHost, "/", "", nil)
		js := regexp.MustCompile(`/assets/[^"]+\.js`).Find(index.body)
		if js == nil {
			t.Fatalf("no script in index.html: %s", index.body)
		}
		for _, c := range []struct {
			path, cache string
			code        int
		}{
			{"/", "no-cache", 200},
			{"/tenants/aB3xQ9", "no-cache", 200}, // falls back to index.html
			{string(js), "public, max-age=31536000, immutable", 200},
			{"/assets/missing-0000.js", "no-store", 404},
		} {
			a := fetch(t, "GET", webAddr, webHost, c.path, "", nil)
			if a.code != c.code || a.hdr.Get("Cache-Control") != c.cache {
				t.Errorf("%s: %d %q", c.path, a.code, a.hdr.Get("Cache-Control"))
			}
			for k, v := range staticHeaders {
				if got := a.hdr.Get(k); got != v {
					t.Errorf("%s: %s = %q", c.path, k, got)
				}
			}
			// Plain HTTP on this computer: no HSTS.
			if a.hdr.Get("Strict-Transport-Security") != "" {
				t.Errorf("%s: HSTS over plain HTTP", c.path)
			}
			if c.code == 200 && c.cache == "no-cache" && !bytes.Equal(a.body, index.body) {
				t.Errorf("%s is not index.html", c.path)
			}
		}
	})

	var session string
	t.Run("api through web keeps the Host header", func(t *testing.T) {
		// claudam-control answers 401, not 403: it saw claudam.localhost:<port>.
		a := fetch(t, "GET", webAddr, webHost, "/api/v1/status", "", nil)
		if a.code != 401 || a.hdr.Get("Cache-Control") != "no-store" || a.hdr.Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("unauthenticated: %d %v", a.code, a.hdr)
		}
		// A Host it does not allow is refused by claudam-control itself.
		a = fetch(t, "GET", webAddr, "evil.localhost:"+port(webAddr), "/api/v1/status", admin, nil)
		if a.code != 403 || !strings.Contains(string(a.body), "Forbidden") {
			t.Fatalf("foreign Host through web: %d %s", a.code, a.body)
		}
		// 03 §4.1: the admin token is no good on a public name.
		if a = fetch(t, "GET", webAddr, webHost, "/api/v1/status", admin, nil); a.code != 401 {
			t.Errorf("admin token on the public name: %d %s", a.code, a.body)
		}
		// 03 §4.9: password and one-time code, on the public name only.
		a = fetch(t, "POST", webAddr, webHost, "/api/v1/session", "", map[string]string{"password": op.password, "code": op.code(t), "label": "weblab"})
		if session = sessionToken(a); session == "" || !strings.Contains(string(a.body), `"scope":"operate"`) || !strings.Contains(string(a.body), `"auth":"password"`) {
			t.Fatalf("login through web: %d %s", a.code, a.body)
		}
		if a = fetch(t, "POST", apiAddr, apiAddr, "/api/v1/session", "", map[string]string{"password": op.password, "code": op.code(t)}); a.code != 403 || refusedBy(a) != "PublicHostOnly" {
			t.Errorf("login on the local name: %d %s", a.code, a.body)
		}
		// Read sessions: the admin token, on the local name only.
		a = fetch(t, "POST", apiAddr, apiAddr, "/api/v1/session/read", admin, map[string]string{"label": "weblab-read"})
		read := sessionToken(a)
		if read == "" || !strings.Contains(string(a.body), `"scope":"read"`) || !strings.Contains(string(a.body), `"auth":"token"`) {
			t.Errorf("session/read on the local name: %d %s", a.code, a.body)
		}
		if a = fetch(t, "POST", webAddr, webHost, "/api/v1/session/read", admin, map[string]string{"label": "x"}); a.code != 401 {
			t.Errorf("session/read on the public name: %d %s", a.code, a.body)
		}
		if a = fetch(t, "GET", webAddr, webHost, "/api/v1/status/brief", read, nil); a.code != 200 {
			t.Errorf("read session through web: %d %s", a.code, a.body)
		}
		a = fetch(t, "GET", webAddr, webHost, "/api/v1/status/brief", session, nil)
		if a.code != 200 || !strings.Contains(string(a.body), `"version":"`+version+`"`) {
			t.Fatalf("status/brief through web: %d %s", a.code, a.body)
		}
	})

	t.Run("access log has no tokens", func(t *testing.T) {
		out := l.mustCompose("logs", "--no-color", "web")
		if !strings.Contains(out, "/api/v1/status/brief") {
			t.Fatalf("no access log:\n%s", out)
		}
		for _, tok := range []string{admin, session, op.password} {
			if tok != "" && strings.Contains(out, tok) {
				t.Fatal("a token or the password is in the web access log")
			}
		}
	})

	t.Run("user portal", func(t *testing.T) { composePortal(t, l, admin, session) })

	t.Run("networks", func(t *testing.T) {
		dbIP, err := docker("inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}} {{end}}", project+"-db-1")
		if err != nil || strings.TrimSpace(dbIP) == "" {
			t.Fatalf("db address: %v %s", err, dbIP)
		}
		dbIP = strings.Fields(dbIP)[0]
		for _, c := range []struct {
			service, target string
			reach           bool
		}{
			{"web", "claudam-control 7080", true},
			{"web", "db 5432", false},
			{"web", dbIP + " 5432", false},
			{"claudam-control", "db 5432", true},
			{"claudam-control", "1.1.1.1 443", true}, // hosts, proxies, storage
		} {
			_, err := l.exec(c.service, "nc -z -w 3 "+c.target)
			if (err == nil) != c.reach {
				t.Errorf("%s -> %s: reachable=%v, want %v", c.service, c.target, err == nil, c.reach)
			}
		}
		// Docker Desktop gives a container that publishes a port a way out
		// (11 §9 item 3); recorded, not asserted.
		_, err = l.exec("web", "nc -z -w 3 1.1.1.1 443")
		t.Logf("web -> 1.1.1.1:443 reachable=%v", err == nil)
	})

	t.Run("web container", func(t *testing.T) {
		if out, err := l.exec("web", "id -u"); err != nil || strings.TrimSpace(out) != "10002" {
			t.Errorf("web runs as %q (%v)", out, err)
		}
		if _, err := l.exec("web", "touch /srv/x"); err == nil {
			t.Error("web file system is writable")
		}
	})

	t.Run("dev server", func(t *testing.T) { devServer(t, root, tmp, op) })

	// WEBLAB_HOLD=10m keeps the lab up after the checks, for a look in a
	// browser at http://claudam.localhost:<web port> (its key directory is
	// in the logged temporary directory and goes with it).
	if hold := os.Getenv("WEBLAB_HOLD"); hold != "" {
		d, err := time.ParseDuration(hold)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("holding for %s at http://%s; key directory %s", d, webHost, filepath.Join(tmp, "keys"))
		time.Sleep(d)
	}

	// After everything that needs claudam-control: the services' part stops
	// it at its end.
	t.Run("host web", func(t *testing.T) { hostWeb(t, l, admin, op, tn) })

	t.Run("images", func(t *testing.T) {
		// 06 M9 "分开": no page in claudam-control's image, no npm code in web's.
		out, err := docker("run", "--rm", "--user", "0", "--entrypoint", "sh", "claudam-control:"+version, "-c",
			`find / -xdev \( -name 'index.html' -o -name 'index-*.js' -o -name '*.tsx' -o -name node_modules \) 2>/dev/null`)
		if err != nil || strings.TrimSpace(out) != "" {
			t.Errorf("claudam-control image: %v %s", err, out)
		}
		out, err = docker("run", "--rm", "--user", "0", "--entrypoint", "sh", "claudam-web:"+version, "-c",
			`find / -xdev \( -name node_modules -o -name '*.tsx' -o -name package.json -o -name 'pnpm-*' \) 2>/dev/null; ls /srv`)
		if err != nil || strings.TrimSpace(out) != "admin\nportal" {
			t.Errorf("web image: %v %q", err, out)
		}
	})
}
