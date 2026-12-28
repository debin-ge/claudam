package deploy

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// portalHost plays the host for the portal's commands, claudam-control's
// answers included.
type portalHost struct {
	site    string
	pilot   int  // addresses on the list, 0: none
	dbOpen  bool // registration in the database
	refuse  bool // the script changes nothing
	notUp   bool // the portal does not answer
	badList bool // claudam-control cannot use the list
	starts  int
}

func (h *portalHost) answer(s string, in []byte) (string, int) {
	change := func(do func()) (string, int) {
		if h.refuse {
			return "", exitRefused
		}
		do()
		h.starts++
		return "", 0
	}
	switch {
	case strings.HasSuffix(s, scriptPortalState):
		return "admin=" + adminName + "\nsite=" + h.site + "\npages=yes\n", 0
	case strings.HasSuffix(s, scriptPortalOn):
		return change(func() { h.site = "portal" })
	case strings.HasSuffix(s, scriptPortalOff):
		return change(func() { h.site, h.pilot = "closed", 0 })
	case strings.HasSuffix(s, scriptPilotOn):
		return change(func() { h.pilot = strings.Count(string(in), "\n") })
	case strings.HasSuffix(s, scriptPilotOff):
		return change(func() { h.pilot = 0 })
	case strings.HasSuffix(s, scriptPortalUp):
		if h.notUp {
			return "", 1
		}
		return "", 0
	case strings.HasSuffix(s, scriptUnitState):
		return "ActiveState=active\nSubState=running\nNRestarts=0\nResult=success\nerror=\n", 0
	}
	return "unexpected script", 1
}

func (h *portalHost) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/v1/status/brief":
		_, _ = w.Write([]byte(`{"controller":{"id":"c","epochLabel":"1","version":"a51b81b"}}`))
	case "/api/v1/system/registration":
		_, _ = fmt.Fprintf(w, `{"open":%t,"pilotEnabled":%t}`, h.dbOpen && h.pilot == 0, h.pilot > 0 && !h.badList)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func TestPortalOnOffPilot(t *testing.T) {
	const list = "one@example.com\r\n\n two@example.com \n"
	on := func(d *Deployer) error { return d.PortalOn(context.Background()) }
	pilot := func(d *Deployer) error { return d.PortalPilotOn(context.Background(), []byte(list)) }
	pilotOff := func(d *Deployer) error { return d.PortalPilotOff(context.Background()) }
	for _, c := range []struct {
		name      string
		host      portalHost
		noContact bool
		run       func(*Deployer) error
		err       string
		site      string
		pilot     int
		starts    int
	}{
		{name: "opens", host: portalHost{site: "closed"}, run: on, site: "portal", starts: 1},
		{name: "registration is open to everybody", host: portalHost{site: "closed", dbOpen: true}, run: on, err: "pause it", site: "closed"},
		{name: "open already, and so is registration", host: portalHost{site: "portal", dbOpen: true}, run: on, site: "portal", starts: 1},
		{name: "no contact address", host: portalHost{site: "closed"}, noContact: true, run: on, err: "USER_CONTACT", site: "closed"},
		{name: "refused on the host", host: portalHost{site: "closed", refuse: true}, run: on, err: "exit", site: "closed"},
		{name: "does not come up", host: portalHost{site: "closed", notUp: true}, run: on, err: `says "not open" again`, site: "closed", starts: 2},
		// It was open before this run: users are not thrown out.
		{name: "open before and does not answer", host: portalHost{site: "portal", notUp: true}, run: on, err: "stays so", site: "portal", starts: 1},
		{name: "closes, list and all", host: portalHost{site: "portal", pilot: 2}, run: func(d *Deployer) error { return d.PortalOff(context.Background()) }, site: "closed", starts: 1},
		{name: "trial", host: portalHost{site: "portal"}, run: pilot, site: "portal", pilot: 2, starts: 1},
		{name: "trial while registration is open", host: portalHost{site: "portal", dbOpen: true}, run: pilot, err: "pause it", site: "portal"},
		{name: "trial with a list that is not taken", host: portalHost{site: "portal", badList: true}, run: pilot, err: "does not take the list", site: "portal", pilot: 2, starts: 1},
		{name: "end of the trial", host: portalHost{site: "portal", pilot: 2}, run: pilotOff, site: "portal", starts: 1},
		{name: "end of the trial, and open to everybody", host: portalHost{site: "portal", pilot: 2, dbOpen: true}, run: pilotOff, err: "open to everybody", site: "portal", starts: 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := c.host
			d, f, out := newFake(t, h.answer)
			installedFacts(t, d)
			d.Cfg.AdminDomain = adminName
			if !c.noContact {
				d.Cfg.UserContact = "help@example.com"
			}
			srv := httptest.NewServer(&h)
			t.Cleanup(srv.Close)
			d.Remote = forwarding{d.Remote, srv.Listener.Addr().String()}
			err := c.run(d)
			if (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
				t.Errorf("got %v, want %q\n%s", err, c.err, out)
			}
			if h.site != c.site || h.pilot != c.pilot || h.starts != c.starts {
				t.Errorf("left with site %s, %d addresses, %d changes", h.site, h.pilot, h.starts)
			}
			// The addresses are other people's: on standard input only.
			for _, who := range []string{"one@", "two@"} {
				if strings.Contains(out.String(), who) || strings.Contains(strings.Join(f.scripts, "\n"), who) || err != nil && strings.Contains(err.Error(), who) {
					t.Errorf("%s shows", who)
				}
			}
		})
	}
}

