//go:build hostlab

package hostlab

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"claudam/internal/pki"
)

// serviceName is a name of the form a tenant's service has; no tenant has
// it here.
const serviceName = "ab3xq93456." + domain

// invocations changes with every start of either service.
func (h *host) invocations(t *testing.T) string {
	t.Helper()
	return h.must(t, "systemctl show -p InvocationID --value claudam-control claudam-web")
}

// signOrigin plays Cloudflare: it signs the request services-cert made in
// dir and saves the certificate where services-on reads it.
func signOrigin(t *testing.T, ca pki.KeyPair, dir string, validity time.Duration, names ...string) {
	t.Helper()
	csr, err := os.ReadFile(filepath.Join(dir, "service-origin.csr"))
	if err != nil {
		t.Fatal(err)
	}
	cert, err := pki.SignCSR(ca, csr, pki.LeafSpec{CommonName: "CloudFlare Origin Certificate", DNSNames: names,
		Usage: pki.ServerAuth, Validity: validity}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "service-origin.crt"), cert, 0o644)
}

// askService asks Caddy on the host for a service's name, with Cloudflare's
// client certificate or without; "refused" when the handshake fails.
func (h *host) askService(t *testing.T, withCert bool) string {
	t.Helper()
	cert := ""
	if withCert {
		cert = "--cert /run/hostlab/pull.crt --key /run/hostlab/pull.key "
	}
	return h.must(t, "curl -sk --max-time 20 --resolve "+serviceName+":443:127.0.0.1 "+cert+
		"-o /dev/null -w '%{http_code} %header{x-claudam-error}' https://"+serviceName+"/ || echo refused")
}

// servicesAreOn: files, modes, the variable, and Caddy behaves so.
func servicesAreOn(t *testing.T, h *host) {
	t.Helper()
	got := h.must(t, "cd /etc/claudam-web && stat -c '%n %U:%G %a' . * && cat services.caddy && grep SERVICE_DOMAIN /etc/claudam/control.env && "+
		"stat -c '%U:%G %a' /etc/claudam/control.env && ls -d /etc/claudam-web* /etc/claudam/*")
	want := `. root:claudam-web 750
service-origin-pull-ca.crt root:claudam-web 644
service-origin.crt root:claudam-web 644
service-origin.key root:claudam-web 640
services.caddy root:claudam-web 644
import /opt/claudam/current/host/services.caddy
CLAUDAM_SERVICE_DOMAIN=` + domain + `
root:root 644
/etc/claudam-web
/etc/claudam/control.env`
	if got != want {
		t.Errorf("on the host:\n%s\nwant:\n%s", got, want)
	}
	if got := h.askService(t, true); got != "404 not_found" {
		t.Errorf("a service's name with Cloudflare's certificate: %q", got)
	}
	if got := h.askService(t, false); !strings.HasSuffix(got, "refused") {
		t.Errorf("a service's name without it: %q", got)
	}
	// 127.0.0.1 is not one of Cloudflare's addresses.
	if got := h.must(t, "curl -s --max-time 20 -H 'Host: "+serviceName+"' -w '%{http_code} %{errormsg}' http://127.0.0.1/ || true"); !strings.HasPrefix(got, "000 ") {
		t.Errorf("port 80: %q", got)
	}
}

// servicesAreOff: the host is as M12 left it.
func servicesAreOff(t *testing.T, h *host) {
	t.Helper()
	h.must(t, "[ -z \"$(ls -d /etc/claudam-web* 2>/dev/null)\" ] && ! grep -q SERVICE_DOMAIN /etc/claudam/control.env && "+
		"[ -z \"$(ss -Hltn 'sport = :80')\" ] && [ -n \"$(ss -Hltn 'sport = :443')\" ]")
	if got := h.askService(t, true); !strings.HasSuffix(got, "refused") {
		t.Errorf("a service's name: %q", got)
	}
}

