package enroll

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	agentfiles "claudam/deploy/agent"
	"claudam/internal/control/artifacts"
	"claudam/internal/control/keys"
	"claudam/internal/pki"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
	"claudam/internal/store/pg/pgtest"
	"claudam/test/fakessh"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Stop()
	os.Exit(code)
}

const testPassword = "root-pw-Zq8!unique"

// env is one enrollment test environment.
type env struct {
	t     *testing.T
	db    *pg.DB
	keys  *keys.Dir
	host  *fakessh.Host
	pve   *httptest.Server
	e     *Enroller
	logs  *bytes.Buffer
	agent string // fake agent program
}

func setup(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	db, err := pg.Open(ctx, pgtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	k, _, err := keys.Ensure(t.TempDir(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	artDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(artDir, "1.0.0"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(artDir, "1.0.0", "claudam-agent"), []byte(fakessh.FakeAgent), 0o755); err != nil {
		t.Fatal(err)
	}
	logs := &bytes.Buffer{}
	log := slog.New(slog.NewTextHandler(&lockedWriter{w: logs}, nil))
	if _, err := artifacts.Register(ctx, db, k, artDir, log); err != nil {
		t.Fatal(err)
	}
	h := fakessh.New(t, testPassword)
	pve := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(pve.Close)
	pvePort, _ := strconv.Atoi(strings.Split(pve.Listener.Addr().String(), ":")[1])

	// init.json: a real request for a key the "host" keeps.
	keyPEM, csr, err := pki.NewKeyAndCSR("pve01")
	if err != nil {
		t.Fatal(err)
	}
	_ = keyPEM
	ij, _ := json.Marshal(map[string]any{"csr": string(csr), "warnings": []string{}})
	_ = os.WriteFile(filepath.Join(h.Fake, "init.json"), ij, 0o644)
	writeProbe(t, h, true)

	if err := db.AddHost(ctx, pg.Host{Name: "pve01", HostNumber: 1, Address: "127.0.0.1", SSHPort: h.Port(),
		SSHHostKeyFPs: []string{"SHA256:" + strings.Repeat("A", 43), h.Fingerprint()}, PVECertFP: CertFingerprint(pve.Certificate().Raw),
		Phase: PhaseRegistered}, ""); err != nil {
		t.Fatal(err)
	}
	e := New(Options{DB: db, Keys: k, Log: log, PreferredVersion: "1.0.0", Root: h.Root, PVEPort: pvePort,
		DialTimeout: 5 * time.Second, AgentWait: time.Second,
		VerifyAgent: func(context.Context, pg.Host, string) error { return nil }})
	return &env{t: t, db: db, keys: k, host: h, pve: pve, e: e, logs: logs, agent: fakessh.FakeAgent}
}

type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

func writeProbe(t *testing.T, h *fakessh.Host, pass bool) {
	res := "Pass"
	if !pass {
		res = "Fail"
	}
	pj, _ := json.Marshal(map[string]any{"node": "pve01", "pass": pass, "checks": []map[string]any{
		{"id": "identity.root", "required": true, "result": "Pass"},
		{"id": "network.noPendingChanges", "required": true, "result": res},
		{"id": "apt.noSubscription", "required": false, "result": "Warn"},
	}, "disks": []any{}})
	if err := os.WriteFile(filepath.Join(h.Fake, "probe.json"), pj, 0o644); err != nil {
		t.Fatal(err)
	}
}

func (v *env) hostRow() pg.Host {
	h, err := v.db.GetHost(context.Background(), "pve01")
	if err != nil {
		v.t.Fatal(err)
	}
	return h
}

func (v *env) calls() string { return v.host.Calls() }

// The control-plane key installed under its comment from before the rename
// to claudam (cc-control, 08 rule 3.5) is found by its type and base64 and
// not appended again.
func TestEnrollKeepsKeyUnderOldComment(t *testing.T) {
	v := setup(t)
	ctx := context.Background()
	f := strings.Fields(v.keys.SSHPublic)
	old := f[0] + " " + f[1] + " cc-control\n"
	if err := os.WriteFile(v.host.Root+"/etc/pve/priv/authorized_keys", []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := v.e.Enroll(ctx, "pve01", []byte(testPassword), false); err != nil {
		t.Fatalf("enroll: %v (%s)", err, v.hostRow().EnrollError)
	}
	if got := v.host.Read("/etc/pve/priv/authorized_keys"); got != old {
		t.Fatalf("authorized_keys: %q", got)
	}
}

func TestEnrollEndToEnd(t *testing.T) {
	v := setup(t)
	ctx := context.Background()
	if err := v.e.Enroll(ctx, "pve01", []byte(testPassword), false); err != nil {
		t.Fatalf("enroll: %v (%s)", err, v.hostRow().EnrollError)
	}
	h := v.hostRow()
	if h.Phase != PhaseConverging || h.EnrollStep != StepDone || h.EnrollError != "" {
		t.Fatalf("host after enroll: %+v", h)
	}
	// No HostConfig yet: host changes start with the first PATCH (02 §2.3).
	if _, err := v.db.GetResource(ctx, "pve01", resources.KindHostConfig, "pve01"); !errors.Is(err, pg.ErrNotFound) {
		t.Fatalf("HostConfig declared by the enrollment: %v", err)
	}
	r := v.host.Root
	if got := v.host.Read("/etc/pve/priv/authorized_keys"); strings.Count(got, strings.TrimSpace(v.keys.SSHPublic)) != 1 {
		t.Fatalf("authorized_keys: %q", got)
	}
	if b, _ := os.ReadFile(r + "/opt/claudam-agent/releases/1.0.0/claudam-agent"); string(b) != v.agent {
		t.Fatal("agent program not uploaded")
	}
	for _, l := range []string{"/opt/claudam-agent/current", "/opt/claudam-agent/last-confirmed"} {
		if tgt, err := os.Readlink(r + l); err != nil || filepath.Base(tgt) != "1.0.0" {
			t.Fatalf("%s -> %s %v", l, tgt, err)
		}
	}
	for _, f := range agentfiles.Files {
		want, _ := agentfiles.FS.ReadFile(f.Name)
		if v.host.Read(f.Path) != string(want) {
			t.Fatalf("%s not installed", f.Path)
		}
	}
	y := v.host.Read("/etc/claudam-agent/agent.yaml")
	for _, want := range []string{"node: pve01", "hostNumber: 1", "publicAddress: 127.0.0.1", "wanBridge: vmbr0", h.PVECertFP} {
		if !strings.Contains(y, want) {
			t.Fatalf("agent.yaml lacks %q:\n%s", want, y)
		}
	}
	var ctl struct {
		ControllerID string   `json:"controllerId"`
		Epoch        int64    `json:"epoch"`
		Pins         []string `json:"pins"`
	}
	if err := json.Unmarshal([]byte(v.host.Read("/etc/claudam-agent/controller.json")), &ctl); err != nil ||
		ctl.ControllerID != v.keys.Instance.ControllerID || len(ctl.Pins) != 1 || ctl.Pins[0] != v.keys.ClientPin() {
		t.Fatalf("controller.json: %+v %v", ctl, err)
	}
	certPEM := v.host.Read("/etc/claudam-agent/tls/agent.crt")
	if err := pki.SignedBy([]byte(certPEM), v.keys.AgentCA.CertPEM, pki.ServerAuth, time.Now()); err != nil {
		t.Fatal(err)
	}
	a, _ := v.db.GetAgent(ctx, "pve01")
	if pin, _ := pki.PinPEM([]byte(certPEM)); a.CertPin != pin {
		t.Fatal("agent pin not stored")
	}
	if !strings.Contains(v.calls(), "systemctl enable claudam-fw-guard.service") || !strings.Contains(v.calls(), "systemctl restart claudam-agent.service") {
		t.Fatalf("calls: %s", v.calls())
	}
	if n := v.countEvents("CP_HOST_ENROLLED"); n != 1 {
		t.Fatalf("enrolled events %d", n)
	}
	v.noPasswordAnywhere()
}

func (v *env) countEvents(code string) int {
	var n int
	_ = v.db.Pool.QueryRow(context.Background(), `SELECT count(*) FROM events WHERE code = $1`, code).Scan(&n)
	return n
}

// The password appears nowhere: not in the database, the logs, the remote
// command lines (10 M2 notes; 06 M2 acceptance "密码").
func (v *env) noPasswordAnywhere() {
	v.t.Helper()
	if strings.Contains(v.logs.String(), testPassword) {
		v.t.Fatal("password in logs")
	}
	if strings.Contains(v.host.Commands(), testPassword) {
		v.t.Fatal("password on a remote command line")
	}
	var n int
	err := v.db.Pool.QueryRow(context.Background(), `
		SELECT (SELECT count(*) FROM events WHERE message LIKE '%'||$1||'%' OR details::text LIKE '%'||$1||'%')
		     + (SELECT count(*) FROM hosts WHERE enroll_error LIKE '%'||$1||'%')
		     + (SELECT count(*) FROM audit_log WHERE request_summary::text LIKE '%'||$1||'%')`, testPassword).Scan(&n)
	if err != nil || n != 0 {
		v.t.Fatalf("password in the database: %d %v", n, err)
	}
	filepath.WalkDir(v.host.Root, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if b, _ := os.ReadFile(p); bytes.Contains(b, []byte(testPassword)) {
				v.t.Fatalf("password written to %s", p)
			}
		}
		return nil
	})
}

func TestEnrollRefusesWrongFingerprints(t *testing.T) {
	v := setup(t)
	ctx := context.Background()
	_, _ = v.db.Pool.Exec(ctx, `UPDATE hosts SET ssh_host_key_fps = ARRAY['SHA256:`+strings.Repeat("B", 43)+`']`)
	err := v.e.Enroll(ctx, "pve01", []byte(testPassword), false)
	var fe *FingerprintError
	if !errors.As(err, &fe) || fe.What != "ssh" || fe.Seen != v.host.Fingerprint() {
		t.Fatalf("want ssh fingerprint error with the seen value, got %v", err)
	}
	if v.host.PasswordLogins() != 0 {
		t.Fatal("logged in with the password despite a wrong fingerprint")
	}
	if h := v.hostRow(); h.Phase != PhaseEnrollFailed || h.EnrollStep != StepFingerprints {
		t.Fatalf("host: %+v", h)
	}
	_, _ = v.db.Pool.Exec(ctx, `UPDATE hosts SET ssh_host_key_fps = ARRAY[$1], pve_cert_fp = $2`, v.host.Fingerprint(), strings.Repeat("00:", 31)+"00")
	err = v.e.Enroll(ctx, "pve01", []byte(testPassword), false)
	if !errors.As(err, &fe) || fe.What != "pve" {
		t.Fatalf("want pve fingerprint error, got %v", err)
	}
}

// Interrupting the enrollment at every remote command and rerunning it
// finishes the job without duplicating anything (06 M2 acceptance "幂等").
func TestEnrollInterruptedAtEveryCommandResumes(t *testing.T) {
	ref := setup(t)
	if err := ref.e.Enroll(context.Background(), "pve01", []byte(testPassword), false); err != nil {
		t.Fatal(err)
	}
	total := len(strings.Split(ref.host.Commands(), "\n"))
	for i := 1; i < total; i++ {
		t.Run(fmt.Sprintf("cmd%02d", i), func(t *testing.T) {
			v := setup(t)
			n := 0
			v.host.DropOn(func(string) bool { n++; return n == i })
			ctx := context.Background()
			if err := v.e.Enroll(ctx, "pve01", []byte(testPassword), false); err == nil {
				t.Fatalf("drop at command %d went unnoticed", i)
			}
			if h := v.hostRow(); h.Phase != PhaseEnrollFailed || h.EnrollError == "" {
				t.Fatalf("host after failure: %+v", h)
			}
			v.host.DropOn(nil)
			// The rerun may or may not need the password again, depending
			// on whether the key got installed.
			if err := v.e.Enroll(ctx, "pve01", []byte(testPassword), false); err != nil {
				t.Fatalf("rerun: %v", err)
			}
			if got := v.host.Read("/etc/pve/priv/authorized_keys"); strings.Count(got, strings.TrimSpace(v.keys.SSHPublic)) != 1 {
				t.Fatalf("authorized_keys after rerun: %q", got)
			}
			matches, _ := filepath.Glob(v.host.Root + "/*/*/*.claudam-tmp")
			if h := v.hostRow(); h.Phase != PhaseConverging || len(matches) > 0 {
				t.Fatalf("host %+v, temp files %v", h, matches)
			}
			v.noPasswordAnywhere()
		})
	}
}

func TestRerunNeedsNoPasswordAndKeepsCertificate(t *testing.T) {
	v := setup(t)
	ctx := context.Background()
	if err := v.e.Enroll(ctx, "pve01", []byte(testPassword), false); err != nil {
		t.Fatal(err)
	}
	cert1 := v.host.Read("/etc/claudam-agent/tls/agent.crt")
	if err := v.e.Enroll(ctx, "pve01", nil, false); err != nil {
		t.Fatal(err)
	}
	if v.host.PasswordLogins() != 1 {
		t.Fatalf("password logins: %d", v.host.PasswordLogins())
	}
	if v.host.Read("/etc/claudam-agent/tls/agent.crt") != cert1 {
		t.Fatal("certificate re-issued on a rerun")
	}
}

func TestEnrollFetchesRedactedRecordings(t *testing.T) {
	v := setup(t)
	dir := t.TempDir()
	v.e.o.RecordDir = dir
	rec, _ := json.Marshal(map[string]any{"path": "/version", "status": 200,
		"body": map[string]any{"data": map[string]any{"version": "9.3.1", "ticket": "PVE:secret-ticket"}}})
	_ = os.WriteFile(filepath.Join(v.host.Fake, "record.json"), rec, 0o644)
	if err := v.e.Enroll(context.Background(), "pve01", []byte(testPassword), false); err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(dir, "pve01", "*", "*.json"))
	if len(files) != 1 || filepath.Base(files[0]) != "_version.json" {
		t.Fatalf("recordings: %v", files)
	}
	b, _ := os.ReadFile(files[0])
	if strings.Contains(string(b), "secret-ticket") || !strings.Contains(string(b), "9.3.1") {
		t.Fatalf("recording not redacted or lost: %s", b)
	}
	if _, err := os.Stat(filepath.Join(v.host.Root, "var/lib/claudam-agent/tmp/probe-record")); !os.IsNotExist(err) {
		t.Fatal("remote recording directory left behind")
	}
}

func TestEnrollStopsOnFailedProbe(t *testing.T) {
	v := setup(t)
	writeProbe(t, v.host, false)
	err := v.e.Enroll(context.Background(), "pve01", []byte(testPassword), false)
	var pf *ProbeFailure
	if !errors.As(err, &pf) || len(pf.Failed) != 1 || pf.Failed[0] != "network.noPendingChanges" {
		t.Fatalf("got %v", err)
	}
	h := v.hostRow()
	if h.Phase != PhaseEnrollFailed || h.EnrollStep != StepProbe {
		t.Fatalf("host %+v", h)
	}
	if strings.Contains(v.calls(), "restart claudam-agent") {
		t.Fatal("agent started despite a failed probe")
	}
	var details string
	_ = v.db.Pool.QueryRow(context.Background(), `SELECT details::text FROM events WHERE code = 'CP_HOST_ENROLL_FAILED'`).Scan(&details)
	if !strings.Contains(details, "network.noPendingChanges") {
		t.Fatalf("probe report not kept: %s", details)
	}
}

func TestEnrollRefusesForeignIdentity(t *testing.T) {
	v := setup(t)
	_ = os.MkdirAll(v.host.Root+"/etc/claudam-agent", 0o700)
	_ = os.WriteFile(v.host.Root+"/etc/claudam-agent/agent.yaml", []byte("schema: 1\nnode: other\n"), 0o600)
	err := v.e.Enroll(context.Background(), "pve01", []byte(testPassword), false)
	if !errors.Is(err, errDiffers) {
		t.Fatalf("got %v", err)
	}
	if v.host.Read("/etc/claudam-agent/agent.yaml") != "schema: 1\nnode: other\n" {
		t.Fatal("identity overwritten")
	}
}

func TestReenrollUsesKeyAndReplacesControllerFiles(t *testing.T) {
	v := setup(t)
	ctx := context.Background()
	if err := v.e.Enroll(ctx, "pve01", []byte(testPassword), false); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(v.host.Root+"/etc/claudam-agent/controller.json", []byte(`{"controllerId":"ctl-old","epoch":7,"pins":["x"]}`), 0o600)
	cert1 := v.host.Read("/etc/claudam-agent/tls/agent.crt")
	if err := v.e.Enroll(ctx, "pve01", nil, true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(v.host.Read("/etc/claudam-agent/controller.json"), v.keys.Instance.ControllerID) {
		t.Fatal("controller.json not replaced")
	}
	if v.host.Read("/etc/claudam-agent/tls/agent.crt") == cert1 {
		t.Fatal("certificate not re-signed on re-enrollment")
	}
	if v.host.PasswordLogins() != 1 {
		t.Fatal("re-enrollment used the password")
	}
	// Without the key installed, a re-enrollment explains what to do.
	_ = os.WriteFile(v.host.Root+"/etc/pve/priv/authorized_keys", nil, 0o600)
	if err := v.e.Enroll(ctx, "pve01", nil, true); err == nil || !strings.Contains(err.Error(), "09 §3.3") {
		t.Fatalf("got %v", err)
	}
}

func TestReinstallKeepsStoreAndOptionallyResetsIt(t *testing.T) {
	v := setup(t)
	ctx := context.Background()
	if err := v.e.Enroll(ctx, "pve01", []byte(testPassword), false); err != nil {
		t.Fatal(err)
	}
	r := v.host.Root
	_ = os.MkdirAll(r+"/var/lib/claudam-agent/upgrade", 0o700)
	_ = os.WriteFile(r+"/var/lib/claudam-agent/agent.db", []byte("db"), 0o600)
	_ = os.WriteFile(r+"/var/lib/claudam-agent/upgrade/trial.json", []byte("{}"), 0o600)
	// A failed upgrade left current elsewhere.
	_ = os.MkdirAll(r+"/opt/claudam-agent/releases/2.0.0", 0o755)
	_ = os.Remove(r + "/opt/claudam-agent/current")
	_ = os.Symlink(r+"/opt/claudam-agent/releases/2.0.0", r+"/opt/claudam-agent/current")
	pinBefore, _ := v.db.GetAgent(ctx, "pve01")
	certBefore := v.host.Read("/etc/claudam-agent/tls/agent.crt")
	if err := v.db.UpdateAgentInfo(ctx, "pve01", "1.0.0", 1, "boot-1"); err != nil {
		t.Fatal(err)
	}

	if err := v.e.Reinstall(ctx, "pve01", ReinstallOptions{}); err != nil {
		t.Fatal(err)
	}
	if v.host.Read("/var/lib/claudam-agent/agent.db") != "db" {
		t.Fatal("store not kept")
	}
	if _, err := os.Stat(r + "/var/lib/claudam-agent/upgrade/trial.json"); !os.IsNotExist(err) {
		t.Fatal("trial.json kept")
	}
	if tgt, _ := os.Readlink(r + "/opt/claudam-agent/current"); filepath.Base(tgt) != "1.0.0" {
		t.Fatalf("current -> %s", tgt)
	}
	if a, _ := v.db.GetAgent(ctx, "pve01"); a.CertPin != pinBefore.CertPin {
		t.Fatal("pin changed without renewCertificate")
	}
	c := v.calls()
	if strings.Index(c, "systemctl stop claudam-agent.service") > strings.LastIndex(c, "systemctl restart claudam-agent.service") {
		t.Fatalf("order of stop/start: %s", c)
	}

	if err := v.e.Reinstall(ctx, "pve01", ReinstallOptions{ResetStore: true, RenewCertificate: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(r + "/var/lib/claudam-agent/agent.db"); !os.IsNotExist(err) {
		t.Fatal("store not moved aside")
	}
	if m, _ := filepath.Glob(r + "/var/lib/claudam-agent/agent.db.reset-*"); len(m) != 1 {
		t.Fatalf("store not kept aside: %v", m)
	}
	// The pin is over the public key, which the host keeps; the
	// certificate itself is new.
	if v.host.Read("/etc/claudam-agent/tls/agent.crt") == certBefore {
		t.Fatal("certificate not renewed")
	}
	if a, _ := v.db.GetAgent(ctx, "pve01"); a.CertPin != pinBefore.CertPin {
		t.Fatal("pin changed although the key did not")
	}
	if h := v.hostRow(); h.Phase != PhaseConverging || h.EnrollStep != "Reinstall/Done" {
		t.Fatalf("host %+v", h)
	}
}

// TestReinstallKeepsVersion: a reinstall skips the upgrade trial, so by
// default it installs the version the agent last reported, not the one
// built with this claudam-control (03 §4.3, 04 §10.4; R12 step 8 swapped
// 0e1dec8 for 6704450). It refuses before touching the host when that
// version is unknown or not in the library; bundledVersion installs the
// bundled one.
func TestReinstallKeepsVersion(t *testing.T) {
	v := setup(t)
	ctx := context.Background()
	const host = "pve01"
	if err := v.e.Enroll(ctx, host, []byte(testPassword), false); err != nil {
		t.Fatal(err)
	}
	r := v.host.Root
	current := func() string {
		tgt, _ := os.Readlink(r + "/opt/claudam-agent/current")
		return filepath.Base(tgt)
	}
	lastEvent := func() map[string]any {
		var d map[string]any
		if err := v.db.Pool.QueryRow(ctx, `SELECT details FROM events WHERE code = $1 ORDER BY id DESC LIMIT 1`,
			resources.EvCPAgentReinstalled).Scan(&d); err != nil {
			t.Fatal(err)
		}
		return d
	}
	refused := func(why string) {
		t.Helper()
		calls := v.calls()
		if _, err := v.e.ReinstallVersion(ctx, host, false); !errors.Is(err, ErrVersionUnavailable) {
			t.Fatalf("%s: ReinstallVersion %v", why, err)
		}
		if err := v.e.Reinstall(ctx, host, ReinstallOptions{}); !errors.Is(err, ErrVersionUnavailable) {
			t.Fatalf("%s: Reinstall %v", why, err)
		}
		if v.calls() != calls {
			t.Fatalf("%s: host touched: %s", why, strings.TrimPrefix(v.calls(), calls))
		}
	}

	// Never reported: refused.
	refused("version unknown")
	// Reported, but not in the library: refused.
	if err := v.db.UpdateAgentInfo(ctx, host, "0.9.0", 1, "boot-1"); err != nil {
		t.Fatal(err)
	}
	refused("version not registered")

	old := t.TempDir()
	_ = os.MkdirAll(filepath.Join(old, "0.9.0"), 0o755)
	if err := os.WriteFile(filepath.Join(old, "0.9.0", "claudam-agent"), []byte(v.agent+"\n# 0.9.0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := artifacts.Register(ctx, v.db, v.keys, old, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	if art, err := v.e.ReinstallVersion(ctx, host, false); err != nil || art.Version != "0.9.0" {
		t.Fatalf("ReinstallVersion: %v %v", art.Version, err)
	}
	if err := v.e.Reinstall(ctx, host, ReinstallOptions{}); err != nil {
		t.Fatal(err)
	}
	if c := current(); c != "0.9.0" {
		t.Fatalf("default reinstall: current -> %s, want the agent's 0.9.0", c)
	}
	if d := lastEvent(); d["version"] != "0.9.0" || d["bundledVersion"] != false {
		t.Fatalf("event details %v", d)
	}

	if err := v.e.Reinstall(ctx, host, ReinstallOptions{BundledVersion: true}); err != nil {
		t.Fatal(err)
	}
	if c := current(); c != "1.0.0" {
		t.Fatalf("bundled reinstall: current -> %s, want 1.0.0", c)
	}
	if d := lastEvent(); d["version"] != "1.0.0" || d["bundledVersion"] != true {
		t.Fatalf("event details %v", d)
	}
}

func TestBusyHostRefusesSecondRun(t *testing.T) {
	v := setup(t)
	if !v.e.lock("pve01") {
		t.Fatal("lock")
	}
	if err := v.e.Enroll(context.Background(), "pve01", nil, false); !errors.Is(err, ErrBusy) {
		t.Fatalf("got %v", err)
	}
	// The background starters refuse at once, before any answer is given
	// (the API answers 409 instead of a 202 for a job that never runs).
	if err := v.e.StartReinstall(context.Background(), "pve01", ReinstallOptions{}); !errors.Is(err, ErrBusy) {
		t.Fatalf("StartReinstall: %v", err)
	}
	if err := v.e.StartProbeTrial(context.Background(), "pve01"); !errors.Is(err, ErrBusy) {
		t.Fatalf("StartProbeTrial: %v", err)
	}
}

// The API reserves a host before moving it into Enrolling (03 §4.3): while
// reserved, nothing else takes it; EnrollReserved runs and gives it back.
func TestReserveHoldsTheHost(t *testing.T) {
	v := setup(t)
	release, ok := v.e.Reserve("pve01")
	if !ok {
		t.Fatal("reserve")
	}
	if _, again := v.e.Reserve("pve01"); again {
		t.Fatal("reserved twice")
	}
	if err := v.e.StartReinstall(context.Background(), "pve01", ReinstallOptions{}); !errors.Is(err, ErrBusy) {
		t.Fatalf("StartReinstall while reserved: %v", err)
	}
	if err := v.e.StartProbeTrial(context.Background(), "pve01"); !errors.Is(err, ErrBusy) {
		t.Fatalf("StartProbeTrial while reserved: %v", err)
	}
	if err := v.e.Enroll(context.Background(), "pve01", nil, false); !errors.Is(err, ErrBusy) {
		t.Fatalf("Enroll while reserved: %v", err)
	}
	pw := []byte(testPassword)
	if err := v.e.EnrollReserved(context.Background(), "pve01", pw, false, release); err != nil {
		t.Fatal(err)
	}
	if v.e.Busy("pve01") {
		t.Fatal("host still reserved after EnrollReserved")
	}
	for _, b := range pw {
		if b != 0 {
			t.Fatal("password not cleared")
		}
	}
	release() // a second release does nothing
	if r2, ok := v.e.Reserve("pve01"); !ok {
		t.Fatal("reserve after release")
	} else {
		r2()
	}
}

func TestFingerprintNormalization(t *testing.T) {
	fp := "SHA256:" + strings.Repeat("a", 43)
	if got, err := NormalizeSSHFingerprint("256 " + fp + " root@metal (ED25519)"); err != nil || got != fp {
		t.Fatalf("%s %v", got, err)
	}
	hexfp := strings.Repeat("ab:", 31) + "ab"
	if got, err := NormalizePVEFingerprint("sha256 Fingerprint=" + hexfp); err != nil || got != strings.ToUpper(hexfp) {
		t.Fatalf("%s %v", got, err)
	}
	if _, err := NormalizePVEFingerprint("AB:CD"); err == nil {
		t.Fatal("short fingerprint accepted")
	}
}
