package harness

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"claudam/internal/control/app"
	"claudam/internal/control/keys"
	ccsync "claudam/internal/control/sync"
	"claudam/internal/pki"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// ControlKeysDir writes a claudam-control key directory whose CAs, client
// certificate, release key and controller id match this agent's fixture.
func (e *Env) ControlKeysDir() string {
	t := e.T
	t.Helper()
	dir := filepath.Join(t.TempDir(), "keys")
	if _, _, err := keys.Ensure(dir, time.Now()); err != nil {
		t.Fatal(err)
	}
	put := func(name string, data []byte) {
		p := filepath.Join(dir, name)
		_ = os.Chmod(p, 0o600)
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	put(keys.AgentCACert, e.PKI.AgentCA.CertPEM)
	put(keys.AgentCAKey, e.PKI.AgentCA.KeyPEM)
	put(keys.ControlCACert, e.PKI.ControlCA.CertPEM)
	put(keys.ControlCAKey, e.PKI.ControlCA.KeyPEM)
	put(keys.ClientCert, e.PKI.Client.CertPEM)
	put(keys.ClientKey, e.PKI.Client.KeyPEM)
	der, err := x509.MarshalPKCS8PrivateKey(e.PKI.ReleaseSK)
	if err != nil {
		t.Fatal(err)
	}
	put(keys.ReleaseSignKey, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	inst, _ := json.Marshal(keys.Instance{ControllerID: ControllerID, Epoch: 1})
	put(keys.InstanceFile, inst)
	return dir
}

// Control is an in-process claudam-control talking to this harness agent.
type Control struct {
	T       testing.TB
	App     *app.App
	DB      *pg.DB
	URL     string
	Token   string
	KeysDir string
	DBURL   string

	cancel context.CancelFunc
	done   chan struct{}
	once   sync.Once
}

// StartControl starts claudam-control on dbURL with keysDir. The agent's host is
// registered on first use.
func (e *Env) StartControl(dbURL, keysDir string, tune ...func(*app.Config)) *Control {
	t := e.T
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	cfg := app.Config{
		Listen:            ln.Addr().String(),
		DatabaseURL:       dbURL,
		KeysDir:           keysDir,
		ArtifactsDir:      filepath.Join(t.TempDir(), "agents"),
		ReconcileInterval: 2 * time.Second,
		LocalHosts:        []string{"127.0.0.1:" + strconv.Itoa(port)},
		TuneSync: func(c *ccsync.Config) {
			c.AgentURL = func(pg.Host) string { return "https://127.0.0.1:" + strconv.Itoa(e.Port) }
			c.EventInterval = 300 * time.Millisecond
			c.PollWait = 2 * time.Second
			c.HostScan = 200 * time.Millisecond
		},
	}
	for _, f := range tune {
		f(&cfg)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if testing.Verbose() {
		log = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
	ctx, cancel := context.WithCancel(context.Background())
	a, err := app.Open(ctx, cfg, log)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	c := &Control{T: t, App: a, DB: a.DB, URL: "http://" + ln.Addr().String(), Token: a.Keys.Token, KeysDir: keysDir, DBURL: dbURL,
		cancel: cancel, done: make(chan struct{})}
	if _, err := a.DB.GetHost(ctx, Node); err != nil {
		pin, _ := pki.PinPEM(e.PKI.Agent.CertPEM)
		if err := a.DB.AddHost(ctx, pg.Host{Name: Node, HostNumber: HostNumber, Address: "127.0.0.1", Phase: "Ready"}, pin); err != nil {
			t.Fatal(err)
		}
	}
	go func() {
		defer close(c.done)
		_ = a.Serve(ctx, ln)
	}()
	t.Cleanup(c.Stop)
	return c
}

// Stop shuts claudam-control down and waits for its loops to end.
func (c *Control) Stop() {
	c.once.Do(func() {
		c.cancel()
		select {
		case <-c.done:
		case <-time.After(15 * time.Second):
			c.T.Error("claudam-control did not stop")
		}
		c.App.Close()
	})
}

// Cancel stops claudam-control without waiting (used by in-process crash hooks).
func (c *Control) Cancel() { c.cancel() }

// Done is closed when Serve returned.
func (c *Control) Done() <-chan struct{} { return c.done }

// API calls the public API with the admin token and the allowed Host.
func (c *Control) API(method, path string, body any, hdr map[string]string) (int, []byte) {
	c.T.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.URL+path, r)
	if err != nil {
		c.T.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	for k, v := range hdr {
		if k == "Host" {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.T.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

// Declare stores a desired spec in the database and wakes the sync.
func (c *Control) Declare(kind, name string, spec any) int64 {
	c.T.Helper()
	b, err := resources.Canonicalize(spec)
	if err != nil {
		c.T.Fatal(err)
	}
	var gen int64
	err = c.DB.Tx(context.Background(), func(tx pgx.Tx) error {
		var err error
		gen, _, err = pg.PutResource(context.Background(), tx, Node, kind, name, b, nil)
		return err
	})
	if err != nil {
		c.T.Fatal(err)
	}
	c.App.Sync.Kick(Node)
	return gen
}

// WaitMirror waits until the status mirror shows phase at observed
// generation gen.
func (c *Control) WaitMirror(kind, name, phase string, gen int64, d time.Duration) pg.ResourceStatus {
	c.T.Helper()
	deadline := time.Now().Add(d)
	var last pg.ResourceStatus
	for time.Now().Before(deadline) {
		s, err := c.DB.GetStatus(context.Background(), Node, kind, name)
		if err == nil {
			last = s
			if s.Phase == phase && s.ObservedGeneration == gen {
				return s
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	c.T.Fatalf("mirror of %s/%s: phase %q gen %d, want %q gen %d", kind, name, last.Phase, last.ObservedGeneration, phase, gen)
	return last
}