// A list that is not one never reaches the host.
func TestPortalPilotList(t *testing.T) {
	d, f, _ := newFake(t, func(string, []byte) (string, int) { return "", 0 })
	installedFacts(t, d)
	before := len(f.scripts)
	for _, bad := range []string{"", "one@example.com, two@example.com\n", "Somebody <one@example.com>\n", strings.Repeat("one@example.com\n", 201)} {
		if err := d.PortalPilotOn(context.Background(), []byte(bad)); err == nil || strings.Contains(err.Error(), "one@") {
			t.Errorf("%.40q: %v", bad, err)
		}
	}
	if len(f.scripts) != before {
		t.Error("a script ran")
	}
}

func TestParseSMTP(t *testing.T) {
	for v, ok := range map[string]bool{"smtp.example.com:465": true, "smtp.example.com:587": true, "smtp.example.com": false, "smtp:587": false,
		"smtp.example.com:0": false, "smtp.example.com:x": false, "-connect.example.com:1": false, "a b.example.com:25": false, "": false} {
		if err := ParseSMTP(v); (err == nil) != ok {
			t.Errorf("%q: %v", v, err)
		}
	}
}

// TestPortalScripts runs what the scripts write here, on a directory in
// place of the host's, with stand-ins for systemctl, Caddy and the ports.
func TestPortalScripts(t *testing.T) {
	template, err := os.ReadFile("../../deploy/host/control.env")
	if err != nil {
		t.Fatal(err)
	}
	const contact = "help@example.com"
	filled := func(admin string, more ...string) string {
		return strings.ReplaceAll(string(template), "@ADMIN_DOMAIN@", admin) + strings.Join(append(more, ""), "\n")
	}
	closed := []string{"CLAUDAM_MAIN_DOMAIN=" + mainName, "CLAUDAM_MAIN_SITE=closed"}
	open := []string{"CLAUDAM_MAIN_DOMAIN=" + mainName, "CLAUDAM_MAIN_SITE=portal", "CLAUDAM_USER_ORIGIN=https://" + mainName, "CLAUDAM_USER_CONTACT=" + contact}
	const services = "CLAUDAM_SERVICE_DOMAIN=" + mainName
	with := func(lines []string, more ...string) []string { return append(append([]string{}, lines...), more...) }
	for _, c := range []struct {
		name     string
		script   string
		before   string
		list     string // pilot-emails before
		in       string
		noPages  bool
		badCaddy bool
		stopped  bool
		want     string // control.env afterwards; "" as before
		wantList string
		restarts string
		code     int
		say      string
	}{
		{name: "on", script: scriptPortalOn, before: filled(adminName, with(closed, services)...), want: filled(adminName, with(open, services)...), restarts: "claudam-control claudam-web"},
		{name: "on again", script: scriptPortalOn, before: filled(adminName, open...), say: "= DIR/etc/control.env"},
		{name: "on with another contact, in the trial", script: scriptPortalOn, list: "x\n", wantList: "x\n",
			before: filled(adminName, open[0], open[1], open[2], "CLAUDAM_USER_CONTACT=old@example.com", "CLAUDAM_USER_PILOT_EMAILS_FILE=DIR/etc/pilot-emails"),
			want:   filled(adminName, with(open, "CLAUDAM_USER_PILOT_EMAILS_FILE=DIR/etc/pilot-emails")...), restarts: "claudam-control claudam-web"},
		{name: "on before the move", script: scriptPortalOn, before: filled(mainName), code: 3, say: "still on " + mainName},
		{name: "on without the pages", script: scriptPortalOn, before: filled(adminName, closed...), noPages: true, code: 3, say: "has no user portal"},
		{name: "on, and Caddy refuses", script: scriptPortalOn, before: filled(adminName, closed...), badCaddy: true, code: 3, say: "nothing changed"},
		{name: "on while stopped", script: scriptPortalOn, before: filled(adminName, closed...), stopped: true, code: 3, say: "is not enabled"},
		{name: "off", script: scriptPortalOff, before: filled(adminName, with(open, "CLAUDAM_USER_PILOT_EMAILS_FILE=DIR/etc/pilot-emails", services)...), list: "x\n",
			want: filled(adminName, with(closed, services)...), restarts: "claudam-control claudam-web", say: "+ removed"},
		{name: "off again", script: scriptPortalOff, before: filled(adminName, closed...)},
		{name: "off before the move", script: scriptPortalOff, before: filled(mainName)},
		{name: "off while stopped", script: scriptPortalOff, before: filled(adminName, open...), stopped: true, want: filled(adminName, closed...), say: "not restarted"},
		{name: "trial", script: scriptPilotOn, before: filled(adminName, with(open, services)...), in: "a\nb\n", wantList: "a\nb\n",
			want: filled(adminName, with(open, "CLAUDAM_USER_PILOT_EMAILS_FILE=DIR/etc/pilot-emails", services)...), restarts: "claudam-control", say: "(2 addresses)"},
		{name: "trial with another list", script: scriptPilotOn, before: filled(adminName, with(open, "CLAUDAM_USER_PILOT_EMAILS_FILE=DIR/etc/pilot-emails")...),
			list: "x\n", in: "a\nb\n", wantList: "a\nb\n", restarts: "claudam-control"},
		{name: "trial, list cut short", script: scriptPilotOn, before: filled(adminName, open...), in: "a\n", code: 3, say: "incomplete"},
		{name: "trial while closed", script: scriptPilotOn, before: filled(adminName, closed...), in: "a\nb\n", code: 3, say: "is not open"},
		{name: "end of the trial", script: scriptPilotOff, before: filled(adminName, with(open, "CLAUDAM_USER_PILOT_EMAILS_FILE=DIR/etc/pilot-emails")...), list: "x\n",
			want: filled(adminName, open...), restarts: "claudam-control"},
		{name: "end of the trial again", script: scriptPilotOff, before: filled(adminName, open...)},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			here := func(s string) string { return strings.ReplaceAll(s, "DIR/", dir+"/") }
			write := func(name, data string, mode os.FileMode) {
				t.Helper()
				p := filepath.Join(dir, name)
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(data), mode); err != nil {
					t.Fatal(err)
				}
			}
			write("etc/control.env", here(c.before), 0o644)
			if c.list != "" {
				write("etc/pilot-emails", c.list, 0o640)
			}
			write("opt/current/host/control.env", string(template), 0o644)
			if !c.noPages {
				write("opt/current/host/main-portal.caddy", "", 0o644)
				write("opt/current/portal/index.html", "", 0o644)
			}
			write("bin/systemctl", "#!/bin/sh\ncase $1 in\nis-enabled) [ "+strconv.FormatBool(!c.stopped)+" = true ] ;;\nrestart) echo \"$2\" >>"+dir+"/restarts ;;\nshow) echo 1 ;;\nesac\n", 0o755)
			write("bin/ss", "#!/bin/sh\necho pid=1,\n", 0o755)
			write("bin/chown", "#!/bin/sh\n", 0o755)
			write("bin/runuser", "#!/bin/sh\n[ "+strconv.FormatBool(!c.badCaddy)+" = true ] || { echo bad; exit 1; }\n", 0o755)
			s := script{vars: [][2]string{{"domain", mainName}, {"contact", contact}, {"count", "2"}}, body: c.script}.text()
			s = strings.NewReplacer("PATH=/usr", "PATH="+dir+"/bin:/usr", "/etc/claudam/", dir+"/etc/", "/opt/claudam/", dir+"/opt/", "/run/claudam-deploy", dir+"/run").Replace(s)
			cmd := exec.CommandContext(t.Context(), "sh", "-c", s)
			cmd.Stdin = strings.NewReader(c.in)
			out, err := cmd.CombinedOutput()
			code := 0
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				code = ee.ExitCode()
			} else if err != nil {
				t.Fatal(err)
			}
			want, wantList := c.want, c.wantList
			if want == "" {
				want = c.before
			}
			got, _ := os.ReadFile(filepath.Join(dir, "etc/control.env"))
			list, _ := os.ReadFile(filepath.Join(dir, "etc/pilot-emails"))
			restarts, _ := os.ReadFile(filepath.Join(dir, "restarts"))
			if code != c.code || string(got) != here(want) || string(list) != wantList || !strings.Contains(string(out), here(c.say)) {
				t.Errorf("exit %d, %s\nlist %q\ncontrol.env:\n%s\nwant:\n%s", code, out, list, got, here(want))
			}
			if r := strings.Join(strings.Fields(string(restarts)), " "); r != c.restarts {
				t.Errorf("restarted %q, want %q", r, c.restarts)
			}
			left, _ := filepath.Glob(filepath.Join(dir, "etc/*claudam-new"))
			if len(left) > 0 {
				t.Errorf("left: %v", left)
			}
		})
	}
}

