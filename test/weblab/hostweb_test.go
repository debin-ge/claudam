//go:build weblab

package weblab

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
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

const (
	// domain is the host's web admin domain in the lab (a placeholder,
	// CLAUDE.md "真机").
	domain = "claudam.example"
	// adminDomain is the web admin's name after the move (11 §2.4).
	adminDomain = "admin." + domain
	// The images the host's Caddy is checked with: the web image's Caddy
	// (the release package ships the same version, 08 §2.17), and Pebble.
	caddyImage  = "caddy:2-alpine@sha256:003a97808e781aa9f7e75cc2f43d34d461099031faf5e20faefb9f61126836f0"
	pebbleImage = "ghcr.io/letsencrypt/pebble:2.10.3@sha256:0c81f05db371f436c97fb894bd6d2ab8fc9c8e2ce40f8bef8a8e15941bcd75ef"
	hsts        = "max-age=31536000"
)

// pebbleConfig is Pebble's own test configuration with the TLS-ALPN-01
// validation on 443, where the host's Caddy listens.
const pebbleConfig = `{"pebble": {
  "listenAddress": "0.0.0.0:14000",
  "managementListenAddress": "0.0.0.0:15000",
  "certificate": "test/certs/localhost/cert.pem",
  "privateKey": "test/certs/localhost/key.pem",
  "httpPort": 5002,
  "tlsPort": 443,
  "ocspResponderURL": "",
  "externalAccountBindingRequired": false,
  "domainBlocklist": ["blocked-domain.example"],
  "retryAfter": {"authz": 3, "order": 5},
  "keyAlgorithm": "ecdsa",
  "profiles": {"default": {"description": "weblab", "validityPeriod": 7776000}}
}}`

// runHostWeb starts Caddy as claudam-web runs it on the host: not root,
// nothing but its state writable, no capabilities. CLAUDAM_ACME_CA and
// SSL_CERT_FILE point it at Pebble; nothing else differs from the host.
// webAdmin is the web admin's name; extra are more docker arguments
// (services_test.go).
func runHostWeb(t *testing.T, dir, webAdmin string, extra ...string) {
	t.Helper()
	args := append([]string{"run", "-d", "--name", project + "-hostweb", "--network", "container:" + project + "-claudam-control-1",
		"--user", "10002:10002", "--read-only",
		"--cap-drop", "ALL", "--security-opt", "no-new-privileges",
		"-e", "CLAUDAM_PUBLIC_HOSTS=" + webAdmin,
		"-e", "CLAUDAM_ACME_CA=https://pebble:14000/dir",
		"-e", "SSL_CERT_FILE=/pebble/minica.pem",
		"-e", "XDG_DATA_HOME=/var/lib/claudam-web", "-e", "XDG_CONFIG_HOME=/var/lib/claudam-web",
		"-v", filepath.Join(dir, "state") + ":/var/lib/claudam-web",
		"-v", filepath.Join(dir, "host") + ":/opt/claudam/current/host:ro",
		"-v", filepath.Join(dir, "web") + ":/opt/claudam/current/web:ro",
		"-v", filepath.Join(dir, "portal") + ":/opt/claudam/current/portal:ro",
		"-v", filepath.Join(dir, "pebble", "minica.pem") + ":/pebble/minica.pem:ro"}, extra...)
	args = append(args, "--entrypoint", "caddy", caddyImage,
		"run", "--config", "/opt/claudam/current/host/Caddyfile", "--adapter", "caddyfile")
	if out, err := docker(args...); err != nil {
		t.Fatalf("host web: %v %s", err, out)
	}
}

