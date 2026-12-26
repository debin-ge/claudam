//go:build hostlab

package hostlab

import (
	"bufio"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// pebbleImage is the certificate authority of the move (the same pin as
// test/weblab).
const pebbleImage = "ghcr.io/letsencrypt/pebble:2.10.3@sha256:0c81f05db371f436c97fb894bd6d2ab8fc9c8e2ce40f8bef8a8e15941bcd75ef"

// pebbleConfig: TLS-ALPN-01 is validated on 443, where claudam-web listens.
const pebbleConfig = `{"pebble": {
  "listenAddress": "0.0.0.0:14000",
  "managementListenAddress": "0.0.0.0:15000",
  "certificate": "test/certs/localhost/cert.pem",
  "privateKey": "test/certs/localhost/key.pem",
  "httpPort": 5002,
  "tlsPort": 443,
  "ocspResponderURL": "",
  "externalAccountBindingRequired": false,
  "retryAfter": {"authz": 3, "order": 5},
  "keyAlgorithm": "ecdsa",
  "profiles": {"default": {"description": "hostlab", "validityPeriod": 7776000}}
}}`

// move is the lab's host with a certificate authority that knows some of its
// names, and the web admin's password.
type move struct {
	h        *host
	hosts    string // Pebble's /etc/hosts, on this computer
	hostIP   string
	password string
}

// newMove starts Pebble next to the host, points claudam-web at it and has
// the host trust what it issues. Pebble knows the main domain only.
func newMove(t *testing.T, h *host, password string) *move {
	t.Helper()
	m := &move{h: h, password: password, hosts: filepath.Join(h.dir, "pebble", "hosts")}
	m.hostIP = mustDocker(t, "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", h.name)
	config, name := filepath.Join(h.dir, "pebble", "config.json"), h.name+"-pebble"
	writeFile(t, config, []byte(pebbleConfig), 0o644)
	m.known(t, domain)
	_, _ = docker("rm", "-f", "-v", name)
	mustDocker(t, "run", "-d", "--name", name, "--network", h.l.network, "-e", "PEBBLE_VA_NOSLEEP=1",
		"-v", config+":/config.json:ro", "-v", m.hosts+":/etc/hosts:ro", pebbleImage, "-config", "/config.json")
	t.Cleanup(func() {
		if t.Failed() {
			out, _ := docker("logs", "--tail", "60", name)
			t.Logf("pebble:\n%s", out)
		}
	})
	ip := mustDocker(t, "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", name)
	minica := filepath.Join(h.dir, "pebble", "minica.pem")
	mustDocker(t, "cp", name+":/test/certs/pebble.minica.pem", minica)
	b, err := os.ReadFile(minica)
	if err != nil {
		t.Fatal(err)
	}
	h.put(t, "/usr/local/share/ca-certificates/pebble-api.crt", "644", b)
	h.must(t, "echo '"+ip+" pebble' >>/etc/hosts && update-ca-certificates >/dev/null 2>&1 && "+
		"for i in $(seq 60); do curl -fsS https://pebble:15000/roots/0 -o /usr/local/share/ca-certificates/pebble-root.crt && break; sleep 0.5; done && "+
		"update-ca-certificates >/dev/null 2>&1")
	h.put(t, "/etc/systemd/system/claudam-web.service.d/hostlab.conf", "644",
		[]byte("[Service]\nEnvironment=CLAUDAM_ACME_CA=https://pebble:14000/dir\n"))
	h.must(t, "systemctl daemon-reload && systemctl restart claudam-web")
	deadline := time.Now().Add(2 * time.Minute)
	for m.page(t, domain) != "status 200" {
		if time.Now().After(deadline) {
			t.Fatalf("the main domain got no certificate from Pebble: %s", m.page(t, domain))
		}
		time.Sleep(time.Second)
	}
	return m
}

// known sets the names Pebble resolves to the host. The file keeps its
// inode: the container has it mounted.
func (m *move) known(t *testing.T, names ...string) {
	t.Helper()
	writeFile(t, m.hosts, []byte("127.0.0.1 localhost\n"+m.hostIP+" "+strings.Join(names, " ")+"\n"), 0o644)
}

// page is how https://name/ answers on the host, "status 200", or why it
// does not.
func (m *move) page(t *testing.T, name string) string {
	t.Helper()
	return m.h.must(t, "curl -sS --max-time 20 --resolve "+name+":443:127.0.0.1 -o /dev/null -w 'status %{http_code}' https://"+name+"/ 2>&1 || true")
}

// pages checks the web admin's name and the main domain, each with a
// certificate the host trusts.
func (m *move) pages(t *testing.T, admin, main string) {
	t.Helper()
	if got := m.page(t, adminDomain); got != admin && (admin != "" || strings.Contains(got, "status 200")) {
		t.Errorf("https://%s/: %s, want %s", adminDomain, got, admin)
	}
	if got := m.page(t, domain); got != main {
		t.Errorf("https://%s/: %s, want %s", domain, got, main)
	}
}

// login logs in on name with the password alone (the one-time code is off).
func (m *move) login(t *testing.T, name string) (int, string) {
	t.Helper()
	a, err := m.h.api(t, "POST", "/api/v1/session", name, "", map[string]string{"password": m.password})
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		SessionToken string `json:"sessionToken"`
	}
	_ = json.Unmarshal(a.body, &v)
	return a.code, v.SessionToken
}