func TestPortalCheck(t *testing.T) {
	const hostIP = "203.0.113.121"
	le := orgCA(t, "Let's Encrypt")
	roots := x509.NewCertPool()
	roots.AddCert(le.cert)
	const options = `{"registrationOpen":false,"pilotEnabled":false,"emailEnabled":true,"googleEnabled":false,"termsVersion":"x","contact":null}`
	good := map[string]string{
		mainName + "/":                     "<title>" + portalMark + "</title>",
		mainName + "/api/user/v1/options":  options,
		adminName + "/":                    "<title>claudam</title>",
		adminName + "/api/v1/status/brief": "{}",
	}
	openState := "admin=" + adminName + "\nsite=portal\norigin=https://" + mainName + "\ncontact=help@example.com\npilot=\npages=yes\n"
	reach := "google=ok HTTP 404\nsmtp=ok CONNECTION ESTABLISHED\n"
	for _, c := range []struct {
		name           string
		state, reach   string
		pages          map[string]string // more pages than good has
		smtp           string
		failed, detail string
	}{
		{name: "before it is open", state: "admin=" + adminName + "\nsite=closed\npages=yes\n", smtp: "smtp.example.com:465", detail: "not open yet"},
		{name: "before the move", state: "admin=" + mainName + "\nsite=\npages=yes\n", failed: "a name of its own"},
		{name: "an old release", state: "admin=" + adminName + "\nsite=closed\npages=no\n", failed: "the release has the user portal"},
		{name: "open", detail: "registration: closed; mail set up: true; Google set up: false"},
		{name: "Google blocked", reach: "google=failed curl: (28) timed out\n", failed: "oauth2.googleapis.com", detail: "timed out"},
		{name: "SMTP refused", smtp: "smtp.example.com:587", reach: "google=ok HTTP 404\nsmtp=failed connect refused\n", failed: "smtp.example.com:587"},
		{name: "SMTP said nothing", smtp: "smtp.example.com:587", reach: "google=ok HTTP 404\n", failed: "smtp.example.com:587"},
		{name: "the admin API on the main domain", pages: map[string]string{mainName + "/api/v1/status/brief": "{}"}, failed: "web admin's API is not on"},
		{name: "the portal's API on the admin's name", pages: map[string]string{adminName + "/api/user/v1/options": options}, failed: "user portal's API is not on"},
		{name: "another page", pages: map[string]string{mainName + "/": "<title>claudam</title>"}, failed: "is the user portal"},
		{name: "no answer of the API", pages: map[string]string{mainName + "/api/user/v1/options": "{}"}, failed: "its API answers"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.state == "" {
				c.state = openState
			}
			if c.reach == "" {
				c.reach = reach
			}
			d, _, out := newFake(t, func(s string, _ []byte) (string, int) {
				switch {
				case strings.HasSuffix(s, scriptPortalState):
					return c.state, 0
				case strings.HasSuffix(s, scriptPortalReach):
					if !strings.Contains(s, "smtp='"+c.smtp+"'\n") {
						t.Errorf("another server is tried:\n%s", s)
					}
					return c.reach, 0
				case strings.HasSuffix(s, scriptResolve):
					return "A=" + hostIP + "\n", 0
				}
				t.Errorf("another script ran:\n%s", s)
				return "", 1
			})
			installedFacts(t, d)
			d.Cfg.AdminDomain = adminName
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				page, ok := c.pages[r.Host+r.URL.Path]
				if !ok {
					page, ok = good[r.Host+r.URL.Path]
				}
				if !ok {
					w.WriteHeader(http.StatusNotFound)
				}
				_, _ = w.Write([]byte(page))
			}))
			srv.Config.ErrorLog = quietLog
			srv.TLS = &tls.Config{Certificates: []tls.Certificate{le.leaf(t, mainName), le.leaf(t, adminName)}}
			srv.StartTLS()
			t.Cleanup(srv.Close)
			d.Dial, d.Roots = (&svcEdge{addrs: map[string]string{hostIP + ":443": srv.Listener.Addr().String()}}).dial, roots
			err := d.PortalCheck(context.Background(), c.smtp)
			if c.failed == "" && err != nil || c.failed != "" && (err == nil || !strings.Contains(err.Error(), c.failed)) {
				t.Errorf("got %v\n%s", err, out)
			}
			if !strings.Contains(out.String(), c.detail) {
				t.Errorf("no %q in\n%s", c.detail, out)
			}
		})
	}
}
