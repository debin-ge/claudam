//go:build fakeresource

package m1

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"claudam/internal/agent/config"
	"claudam/internal/faults"
	"claudam/internal/resources"
	"claudam/internal/resources/fixture"
	"claudam/internal/store/pg/pgtest"
	"claudam/test/harness"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Stop()
	os.Exit(code)
}

// controlEnv starts an agent and claudam-control with the host seeded and the
// fake resource declared through the database.
func controlEnv(t *testing.T) (*harness.Env, *harness.Control) {
	t.Helper()
	dbURL := pgtest.URL(t)
	e := harness.New(t)
	keysDir := e.ControlKeysDir()
	e.Start()
	c := e.StartControl(dbURL, keysDir)
	c.Declare(resources.KindHostConfig, harness.Node, fixture.HostConfigSpec())
	return e, c
}

func countEvents(t *testing.T, c *harness.Control, code string) int {
	t.Helper()
	var n int
	if err := c.DB.Pool.QueryRow(context.Background(), `SELECT count(*) FROM events WHERE code = $1`, code).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func waitEvent(t *testing.T, c *harness.Control, code string, d time.Duration) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if countEvents(t, c, code) > 0 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("no %s event", code)
}

func TestControlDeliversMirrorsAndServes(t *testing.T) {
	e, c := controlEnv(t)
	gen := c.Declare(fake, "f1", fakeSpec(""))
	c.WaitMirror(fake, "f1", "Ready", gen, 30*time.Second)
	if !slices.Equal(e.PVE.VMIDs(), ours) {
		t.Fatalf("VMs: %v", e.PVE.VMIDs())
	}
	r, err := c.DB.GetResource(context.Background(), harness.Node, fake, "f1")
	if err != nil || r.DeliveredGeneration != gen {
		t.Fatalf("delivered generation %d (%v)", r.DeliveredGeneration, err)
	}
	// Agent events are pulled into the database.
	waitEvent(t, c, resources.EvAgentStarted, 10*time.Second)
	waitEvent(t, c, resources.EvCPHostOnline, 10*time.Second)

	// Public API: token, Host header, status.
	st, b := c.API("GET", "/api/v1/status", nil, nil)
	if st != 200 {
		t.Fatalf("status: %d %s", st, b)
	}
	var s struct {
		Controller struct {
			ID       string  `json:"id"`
			Epoch    int64   `json:"epoch"`
			ReadOnly *string `json:"readOnly"`
		} `json:"controller"`
		Hosts []struct {
			Name       string `json:"name"`
			Connection string `json:"connection"`
		} `json:"hosts"`
	}
	harness.MustJSON(t, b, &s)
	if s.Controller.ID != harness.ControllerID || s.Controller.Epoch != 1 || s.Controller.ReadOnly != nil {
		t.Fatalf("controller: %+v", s.Controller)
	}
	if len(s.Hosts) != 1 || s.Hosts[0].Connection != "Online" {
		t.Fatalf("hosts: %+v", s.Hosts)
	}
	if st, b := c.API("GET", "/api/v1/status", nil, map[string]string{"Host": "evil.example:7080"}); st != http.StatusForbidden ||
		harness.ErrorCode(b) != resources.CodeForbidden {
		t.Fatalf("foreign Host header: %d %s", st, b)
	}
	saved := c.Token
	c.Token = "wrong"
	if st, _ := c.API("GET", "/api/v1/status", nil, nil); st != http.StatusUnauthorized {
		t.Fatalf("wrong token: %d", st)
	}
	c.Token = saved
	// An unknown query parameter is ignored; code is a filter (03 §4.9).
	if st, b := c.API("GET", "/api/v1/events?junk=x&level=Info", nil, nil); st != 200 || !strings.Contains(string(b), resources.EvAgentStarted) {
		t.Fatalf("events: %d %s", st, b)
	}
	if st, b := c.API("GET", "/api/v1/events?code="+resources.EvAgentStarted, nil, nil); st != 200 || !strings.Contains(string(b), resources.EvAgentStarted) {
		t.Fatalf("events by code: %d %s", st, b)
	}
	if st, b := c.API("GET", "/api/v1/system/ssh-public-key", nil, nil); st != 200 || !strings.HasPrefix(string(b), "ssh-ed25519 ") {
		t.Fatalf("ssh key: %d %s", st, b)
	}
	if st, b := c.API("GET", "/api/v1/openapi.json", nil, nil); st != 200 || !json.Valid(b) || !strings.Contains(string(b), "/api/v1/tenants") {
		t.Fatalf("openapi: %d", st)
	}
	// No CORS headers.
	req, _ := http.NewRequest("OPTIONS", c.URL+"/api/v1/status", nil)
	req.Header.Set("Origin", "https://evil.example")
	resp, err := http.DefaultClient.Do(req)
	if err == nil {
		if resp.Header.Get("Access-Control-Allow-Origin") != "" {
			t.Fatal("CORS header sent")
		}
		resp.Body.Close()
	}
}

