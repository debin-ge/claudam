//go:build weblab

package weblab

import (
	"bytes"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"claudam/internal/resources/fixture"
)

// TestMeridianTransport exercises the production Caddy snippet and its
// dynamic TLS server name, without a gateway, a cloud account or a real key.
func TestMeridianTransport(t *testing.T) {
	if os.Getenv("CLAUDAM_WEBLAB_INSIDE") == "1" {
		meridianTransport(t)
		return
	}
	arch, err := docker("version", "-f", "{{.Server.Arch}}")
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	b := exec.Command("go", "test", "-c", "-tags", "weblab", "-o", filepath.Join(tmp, "lab"))
	b.Env = append(os.Environ(), "GOOS=linux", "CGO_ENABLED=0", "GOARCH="+strings.TrimSpace(arch))
	if out, err := b.CombinedOutput(); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	src, err := os.ReadFile("../../deploy/host/services.caddy")
	if err != nil {
		t.Fatal(err)
	}
	_, snippet, ok := strings.Cut(string(src), "import cloudflare-ips.caddy")
	snippet, _, end := strings.Cut(snippet, "*.{$CLAUDAM_SERVICE_DOMAIN}")
	if !ok || !end {
		t.Fatal("services snippet missing")
	}
	if err := os.WriteFile(filepath.Join(tmp, "Caddyfile"), []byte(snippet+"\nhttp://:8888 {\n import service\n}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	out, err := docker("run", "--rm", "--network", "none", "-e", "CLAUDAM_WEBLAB_INSIDE=1", "-v", tmp+":/check:ro", "--entrypoint", "/check/lab", caddyImage, "-test.run=^TestMeridianTransport$", "-test.timeout=30s")
	if err != nil {
		t.Fatalf("isolated Caddy: %v %s", err, out)
	}
}

func meridianTransport(t *testing.T) {
	d := fixture.MeridianIdentity()
	user := randomHex(24)
	pair, err := tls.X509KeyPair([]byte(d.Cert), []byte(d.PrivateKey))
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	up := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		body, _ := io.ReadAll(r.Body)
		if r.TLS == nil || r.TLS.ServerName != d.Name || r.Header.Get("Authorization") != "Bearer "+d.Key ||
			r.Header.Get("X-Api-Key") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("X-Claudam-Origin") != "" || string(body) != "payload" {
			t.Error("wrong origin identity, headers or body")
		}
		w.Header().Set("Authorization", "Bearer "+d.Key)
		w.Header().Set("X-Api-Key", d.Key)
		w.WriteHeader(200)
	}))
	up.TLS = &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS13}
	up.StartTLS()
	defer up.Close()
	const dir = "/run/claudam-route"
	if err := os.MkdirAll(dir, 0711); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir+"/ca.pem", []byte(d.CA), 0644); err != nil {
		t.Fatal(err)
	}
	serve := func(network, addr string, h http.HandlerFunc) {
		ln, err := net.Listen(network, addr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ln.Close() })
		go http.Serve(ln, h)
	}
	serve("tcp", "127.0.0.1:7080", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/service-route" || r.Header.Get("X-Forwarded-Method") != "POST" {
			t.Error("unexpected route request")
		}
		name := d.Name
		if strings.HasSuffix(r.Header.Get("X-Forwarded-Uri"), "?mismatch") {
			name = "wrong.origin.invalid"
		}
		w.Header().Set("X-Claudam-Upstream", up.Listener.Addr().String())
		w.Header().Set("X-Claudam-Auth", "meridian")
		w.Header().Set("X-Claudam-Origin", name)
	})
	serve("unix", dir+"/origin.sock", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/origin" || r.Header.Get("X-Forwarded-Method") != "POST" || r.Header.Get("X-Claudam-Origin") == "" {
			t.Error("unexpected private authentication request")
		}
		if r.Header.Get("X-Api-Key") != user {
			w.WriteHeader(401)
			return
		}
		w.Header().Set("Authorization", "Bearer "+d.Key)
	})
	var logs bytes.Buffer
	c := exec.Command("caddy", "run", "--config", "/check/Caddyfile")
	c.Stdout, c.Stderr = &logs, &logs
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = c.Process.Kill()
		_ = c.Wait()
		if strings.Contains(logs.String(), d.Key) {
			t.Error("instance credential in Caddy log")
		}
	}()
	for range 100 {
		if conn, err := net.DialTimeout("tcp", "127.0.0.1:8888", 100*time.Millisecond); err == nil {
			conn.Close()
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	for _, tc := range []struct {
		query, key string
		status     int
	}{{"", user, 200}, {"", "bad", 401}, {"?mismatch", user, 503}} {
		req, _ := http.NewRequest("POST", "http://127.0.0.1:8888/v1/messages"+tc.query, strings.NewReader("payload"))
		req.Header.Set("X-Api-Key", tc.key)
		req.Header.Set("Authorization", "Bearer "+user)
		req.Header.Set("Cookie", "a=b")
		req.Header.Set("X-Claudam-Origin", "untrusted.invalid")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != tc.status || res.Header.Get("Authorization") != "" || res.Header.Get("X-Api-Key") != "" || bytes.Contains(body, []byte(d.Key)) {
			t.Errorf("unexpected response, got %d want %d, or credential exposed", res.StatusCode, tc.status)
		}
	}
	if calls.Load() != 1 {
		t.Errorf("origin received %d requests, want 1", calls.Load())
	}
}
