//go:build hostlab

package hostlab

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

// smtpServer is fakegh under another name.
const smtpServer = "smtp.example.com"

const (
	pilotFile = "/etc/claudam/pilot-emails"
	contact   = "help" + "@" + domain
)

// portalIs: control.env, the list and what claudam-control says of both,
// with the work VM services on.
func portalIs(t *testing.T, h *host, open, pilot bool) {
	t.Helper()
	site, more := "closed", ""
	if open {
		site, more = "portal", "CLAUDAM_USER_ORIGIN=https://"+domain+"\nCLAUDAM_USER_CONTACT="+contact+"\n"
		if pilot {
			more += "CLAUDAM_USER_PILOT_EMAILS_FILE=" + pilotFile + "\n"
		}
	}
	want := "CLAUDAM_MAIN_DOMAIN=" + domain + "\nCLAUDAM_MAIN_SITE=" + site + "\n" + more + "CLAUDAM_SERVICE_DOMAIN=" + domain + "\n"
	h.must(t, "{ sed 's/@ADMIN_DOMAIN@/"+adminDomain+"/g' /opt/claudam/current/host/control.env; printf '%s' '"+want+"'; } | diff - /etc/claudam/control.env")
	list := "[ ! -e " + pilotFile + " ]"
	if pilot {
		list = "[ \"$(stat -c '%U:%G %a' " + pilotFile + ")\" = 'root:claudam-control 640' ]"
	}
	h.must(t, list+" && [ -z \"$(ls /etc/claudam | grep claudam-new)\" ]")
	var reg struct{ Open, PilotEnabled bool }
	h.get(t, "/api/v1/system/registration", h.token(t), &reg)
	if reg.Open || reg.PilotEnabled != pilot {
		t.Errorf("registration: %+v", reg)
	}
	answer, err := h.api(t, "GET", "/api/user/v1/options", domain, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if (answer.code == http.StatusOK) != open || open && !strings.Contains(string(answer.body), `"contact":"`+contact+`"`) {
		t.Errorf("the portal's options: %d %s", answer.code, answer.body)
	}
}

// testPortalOn: 09 §16.3, on a host whose web admin has moved and whose
// services are on; it ends with the portal open and the trial going on.
func testPortalOn(t *testing.T, h *host, m *move) {
	ids := h.invocations(t)
	same := func(what string) {
		t.Helper()
		if h.invocations(t) != ids {
			t.Errorf("%s restarted a service", what)
		}
	}

	// Before: the read-only check, with a server of either kind.
	for _, port := range []string{"465", "587"} {
		out := h.mustDeploy(t, "portal-check", "--smtp", smtpServer+":"+port)
		if !strings.Contains(out, "[ok  ] the host reaches "+smtpServer+":"+port) || !strings.Contains(out, "not open yet") {
			t.Errorf("portal-check with port %s", port)
		}
	}
	// Nothing listens there; and a server whose certificate has another name.
	h.failDeploy(t, "portal check failed", "portal-check", "--smtp", smtpServer+":2525")
	h.must(t, "echo '"+h.l.ghIP+" mail.example.com' >>/etc/hosts")
	h.failDeploy(t, "portal check failed", "portal-check", "--smtp", "mail.example.com:465")

	h.failDeploy(t, "USER_CONTACT", "portal-on")
	h.failDeploy(t, "portal-on first", "portal-pilot", "--emails", trialList(t, h, "one"))
	same("what was refused")
	portalIs(t, h, false, false)

	// Caddy does not start with it: closed again.
	h.contact = contact
	h.writeEnv(t, h.hostKey, node)
	h.must(t, "touch /run/hostlab/fault-web-restart")
	h.failDeploy(t, "says \"not open\" again", "portal-on")
	portalIs(t, h, false, false)
	m.pages(t, "status 200", "status 503")

	out := h.mustDeploy(t, "portal-on")
	if !strings.Contains(out, "registration: closed") {
		t.Error("portal-on does not say that registration is closed")
	}
	portalIs(t, h, true, false)
	m.pages(t, "status 200", "status 200")
	servicesAreOn(t, h)
	ids = h.invocations(t)
	if c := changes(h.mustDeploy(t, "portal-on")); len(c) > 0 {
		t.Errorf("the second portal-on changed: %q", c)
	}
	same("the second portal-on")

	// The web admin's name and the portal's do not answer for each other.
	for _, c := range []struct{ name, path string }{{domain, "/api/v1/status/brief"}, {adminDomain, "/api/user/v1/options"}} {
		if got := h.must(t, "curl -sS --max-time 20 --resolve "+c.name+":443:127.0.0.1 -o /dev/null -w '%{http_code}' https://"+c.name+c.path); got != "404" {
			t.Errorf("https://%s%s: %s", c.name, c.path, got)
		}
	}
	// The query of a request to the portal is not logged: Google's code
	// comes in one (12 §2.1).
	h.must(t, "curl -sS --max-time 20 --resolve "+domain+":443:127.0.0.1 -o /dev/null 'https://"+domain+"/api/user/v1/google/callback?code=hostlab-secret-code' && sleep 1 && "+
		"journalctl -u claudam-web -o cat --no-pager | grep -q google/callback && ! journalctl -u claudam-web -u claudam-control -o cat --no-pager | grep -q hostlab-secret-code")
	// The portal cannot take the name back under the web admin's feet.
	h.admin = ""
	h.writeEnv(t, h.hostKey, node)
	h.failDeploy(t, "turn it off first", "move-admin")
	h.admin = adminDomain
	h.writeEnv(t, h.hostKey, node)
	portalIs(t, h, true, false)

	// The trial: the addresses are in no output and on no command line.
	s := h.sample(t)
	out = h.mustDeploy(t, "portal-pilot", "--emails", trialList(t, h, "one", "two"))
	cmdlines := s.stop(t)
	noSecrets(t, "portal-pilot's output", out, "trial-one", "trial-two")
	noSecrets(t, "command lines on the host during portal-pilot", cmdlines, "trial-one", "trial-two")
	portalIs(t, h, true, true)
	h.must(t, "! journalctl -u claudam-control -o cat --no-pager | grep -q trial-")
	ids = h.invocations(t)
	if c := changes(h.mustDeploy(t, "portal-pilot", "--emails", trialList(t, h, "one", "two"))); len(c) > 0 {
		t.Errorf("the same list again changed: %q", c)
	}
	h.mustDeploy(t, "portal-on") // keeps the trial
	same("the same list again, or portal-on during the trial")
	portalIs(t, h, true, true)
}

// testPortalOff: the trial ends, then the portal closes (09 §16.3 step 7,
// §16.5).
func testPortalOff(t *testing.T, h *host, m *move) {
	h.mustDeploy(t, "portal-pilot", "--off")
	portalIs(t, h, true, false)
	h.mustDeploy(t, "portal-pilot", "--emails", trialList(t, h, "three"))
	h.mustDeploy(t, "portal-off")
	portalIs(t, h, false, false)
	m.pages(t, "status 200", "status 503")
	servicesAreOn(t, h)
	ids := h.invocations(t)
	if c := changes(h.mustDeploy(t, "portal-off")); len(c) > 0 || h.invocations(t) != ids {
		t.Errorf("the second portal-off changed: %q", c)
	}
}

func trialList(t *testing.T, h *host, who ...string) string {
	t.Helper()
	var list strings.Builder
	for _, w := range who {
		list.WriteString("trial-" + w + "@" + "example.com\n")
	}
	name := filepath.Join(h.dir, "pilot-emails")
	writeFile(t, name, []byte(list.String()), 0o600)
	return name
}