// R7 (07 §2.12): a status poll that brings no change counts as contact.
// Only polls with changes did, so an idle host was offline to the
// scheduler after 10 minutes.
func TestControlIdleContact(t *testing.T) {
	_, c := controlEnv(t)
	gen := c.Declare("Fake", "f1", fakeSpec(""))
	c.WaitMirror("Fake", "f1", "Ready", gen, 30*time.Second)
	ctx := context.Background()
	// Retry while statuses still settle: the window must see no change.
	for try := 0; try < 5; try++ {
		old := time.Now().Add(-time.Hour)
		if _, err := c.DB.Pool.Exec(ctx, `UPDATE agents SET last_contact_at = $2 WHERE host = $1`, harness.Node, old); err != nil {
			t.Fatal(err)
		}
		before, err := c.DB.GetAgent(ctx, harness.Node)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Second) // two and a half 2 s polls
		after, err := c.DB.GetAgent(ctx, harness.Node)
		if err != nil {
			t.Fatal(err)
		}
		if after.StatusSeq != before.StatusSeq {
			continue
		}
		if after.LastContactAt == nil || time.Since(*after.LastContactAt) > 10*time.Second {
			t.Fatalf("no contact recorded in an idle window: %v", after.LastContactAt)
		}
		return
	}
	t.Fatal("statuses never settled")
}

func TestControlReconnectAndRedeliver(t *testing.T) {
	e, c := controlEnv(t)
	foreign(e)
	gen := c.Declare(fake, "f1", fakeSpec(""))
	c.WaitMirror(fake, "f1", "Ready", gen, 30*time.Second)

	// The agent goes away; the desired state changes meanwhile.
	e.Stop()
	waitEvent(t, c, resources.EvCPHostOffline, 15*time.Second)
	gen2 := c.Declare(fake, "f1", fakeSpec("blue"))
	if gen2 != gen+1 {
		t.Fatalf("generation %d", gen2)
	}
	e.Start()
	c.WaitMirror(fake, "f1", "Ready", gen2, 30*time.Second)
	checkFinal(t, e, "blue")
}

func TestControlStoreRebuildReseeds(t *testing.T) {
	e, c := controlEnv(t)
	foreign(e)
	gen := c.Declare(fake, "f1", fakeSpec("x"))
	c.WaitMirror(fake, "f1", "Ready", gen, 30*time.Second)
	before, _ := c.DB.GetAgent(context.Background(), harness.Node)

	e.Stop()
	for _, suffix := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(e.Paths.DB() + suffix)
	}
	e.Start()
	waitEvent(t, c, resources.EvCPAgentStoreChanged, 20*time.Second)
	c.WaitMirror(fake, "f1", "Ready", gen, 30*time.Second)
	after, _ := c.DB.GetAgent(context.Background(), harness.Node)
	if after.StoreID == before.StoreID || after.StoreID == "" {
		t.Fatalf("store id not updated: %s -> %s", before.StoreID, after.StoreID)
	}
	// Reseeding reclaims the existing VMs: no duplicates.
	checkFinal(t, e, "x")
}

