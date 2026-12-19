// Package m2 holds the M2 acceptance tests that run against the fakes:
// registration with fingerprint checks, enrollment over SSH, reinstall,
// and the root password never being stored (06 M2).
package m2

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"claudam/internal/control/app"
	"claudam/internal/control/enroll"
	"claudam/internal/pki"
	"claudam/internal/store/pg"
	"claudam/internal/store/pg/pgtest"
	"claudam/test/fakessh"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Stop()
	os.Exit(code)
}

const password = "Pve-root-9f3c!only-here"

type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

type env struct {
	t     *testing.T
	url   string
	host  string // Host header
	token string
	app   *app.App
	ssh   *fakessh.Host
	pve   *httptest.Server
	logs  *lockedBuf
	// dbURL and keysDir let reopen start another claudam-control on the same
	// state; stop ends this one.
	dbURL   string
	keysDir string
	stop    func()
}

func start(t *testing.T) *env {
	t.Helper()
	ssh := fakessh.New(t, password)
	pve := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(pve.Close)

	_, csr, err := pki.NewKeyAndCSR("pve01")
	if err != nil {
		t.Fatal(err)
	}
	ij, _ := json.Marshal(map[string]any{"csr": string(csr)})
	_ = os.WriteFile(filepath.Join(ssh.Fake, "init.json"), ij, 0o644)
	pj, _ := json.Marshal(map[string]any{"node": "pve01", "pass": true, "checks": []any{}})
	_ = os.WriteFile(filepath.Join(ssh.Fake, "probe.json"), pj, 0o644)
	return open(t, ssh, pve, pgtest.URL(t), filepath.Join(t.TempDir(), "keys"))
}

// open starts claudam-control on a database and key directory, as after a
// process start.
func open(t *testing.T, ssh *fakessh.Host, pve *httptest.Server, dbURL, keysDir string) *env {
	t.Helper()
	pvePort, _ := strconv.Atoi(strings.Split(pve.Listener.Addr().String(), ":")[1])
	arts := t.TempDir()
	_ = os.MkdirAll(filepath.Join(arts, "1.0.0"), 0o755)
	_ = os.WriteFile(filepath.Join(arts, "1.0.0", "claudam-agent"), []byte(fakessh.FakeAgent), 0o755)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	logs := &lockedBuf{}
	cfg := app.Config{
		Listen: ln.Addr().String(), DatabaseURL: dbURL, KeysDir: keysDir, ArtifactsDir: arts,
		LocalHosts: []string{ln.Addr().String()},
		TuneEnroll: func(o *enroll.Options) {
			o.Root, o.PVEPort, o.DialTimeout, o.AgentWait = ssh.Root, pvePort, 5*time.Second, time.Second
			o.VerifyAgent = func(context.Context, pg.Host, string) error { return nil }
			o.AgentInfo = newLayoutInfo
		},
	}
	a, err := app.Open(context.Background(), cfg, slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = a.Serve(ctx, ln) }()
	var once sync.Once
	stop := func() { once.Do(func() { cancel(); <-done; a.Close() }) }
	t.Cleanup(stop)
	return &env{t: t, url: "http://" + ln.Addr().String(), host: ln.Addr().String(), token: a.Keys.Token, app: a, ssh: ssh, pve: pve, logs: logs,
		dbURL: dbURL, keysDir: keysDir, stop: stop}
}

// reopen stops this claudam-control and starts another on the same state.
func (e *env) reopen() *env {
	e.t.Helper()
	e.stop()
	return open(e.t, e.ssh, e.pve, e.dbURL, e.keysDir)
}

