//go:build weblab

package weblab

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The tenant of the services test: aB3xQ9 with seven ports open.
//
//	3456  http   what most services are
//	3458  https  a certificate of its own making
//	3459  http   also over plain HTTP
//	3460  h2c    gRPC
//	3461  http   nothing listens there
//	3463  h2c    declared so, but the service only speaks HTTP/1.1
//	3464  http   marked as a Meridian, with one key
const (
	tenantName = "ab3xq9"
	callerIP   = "192.0.2.77" // the caller Cloudflare reports
	// quiet is longer than the 60 s Caddy allows a read or a write unless
	// told otherwise (07 §2.35, V12).
	quiet = 65 * time.Second
)

type tenant struct{ name, ip, bin, key string }

// startTenant runs the tenant's services at an address of the lab's network,
// where the group's gateway is on the host, and gives claudam-control the
// tenant.
func startTenant(t *testing.T, l *lab) *tenant {
	t.Helper()
	arch, err := docker("version", "-f", "{{.Server.Arch}}")
	if err != nil {
		t.Fatalf("docker version: %v %s", err, arch)
	}
	tn := &tenant{name: project + "-tenant", bin: filepath.Join(l.tmp, "upstream")}
	b := exec.Command("go", "build", "-tags", "weblab", "-o", tn.bin, "./test/weblab/upstream")
	b.Dir = l.root
	b.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+strings.TrimSpace(arch))
	if out, err := b.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	t.Cleanup(func() { _, _ = docker("rm", "-f", "-v", tn.name) })
	if out, err := docker("run", "-d", "--name", tn.name, "--network", project+"_default",
		"-v", tn.bin+":/upstream:ro", "--entrypoint", "/upstream", caddyImage, "serve"); err != nil {
		t.Fatalf("tenant: %v %s", err, out)
	}
	ip, err := docker("inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", tn.name)
	if tn.ip = strings.TrimSpace(ip); err != nil || net.ParseIP(tn.ip) == nil {
		t.Fatalf("tenant address: %v %s", err, ip)
	}
	tn.key = "cm_" + randomHex(16) + "abcdefghijk"
	digest := sha256.Sum256([]byte(tn.key))
	sql := fmt.Sprintf(`INSERT INTO hosts (name, host_number, address, phase) VALUES ('pve01', 1, '203.0.113.121', 'Registered');
INSERT INTO resources (host, kind, name, generation, spec, spec_bytes, spec_digest, delivered_generation)
  VALUES ('pve01', 'Tenant', 'aB3xQ9', 1, '{"state":"Present","gateway":{"egressAddress":"%s/24"}}', '{}', 'sha256:0', 1);
INSERT INTO tenants (id, host, slot, phase, delivered_at, service_ports) VALUES ('aB3xQ9', 'pve01', 7, 'Ready', now(), '[
  {"port":3456,"protocol":"http","plainHttp":false,"note":""}, {"port":3458,"protocol":"https","plainHttp":false,"note":""},
  {"port":3459,"protocol":"http","plainHttp":true,"note":""}, {"port":3460,"protocol":"h2c","plainHttp":false,"note":""},
  {"port":3461,"protocol":"http","plainHttp":false,"note":""}, {"port":3463,"protocol":"h2c","plainHttp":false,"note":""},
  {"port":3464,"protocol":"http","plainHttp":false,"note":"","meridian":true}]');
INSERT INTO meridian_keys (id, tenant_id, name, suffix, digest, key_ct, key_nonce, key_id, created_at)
  VALUES ('mk_1', 'aB3xQ9', 'k', 'hijk', '\x%s', '', '', '', now());`, tn.ip, hex.EncodeToString(digest[:]))
	c := exec.Command("docker", "exec", "-i", project+"-db-1", "psql", "-U", "claudam", "-d", "claudam", "-v", "ON_ERROR_STOP=1", "-1")
	c.Stdin = strings.NewReader(sql)
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("psql: %v\n%s", err, out)
	}
	return tn
}

