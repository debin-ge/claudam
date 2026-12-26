package deploy

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const (
	mainName  = "claudam.example"
	adminName = "admin." + mainName
)

// adminHost plays the host for move-admin: which name the web admin is on,
// and what a move that was cut off left. Every start of claudam-control is
// counted.
type adminHost struct {
	admin, from string
	a           string // what names resolve to
	refuse      bool   // the move script changes nothing
	noCert      map[string]bool
	starts      int
}

var adminVar = regexp.MustCompile(`(?m)^admin='([^']+)'$`)

func (h *adminHost) answer(s string, _ []byte) (string, int) {
	name := ""
	if m := adminVar.FindStringSubmatch(s); m != nil {
		name = m[1]
	}
	switch {
	case strings.HasSuffix(s, scriptAdminState):
		return "admin=" + h.admin + "\nfrom=" + h.from + "\n", 0
	case strings.HasSuffix(s, scriptResolve):
		return "A=" + h.a + "\n", 0
	case strings.HasSuffix(s, scriptMoveAdmin):
		if h.refuse {
			return "", exitRefused
		}
		if h.admin != name {
			if h.from == "" {
				h.from = h.admin
			}
			h.admin = name
			h.starts++
		}
		return "", 0
	case strings.HasSuffix(s, scriptUnitState):
		return "ActiveState=active\nSubState=running\nNRestarts=0\nResult=success\nerror=\n", 0
	case strings.HasSuffix(s, scriptAdminCert):
		if h.noCert[name] {
			return "", 1
		}
		return "", 0
	case strings.HasSuffix(s, scriptAdminMoved):
		h.from = ""
		return "", 0
	}
	return "unexpected script", 1
}

func TestMoveAdmin(t *testing.T) {
	const here = "203.0.113.121"
	for _, c := range []struct {
		name   string
		host   adminHost
		to     string // ADMIN_DOMAIN, default adminName
		err    string
		admin  string // where it is afterwards
		starts int
	}{
		{name: "moves", host: adminHost{admin: mainName}, admin: adminName, starts: 1},
		{name: "again", host: adminHost{admin: adminName}, admin: adminName},
		{name: "back to the main domain", host: adminHost{admin: adminName}, to: mainName, admin: mainName, starts: 1},
		{name: "goes on after a cut", host: adminHost{admin: adminName, from: mainName}, admin: adminName},
		{name: "through the proxy", host: adminHost{admin: mainName, a: "104.21.3.4"}, err: "nothing was changed", admin: mainName},
		{name: "refused on the host", host: adminHost{admin: mainName, refuse: true}, err: "exit", admin: mainName},
		{name: "no certificate", host: adminHost{admin: mainName, noCert: map[string]bool{adminName: true}},
			err: "is on " + mainName + " again", admin: mainName, starts: 2},
		{name: "no certificate after a cut", host: adminHost{admin: adminName, from: mainName, noCert: map[string]bool{adminName: true}},
			err: "is on " + mainName + " again", admin: mainName, starts: 1},
		// It was there before this run: the name is not what is wrong.
		{name: "no certificate any more", host: adminHost{admin: adminName, noCert: map[string]bool{adminName: true}}, err: "certificate for", admin: adminName},
		{name: "no certificate on either", host: adminHost{admin: mainName, noCert: map[string]bool{adminName: true, mainName: true}},
			err: "going back to " + mainName + " failed too", admin: mainName, starts: 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := c.host
			if h.a == "" {
				h.a = here
			}
			d, _, out := newFake(t, h.answer)
			installedFacts(t, d)
			d.Cfg.AdminDomain = adminName
			if c.to != "" {
				d.Cfg.AdminDomain = c.to
			}
			d.Remote = forwarding{d.Remote, statusBrief(t, "a51b81b")}
			err := d.MoveAdmin(t.Context())
			if (err == nil) != (c.err == "") || err != nil && !strings.Contains(err.Error(), c.err) {
				t.Errorf("got %v, want %q\n%s", err, c.err, out)
			}
			if h.admin != c.admin || h.starts != c.starts {
				t.Errorf("the web admin is on %s after %d changes, want %s after %d", h.admin, h.starts, c.admin, c.starts)
			}
			if c.err == "" && h.from != "" {
				t.Errorf("a finished move left %q to go back to", h.from)
			}
		})
	}
}

// A run the owner breaks off does not go back: the next one goes on.
func TestMoveAdminInterrupted(t *testing.T) {
	h := adminHost{admin: mainName, a: "203.0.113.121"}
	ctx, cancel := context.WithCancel(t.Context())
	d, _, _ := newFake(t, func(s string, in []byte) (string, int) {
		if strings.HasSuffix(s, scriptAdminCert) {
			cancel()
			return "", 1
		}
		return h.answer(s, in)
	})
	installedFacts(t, d)
	d.Cfg.AdminDomain = adminName
	d.Remote = forwarding{d.Remote, statusBrief(t, "a51b81b")}
	if err := d.MoveAdmin(ctx); err == nil || !strings.Contains(err.Error(), "run move-admin again") {
		t.Errorf("got %v", err)
	}
	if h.admin != adminName || h.from != mainName {
		t.Errorf("left at %s, from %q", h.admin, h.from)
	}
}