// session is how claudam-control takes a session on name.
func (m *move) session(t *testing.T, name, token string) int {
	t.Helper()
	a, err := m.h.api(t, "GET", "/api/v1/status/brief", name, token, nil)
	if err != nil {
		t.Fatal(err)
	}
	return a.code
}

func (m *move) mustLogin(t *testing.T, name string) string {
	t.Helper()
	code, token := m.login(t, name)
	if code != http.StatusOK || token == "" || m.session(t, name, token) != http.StatusOK {
		t.Fatalf("login on %s: %d", name, code)
	}
	return token
}

// webAdminIsAt: control.env is the release's template with this name, and
// what goes with it.
func webAdminIsAt(t *testing.T, h *host, admin string, more ...string) {
	t.Helper()
	want := ""
	if admin != domain {
		want = "CLAUDAM_MAIN_DOMAIN=" + domain + "\nCLAUDAM_MAIN_SITE=closed\n"
	}
	for _, l := range more {
		want += l + "\n"
	}
	h.must(t, "{ sed 's/@ADMIN_DOMAIN@/"+admin+"/g' /opt/claudam/current/host/control.env; printf '%s' '"+want+"'; } | diff - /etc/claudam/control.env")
	h.must(t, "[ ! -e /run/claudam-deploy/admin-from ] && [ ! -e /etc/claudam/control.env.claudam-new ]")
}