func TestControlEpochStaleBecomesReadOnly(t *testing.T) {
	e, c := controlEnv(t)
	gen := c.Declare(fake, "f1", fakeSpec(""))
	c.WaitMirror(fake, "f1", "Ready", gen, 30*time.Second)

	// Another controller instance took over: the agent now requires epoch 2.
	e.Stop()
	if err := config.WriteController(e.Paths.ControllerJSON(), config.Controller{ControllerID: harness.ControllerID, Epoch: 2,
		Pins: []string{e.PKI.ClientPin}}); err != nil {
		t.Fatal(err)
	}
	e.Start()
	c.Declare(fake, "f1", fakeSpec("late"))
	deadline := time.Now().Add(20 * time.Second)
	for {
		in, _ := c.DB.GetInstance(context.Background())
		if in.ReadOnlyReason != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("control plane did not become read-only")
		}
		time.Sleep(50 * time.Millisecond)
	}
	waitEvent(t, c, resources.EvCPEpochMismatch, 5*time.Second)
	// The stale write never reached the agent.
	_, st, _ := e.Resource(fake, "f1")
	if st.ObservedGeneration != gen {
		t.Fatalf("agent observed generation %d, want %d", st.ObservedGeneration, gen)
	}
	stc, b := c.API("GET", "/api/v1/status", nil, nil)
	if stc != 200 || !strings.Contains(string(b), `"readOnly":"`) {
		t.Fatalf("status while read-only: %d %s", stc, b)
	}
}

// crashAt installs an in-process hook that "kills" claudam-control at a point:
// it stops the app and ends the goroutine (its transaction rolls back via
// the deferred rollback), like a process exit seen from the database.
func crashAt(c *harness.Control, point string) (hit chan struct{}, restore func()) {
	hit = make(chan struct{})
	fired := false
	restore = faults.Set(func(p string) {
		if p != point || fired {
			return
		}
		fired = true
		close(hit)
		c.Cancel()
		runtime.Goexit()
	})
	return hit, restore
}

func TestControlCrashAfterPutBeforeMarkDelivered(t *testing.T) {
	dbURL := pgtest.URL(t)
	e := harness.New(t)
	keysDir := e.ControlKeysDir()
	e.Start()
	c := e.StartControl(dbURL, keysDir)
	hit, restore := crashAt(c, "sync:after-put-before-mark-delivered")
	c.Declare(resources.KindHostConfig, harness.Node, fixture.HostConfigSpec())
	select {
	case <-hit:
	case <-time.After(20 * time.Second):
		t.Fatal("fault point not reached")
	}
	restore()
	<-c.Done()
	c.Stop()
	r, _ := c.DB.GetResource(context.Background(), harness.Node, resources.KindHostConfig, harness.Node)
	if r.DeliveredGeneration != 0 {
		t.Fatalf("delivered recorded despite the crash: %d", r.DeliveredGeneration)
	}

	// Restart: the agent already holds generation 1; it is recognized,
	// not duplicated.
	c2 := e.StartControl(dbURL, keysDir)
	gen := c2.Declare(fake, "f1", fakeSpec(""))
	c2.WaitMirror(fake, "f1", "Ready", gen, 30*time.Second)
	r, _ = c2.DB.GetResource(context.Background(), harness.Node, resources.KindHostConfig, harness.Node)
	if r.DeliveredGeneration != 1 {
		t.Fatalf("HostConfig delivered generation %d", r.DeliveredGeneration)
	}
	_, hst, _ := e.Resource(resources.KindHostConfig, harness.Node)
	if hst.ObservedGeneration != 1 {
		t.Fatalf("agent HostConfig observed generation %d", hst.ObservedGeneration)
	}
}

func TestControlCrashBeforeStatusCommit(t *testing.T) {
	dbURL := pgtest.URL(t)
	e := harness.New(t)
	keysDir := e.ControlKeysDir()
	e.Start()
	c := e.StartControl(dbURL, keysDir)
	hit, restore := crashAt(c, "sync:status-batch-pre-commit")
	c.Declare(resources.KindHostConfig, harness.Node, fixture.HostConfigSpec())
	select {
	case <-hit:
	case <-time.After(20 * time.Second):
		t.Fatal("fault point not reached")
	}
	restore()
	<-c.Done()
	c.Stop()
	a, _ := c.DB.GetAgent(context.Background(), harness.Node)
	if a.StatusSeq != 0 {
		t.Fatalf("status cursor advanced despite the crash: %d", a.StatusSeq)
	}
	c2 := e.StartControl(dbURL, keysDir)
	gen := c2.Declare(fake, "f1", fakeSpec(""))
	c2.WaitMirror(fake, "f1", "Ready", gen, 30*time.Second)
	if a, _ := c2.DB.GetAgent(context.Background(), harness.Node); a.StatusSeq == 0 {
		t.Fatal("status cursor did not advance after restart")
	}
}

