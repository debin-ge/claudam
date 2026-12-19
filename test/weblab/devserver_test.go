//go:build weblab

package weblab

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// devContainer is the dev server's container in this lab.
var devContainer = project + "-dev"

// devClient gives up instead of hanging the lab until its 20 minutes run out.
var devClient = &http.Client{Timeout: 30 * time.Second}

// syncBuffer collects dev.sh's output while it runs.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// devSh is web/dev.sh running against the lab.
type devSh struct {
	cmd  *exec.Cmd
	out  *syncBuffer
	done chan struct{} // closed when dev.sh has exited
}

// startDev runs web/dev.sh against the lab. stdin is what you would type
// at its prompts (WRITES=1 asks for the password and a code, 11 §8.1).
func startDev(t *testing.T, root, tmp string, writes bool, stdin string) *devSh {
	t.Helper()
	if _, err := os.Stat(filepath.Join(root, "web/admin/node_modules/.bin/vite")); err != nil {
		t.Fatal("run `make web-install` first: the dev server runs from web/admin/node_modules")
	}
	cmd := exec.Command("bash", "web/dev.sh")
	cmd.Dir = root
	w := "0"
	if writes {
		w = "1"
	}
	cmd.Env = append(os.Environ(),
		"CLAUDAM_DEV_API_URL=http://"+apiAddr,
		"CLAUDAM_DEV_KEYS="+filepath.Join(tmp, "keys"),
		"CLAUDAM_DEV_NETWORK="+project+"_default",
		"CLAUDAM_DEV_PORT="+port(devAddr),
		"CLAUDAM_DEV_CONTAINER="+devContainer,
		// WRITES=1 logs in on the web admin's address (11 §8.1).
		"WEB_URL=http://"+webHost,
		"WRITES="+w)
	out := &syncBuffer{}
	cmd.Stdout, cmd.Stderr = out, out
	cmd.Stdin = strings.NewReader(stdin)
	// Its own process group: Ctrl-C reaches dev.sh and docker run together.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	d := &devSh{cmd: cmd, out: out, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		close(d.done)
	}()
	t.Cleanup(func() { d.stop(t) })
	deadline := time.Now().Add(90 * time.Second)
	for {
		req, _ := http.NewRequest("GET", "http://"+devAddr+"/", nil)
		req.Host = devHost
		if res, err := devClient.Do(req); err == nil {
			res.Body.Close()
			if res.StatusCode == 200 {
				return d
			}
		}
		select {
		case <-d.done:
			t.Fatalf("dev.sh exited:\n%s", out)
		case <-time.After(time.Second):
		}
		if time.Now().After(deadline) {
			t.Fatalf("dev server did not come up:\n%s", out)
		}
	}
}

// stop is Ctrl-C in the terminal.
func (d *devSh) stop(t *testing.T) string {
	select {
	case <-d.done:
		return d.out.String()
	default:
	}
	_ = syscall.Kill(-d.cmd.Process.Pid, syscall.SIGINT)
	select {
	case <-d.done:
	case <-time.After(60 * time.Second):
		_ = syscall.Kill(-d.cmd.Process.Pid, syscall.SIGKILL)
		<-d.done
		t.Errorf("dev.sh did not stop on Ctrl-C:\n%s", d.out)
	}
	return d.out.String()
}

