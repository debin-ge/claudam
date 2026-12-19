// Package harness runs a real claudam-agent process (test build, with the fake
// resource and env-driven fault points) against the simulated PVE, with the
// full TLS setup of 03 §1.1. Crash injection kills the process at a named
// point (CLAUDAM_FAULT_POINT); restarting reuses the same root directory.
package harness

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"claudam/internal/agent/config"
	"claudam/internal/pki"
	"claudam/test/fakepve"
)

// Node and identity used by every harness agent.
const (
	Node          = "pve01"
	HostNumber    = 1
	PublicAddress = "203.0.113.121"
	ControllerID  = "ctl-test"
	pveToken      = "claudam-agent@pve!agent=s3cret-token"
	// FaultExitCode equals faults.ExitCode (test builds only).
	FaultExitCode = 86
)

// raceEnabled is set by race.go when the tests run under -race; the agent
// subprocess is then built with the race detector too.
var raceEnabled bool

var (
	buildOnce sync.Once
	binPath   string
	buildErr  error
)

// repoRoot finds the module root from this file's location.
func repoRoot() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

// AgentBinary builds the test agent once per test process.
func AgentBinary(t testing.TB) string {
	buildOnce.Do(func() {
		dir, err := os.MkdirTemp("", "claudam-agent-bin-")
		if err != nil {
			buildErr = err
			return
		}
		binPath = filepath.Join(dir, "claudam-agent")
		args := []string{"build", "-tags", "fakeresource", "-o", binPath}
		if raceEnabled {
			args = append(args, "-race")
		}
		cmd := exec.Command("go", append(args, "./cmd/claudam-agent")...)
		cmd.Dir = repoRoot()
		out, err := cmd.CombinedOutput()
		if err != nil {
			buildErr = fmt.Errorf("build claudam-agent: %v\n%s", err, out)
		}
	})
	if buildErr != nil {
		t.Fatal(buildErr)
	}
	return binPath
}

// PKI holds the test certificate material.
type PKI struct {
	ControlCA pki.KeyPair
	AgentCA   pki.KeyPair
	Client    pki.KeyPair
	Agent     pki.KeyPair
	ClientPin string
	ReleaseSK ed25519.PrivateKey
	ReleasePK ed25519.PublicKey
}

// NewPKI creates CAs and leaf certificates.
func NewPKI(t testing.TB) *PKI {
	now := time.Now()
	p := &PKI{}
	var err error
	if p.ControlCA, err = pki.NewCA("claudam control CA", 365*24*time.Hour, now); err != nil {
		t.Fatal(err)
	}
	if p.AgentCA, err = pki.NewCA("claudam agent CA", 24*time.Hour, now); err != nil {
		t.Fatal(err)
	}
	// More than 30 days, so claudam-control does not rotate it (03 §3.6).
	if p.Client, err = pki.IssueLeaf(p.ControlCA, pki.LeafSpec{CommonName: ControllerID, Usage: pki.ClientAuth, Validity: 90 * 24 * time.Hour}, now); err != nil {
		t.Fatal(err)
	}
	if p.Agent, err = pki.IssueLeaf(p.AgentCA, pki.LeafSpec{CommonName: Node, IPs: []net.IP{net.ParseIP("127.0.0.1")}, Usage: pki.ServerAuth, Validity: time.Hour}, now); err != nil {
		t.Fatal(err)
	}
	if p.ClientPin, err = pki.PinPEM(p.Client.CertPEM); err != nil {
		t.Fatal(err)
	}
	if p.ReleasePK, p.ReleaseSK, err = ed25519.GenerateKey(rand.Reader); err != nil {
		t.Fatal(err)
	}
	return p
}

// Env is one agent under test.
type Env struct {
	T     testing.TB
	Root  string
	Paths config.Paths
	PVE   *fakepve.Server
	PKI   *PKI
	Port  int
	Epoch int64

	mu     sync.Mutex
	cmd    *exec.Cmd
	stderr *bytes.Buffer
	exited chan struct{}
	code   int

	client *http.Client
}