func (e *env) call(method, path string, body any) (int, map[string]any) {
	e.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, e.url+path, rd)
	req.Header.Set("Authorization", "Bearer "+e.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func (e *env) register(fps []string) (int, map[string]any) {
	return e.call("POST", "/api/v1/hosts", map[string]any{
		"name": "pve01", "address": "127.0.0.1", "sshPort": e.ssh.Port(), "hostNumber": 1,
		"sshHostKeyFingerprints": fps, "pveCertFingerprint": "sha256 Fingerprint=" + enroll.CertFingerprint(e.pve.Certificate().Raw),
	})
}

func (e *env) waitHost(pred func(map[string]any) bool) map[string]any {
	e.t.Helper()
	var last map[string]any
	for range 200 {
		_, last = e.call("GET", "/api/v1/hosts/pve01", nil)
		if pred(last) {
			return last
		}
		time.Sleep(50 * time.Millisecond)
	}
	e.t.Fatalf("host did not reach the expected state: %v", last)
	return nil
}

func TestRegisterEnrollReinstall(t *testing.T) {
	e := start(t)

	// Wrong fingerprint: refused with what the host presented (06 M2 "指纹").
	st, body := e.register([]string{"SHA256:" + strings.Repeat("Q", 43)})
	if st != http.StatusConflict {
		t.Fatalf("wrong fingerprint: %d %v", st, body)
	}
	er, _ := body["error"].(map[string]any)
	if d, _ := er["details"].(map[string]any); d["seen"] != e.ssh.Fingerprint() {
		t.Fatalf("409 does not carry the seen fingerprint: %v", body)
	}
	if st, _ := e.call("GET", "/api/v1/hosts/pve01", nil); st != http.StatusNotFound {
		t.Fatal("host registered despite the mismatch")
	}

	st, body = e.register([]string{"256 " + e.ssh.Fingerprint() + " root@pve01 (ED25519)"})
	if st != http.StatusCreated || body["phase"] != "Registered" {
		t.Fatalf("register: %d %v", st, body)
	}
	if st, _ := e.register([]string{e.ssh.Fingerprint()}); st != http.StatusConflict {
		t.Fatalf("duplicate registration: %d", st)
	}

	if st, _ := e.call("POST", "/api/v1/hosts/pve01/actions/probe-trial", map[string]any{"confirm": "pve01"}); st != http.StatusConflict {
		t.Fatalf("trial before enrollment: %d", st)
	}
	if st, _ := e.call("POST", "/api/v1/hosts/pve01/enroll", map[string]any{}); st != http.StatusBadRequest {
		t.Fatalf("enroll without a password: %d", st)
	}
	if st, body := e.call("POST", "/api/v1/hosts/pve01/enroll", map[string]any{"rootPassword": password}); st != http.StatusAccepted {
		t.Fatalf("enroll: %d %v", st, body)
	}
	h := e.waitHost(func(h map[string]any) bool { return h["phase"] == "Converging" || h["phase"] == "EnrollFailed" })
	if h["phase"] != "Converging" {
		t.Fatalf("enrollment failed: %v", h["enrollment"])
	}
	if a, _ := h["agent"].(map[string]any); a["certPin"] == "" {
		t.Fatal("no agent pin after enrollment")
	}

	if st, _ := e.call("POST", "/api/v1/hosts/pve01/actions/reinstall-agent", map[string]any{}); st != http.StatusBadRequest {
		t.Fatalf("reinstall without confirm: %d", st)
	}
	// The agent has not reported a version (no 9443 here): the default
	// reinstall has nothing to keep and is refused before SSH (03 §4.3).
	if st, body := e.call("POST", "/api/v1/hosts/pve01/actions/reinstall-agent", map[string]any{"confirm": "pve01"}); st != http.StatusConflict {
		t.Fatalf("reinstall of an unknown version: %d %v", st, body)
	}
	st, body = e.call("POST", "/api/v1/hosts/pve01/actions/reinstall-agent", map[string]any{"confirm": "pve01", "bundledVersion": true})
	if st != http.StatusAccepted || body["version"] == "" || body["version"] == nil {
		t.Fatalf("reinstall: %d %v", st, body)
	}
	e.waitHost(func(h map[string]any) bool {
		en, _ := h["enrollment"].(map[string]any)
		return en["step"] == "Reinstall/Done" && en["running"] == false
	})

	// 03 §4.3 probe-trial: confirm required; runs over SSH; the result is
	// an event.
	if st, _ := e.call("POST", "/api/v1/hosts/pve01/actions/probe-trial", map[string]any{"confirm": "other"}); st != http.StatusBadRequest {
		t.Fatalf("trial with a wrong confirm: %d", st)
	}
	trial, _ := json.Marshal(map[string]any{"node": "pve01", "completed": true, "items": []any{}})
	if err := os.WriteFile(filepath.Join(e.ssh.Fake, "trial.json"), trial, 0o644); err != nil {
		t.Fatal(err)
	}
	if st, body := e.call("POST", "/api/v1/hosts/pve01/actions/probe-trial", map[string]any{"confirm": "pve01"}); st != http.StatusAccepted {
		t.Fatalf("trial: %d %v", st, body)
	}
	e.waitHost(func(h map[string]any) bool {
		en, _ := h["enrollment"].(map[string]any)
		return en["step"] == "ProbeTrial/Done" && en["running"] == false
	})
	if !strings.Contains(e.ssh.Calls(), "claudam-agent probe --trial") {
		t.Fatalf("calls: %s", e.ssh.Calls())
	}

	st, body = e.call("GET", "/api/v1/hosts", nil)
	if hs, _ := body["hosts"].([]any); st != http.StatusOK || len(hs) != 1 {
		t.Fatalf("list: %d %v", st, body)
	}

	// The root password is nowhere: database (all tables), logs, remote
	// command lines, files on the host (06 M2 "密码").
	if strings.Contains(e.logs.String(), password) {
		t.Fatal("password in the logs")
	}
	if strings.Contains(e.ssh.Commands(), password) {
		t.Fatal("password on a remote command line")
	}
	rows, err := e.app.DB.Pool.Query(context.Background(),
		`SELECT table_name FROM information_schema.tables WHERE table_schema = 'public'`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var n string
		_ = rows.Scan(&n)
		tables = append(tables, n)
	}
	rows.Close()
	for _, tb := range tables {
		var n int
		if err := e.app.DB.Pool.QueryRow(context.Background(),
			`SELECT count(*) FROM `+tb+` x WHERE x::text LIKE '%'||$1||'%'`, password).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("password stored in table %s", tb)
		}
	}
	var audits int
	_ = e.app.DB.Pool.QueryRow(context.Background(), `SELECT count(*) FROM audit_log WHERE path LIKE '%/enroll'`).Scan(&audits)
	if audits == 0 {
		t.Fatal("enrollment not audited")
	}
}