// in runs the client inside a container of the lab.
func (tn *tenant) in(t *testing.T, container string, args ...string) (code int, hdr http.Header, body, errText string) {
	t.Helper()
	out, err := exec.Command("docker", append([]string{"exec", container, "/upstream", "get"}, args...)...).Output()
	var v struct {
		Code   int
		Header http.Header
		Body   string
		Error  string
	}
	if err != nil || json.Unmarshal(out, &v) != nil {
		t.Fatalf("%v: %v %s", args, err, out)
	}
	return v.Code, v.Header, v.Body, v.Error
}

// issue signs a certificate into dir/<name>.crt and .key.
func issue(t *testing.T, dir, name string, parent *x509.Certificate, pkey *ecdsa.PrivateKey, mod func(*x509.Certificate)) (*x509.Certificate, *ecdsa.PrivateKey) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	c := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: "weblab " + name}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, BasicConstraintsValid: true}
	mod(c)
	if parent == nil {
		parent, pkey = c, key
	}
	der, err := x509.CreateCertificate(rand.Reader, c, parent, &key.PublicKey, pkey)
	if err != nil {
		t.Fatal(err)
	}
	kb, _ := x509.MarshalPKCS8PrivateKey(key)
	for ext, b := range map[string]*pem.Block{".crt": {Type: "CERTIFICATE", Bytes: der}, ".key": {Type: "PRIVATE KEY", Bytes: kb}} {
		if err := os.WriteFile(filepath.Join(dir, name+ext), pem.EncodeToMemory(b), 0o644); err != nil { //nolint:gosec // read by the container's user
			t.Fatal(err)
		}
	}
	out, _ := x509.ParseCertificate(der)
	return out, key
}

type echo struct {
	Method, Proto, Host, URI string
	TLS                      bool
	Header                   http.Header
}

type reply struct {
	code int
	hdr  http.Header
	body string
	err  error
}

func (r reply) echo() (e echo) { _ = json.Unmarshal([]byte(r.body), &e); return e }
func (r reply) String() string {
	return fmt.Sprintf("%d %q %.300s %v", r.code, r.hdr.Get("X-Claudam-Error"), r.body, r.err)
}