// New prepares an agent root and starts the simulated PVE. The agent is not
// started.
func New(t testing.TB) *Env {
	t.Helper()
	root := t.TempDir()
	srv := fakepve.New(Node, pveToken)
	url, fp := srv.Start()
	t.Cleanup(srv.Close)
	e := &Env{T: t, Root: root, Paths: config.Paths{Root: root}, PVE: srv, PKI: NewPKI(t), Port: freePort(t), Epoch: 1}
	p := e.Paths
	write := func(path string, data []byte, mode os.FileMode) {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, mode); err != nil {
			t.Fatal(err)
		}
	}
	yaml := fmt.Sprintf(`schema: 1
node: %s
hostNumber: %d
publicAddress: %s
wanBridge: vmbr0
listen: ["127.0.0.1:%d"]
canaryPort: %d
pve:
  endpoint: %s
  tokenFile: /etc/claudam-agent/pve-token
  certFingerprint: "%s"
`, Node, HostNumber, PublicAddress, e.Port, freePort(t), url, fp)
	write(p.AgentYAML(), []byte(yaml), 0o644)
	write(p.PVEToken(), []byte(pveToken+"\n"), 0o600)
	write(p.TLSKey(), e.PKI.Agent.KeyPEM, 0o600)
	write(p.TLSCert(), e.PKI.Agent.CertPEM, 0o644)
	write(p.ControlCA(), e.PKI.ControlCA.CertPEM, 0o644)
	write(p.AgentCA(), e.PKI.AgentCA.CertPEM, 0o644)
	der, err := x509.MarshalPKIXPublicKey(e.PKI.ReleasePK)
	if err != nil {
		t.Fatal(err)
	}
	write(p.ReleasePub(), pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0o444)
	write(p.Abs("/proc/sys/kernel/random/boot_id"), []byte("boot-1\n"), 0o644)
	if err := config.WriteController(p.ControllerJSON(), config.Controller{ControllerID: ControllerID, Epoch: 1, Pins: []string{e.PKI.ClientPin}}); err != nil {
		t.Fatal(err)
	}
	e.client = e.newClient(e.PKI.Client)
	t.Cleanup(func() {
		e.Kill()
		if strings.Contains(e.Logs(), "WARNING: DATA RACE") {
			t.Errorf("data race in the agent process:\n%s", e.Logs())
		}
	})
	return e
}

func freePort(t testing.TB) int {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func (e *Env) newClient(kp pki.KeyPair) *http.Client {
	pin, err := pki.PinPEM(e.PKI.Agent.CertPEM)
	if err != nil {
		e.T.Fatal(err)
	}
	cfg, err := pki.ClientConfig(kp, e.PKI.AgentCA.CertPEM, pin)
	if err != nil {
		e.T.Fatal(err)
	}
	return &http.Client{Timeout: 90 * time.Second, Transport: &http.Transport{TLSClientConfig: cfg, DisableKeepAlives: true}}
}

// Start runs the agent; extra environment entries (CLAUDAM_FAULT_POINT=…) are
// passed through. It waits until /v1/info answers unless a fault is
// configured (the process may exit before serving).
func (e *Env) Start(env ...string) {
	e.T.Helper()
	bin := AgentBinary(e.T)
	cmd := exec.Command(bin, "run", "--root", e.Root, "--task-poll", "20ms")
	cmd.Env = append(os.Environ(), env...)
	e.mu.Lock()
	buf := e.stderr
	if buf == nil {
		buf = &bytes.Buffer{}
	}
	fmt.Fprintf(buf, "----- start %s -----\n", strings.Join(env, " "))
	e.mu.Unlock()
	cmd.Stderr = &lockedWriter{w: buf, mu: &e.mu}
	cmd.Stdout = cmd.Stderr
	if err := cmd.Start(); err != nil {
		e.T.Fatal(err)
	}
	exited := make(chan struct{})
	e.mu.Lock()
	e.cmd, e.stderr, e.exited, e.code = cmd, buf, exited, -1
	e.mu.Unlock()
	go func() {
		err := cmd.Wait()
		code := 0
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		}
		e.mu.Lock()
		e.code = code
		e.mu.Unlock()
		close(exited)
	}()
	faulted := false
	for _, kv := range env {
		if strings.HasPrefix(kv, "CLAUDAM_FAULT_POINT=") {
			faulted = true
		}
	}
	if !faulted {
		e.WaitReady(15 * time.Second)
	}
}

type lockedWriter struct {
	w  io.Writer
	mu *sync.Mutex
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// Logs returns the agent's output so far.
func (e *Env) Logs() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.stderr == nil {
		return ""
	}
	return e.stderr.String()
}