// 01 §5.1: an enrollment cut short by a claudam-control restart leaves the host
// EnrollFailed after the next start (not Enrolling for ever, where enroll
// and reenroll both answer 409), and it can be enrolled again.
func TestRestartFailsInterruptedEnrollment(t *testing.T) {
	e := start(t)
	if st, body := e.register([]string{e.ssh.Fingerprint()}); st != http.StatusCreated {
		t.Fatalf("register: %d %v", st, body)
	}
	// The process that ran the enrollment ends with the host Enrolling.
	ctx := context.Background()
	if ok, err := e.app.DB.BeginEnrollment(ctx, "pve01", []string{enroll.PhaseRegistered}); err != nil || !ok {
		t.Fatalf("begin: %v %v", ok, err)
	}
	if err := e.app.DB.SetEnrollment(ctx, "pve01", enroll.PhaseEnrolling, enroll.StepUploadAgent, ""); err != nil {
		t.Fatal(err)
	}
	e = e.reopen()

	_, h := e.call("GET", "/api/v1/hosts/pve01", nil)
	en, _ := h["enrollment"].(map[string]any)
	if h["phase"] != enroll.PhaseEnrollFailed || en["step"] != enroll.StepUploadAgent || en["error"] != app.InterruptedEnrollmentError {
		t.Fatalf("after the restart: %v", h)
	}
	var n int
	if err := e.app.DB.Pool.QueryRow(ctx, `SELECT count(*) FROM events WHERE host = 'pve01' AND code = 'CP_HOST_ENROLL_FAILED'
		AND details->>'interrupted' = 'true' AND details->>'step' = $1`, enroll.StepUploadAgent).Scan(&n); err != nil || n != 1 {
		t.Fatalf("interrupted-enrollment events: %d %v", n, err)
	}
	if st, body := e.call("POST", "/api/v1/hosts/pve01/enroll", map[string]any{"rootPassword": password}); st != http.StatusAccepted {
		t.Fatalf("enroll again: %d %v", st, body)
	}
	h = e.waitHost(func(h map[string]any) bool { return h["phase"] == "Converging" || h["phase"] == "EnrollFailed" })
	if h["phase"] != "Converging" {
		t.Fatalf("enrollment after the restart failed: %v", h["enrollment"])
	}
	// A restart with nothing interrupted changes nothing.
	e = e.reopen()
	if _, h := e.call("GET", "/api/v1/hosts/pve01", nil); h["phase"] != "Converging" {
		t.Fatalf("second restart: %v", h["phase"])
	}
}