// hostWeb runs deploy/host/Caddyfile with the shared site.caddy, laid out as
// in the release package (/opt/claudam/current/host/, .../web/), in the
// lab's claudam-control network namespace: 127.0.0.1:7080 is claudam-control
// as on the host (11 §2.1, 09 §13.1). The certificate comes from Pebble by
// TLS-ALPN-01. 06 M12 "Caddy" and "来源地址".
func hostWeb(t *testing.T, l *lab, admin string, op *operator, tn *tenant) {
	dir := filepath.Join(l.tmp, "hostweb")
	for _, d := range []string{"host", "pebble", "state"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Caddy's own state, writable for its user; kept when the services test
	// starts it again.
	if err := os.Chmod(filepath.Join(dir, "state"), 0o777); err != nil { //nolint:gosec // a temporary directory
		t.Fatal(err)
	}
	for src, dst := range map[string]string{"deploy/host/Caddyfile": "host/Caddyfile", "web/site.caddy": "host/site.caddy",
		"deploy/host/main-closed.caddy": "host/main-closed.caddy", "deploy/host/main-portal.caddy": "host/main-portal.caddy", "deploy/host/services.caddy": "host/services.caddy", "deploy/host/cloudflare-ips.caddy": "host/cloudflare-ips.caddy"} {
		b, err := os.ReadFile(filepath.Join(l.root, src))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, dst), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "pebble", "config.json"), []byte(pebbleConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	// The pages as built into the web image; Pebble's root for its own API.
	for _, c := range []struct{ image, src, dst string }{
		{"claudam-web:" + version, "/srv/admin", filepath.Join(dir, "web")},
		{"claudam-web:" + version, "/srv/portal", filepath.Join(dir, "portal")},
		{pebbleImage, "/test/certs/pebble.minica.pem", filepath.Join(dir, "pebble", "minica.pem")},
	} {
		id, err := docker("create", c.image)
		if err != nil {
			t.Fatalf("docker create %s: %v %s", c.image, err, id)
		}
		id = strings.TrimSpace(id)
		out, err := docker("cp", id+":"+c.src, c.dst)
		_, _ = docker("rm", id)
		if err != nil {
			t.Fatalf("docker cp %s: %v %s", c.src, err, out)
		}
	}

	pebble, hostweb := project+"-pebble", project+"-hostweb"
	t.Cleanup(func() {
		if t.Failed() {
			out, _ := docker("logs", "--tail", "40", hostweb)
			t.Logf("%s:\n%s", hostweb, out)
		}
		// Before the Compose network goes (cleanups run last-in first-out).
		_, _ = docker("rm", "-f", "-v", hostweb, pebble)
	})
	if out, err := docker("run", "-d", "--name", pebble, "--network", project+"_default", "--network-alias", "pebble",
		"-e", "PEBBLE_VA_NOSLEEP=1", "-v", filepath.Join(dir, "pebble", "config.json")+":/config.json:ro",
		pebbleImage, "-config", "/config.json"); err != nil {
		t.Fatalf("pebble: %v %s", err, out)
	}
	// Without /etc/claudam-web and CLAUDAM_SERVICE_DOMAIN: the work VM
	// services are off, and everything here is as before M13 (06 M13
	// "功能没打开").
	runHostWeb(t, dir, domain)

	// Pebble's root this run, from its management API.
	var roots *x509.CertPool
	deadline := time.Now().Add(60 * time.Second)
	for roots == nil {
		out, err := docker("exec", hostweb, "wget", "-q", "-O", "-", "--no-check-certificate", "https://pebble:15000/roots/0")
		if p, _ := pem.Decode([]byte(out)); err == nil && p != nil {
			if c, err := x509.ParseCertificate(p.Bytes); err == nil {
				roots = x509.NewCertPool()
				roots.AddCert(c)
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("Pebble's root: %v %s", err, out)
		}
		time.Sleep(time.Second)
	}

	dial := func(cfg *tls.Config) (*tls.Conn, error) {
		d := &net.Dialer{Timeout: 5 * time.Second}
		return tls.DialWithDialer(d, "tcp", httpsAddr, cfg)
	}
	// The certificate, issued by Pebble for the domain.
	deadline = time.Now().Add(90 * time.Second)
	for {
		c, err := dial(&tls.Config{ServerName: domain, RootCAs: roots})
		if err == nil {
			c.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no certificate from Pebble: %v", err)
		}
		time.Sleep(time.Second)
	}
	logs, _ := docker("logs", hostweb)
	if !strings.Contains(logs, `"challenge_type":"tls-alpn-01"`) || !strings.Contains(logs, "certificate obtained successfully") ||
		strings.Contains(logs, `"challenge_type":"http-01"`) {
		t.Errorf("issuance did not go by TLS-ALPN-01 only:\n%s", logs)
	}

	// A browser on the domain: SNI and Host are the domain, port 443.
	client := &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, httpsAddr)
		},
		TLSClientConfig:   &tls.Config{RootCAs: roots},
		ForceAttemptHTTP2: true,
	}}
	do := func(t *testing.T, method, host, path, auth string, hdr map[string]string, body any) answer {
		t.Helper()
		var rd io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rd = bytes.NewReader(b)
		}
		req, err := http.NewRequest(method, "https://"+domain+path, rd)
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
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s %s (Host %s): %v", method, path, host, err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		if res.ProtoMajor != 2 {
			t.Errorf("%s: %s, not HTTP/2", path, res.Proto)
		}
		if v := res.Header.Get("Alt-Svc"); v != "" {
			t.Errorf("%s: Alt-Svc %q offers HTTP/3", path, v)
		}
		return answer{res.StatusCode, res.Header, b}
	}

	t.Run("page", func(t *testing.T) {
		index := do(t, "GET", domain, "/", "", nil, nil)
		js := regexp.MustCompile(`/assets/[^"]+\.js`).Find(index.body)
		if js == nil {
			t.Fatalf("no script in index.html: %d %s", index.code, index.body)
		}
		for _, c := range []struct {
			path, cache string
			code        int
		}{
			{"/", "no-cache", 200},
			{"/tenants/aB3xQ9", "no-cache", 200},
			{string(js), "public, max-age=31536000, immutable", 200},
			{"/assets/missing-0000.js", "no-store", 404},
		} {
			a := do(t, "GET", domain, c.path, "", nil, nil)
			if a.code != c.code || a.hdr.Get("Cache-Control") != c.cache {
				t.Errorf("%s: %d %q", c.path, a.code, a.hdr.Get("Cache-Control"))
			}
			for k, v := range staticHeaders {
				if got := a.hdr.Get(k); got != v {
					t.Errorf("%s: %s = %q", c.path, k, got)
				}
			}
			if got := a.hdr.Values("Strict-Transport-Security"); len(got) != 1 || got[0] != hsts {
				t.Errorf("%s: HSTS %q", c.path, got)
			}
		}
	})

	var session string
	t.Run("api", func(t *testing.T) {
		// claudam-control's own answer, with HSTS added by Caddy.
		a := do(t, "GET", domain, "/api/v1/status", "", nil, nil)
		if a.code != 401 || a.hdr.Get("Cache-Control") != "no-store" || a.hdr.Get("Strict-Transport-Security") != hsts {
			t.Fatalf("unauthenticated: %d %v", a.code, a.hdr)
		}
		if a = do(t, "GET", domain, "/api/v1/status", admin, nil, nil); a.code != 401 {
			t.Errorf("admin token on the domain: %d %s", a.code, a.body)
		}
		a = do(t, "POST", domain, "/api/v1/session", "", nil, map[string]string{"password": op.password, "code": op.code(t), "label": "weblab-host"})
		if session = sessionToken(a); session == "" || a.hdr.Get("Strict-Transport-Security") != hsts {
			t.Fatalf("login on the domain: %d %s", a.code, a.body)
		}
		a = do(t, "GET", domain, "/api/v1/status/brief", session, nil, nil)
		if a.code != 200 || !strings.Contains(string(a.body), `"version":"`+version+`"`) ||
			a.hdr.Get("Strict-Transport-Security") != hsts || a.hdr.Get("Cache-Control") != "no-store" {
			t.Fatalf("status/brief on the domain: %d %v %s", a.code, a.hdr, a.body)
		}
	})

	t.Run("other names never reach claudam-control", func(t *testing.T) {
		backups := func() int {
			m, _ := filepath.Glob(filepath.Join(l.tmp, "backups", "claudam-backup-*.tar.age"))
			return len(m)
		}
		// The probe works: on the local name it makes a backup.
		before := backups()
		if a := fetch(t, "POST", apiAddr, apiAddr, "/api/v1/system/backup", admin, nil); a.code != 200 || backups() != before+1 {
			t.Fatalf("backup on the local name: %d %s", a.code, a.body)
		}
		before = backups()
		// Through the domain's TLS, with another Host: 421 from Caddy.
		for _, host := range []string{"127.0.0.1:7080", "localhost:7080", apiAddr, "www." + domain, "evil.example", "203.0.113.121"} {
			if a := do(t, "POST", host, "/api/v1/system/backup", admin, nil, nil); a.code != 421 {
				t.Errorf("Host %s: %d %s", host, a.code, a.body)
			}
		}
		if n := backups(); n != before {
			t.Errorf("a request with another Host made a backup (%d -> %d)", before, n)
		}
		// No SNI (as when opened by address) and another SNI: no handshake.
		for _, sni := range []string{"", "www." + domain, "203.0.113.121"} {
			c, err := dial(&tls.Config{ServerName: sni, InsecureSkipVerify: true}) //nolint:gosec // the handshake must fail
			if err == nil {
				c.Close()
				t.Errorf("SNI %q: handshake succeeded", sni)
			} else {
				t.Logf("SNI %q: %v", sni, err)
			}
		}
	})

	t.Run("TLS and HTTP versions", func(t *testing.T) {
		for _, c := range []struct {
			v  uint16
			ok bool
		}{{tls.VersionTLS10, false}, {tls.VersionTLS11, false}, {tls.VersionTLS12, true}, {tls.VersionTLS13, true}} {
			conn, err := dial(&tls.Config{ServerName: domain, RootCAs: roots, MinVersion: c.v, MaxVersion: c.v})
			if err == nil {
				conn.Close()
			}
			if (err == nil) != c.ok {
				t.Errorf("TLS %x: handshake ok=%v, want %v (%v)", c.v, err == nil, c.ok, err)
			} else if err != nil {
				t.Logf("TLS %x: %v", c.v, err)
			}
		}
		// Nothing on UDP 443 (HTTP/3) and nothing on 80 in the namespace.
		out, err := docker("exec", hostweb, "netstat", "-tuln")
		if err != nil {
			t.Fatalf("netstat: %v %s", err, out)
		}
		for _, line := range strings.Split(out, "\n") {
			f := strings.Fields(line)
			if len(f) < 4 {
				continue
			}
			if (strings.HasPrefix(f[0], "udp") && strings.HasSuffix(f[3], ":443")) || strings.HasSuffix(f[3], ":80") {
				t.Errorf("listening: %s", line)
			}
		}
	})

	t.Run("X-Forwarded-For from outside is not trusted", func(t *testing.T) {
		// Five wrong logins lock this source (03 §4.9); the event names the
		// source claudam-control took: the peer Caddy saw, not the header.
		const spoofed = "198.51.100.7"
		for range 5 {
			_ = do(t, "POST", domain, "/api/v1/session", "", map[string]string{"X-Forwarded-For": spoofed},
				map[string]string{"password": "wrong-" + randomHex(8), "code": "000000"})
		}
		a := fetch(t, "GET", apiAddr, apiAddr, "/api/v1/events?code=CP_LOGIN_FAILED&order=desc&limit=5", admin, nil)
		m := regexp.MustCompile(`"source":"([^"]*)"`).FindSubmatch(a.body)
		if a.code != 200 || m == nil {
			t.Fatalf("CP_LOGIN_FAILED: %d %s", a.code, a.body)
		}
		if src := string(m[1]); src == spoofed || src == "local" || src == "" || strings.HasPrefix(src, "127.") || strings.Contains(src, spoofed) {
			t.Errorf("source %q", src)
		} else {
			t.Logf("source %s", src)
		}
	})

	t.Run("access log has no tokens", func(t *testing.T) {
		out, _ := docker("logs", hostweb)
		if !strings.Contains(out, "/api/v1/status/brief") {
			t.Fatalf("no access log:\n%s", out)
		}
		for _, tok := range []string{admin, session, op.password} {
			if tok != "" && strings.Contains(out, tok) {
				t.Fatal("a token or the password is in the host web's access log")
			}
		}
	})
	// Last: it starts Caddy again with the services on and ends without
	// claudam-control.
	t.Run("services", func(t *testing.T) { services(t, l, tn, dir, roots, do) })
}