// forwarding is a fake remote whose SSH forward leads to addr.
type forwarding struct {
	Remote
	addr string
}

func (f forwarding) DialContext(ctx context.Context, network, _ string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, network, f.addr)
}

func statusBrief(t *testing.T, version string) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"controller":{"id":"c","epochLabel":"1","version":"` + version + `"}}`))
	}))
	t.Cleanup(srv.Close)
	return srv.Listener.Addr().String()
}

// TestControlEnv runs scriptEnv here, on a directory instead of the host's
// /etc and /opt: what an install, an upgrade and an older release write.
func TestControlEnv(t *testing.T) {
	template, err := os.ReadFile("../../deploy/host/control.env")
	if err != nil {
		t.Fatal(err)
	}
	const services, portal = "CLAUDAM_SERVICE_DOMAIN=" + mainName, "CLAUDAM_MAIN_SITE=portal"
	userLines := "CLAUDAM_USER_ORIGIN=https://" + mainName + "\nCLAUDAM_USER_CONTACT=help@" + mainName + "\nCLAUDAM_USER_PILOT_EMAILS_FILE=/etc/claudam/pilot-emails"
	mainLines := "CLAUDAM_MAIN_DOMAIN=" + mainName + "\nCLAUDAM_MAIN_SITE=closed"
	filled := func(admin string, more ...string) string {
		return strings.ReplaceAll(string(template), "@ADMIN_DOMAIN@", admin) + strings.Join(append(more, ""), "\n")
	}
	old := bytes.ReplaceAll(template, []byte("@ADMIN_DOMAIN@"), []byte("@DOMAIN@"))
	for _, c := range []struct {
		name      string
		before    string
		template  []byte
		noPortal  bool   // the release has no main-portal.caddy
		admin     string // ADMIN_DOMAIN
		want, say string
		code      int
	}{
		{name: "first install", admin: mainName, want: filled(mainName)},
		{name: "first install on a name of its own", admin: adminName, want: filled(adminName, mainLines)},
		{name: "upgrade before the move", before: filled(mainName, services), admin: adminName, want: filled(mainName, services), say: "stays at " + mainName},
		{name: "upgrade after the move", before: filled(adminName, mainLines, services), admin: adminName, want: filled(adminName, mainLines, services)},
		{name: "upgrade with the portal open", before: filled(adminName, "CLAUDAM_MAIN_DOMAIN="+mainName, portal, userLines, services), admin: adminName,
			want: filled(adminName, "CLAUDAM_MAIN_DOMAIN="+mainName, portal, userLines, services)},
		{name: "a release without the portal while it is open", before: filled(adminName, "CLAUDAM_MAIN_DOMAIN="+mainName, portal, userLines), noPortal: true, admin: adminName,
			want: filled(adminName, "CLAUDAM_MAIN_DOMAIN="+mainName, portal, userLines), code: 3, say: "close it first"},
		{name: "a release without the portal while it is closed", before: filled(adminName, mainLines), noPortal: true, admin: adminName, want: filled(adminName, mainLines)},
		{name: "deploy.env forgot the name", before: filled(adminName, mainLines), admin: mainName, want: filled(adminName, mainLines), code: 3, say: "put ADMIN_DOMAIN=" + adminName},
		{name: "an older release", before: filled(mainName), template: old, admin: adminName, want: filled(mainName)},
		{name: "an older release after the move", before: filled(adminName, mainLines), template: old, admin: adminName, want: filled(adminName, mainLines), code: 3, say: "move it back first"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			env, host := filepath.Join(dir, "etc/control.env"), filepath.Join(dir, "opt/releases/v/host")
			for _, d := range []string{filepath.Dir(env), host} {
				if err := os.MkdirAll(d, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			tpl := c.template
			if tpl == nil {
				tpl = template
			}
			if err := os.WriteFile(filepath.Join(host, "control.env"), tpl, 0o644); err != nil {
				t.Fatal(err)
			}
			if !c.noPortal {
				if err := os.WriteFile(filepath.Join(host, "main-portal.caddy"), nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if c.before != "" {
				if err := os.WriteFile(env, []byte(c.before), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			s := script{vars: [][2]string{{"ver", "v"}, {"domain", mainName}, {"admin", c.admin}}, body: scriptEnv}.text()
			s = strings.NewReplacer("/etc/claudam/", dir+"/etc/", "/opt/claudam/", dir+"/opt/").Replace(s)
			out, err := exec.CommandContext(t.Context(), "sh", "-c", s).CombinedOutput()
			code := 0
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				code = ee.ExitCode()
			} else if err != nil {
				t.Fatal(err)
			}
			got, _ := os.ReadFile(env)
			if code != c.code || string(got) != c.want || !strings.Contains(string(out), c.say) {
				t.Errorf("exit %d, %s\ncontrol.env:\n%s\nwant:\n%s", code, out, got, c.want)
			}
		})
	}
}