// devFetch asks the dev server as a browser would, with credentials of its
// own that must not reach claudam-control.
func devFetch(t *testing.T, method, path, host string) answer {
	t.Helper()
	req, err := http.NewRequest(method, "http://"+devAddr+path, strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer browser-token")
	req.Header.Set("Cookie", "claudam_session=cls_"+strings.Repeat("B", 43))
	res, err := devClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer res.Body.Close()
	var b bytes.Buffer
	_, _ = b.ReadFrom(res.Body)
	return answer{res.StatusCode, res.Header, b.Bytes()}
}

// devFetchFrom is devFetch with the Origin and Sec-Fetch-Site a browser adds.
func devFetchFrom(t *testing.T, method, path, origin, site string) answer {
	t.Helper()
	req, err := http.NewRequest(method, "http://"+devAddr+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = devHost
	req.Header.Set("Origin", origin)
	req.Header.Set("Sec-Fetch-Site", site)
	res, err := devClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer res.Body.Close()
	var b bytes.Buffer
	_, _ = b.ReadFrom(res.Body)
	return answer{res.StatusCode, res.Header, b.Bytes()}
}

// refusedBy is the details.reason of an error answer.
func refusedBy(a answer) string {
	var e struct {
		Error struct {
			Details struct {
				Reason string `json:"reason"`
			} `json:"details"`
		} `json:"error"`
	}
	_ = json.Unmarshal(a.body, &e)
	return e.Error.Details.Reason
}

// devServer is 11 §8.1 against the lab: 06 M9 "开发环境只读" and the dev
// server's half of 11 §9 item 3.
func devServer(t *testing.T, root, tmp string, op *operator) {
	admin := op.admin
	d := startDev(t, root, tmp, false, "")

	// The browser's Authorization and Cookie are replaced by the session.
	a := devFetch(t, "GET", "/api/v1/status/brief", devHost)
	if a.code != 200 || !strings.Contains(string(a.body), `"version":"`+version+`"`) {
		t.Fatalf("GET through the dev server: %d %s", a.code, a.body)
	}
	if a = devFetch(t, "GET", "/api/v1/session", devHost); a.code != 200 || !strings.Contains(string(a.body), `"label":"web-dev"`) || !strings.Contains(string(a.body), `"scope":"read"`) {
		t.Errorf("session seen by claudam-control: %d %s", a.code, a.body)
	}

	// Refused by the dev server itself, never forwarded.
	for _, c := range []struct{ method, path string }{
		{"POST", "/api/v1/system/backup"},
		{"PATCH", "/api/v1/hosts/x/config"},
		{"DELETE", "/api/v1/session"},
		{"POST", "/api/v1/session"},
		{"GET", "/api/v1/tenants/aB3xQ9/credentials?confirm=aB3xQ9"},
		{"GET", "/api/v1/tenants/aB3xQ9/%63redentials?confirm=aB3xQ9"},
	} {
		a := devFetch(t, c.method, c.path, devHost)
		if a.code != 403 || refusedBy(a) != "DevServer" {
			t.Errorf("%s %s: %d %s", c.method, c.path, a.code, a.body)
		}
	}

	// Vite keeps its host check, on /api/ too (the forwarding checks Host
	// again behind it); another page's request on the right Host is
	// refused by the forwarding; nothing outside web/admin/ is served.
	if a := devFetch(t, "GET", "/", "evil.example:"+port(devAddr)); a.code != 403 {
		t.Errorf("foreign Host: %d", a.code)
	}
	if a := devFetch(t, "GET", "/api/v1/status/brief", "evil.example:"+port(devAddr)); a.code != 403 {
		t.Errorf("foreign Host on /api/: %d %s", a.code, a.body)
	}
	if a := devFetchFrom(t, "GET", "/api/v1/status/brief", "http://evil.example", "cross-site"); a.code != 403 || refusedBy(a) != "DevServer" {
		t.Errorf("another page on /api/: %d %s", a.code, a.body)
	}
	if a := devFetchFrom(t, "GET", "/api/v1/status/brief", "http://"+devHost, "same-origin"); a.code != 200 {
		t.Errorf("the dev page itself: %d %s", a.code, a.body)
	}
	for _, p := range []string{"/@fs/run/claudam-dev/session", "/run/claudam-dev/session", "/@fs/run/claudam-dev/../claudam-dev/session"} {
		if a := devFetch(t, "GET", p, devHost); bytes.Contains(a.body, []byte("cls_")) {
			t.Errorf("%s gives the session token away", p)
		}
	}

	// No admin token in the container: not in its environment, arguments,
	// mounts or files; the key directory is not there at all.
	inspect, err := docker("inspect", devContainer)
	if err != nil {
		t.Fatal(err)
	}
	inside, err := docker("exec", devContainer, "sh", "-c",
		`cat /proc/1/environ /proc/*/cmdline 2>/dev/null; ls /keys 2>&1; grep -rsl . /run/claudam-dev; cat /run/claudam-dev/session`)
	if err != nil {
		t.Fatalf("exec: %v %s", err, inside)
	}
	if strings.Contains(inspect, admin) || strings.Contains(inside, admin) {
		t.Error("the admin token is in the dev container")
	}
	if strings.Contains(inspect, "cls_") {
		t.Error("the session token is in the container's configuration")
	}
	var session string
	for _, line := range strings.Fields(inside) {
		if strings.HasPrefix(line, "cls_") && len(line) == 47 {
			session = line
		}
	}
	if session == "" {
		t.Fatal("no session token mounted at /run/claudam-dev/session")
	}

	// Networks: claudam-control yes, the database no; the way out is recorded.
	for target, reach := range map[string]bool{"claudam-control 7080": true, "db 5432": false} {
		_, err := docker("exec", devContainer, "nc", "-z", "-w", "3", strings.Fields(target)[0], strings.Fields(target)[1])
		if (err == nil) != reach {
			t.Errorf("dev -> %s: reachable=%v, want %v", target, err == nil, reach)
		}
	}
	_, err = docker("exec", devContainer, "nc", "-z", "-w", "3", "1.1.1.1", "443")
	t.Logf("dev -> 1.1.1.1:443 reachable=%v (08 §8.10)", err == nil)

	// Ctrl-C: the container goes, the session is revoked.
	out := d.stop(t)
	if !strings.Contains(out, "session web-dev revoked") {
		t.Errorf("dev.sh output:\n%s", out)
	}
	if strings.Contains(out, admin) || strings.Contains(out, session) {
		t.Error("dev.sh printed a token")
	}
	if _, err := docker("container", "inspect", devContainer); err == nil {
		t.Error("dev container still there")
	}
	if a := fetch(t, "GET", apiAddr, apiAddr, "/api/v1/status/brief", session, nil); a.code != 401 {
		t.Errorf("session after stop: %d", a.code)
	}

	// WRITES=1: changes reach claudam-control (which still refuses tiers not
	// open to sessions, 11 §6); credentials and the session routes do not.
	// The session is an operate one from the password and a code, logged in
	// on the web admin's address (11 §8.1).
	typed := op.password + "\n" + op.code(t) + "\n"
	d = startDev(t, root, tmp, true, typed)
	if a := devFetch(t, "GET", "/api/v1/session", devHost); !strings.Contains(string(a.body), `"label":"web-dev-writes"`) || !strings.Contains(string(a.body), `"scope":"operate"`) {
		t.Errorf("WRITES=1 session: %d %s", a.code, a.body)
	}
	if a := devFetch(t, "PATCH", "/api/v1/hosts/x/config", devHost); refusedBy(a) == "DevServer" {
		t.Errorf("WRITES=1 refused a change itself: %d %s", a.code, a.body)
	}
	for _, p := range []string{"/api/v1/tenants/aB3xQ9/credentials?confirm=aB3xQ9", "/api/v1/session"} {
		method := "GET"
		if p == "/api/v1/session" {
			method = "DELETE"
		}
		if a := devFetch(t, method, p, devHost); a.code != 403 || refusedBy(a) != "DevServer" {
			t.Errorf("WRITES=1 %s %s: %d %s", method, p, a.code, a.body)
		}
	}
	out = d.stop(t)
	if !strings.Contains(out, "session web-dev-writes revoked") {
		t.Errorf("dev.sh output:\n%s", out)
	}
	if strings.Contains(out, admin) || (op.password != "" && strings.Contains(out, op.password)) {
		t.Error("dev.sh printed the admin token or the password")
	}
}