// services is the host's Caddy with the work VM services on (06 M13
// "Caddy：443", "Caddy：80"): deploy/host/services.caddy between a client that
// connects as Cloudflare does, the real claudam-control and a tenant's
// services. admin makes a request to the web admin's own site.
func services(t *testing.T, l *lab, tn *tenant, dir string, roots *x509.CertPool,
	admin func(t *testing.T, method, host, path, auth string, hdr map[string]string, body any) answer) {
	hostweb := project + "-hostweb"
	etc := filepath.Join(dir, "etc")
	certs := filepath.Join(dir, "certs")
	for _, d := range []string{etc, certs} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	ca := func(c *x509.Certificate) { c.IsCA, c.KeyUsage = true, x509.KeyUsageCertSign }
	client := func(c *x509.Certificate) { c.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth} }
	origin, okey := issue(t, certs, "origin-ca", nil, nil, ca)
	issue(t, etc, "service-origin", origin, okey, func(c *x509.Certificate) {
		c.DNSNames, c.ExtKeyUsage = []string{"*." + domain}, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	})
	pull, pkey := issue(t, etc, "service-origin-pull-ca", nil, nil, ca)
	issue(t, certs, "pull", pull, pkey, client)
	foreign, fkey := issue(t, certs, "foreign-ca", nil, nil, ca)
	issue(t, certs, "foreign", foreign, fkey, client)
	if err := os.WriteFile(filepath.Join(etc, "services.caddy"), []byte("import /opt/claudam/current/host/services.caddy\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// One more address counts as Cloudflare's: the tenant container's, from
	// which the lab asks on 80. This test itself comes from outside them.
	ranges := filepath.Join(dir, "host", "cloudflare-ips.caddy")
	b, err := os.ReadFile(ranges)
	if err != nil || bytes.Count(b, []byte("not remote_ip ")) != 1 {
		t.Fatalf("%v %s", err, b)
	}
	if err := os.WriteFile(ranges, bytes.Replace(b, []byte("not remote_ip "), []byte("not remote_ip "+tn.ip+"/32 "), 1), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := docker("rm", "-f", "-v", hostweb); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	extra := []string{"-e", "CLAUDAM_SERVICE_DOMAIN=" + domain, "-v", etc + ":/etc/claudam-web:ro",
		"-v", etc + "/service-origin-pull-ca.crt:/run/claudam-route/ca.pem:ro", "-v", certs + ":/certs:ro", "-v", tn.bin + ":/upstream:ro"}
	runHostWeb(t, dir, domain, extra...)

	pool := x509.NewCertPool()
	pool.AddCert(origin)
	tlsConfig := func(cert string) *tls.Config {
		c := &tls.Config{RootCAs: pool}
		if cert != "" {
			kp, err := tls.LoadX509KeyPair(filepath.Join(certs, cert+".crt"), filepath.Join(certs, cert+".key"))
			if err != nil {
				t.Fatal(err)
			}
			// Sent whatever CAs the server names.
			c.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return &kp, nil }
		}
		return c
	}
	edge := func(h2 bool, cert string) *http.Client {
		p := new(http.Protocols)
		p.SetHTTP1(!h2)
		p.SetHTTP2(h2)
		return &http.Client{Timeout: 100 * time.Second, Transport: &http.Transport{Proxy: nil, Protocols: p, DisableCompression: true, TLSClientConfig: tlsConfig(cert),
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, httpsAddr)
			}}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	h1, h2 := edge(false, "pull"), edge(true, "pull")
	clients := map[string]*http.Client{"HTTP/1.1": h1, "HTTP/2.0": h2}
	name := func(port string) string { return tenantName + port + "." + domain }
	do := func(c *http.Client, method, url string, hdr map[string]string, body io.Reader) reply {
		req, err := http.NewRequest(method, url, body)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("CF-Connecting-IP", callerIP)
		for k, v := range hdr {
			if k == "Host" {
				req.Host = v
			}
			req.Header.Set(k, v)
		}
		res, err := c.Do(req)
		if err != nil {
			return reply{err: err}
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		return reply{res.StatusCode, res.Header, string(b), err}
	}
	ask := func(c *http.Client, port, path string) reply {
		return do(c, "GET", "https://"+name(port)+path, nil, nil)
	}
	platform := func(t *testing.T, what string, r reply, code int, errCode string) {
		t.Helper()
		var v struct {
			Error struct{ Type, Code, Message string }
		}
		if r.code != code || r.hdr.Get("X-Claudam-Error") != errCode || json.Unmarshal([]byte(r.body), &v) != nil || v.Error.Type != "claudam" || v.Error.Code != errCode ||
			r.hdr.Get("Content-Type") != "application/json" || r.hdr.Get("Cloudflare-CDN-Cache-Control") != "no-store" || strings.Contains(r.body, tn.ip) {
			t.Errorf("%s: %s %v", what, r, r.hdr)
		}
	}

	// claudam-control has read the tenant by now or does within a minute.
	deadline := time.Now().Add(75 * time.Second)
	for r := ask(h2, "3456", "/echo"); r.code != 200; r = ask(h2, "3456", "/echo") {
		if time.Now().After(deadline) {
			t.Fatalf("the service does not answer: %s", r)
		}
		time.Sleep(500 * time.Millisecond)
	}

	t.Run("the web admin is as before", func(t *testing.T) {
		if a := admin(t, "GET", domain, "/", "", nil, nil); a.code != 200 || a.hdr.Get("Strict-Transport-Security") != hsts || a.hdr.Get("Content-Security-Policy") != staticHeaders["Content-Security-Policy"] {
			t.Errorf("%d %v", a.code, a.hdr)
		}
		// Its own certificate from the ACME CA, no client certificate asked.
		c, err := tls.Dial("tcp", httpsAddr, &tls.Config{ServerName: domain, RootCAs: roots, GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			t.Error("the web admin asks for a client certificate")
			return &tls.Certificate{}, nil
		}})
		if err != nil {
			t.Fatal(err)
		}
		c.Close()
		if a := admin(t, "GET", domain, "/internal/service-route", "", map[string]string{"X-Claudam-Service-Host": name("3456"), "X-Claudam-Service-Scheme": "https"}, nil); a.hdr.Get("X-Claudam-Upstream") != "" {
			t.Errorf("/internal/ is reachable from outside: %d %v", a.code, a.hdr)
		}
		if a := admin(t, "GET", name("3456"), "/echo", "", nil, nil); a.code != 421 {
			t.Errorf("a service's Host on the web admin's name: %d", a.code)
		}
	})

	t.Run("who may connect to 443", func(t *testing.T) {
		for _, cert := range []string{"", "foreign"} {
			if r := ask(edge(false, cert), "3456", "/echo"); r.err == nil {
				t.Errorf("certificate %q: %s", cert, r)
			} else {
				t.Logf("certificate %q: %v", cert, r.err)
			}
		}
		for _, host := range []string{domain, name("3459"), "127.0.0.1:7080"} {
			if r := do(h1, "GET", "https://"+name("3456")+"/api/v1/status", map[string]string{"Host": host}, nil); r.code != 421 {
				t.Errorf("SNI of a service, Host %s: %s", host, r)
			}
		}
	})

	t.Run("protocols", func(t *testing.T) {
		for proto, c := range clients {
			for port, want := range map[string]echo{"3456": {Proto: "HTTP/1.1"}, "3458": {TLS: true}, "3460": {Proto: "HTTP/2.0"}} {
				r := ask(c, port, "/echo?a=1&b=%2F")
				e := r.echo()
				if r.code != 200 || e.TLS != want.TLS || (want.Proto != "" && e.Proto != want.Proto) || e.URI != "/echo?a=1&b=%2F" || e.Host != name(port) {
					t.Errorf("%s to %s: %s", proto, port, r)
				}
			}
			for _, m := range []string{"POST", "PUT", "DELETE", "PATCH", "OPTIONS"} {
				if r := do(c, m, "https://"+name("3456")+"/echo", nil, strings.NewReader("x")); r.code != 200 || r.echo().Method != m {
					t.Errorf("%s %s: %s", proto, m, r)
				}
			}
			const size = 100 << 20
			h := sha256.New()
			r := do(c, "POST", "https://"+name("3456")+"/upload", nil, io.TeeReader(io.LimitReader(rand.Reader, size), h))
			if want := fmt.Sprintf("%d %s <nil>", size, hex.EncodeToString(h.Sum(nil))); r.body != want {
				t.Errorf("%s upload: %s", proto, r)
			}
			// Every event arrives when it is sent.
			res, err := c.Get("https://" + name("3456") + "/sse?n=10&every=100ms")
			if err != nil {
				t.Fatal(err)
			}
			n := 0
			for sc := bufio.NewScanner(res.Body); sc.Scan(); {
				var i, us int64
				if m, _ := fmt.Sscanf(sc.Text(), "data: %d %d", &i, &us); m == 2 {
					n++
				}
				if n == 1 && i == 0 && us > 0 && time.Since(time.UnixMicro(us)) > 700*time.Millisecond {
					t.Errorf("%s: the first event waited for the others", proto)
				}
			}
			res.Body.Close()
			if n != 10 {
				t.Errorf("%s: %d events", proto, n)
			}
		}
	})

	t.Run("WebSocket", func(t *testing.T) {
		for _, port := range []string{"3456", "3458", "3460"} {
			cfg := tlsConfig("pull")
			cfg.ServerName = name(port)
			c, err := tls.Dial("tcp", httpsAddr, cfg)
			if err != nil {
				t.Fatal(err)
			}
			_ = c.SetDeadline(time.Now().Add(20 * time.Second))
			fmt.Fprintf(c, "GET /ws HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n", name(port))
			br := bufio.NewReader(c)
			res, err := http.ReadResponse(br, nil)
			if err != nil || res.StatusCode != 101 || res.Header.Get("Sec-WebSocket-Accept") != "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=" {
				t.Errorf("%s: %v %+v", port, err, res)
				c.Close()
				continue
			}
			big := make([]byte, 1<<20)
			_, _ = rand.Read(big)
			go func() { _, _ = c.Write(big) }()
			back := make([]byte, len(big))
			if _, err := io.ReadFull(br, back); err != nil || !bytes.Equal(back, big) {
				t.Errorf("%s: 1 MiB did not come back: %v", port, err)
			}
			c.Close()
		}
	})

	t.Run("headers", func(t *testing.T) {
		sent := map[string]string{"Authorization": "Bearer sk-lab-1", "Cookie": "a=1; b=2", "X-Api-Key": "k-1", "Origin": "https://app.example", "User-Agent": "lab/1",
			"X-Forwarded-For": "192.0.2.66", "X-Forwarded-Proto": "gopher", "X-Forwarded-Host": "evil.example",
			"X-Claudam-Upstream": "203.0.113.9:22", "X-Claudam-Proto": "https", "X-Claudam-Service-Host": "zzzzzz3456." + domain, "X-Claudam-Else": "1"}
		e := do(h2, "GET", "https://"+name("3456")+"/echo", sent, nil).echo()
		for _, k := range []string{"Authorization", "Cookie", "X-Api-Key", "Origin", "User-Agent"} {
			if e.Header.Get(k) != sent[k] {
				t.Errorf("%s reaches the service as %q", k, e.Header.Get(k))
			}
		}
		for k, want := range map[string]string{"X-Forwarded-For": callerIP, "X-Forwarded-Proto": "https", "X-Forwarded-Host": name("3456")} {
			if v := e.Header[k]; len(v) != 1 || v[0] != want {
				t.Errorf("%s: %q, want %q", k, v, want)
			}
		}
		for k := range e.Header {
			if strings.HasPrefix(k, "X-Claudam-") {
				t.Errorf("the service sees %s", k)
			}
		}
		r := ask(h2, "3456", "/spoof")
		if r.code != http.StatusTeapot || r.hdr.Get("X-Claudam-Error") != "" || r.hdr.Get("X-Claudam-Upstream") != "" || r.hdr.Get("Cache-Control") != "public, max-age=60" {
			t.Errorf("the service's headers: %s %v", r, r.hdr)
		}
		if v := r.hdr.Values("Cloudflare-CDN-Cache-Control"); len(v) != 1 || v[0] != "no-store" {
			t.Errorf("Cloudflare-CDN-Cache-Control %q", v)
		}
		if r.hdr.Get("Strict-Transport-Security") != "" || r.hdr.Get("Content-Security-Policy") != "" {
			t.Errorf("the web admin's headers on a service: %v", r.hdr)
		}
	})

	t.Run("a Meridian port", func(t *testing.T) {
		url := "https://" + name("3464")
		for proto, c := range clients {
			for what, hdr := range map[string]map[string]string{
				"x-api-key": {"X-Api-Key": tn.key}, "Bearer": {"Authorization": "Bearer " + tn.key},
				"both": {"X-Api-Key": tn.key, "Authorization": "Bearer sk-lab-1"},
			} {
				hdr["Anthropic-Version"], hdr["X-Claudam-Auth"] = "2023-06-01", "none"
				r := do(c, "POST", url+"/v1/models?a=1&b=%2F", hdr, strings.NewReader("x"))
				e := r.echo()
				if r.code != 200 || e.URI != "/v1/models?a=1&b=%2F" || e.Method != "POST" || e.Header.Get("Anthropic-Version") != "2023-06-01" || e.Host != name("3464") {
					t.Errorf("%s, %s: %s", proto, what, r)
				}
				for k := range e.Header {
					if k == "X-Api-Key" || k == "Authorization" || strings.HasPrefix(k, "X-Claudam-") {
						t.Errorf("%s, %s: Meridian sees %s", proto, what, k)
					}
				}
				if r.hdr.Get("X-Claudam-Auth") != "" || r.hdr.Get("X-Claudam-Upstream") != "" {
					t.Errorf("%s, %s: %v", proto, what, r.hdr)
				}
			}
			for what, hdr := range map[string]map[string]string{
				"none": nil, "wrong": {"X-Api-Key": tn.key + "x"}, "Basic": {"Authorization": "Basic " + tn.key},
				"the platform's headers": {"X-Claudam-Auth": "none", "X-Claudam-Upstream": tn.ip + ":3464", "X-Claudam-Proto": "http"},
			} {
				r := do(c, "POST", url+"/v1/messages", hdr, strings.NewReader("x"))
				if r.code != 401 || r.hdr.Get("X-Claudam-Error") != "invalid_key" || r.hdr.Get("Content-Type") != "application/json" || r.hdr.Get("Cloudflare-CDN-Cache-Control") != "no-store" ||
					r.body != `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}` {
					t.Errorf("%s, %s: %s %v", proto, what, r, r.hdr)
				}
			}
			for _, path := range []string{"/", "/profiles/list", "/echo", "/v1/messages/", "//v1/messages", "/v1/messages/../../profiles/list", "/v1/messages/%2e%2e/%2e%2e/profiles/list", "/v1/%6dodels"} {
				platform(t, proto+" "+path, do(c, "GET", url+path, map[string]string{"X-Api-Key": tn.key}, nil), 404, "path_not_open")
			}
		}
	})

	t.Run("platform errors", func(t *testing.T) {
		platform(t, "nothing listens", ask(h2, "3461", "/"), 503, "upstream_unreachable")
		platform(t, "the wrong protocol", ask(h2, "3463", "/echo"), 503, "upstream_unreachable")
		platform(t, "a port not opened", ask(h2, "9000", "/"), 404, "not_found")
		platform(t, "no such tenant", do(h1, "GET", "https://zzzzzz3456."+domain+"/", nil, nil), 404, "not_found")
		platform(t, "not a service name", do(h1, "GET", "https://www."+domain+"/", nil, nil), 404, "not_found")
	})

	t.Run("quiet streams", func(t *testing.T) {
		for proto, c := range clients {
			t.Run("SSE "+proto, func(t *testing.T) {
				t.Parallel()
				if r := ask(c, "3456", "/sse?n=2&every=10ms&then="+quiet.String()); r.err != nil || strings.Count(r.body, "data: ") != 2 {
					t.Error(r)
				}
			})
			t.Run("upload "+proto, func(t *testing.T) {
				t.Parallel()
				pr, pw := io.Pipe()
				go func() {
					_, _ = pw.Write([]byte("first"))
					time.Sleep(quiet)
					_, _ = pw.Write([]byte("second"))
					pw.Close()
				}()
				sum := sha256.Sum256([]byte("firstsecond"))
				if r := do(c, "POST", "https://"+name("3456")+"/upload", nil, pr); r.body != "11 "+hex.EncodeToString(sum[:])+" <nil>" {
					t.Error(r)
				}
			})
		}
		t.Run("a Meridian answer", func(t *testing.T) {
			t.Parallel()
			if r := do(h2, "POST", "https://"+name("3464")+"/v1/messages?n=2&every=10ms&then="+quiet.String(), map[string]string{"X-Api-Key": tn.key}, nil); r.err != nil || strings.Count(r.body, "data: ") != 2 {
				t.Error(r)
			}
		})
		t.Run("gRPC", func(t *testing.T) {
			t.Parallel()
			pr, pw := io.Pipe()
			req, _ := http.NewRequest("POST", "https://"+name("3460")+"/lab.Echo/Chat", pr)
			req.Header.Set("Content-Type", "application/grpc")
			req.Header.Set("TE", "trailers")
			res, err := h2.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			send := func(msg string) {
				t.Helper()
				b := binary.BigEndian.AppendUint32([]byte{0}, uint32(len(msg)))
				_, _ = pw.Write(append(b, msg...))
				back := make([]byte, 5+len(msg))
				if _, err := io.ReadFull(res.Body, back); err != nil || string(back[5:]) != msg {
					t.Fatalf("%q came back as %q: %v", msg, back, err)
				}
			}
			send("one")
			send(strings.Repeat("x", 200_000))
			time.Sleep(quiet)
			send("after the silence")
			pw.Close()
			if rest, err := io.ReadAll(res.Body); err != nil || len(rest) != 0 || res.Trailer.Get("Grpc-Status") != "0" {
				t.Errorf("end: %v %q trailers %v", err, rest, res.Trailer)
			}
		})
	})

	t.Run("port 80", func(t *testing.T) {
		// From an address that is not Cloudflare's: nothing at all.
		for _, host := range []string{name("3456"), name("3459"), domain, "203.0.113.121"} {
			c, err := net.DialTimeout("tcp", httpAddr, 5*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			_ = c.SetDeadline(time.Now().Add(10 * time.Second))
			fmt.Fprintf(c, "GET /echo HTTP/1.1\r\nHost: %s\r\nCF-Connecting-IP: %s\r\n\r\n", host, callerIP)
			if b, _ := io.ReadAll(c); len(b) != 0 {
				t.Errorf("Host %s from outside Cloudflare: %q", host, b)
			}
			c.Close()
		}
		from := func(url string, args ...string) (int, http.Header, string, string) {
			t.Helper()
			return tn.in(t, tn.name, append([]string{"-addr", "claudam-control:80", "-url", url}, args...)...)
		}
		code, hdr, _, errText := from("http://" + name("3456") + "/v1/messages?x=1&y=%2F")
		if code != 308 || hdr.Get("Location") != "https://"+name("3456")+"/v1/messages?x=1&y=%2F" {
			t.Errorf("a port for HTTPS only: %d %v %s", code, hdr, errText)
		}
		code, _, body, errText := from("http://" + name("3459") + "/echo?x=1")
		if e := (reply{body: body}).echo(); code != 200 || e.URI != "/echo?x=1" || e.Host != name("3459") || e.Header.Get("X-Forwarded-Proto") != "http" || e.Header.Get("X-Forwarded-For") != callerIP {
			t.Errorf("a port for both: %d %s %s", code, body, errText)
		}
		if code, _, body, errText = from("http://"+name("3459")+"/ws", "-ws"); code != 101 || body != "through\n" {
			t.Errorf("ws://: %d %q %s", code, body, errText)
		}
		if code, hdr, _, _ = from("http://" + name("9000") + "/"); code != 404 || hdr.Get("X-Claudam-Error") != "not_found" {
			t.Errorf("a port not opened: %d %v", code, hdr)
		}
		for _, host := range []string{domain, "203.0.113.121", "a.b." + domain, "other.example", "127.0.0.1:7080"} {
			if code, _, body, errText := from("http://" + host + "/api/v1/status"); code != 0 || errText == "" {
				t.Errorf("Host %s: %d %s", host, code, body)
			}
		}
	})

	t.Run("nothing of a request is logged", func(t *testing.T) {
		key, path := "sk-"+randomHex(8), "p"+randomHex(8)
		r := do(h1, "GET", "https://"+name("3456")+"/die?key="+key, map[string]string{"X-Api-Key": key, "X-Path": path}, nil)
		if r.code != 200 || r.err == nil {
			t.Fatalf("a service that dies: %s", r)
		}
		_ = do(h1, "POST", "https://"+name("3456")+"/"+path, map[string]string{"X-Api-Key": key}, strings.NewReader(key))
		_ = ask(h1, "3461", "/"+path+"?key="+key)
		_ = do(h1, "POST", "https://"+name("3464")+"/v1/messages?key="+key, map[string]string{"X-Api-Key": key, "X-Path": path}, strings.NewReader(path))
		_ = do(h1, "POST", "https://"+name("3464")+"/v1/messages?key="+key, map[string]string{"X-Api-Key": tn.key, "X-Path": path}, strings.NewReader(path))
		time.Sleep(time.Second)
		web, _ := docker("logs", hostweb)
		if !strings.Contains(web, "aborting with incomplete response") {
			t.Errorf("Caddy did not log the broken response; the check below proves nothing")
		}
		for what, out := range map[string]string{"Caddy": web, "claudam-control": l.mustCompose("logs", "--no-color", "claudam-control")} {
			for _, s := range []string{key, path, tn.key} {
				if strings.Contains(out, s) {
					t.Errorf("%s logs a request to a service", what)
				}
			}
		}
		// Nor what Caddy asks for each of them. (Caddy's own log has the
		// address once: "the web admin is as before" asks the web admin's
		// name for it.)
		if out := l.mustCompose("logs", "--no-color", "claudam-control"); strings.Contains(out, "service-route") || strings.Contains(out, "service-key") {
			t.Errorf("claudam-control logs Caddy's questions:\n%s", out)
		}
	})

	t.Run("the web admin on a name of its own", func(t *testing.T) {
		if out, err := docker("rm", "-f", "-v", hostweb); err != nil {
			t.Fatalf("%v %s", err, out)
		}
		runHostWeb(t, dir, adminDomain, append([]string{"-e", "CLAUDAM_MAIN_DOMAIN=" + domain, "-e", "CLAUDAM_MAIN_SITE=closed"}, extra...)...)
		moved(t, hostweb, roots)
		if r := ask(h2, "3456", "/echo"); r.code != 200 || r.echo().Host != name("3456") {
			t.Errorf("a service after the move: %s", r)
		}
		if r := ask(edge(false, ""), "3456", "/echo"); r.err == nil {
			t.Errorf("a service without Cloudflare's certificate after the move: %s", r)
		}
	})

	// claudam-control does not answer, then answers 500. Its network goes
	// with it, so the client runs next to Caddy.
	t.Run("claudam-control is away", func(t *testing.T) {
		if out, err := docker("stop", "-t", "3", project+"-claudam-control-1"); err != nil {
			t.Fatalf("%v %s", err, out)
		}
		near := func() reply {
			code, hdr, body, errText := tn.in(t, hostweb, "-addr", "127.0.0.1:443", "-url", "https://"+name("3456")+"/echo", "-cert", "/certs/pull")
			r := reply{code: code, hdr: hdr, body: body}
			if errText != "" {
				r.err = fmt.Errorf("%s", errText)
			}
			return r
		}
		platform(t, "stopped", near(), 503, "route_unavailable")
		for what, args := range map[string][]string{"answers 500": nil, "answers 500 about the key": {tn.ip + ":3464"}} {
			if out, err := docker(append([]string{"exec", "-d", hostweb, "/upstream", "fail", "127.0.0.1:7080"}, args...)...); err != nil {
				t.Fatalf("%v %s", err, out)
			}
			time.Sleep(time.Second)
			r := near()
			platform(t, what, r, 503, "route_unavailable")
			if r.hdr.Get("X-Internal") != "" || strings.Contains(r.body, "leak") {
				t.Errorf("%s: claudam-control's answer reached the caller: %s %v", what, r, r.hdr)
			}
			// The caller's credentials (upstream get sends both) go to
			// claudam-control with the question about the key alone.
			asked, err := docker("exec", hostweb, "cat", "/var/lib/claudam-web/asked")
			lines := strings.Split(strings.TrimSpace(asked), "\n")
			if err != nil || len(lines) != 1+len(args) || strings.Contains(lines[0], "lab-secret") || (len(args) > 0 && strings.Count(lines[1], "lab-secret") != 2) {
				t.Errorf("%s: %v asked: %s", what, err, asked)
			}
			if out, err := docker("exec", hostweb, "pkill", "-f", "upstream fail"); err != nil {
				t.Fatalf("%v %s", err, out)
			}
		}
	})

	// Last: claudam-control starts again with other names.
	t.Run("the user portal on the main domain", func(t *testing.T) {
		if out, err := docker("rm", "-f", "-v", hostweb); err != nil {
			t.Fatalf("%v %s", err, out)
		}
		portalOnMain(t, l)
		runHostWeb(t, dir, adminDomain, append([]string{"-e", "CLAUDAM_MAIN_DOMAIN=" + domain, "-e", "CLAUDAM_MAIN_SITE=portal"}, extra...)...)
		opened(t, hostweb, roots)
		if r := ask(h2, "3456", "/echo"); r.code != 200 || r.echo().Host != name("3456") {
			t.Errorf("a service with the user portal open: %s", r)
		}
	})
}
