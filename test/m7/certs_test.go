//go:build fakeresource

package m7

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"claudam/internal/control/keys"
	ccsync "claudam/internal/control/sync"
	"claudam/internal/faults"
	"claudam/internal/pki"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
	"claudam/test/harness"
)

func fastCertChecks(t *testing.T) {
	old := ccsync.CertCheckInterval
	ccsync.CertCheckInterval = 300 * time.Millisecond
	t.Cleanup(func() { ccsync.CertCheckInterval = old })
}

func waitAgent(t *testing.T, db *pg.DB, what string, ok func(pg.Agent) bool) pg.Agent {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		a, err := db.GetAgent(context.Background(), harness.Node)
		if err == nil && ok(a) {
			return a
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: agent row %+v (%v)", what, a, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// 06 M7 「证书」: an agent certificate within 30 days of expiry is renewed; the
// session reconnects pinned to the new certificate and keeps delivering.
func TestAgentCertRenewal(t *testing.T) {
	fastCertChecks(t)
	e, c, _ := takeoverEnv(t)
	ctx := context.Background()
	a0, _ := c.DB.GetAgent(ctx, harness.Node)
	if _, err := c.DB.Pool.Exec(ctx, `UPDATE agents SET cert_not_after = now() + interval '1 day' WHERE host = $1`, harness.Node); err != nil {
		t.Fatal(err)
	}
	a := waitAgent(t, c.DB, "renewal", func(a pg.Agent) bool { return a.CertPin != a0.CertPin && a.NextCertPin == "" })
	if a.CertNotAfter == nil || time.Until(*a.CertNotAfter) < keys.AgentCertValidity-time.Hour {
		t.Fatalf("not after %v", a.CertNotAfter)
	}
	if countEvents(t, c, resources.EvCPCertRenewed) != 1 {
		t.Fatal("no CP_CERT_RENEWED")
	}
	// The agent serves the new certificate and the session still works.
	cert, err := os.ReadFile(e.Paths.TLSCert())
	if err != nil {
		t.Fatal(err)
	}
	if pin, _ := pki.PinPEM(cert); pin != a.CertPin {
		t.Fatalf("agent.crt pin %s, recorded %s", pin, a.CertPin)
	}
	g := c.Declare(fake, "f2", fakeSpec("", 311))
	c.WaitMirror(fake, "f2", "Ready", g, 30*time.Second)
	// Not due any more: no second renewal.
	time.Sleep(time.Second)
	if countEvents(t, c, resources.EvCPCertRenewed) != 1 {
		t.Fatal("renewed twice")
	}
}

// claudam-control dies after the agent installed the new certificate and
// before the database recorded it: the next claudam-control accepts both pins
// and finishes the renewal.
func TestAgentCertRenewalCrash(t *testing.T) {
	fastCertChecks(t)
	e, c, keysDir := takeoverEnv(t)
	ctx := context.Background()
	a0, _ := c.DB.GetAgent(ctx, harness.Node)
	hit := make(chan struct{})
	var once sync.Once
	restore := faults.Set(func(p string) {
		if p != "certs:installed" {
			return
		}
		fired := false
		once.Do(func() { fired = true })
		if fired {
			close(hit)
			c.Cancel()
			runtime.Goexit()
		}
	})
	if _, err := c.DB.Pool.Exec(ctx, `UPDATE agents SET cert_not_after = now() + interval '1 day' WHERE host = $1`, harness.Node); err != nil {
		t.Fatal(err)
	}
	select {
	case <-hit:
	case <-time.After(30 * time.Second):
		t.Fatal("fault point never hit")
	}
	restore()
	c.Stop()
	db, err := pg.Open(ctx, c.DBURL)
	if err != nil {
		t.Fatal(err)
	}
	a, err := db.GetAgent(ctx, harness.Node)
	db.Close()
	if err != nil || a.CertPin != a0.CertPin || a.NextCertPin == "" {
		t.Fatalf("after the crash %+v %v", a, err)
	}
	c2 := e.StartControl(c.DBURL, keysDir)
	a = waitAgent(t, c2.DB, "finish", func(x pg.Agent) bool { return x.CertPin == a.NextCertPin && x.NextCertPin == "" })
	g := c2.Declare(fake, "f2", fakeSpec("", 311))
	c2.WaitMirror(fake, "f2", "Ready", g, 30*time.Second)
}

// 06 M7 「证书」: the controller's client certificate is replaced; the
// agent is moved to the new pin in two steps and the old certificate is
// dropped. A host offline during the rotation keeps the old pin and is
// moved when it comes back; the old certificate stays until then.
func TestClientCertRotation(t *testing.T) {
	fastCertChecks(t)
	e, c, keysDir := takeoverEnv(t)
	ctx := context.Background()
	k := c.App.Keys
	oldPin := k.ClientPin()

	e.Stop()
	if err := c.App.Sync.RotateClientCert(ctx); err != nil {
		t.Fatal(err)
	}
	newPin := k.ClientPin()
	if newPin == oldPin || k.PrevClientPin() != oldPin {
		t.Fatalf("rotation: %s -> %s (prev %s)", oldPin, newPin, k.PrevClientPin())
	}
	if err := c.App.Sync.CheckClientCert(ctx); err != nil {
		t.Fatal(err)
	}
	a, _ := c.DB.GetAgent(ctx, harness.Node)
	if !slices.Equal(a.ControllerPins, []string{oldPin}) {
		t.Fatalf("offline host pins %v", a.ControllerPins)
	}
	if _, err := os.Stat(filepath.Join(keysDir, keys.PrevClientCert)); err != nil {
		t.Fatal("the old certificate was dropped while a host still needs it")
	}

	// claudam-control restarts meanwhile; the unfinished rotation is loaded
	// from the key directory.
	c.Stop()
	kd, err := keys.Load(keysDir)
	if err != nil || kd.ClientPin() != newPin || kd.PrevClientPin() != oldPin {
		t.Fatalf("the rotation state was not reloaded: %v", err)
	}
	e.Start()
	c2 := e.StartControl(c.DBURL, keysDir)
	waitAgent(t, c2.DB, "pins", func(a pg.Agent) bool { return slices.Equal(a.ControllerPins, []string{newPin}) })
	g := c2.Declare(fake, "f2", fakeSpec("", 311))
	c2.WaitMirror(fake, "f2", "Ready", g, 30*time.Second)

	deadline := time.Now().Add(30 * time.Second)
	for c2.App.Keys.PrevClientPair() != nil {
		if time.Now().After(deadline) {
			t.Fatal("the old certificate was kept")
		}
		time.Sleep(100 * time.Millisecond)
	}
	if _, err := os.Stat(filepath.Join(keysDir, keys.PrevClientCert)); !os.IsNotExist(err) {
		t.Fatalf("client-prev.crt: %v", err)
	}
	// The agent refuses the old certificate now.
	if _, _, err := tryAgent(e, e.PKI.Client); err == nil {
		t.Fatal("the agent still accepts the old client certificate")
	}
}

func tryAgent(e *harness.Env, kp pki.KeyPair) (int, []byte, error) {
	cl := e.ClientFor(kp)
	resp, err := cl.Get("https://127.0.0.1:" + strconv.Itoa(e.Port) + "/v1/info")
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	return resp.StatusCode, nil, nil
}