// WaitReady polls /v1/info until it answers 200.
func (e *Env) WaitReady(d time.Duration) {
	e.T.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if e.Exited() {
			e.T.Fatalf("agent exited (code %d) before becoming ready:\n%s", e.ExitCode(), e.Logs())
		}
		st, _, _ := e.Do("GET", "/v1/info", nil, nil)
		if st == http.StatusOK {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	e.T.Fatalf("agent not ready after %s:\n%s", d, e.Logs())
}

// Exited reports whether the process has ended.
func (e *Env) Exited() bool {
	e.mu.Lock()
	ch := e.exited
	e.mu.Unlock()
	if ch == nil {
		return true
	}
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// ExitCode returns the exit code once exited (-1 while running).
func (e *Env) ExitCode() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.code
}

// WaitExit waits for the process to end and returns its exit code.
func (e *Env) WaitExit(d time.Duration) int {
	e.T.Helper()
	e.mu.Lock()
	ch := e.exited
	e.mu.Unlock()
	if ch == nil {
		return e.ExitCode()
	}
	select {
	case <-ch:
		return e.ExitCode()
	case <-time.After(d):
		e.T.Fatalf("agent did not exit within %s:\n%s", d, e.Logs())
		return -1
	}
}

// WaitCrash waits for an injected-fault exit.
func (e *Env) WaitCrash(d time.Duration) {
	e.T.Helper()
	if code := e.WaitExit(d); code != FaultExitCode {
		e.T.Fatalf("agent exited with %d, want fault exit %d:\n%s", code, FaultExitCode, e.Logs())
	}
}

// Kill ends the process with SIGKILL.
func (e *Env) Kill() {
	e.mu.Lock()
	cmd, ch := e.cmd, e.exited
	e.mu.Unlock()
	if cmd == nil || cmd.Process == nil || ch == nil {
		return
	}
	select {
	case <-ch:
		return
	default:
	}
	_ = cmd.Process.Kill()
	<-ch
}

// Stop ends the process with SIGTERM.
func (e *Env) Stop() {
	e.mu.Lock()
	cmd, ch := e.cmd, e.exited
	e.mu.Unlock()
	if cmd == nil || ch == nil {
		return
	}
	_ = cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		e.Kill()
	}
}

// ---------- client ----------

// Do sends a request with the controller headers. body may be []byte or a
// value to marshal.
func (e *Env) Do(method, path string, body any, hdr map[string]string) (int, []byte, http.Header) {
	return e.DoWith(e.client, ControllerID, e.Epoch, method, path, body, hdr)
}

// DoWith sends a request with an explicit client and controller identity.
func (e *Env) DoWith(c *http.Client, id string, epoch int64, method, path string, body any, hdr map[string]string) (int, []byte, http.Header) {
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case []byte:
		rd = bytes.NewReader(b)
	case io.Reader:
		rd = b
	default:
		j, err := json.Marshal(b)
		if err != nil {
			e.T.Fatal(err)
		}
		rd = bytes.NewReader(j)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, "https://127.0.0.1:"+strconv.Itoa(e.Port)+path, rd)
	if err != nil {
		e.T.Fatal(err)
	}
	req.Header.Set("Claudam-Controller", fmt.Sprintf("%s;epoch=%d", id, epoch))
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := c.Do(req)
	if err != nil {
		return 0, []byte(err.Error()), nil
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b, resp.Header
}

// ClientFor returns an HTTP client using another client certificate.
func (e *Env) ClientFor(kp pki.KeyPair) *http.Client { return e.newClient(kp) }

// TLSConfigFor returns a raw TLS client config (for handshake tests).
func (e *Env) TLSConfigFor(kp pki.KeyPair) *tls.Config {
	pin, _ := pki.PinPEM(e.PKI.Agent.CertPEM)
	cfg, err := pki.ClientConfig(kp, e.PKI.AgentCA.CertPEM, pin)
	if err != nil {
		e.T.Fatal(err)
	}
	return cfg
}

// MustJSON decodes a response body.
func MustJSON(t testing.TB, b []byte, out any) {
	t.Helper()
	if err := json.Unmarshal(b, out); err != nil {
		t.Fatalf("decode %s: %v", b, err)
	}
}

// RefreshClient rebuilds the default client from e.PKI (after a
// certificate renewal).
func (e *Env) RefreshClient() { e.client = e.newClient(e.PKI.Client) }