func TestControlDisconnectAfterDelivery(t *testing.T) {
	dbURL := pgtest.URL(t)
	e := harness.New(t)
	keysDir := e.ControlKeysDir()
	e.Start()
	foreign(e)
	c := e.StartControl(dbURL, keysDir)
	c.Declare(resources.KindHostConfig, harness.Node, fixture.HostConfigSpec())
	gen := c.Declare(fake, "f1", fakeSpec("d"))
	// Stop the control plane as soon as the agent holds the declaration.
	deadline := time.Now().Add(20 * time.Second)
	for {
		r, _ := c.DB.GetResource(context.Background(), harness.Node, fake, "f1")
		if r.DeliveredGeneration == gen {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("not delivered")
		}
		time.Sleep(10 * time.Millisecond)
	}
	c.Stop()
	// The agent converges on its own.
	e.WaitPhase(fake, "f1", "Ready", gen, 30*time.Second)
	checkFinal(t, e, "d")

	c2 := e.StartControl(dbURL, keysDir)
	c2.WaitMirror(fake, "f1", "Ready", gen, 30*time.Second)
	// Cursors catch up exactly: status to the agent's sequence, events
	// without gaps or duplicates.
	info := e.Info()
	agentEventSeq := int64(info["eventSeq"].(float64))
	deadline = time.Now().Add(15 * time.Second)
	for {
		a, _ := c2.DB.GetAgent(context.Background(), harness.Node)
		var n, maxSeq int64
		_ = c2.DB.Pool.QueryRow(context.Background(), `SELECT count(*), COALESCE(max(agent_seq), 0) FROM events WHERE agent_seq IS NOT NULL`).Scan(&n, &maxSeq)
		if a.EventSeq >= agentEventSeq && maxSeq == a.EventSeq {
			if n != maxSeq {
				t.Fatalf("imported %d agent events for sequence 1..%d (gap or duplicate)", n, maxSeq)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("event cursor %d, agent at %d", a.EventSeq, agentEventSeq)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if a, _ := c2.DB.GetAgent(context.Background(), harness.Node); a.StatusSeq < int64(info["statusSeq"].(float64)) {
		t.Fatalf("status cursor %d behind agent %v", a.StatusSeq, info["statusSeq"])
	}
}

func TestControlDigestConflictBlocksHost(t *testing.T) {
	e, c := controlEnv(t)
	gen := c.Declare(fake, "f1", fakeSpec("one"))
	c.WaitMirror(fake, "f1", "Ready", gen, 30*time.Second)

	// The database now holds other content under the same generation (a
	// restored backup, a second controller): the agent refuses, and the
	// control plane stops writing to this host.
	other, _ := resources.Canonicalize(fakeSpec("two"))
	if _, err := c.DB.Pool.Exec(context.Background(), `UPDATE resources SET spec = $4, spec_bytes = $5, spec_digest = $6
		WHERE host = $1 AND kind = $2 AND name = $3`, harness.Node, fake, "f1", json.RawMessage(other), other, resources.Digest(other)); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		a, _ := c.DB.GetAgent(context.Background(), harness.Node)
		if a.WriteBlockedReason != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("host not write-blocked after a digest conflict")
		}
		time.Sleep(50 * time.Millisecond)
	}
	waitEvent(t, c, resources.EvCPReconcileConflict, 5*time.Second)
	// Writes stop: a new generation is not delivered.
	gen2 := c.Declare(fake, "f1", fakeSpec("three"))
	time.Sleep(2 * time.Second)
	r, _ := c.DB.GetResource(context.Background(), harness.Node, fake, "f1")
	if r.DeliveredGeneration >= gen2 {
		t.Fatal("delivered to a write-blocked host")
	}
	_, st, _ := e.Resource(fake, "f1")
	if st.ObservedGeneration != gen {
		t.Fatalf("agent moved to generation %d", st.ObservedGeneration)
	}
}