// testServicesOn: 06 M13 「部署器」, up to services that are on.
func testServicesOn(t *testing.T, h *host) {
	servicesAreOff(t, h)
	dir := filepath.Join(h.keys, "services")
	ids := h.invocations(t)
	h.failDeploy(t, "services-cert", "services-on")
	certOut := h.mustDeploy(t, "services-cert")
	if !strings.Contains(certOut, "-----BEGIN CERTIFICATE REQUEST-----") || strings.Contains(certOut, "host#") {
		t.Fatal("services-cert did not print the request, or went to the host")
	}
	secrets := slices.Concat(privateLines(t, filepath.Join(dir, "service-origin.key")), privateLines(t, filepath.Join(dir, "service-origin-pull.key")))
	for f, name := range map[string]string{"crt": "service-origin-pull.crt", "key": "service-origin-pull.key"} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		h.put(t, "/run/hostlab/pull."+f, "600", b)
	}
	h.failDeploy(t, "the certificate Cloudflare signed", "services-on")

	cloudflare, err := pki.NewCA("hostlab origin CA", 24*time.Hour, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	const wildcard = "*." + domain
	signOrigin(t, cloudflare, dir, time.Hour, wildcard, domain)
	h.failDeploy(t, "for "+wildcard+" only", "services-on")
	signOrigin(t, cloudflare, dir, -time.Minute, wildcard)
	h.failDeploy(t, "expired", "services-on")
	other, err := pki.IssueLeaf(cloudflare, pki.LeafSpec{CommonName: "x", DNSNames: []string{wildcard}, Usage: pki.ServerAuth, Validity: time.Hour}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "service-origin.crt"), other.CertPEM, 0o644)
	h.failDeploy(t, "does not belong to", "services-on")
	signOrigin(t, cloudflare, dir, time.Hour, wildcard)

	// A configuration Caddy refuses, and a taken port 80: nothing changed.
	h.must(t, "cp -p /opt/claudam/current/host/services.caddy /run/hostlab/services.caddy && echo 'nonsense {' >>/opt/claudam/current/host/services.caddy")
	h.failDeploy(t, "caddy validate refused", "services-on")
	servicesAreOff(t, h)
	h.must(t, "cp -p /run/hostlab/services.caddy /opt/claudam/current/host/services.caddy && "+
		"systemd-run -q --unit hostlab-80 openssl s_server -quiet -accept 80 -cert /etc/hostlab/agent.crt -key /etc/hostlab/agent.key && "+
		"for i in $(seq 50); do ss -Hltn | grep -q ':80 ' && exit 0; sleep 0.2; done; exit 1")
	h.failDeploy(t, "port 80 is taken", "services-on")
	h.must(t, "systemctl stop hostlab-80")
	servicesAreOff(t, h)
	if h.invocations(t) != ids {
		t.Error("a refused services-on restarted a service")
	}

	s := h.sample(t)
	out := h.mustDeploy(t, "services-on")
	cmdlines := s.stop(t)
	noSecrets(t, "the output of services-cert and services-on", certOut+out, secrets...)
	noSecrets(t, "command lines on the host during services-on", cmdlines, secrets...)
	servicesAreOn(t, h)
	if now := strings.Fields(h.invocations(t)); len(now) != 2 || strings.Contains(ids, now[0]) || strings.Contains(ids, now[1]) {
		t.Error("services-on did not restart both services")
	}

	// Again, and an install over it: nothing changes.
	ids = h.invocations(t)
	for _, args := range [][]string{{"services-on"}, {"services-cert"}, {"install", "--version", v1, "--keys", h.keys}} {
		if c := changes(h.mustDeploy(t, args...)); len(c) > 0 {
			t.Errorf("%s again changed: %q", args[0], c)
		}
	}
	if h.invocations(t) != ids {
		t.Error("a second run restarted a service")
	}
	h.must(t, "[ ! -e /var/lib/claudam/keys/services ]")

	// services-check only reads. The host's 443 is not published to this
	// computer and nothing resolves to Cloudflare here: those items fail
	// (internal/deploy tests them), the host's own state passes.
	out = h.failDeploy(t, "services check failed", "services-check")
	if !strings.Contains(out, "[ok  ] installed on the host") || !strings.Contains(out, "[ok  ] "+domain+" resolves to HOST only") {
		t.Error("services-check does not find what is installed")
	}
	if len(changes(out)) > 0 || h.invocations(t) != ids {
		t.Error("services-check changed something")
	}

	// A run cut off between the files and the restart: the next one
	// restarts.
	signOrigin(t, cloudflare, dir, 2*time.Hour, wildcard)
	h.must(t, "touch /run/hostlab/fault-web-restart")
	h.failDeploy(t, "restart of claudam-web refused", "services-on")
	c := changes(h.mustDeploy(t, "services-on"))
	if len(c) != 1 || !strings.Contains(c[0], "restarted claudam-web") {
		t.Errorf("after a run cut off before the restart: %q", c)
	}
	// Only claudam-web reads the certificates.
	if now := strings.Fields(h.invocations(t)); !strings.Contains(ids, now[0]) || strings.Contains(ids, now[1]) {
		t.Error("a new certificate: not exactly claudam-web restarted")
	}
	servicesAreOn(t, h)

	journal := h.must(t, "journalctl --no-pager -o cat -u claudam-web -u claudam-control -u ssh")
	noSecrets(t, "the journal", journal, secrets...)
}

// testServicesOff: 06 M13 「关掉功能后回到没打开的样子」.
func testServicesOff(t *testing.T, h *host) {
	servicesAreOn(t, h) // through an upgrade, a rollback and another upgrade
	h.mustDeploy(t, "services-off")
	servicesAreOff(t, h)
	h.must(t, `sed 's/@DOMAIN@/`+domain+`/g' /opt/claudam/current/host/control.env | cmp - /etc/claudam/control.env`)
	ids := h.invocations(t)
	if c := changes(h.mustDeploy(t, "services-off")); len(c) > 0 || h.invocations(t) != ids {
		t.Errorf("the second services-off changed: %q", c)
	}
	h.failDeploy(t, "are not on", "services-check")
}

// privateLines are the lines of a PEM private key.
func privateLines(t *testing.T, name string) []string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	var s []string
	for _, l := range strings.Split(string(b), "\n") {
		if len(l) >= 24 && !strings.HasPrefix(l, "-----") {
			s = append(s, l)
		}
	}
	return s
}