// testMove: 06 M14 "搬管理界面", on a host with the services on.
func testMove(t *testing.T, h *host, password string) *move {
	const services = "CLAUDAM_SERVICE_DOMAIN=" + domain
	h.mustDeploy(t, "credential", "--otp", "off")
	m := newMove(t, h, password)

	// Without ADMIN_DOMAIN the web admin is where it should be.
	ids := h.invocations(t)
	if c := changes(h.mustDeploy(t, "move-admin")); len(c) > 0 || h.invocations(t) != ids {
		t.Errorf("move-admin with nothing to move changed: %q", c)
	}
	h.admin = adminDomain
	h.writeEnv(t, h.hostKey, node)
	// An upgrade or install does not move it.
	if out := h.mustDeploy(t, "install", "--version", v1, "--keys", h.keys); len(changes(out)) > 0 || !strings.Contains(out, "stays at "+domain) {
		t.Error("install over it moved the web admin")
	}

	// The name leads elsewhere: nothing changes.
	h.must(t, "cp /etc/hosts /run/hosts.orig && { grep -v "+adminDomain+" /run/hosts.orig; echo '192.0.2.7 "+adminDomain+"'; } >/etc/hosts")
	h.failDeploy(t, "nothing was changed", "move-admin")
	h.must(t, "cat /run/hosts.orig >/etc/hosts")
	if h.invocations(t) != ids {
		t.Error("a refused move restarted a service")
	}
	webAdminIsAt(t, h, domain, services)

	// Caddy does not start: back at once. (Whether a session lives through
	// that depends on how far claudam-control got in between.)
	h.must(t, "touch /run/hostlab/fault-web-restart")
	h.failDeploy(t, "the web admin is on "+domain+" again", "move-admin")
	webAdminIsAt(t, h, domain, services)
	m.pages(t, "", "status 200")

	// No certificate for the new name (Pebble does not know it): back after
	// three minutes, and the sessions from before are gone.
	token := m.mustLogin(t, domain)
	out := h.failDeploy(t, "the web admin is on "+domain+" again", "move-admin")
	if !strings.Contains(out, "does not come with a certificate") || !strings.Contains(out, "obtain") {
		t.Error("the failed move does not show why there is no certificate")
	}
	webAdminIsAt(t, h, domain, services)
	m.pages(t, "", "status 200")
	if code := m.session(t, domain, token); code != http.StatusUnauthorized {
		t.Errorf("a session from before the attempt: %d", code)
	}
	servicesAreOn(t, h)

	// A run cut off while it waits for the certificate: the next one goes
	// on from there.
	token = m.mustLogin(t, domain)
	cmd := exec.Command(h.l.deploy, "--config", h.env, "move-admin")
	cmd.Dir = h.dir
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// It says itself when it begins to wait; the curl it asks with is gone
	// again too fast to be looked for on the host.
	late := time.AfterFunc(2*time.Minute, func() { _ = cmd.Process.Kill() })
	waiting, said := false, bufio.NewScanner(pipe)
	for !waiting && said.Scan() {
		waiting = strings.Contains(said.Text(), "[4/4]")
	}
	late.Stop()
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if !waiting {
		t.Fatal("move-admin did not get to the certificate")
	}
	h.must(t, "[ \"$(cat /run/claudam-deploy/admin-from)\" = "+domain+" ]")
	m.known(t, domain, adminDomain)
	if c := changes(h.mustDeploy(t, "move-admin")); len(c) > 0 {
		t.Errorf("the run after a cut changed: %q", c)
	}
	webAdminIsAt(t, h, adminDomain, services)
	m.pages(t, "status 200", "status 503")

	// Every session from before is gone, on either name; the main domain
	// takes no login any more.
	if a, b := m.session(t, domain, token), m.session(t, adminDomain, token); a != http.StatusForbidden || b != http.StatusUnauthorized {
		t.Errorf("the old session: %d on %s, %d on %s", a, domain, b, adminDomain)
	}
	if code, _ := m.login(t, domain); code != http.StatusForbidden {
		t.Errorf("login on the main domain: %d", code)
	}
	token = m.mustLogin(t, adminDomain)

	// Again: nothing changes, and the new session stays.
	ids = h.invocations(t)
	for _, args := range [][]string{{"move-admin"}, {"services-on"}, {"install", "--version", v1, "--keys", h.keys}, {"restart"}} {
		if c := changes(h.mustDeploy(t, args...)); args[0] != "restart" && (len(c) > 0 || h.invocations(t) != ids) {
			t.Errorf("%s after the move changed: %q", args[0], c)
		}
	}
	if code := m.session(t, adminDomain, token); code != http.StatusOK {
		t.Errorf("a session on the new name after a restart: %d", code)
	}
	servicesAreOn(t, h)
	out = h.failDeploy(t, "services check failed", "services-check")
	for _, item := range []string{"installed on the host", domain + " resolves to HOST only", adminDomain + " resolves to HOST only"} {
		if !strings.Contains(out, "[ok  ] "+item) {
			t.Errorf("services-check: no passed item %q", item)
		}
	}

	// deploy.env without the name: the deployer stops instead of moving it.
	h.admin = ""
	h.writeEnv(t, h.hostKey, node)
	h.failDeploy(t, "put ADMIN_DOMAIN="+adminDomain+" there", "install", "--version", v1, "--keys", h.keys)
	webAdminIsAt(t, h, adminDomain, services)
	h.admin = adminDomain
	h.writeEnv(t, h.hostKey, node)
	return m
}

// testMoveBack: the same command brings it back to the main domain.
func testMoveBack(t *testing.T, h *host, m *move) {
	token := m.mustLogin(t, adminDomain)
	h.admin = ""
	h.writeEnv(t, h.hostKey, node)
	h.mustDeploy(t, "move-admin")
	webAdminIsAt(t, h, domain)
	m.pages(t, "", "status 200")
	if code := m.session(t, domain, token); code != http.StatusUnauthorized {
		t.Errorf("a session of the other name: %d", code)
	}
	m.mustLogin(t, domain)
}
