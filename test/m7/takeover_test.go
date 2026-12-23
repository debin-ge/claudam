//go:build fakeresource

// Package m7 holds the end-to-end tests of backup, restore and takeover
// (06 M7 「恢复」「两个控制面」).
package m7

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/jackc/pgx/v5"

	"claudam/internal/agent/config"
	"claudam/internal/control/api"
	"claudam/internal/control/app"
	"claudam/internal/control/backup"
	"claudam/internal/control/keys"
	ccsync "claudam/internal/control/sync"
	"claudam/internal/faults"
	"claudam/internal/resources"
	"claudam/internal/resources/fixture"
	"claudam/internal/store/pg"
	"claudam/internal/store/pg/pgtest"
	"claudam/test/harness"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Stop()
	os.Exit(code)
}

const fake = "Fake"

func fakeSpec(label string, base int) harness.FakeSpec {
	return harness.FakeSpec{State: resources.StatePresent, VMIDs: []int{base, base + 1, base + 2}, Label: label}
}

// restoredDump makes a real backup with a fresh recovery identity and
// returns its db.sql.
func restoredDump(t *testing.T, c *harness.Control) []byte {
	t.Helper()
	//lint:ignore SA1019 X25519 is the decided backup format (08 §2.12).
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	b := c.App.Backups
	b.Keys.Backup = id.Recipient()
	b.Dump = pgtest.Dump(c.DBURL)
	b.Dir = t.TempDir()
	res, err := b.Once(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(res.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	r, err := age.Decrypt(f, id)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			t.Fatal("no db.sql in the backup")
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Name == "db.sql" {
			b, _ := io.ReadAll(tr)
			return b
		}
	}
}

func instance(t *testing.T, c *harness.Control) pg.Instance {
	t.Helper()
	in, err := c.DB.GetInstance(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return in
}

// 06 M7 「恢复」: a backup, changes after it, the database restored from
// it: claudam-control starts read-only and delivers nothing; the takeover
// imports what the agent holds, holds back what only the database has,
// and writes resume.
func TestRestoreAndTakeover(t *testing.T) {
	ctx := context.Background()
	e := harness.New(t)
	keysDir := e.ControlKeysDir()
	e.Start()
	c := e.StartControl(pgtest.URL(t), keysDir)
	c.Declare(resources.KindHostConfig, harness.Node, fixture.HostConfigSpec())
	g1 := c.Declare(fake, "f1", fakeSpec("", 301))
	c.WaitMirror(fake, "f1", "Ready", g1, 30*time.Second)

	sql := restoredDump(t, c)

	// After the backup: f1 changes, f2 is new.
	g1b := c.Declare(fake, "f1", fakeSpec("after", 301))
	g2 := c.Declare(fake, "f2", fakeSpec("", 311))
	c.WaitMirror(fake, "f1", "Ready", g1b, 30*time.Second)
	c.WaitMirror(fake, "f2", "Ready", g2, 30*time.Second)
	c.Stop()

	// The database comes back from the backup; f3 exists only there.
	restored := pgtest.Restore(t, sql)
	db, err := pg.Open(ctx, restored)
	if err != nil {
		t.Fatal(err)
	}
	b3, _ := resources.Canonicalize(fakeSpec("", 321))
	if err := db.Tx(ctx, func(tx pgx.Tx) error {
		_, _, err := pg.PutResource(ctx, tx, harness.Node, fake, "f3", b3, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	db.Close()

	c2 := e.StartControl(restored, keysDir)
	in := instance(t, c2)
	if in.ReadOnlyReason == nil || *in.ReadOnlyReason != backup.RestoredReason {
		t.Fatalf("restored instance %+v", in)
	}
	if code, b := c2.API("PATCH", "/api/v1/hosts/"+harness.Node+"/config", map[string]any{}, nil); code != 503 || !strings.Contains(string(b), "ReadOnly") {
		t.Fatalf("write while restored: %d %s", code, b)
	}
	time.Sleep(3 * time.Second) // a reconcile round and delivery ticks
	if code, _, _ := e.Resource(fake, "f3"); code != http.StatusNotFound {
		t.Fatalf("f3 delivered while read-only: %d", code)
	}

	if code, b := c2.API("POST", "/api/v1/system/takeover", map[string]any{"confirm": "nope"}, nil); code != 400 {
		t.Fatalf("takeover without confirm: %d %s", code, b)
	}
	code, b := c2.API("POST", "/api/v1/system/takeover", map[string]any{"confirm": "takeover", "reason": "restore drill"}, nil)
	if code != 200 {
		t.Fatalf("takeover %d %s", code, b)
	}
	var res api.TakeoverResult
	harness.MustJSON(t, b, &res)
	if keys.EpochCount(res.Epoch) != 2 || res.EpochLabel != keys.EpochLabel(res.Epoch) || len(res.Hosts) != 1 || res.Hosts[0].State != ccsync.TakeoverDone {
		t.Fatalf("takeover result %s", b)
	}
	hr := res.Hosts[0]
	names := func(rs []ccsync.ResourceRef) string {
		var out []string
		for _, r := range rs {
			out = append(out, r.Name)
		}
		return strings.Join(out, ",")
	}
	if names(hr.Imported) != "f1,f2" || names(hr.Held) != "f3" || len(hr.Conflicts) != 0 {
		t.Fatalf("imported %s held %s conflicts %v", names(hr.Imported), names(hr.Held), hr.Conflicts)
	}
	// Both sides at the new epoch; writes resume.
	in = instance(t, c2)
	k, _, err := keys.Ensure(keysDir, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if in.Epoch != res.Epoch || in.ReadOnlyReason != nil || k.Inst().Epoch != res.Epoch {
		t.Fatalf("instance %+v keys epoch %d", in, k.Inst().Epoch)
	}
	for _, n := range []string{"f1", "f2"} {
		r, err := c2.DB.GetResource(ctx, harness.Node, fake, n)
		if err != nil || r.DeliveredGeneration != r.Generation {
			t.Fatalf("%s: %+v %v", n, r, err)
		}
	}
	if r, _ := c2.DB.GetResource(ctx, harness.Node, fake, "f1"); r.Generation != g1b {
		t.Fatalf("f1 generation %d, want %d", r.Generation, g1b)
	}
	c2.WaitMirror(fake, "f2", "Ready", g2, 10*time.Second)
	code, b = c2.API("GET", "/api/v1/status", nil, nil)
	if code != 200 || !strings.Contains(string(b), `"held":[{`) || !strings.Contains(string(b), `"name":"f3"`) {
		t.Fatalf("status %d %s", code, b)
	}
	if code, _, _ := e.Resource(fake, "f3"); code != http.StatusNotFound {
		t.Fatalf("held f3 delivered: %d", code)
	}

	// The operator resends f3.
	path := "/api/v1/hosts/" + harness.Node + "/resources/Fake/f3/held"
	if code, b := c2.API("POST", path, map[string]any{"decision": "resend", "confirm": "f2"}, nil); code != 400 {
		t.Fatalf("wrong confirm: %d %s", code, b)
	}
	if code, b := c2.API("POST", path, map[string]any{"decision": "resend", "confirm": "f3"}, nil); code != 200 {
		t.Fatalf("resend: %d %s", code, b)
	}
	c2.WaitMirror(fake, "f3", "Ready", 1, 30*time.Second)
	if code, _ := c2.API("POST", path, map[string]any{"decision": "resend", "confirm": "f3"}, nil); code != 409 {
		t.Fatalf("second decision: %d", code)
	}
	// Writes go through again.
	g1c := c2.Declare(fake, "f1", fakeSpec("later", 301))
	c2.WaitMirror(fake, "f1", "Ready", g1c, 30*time.Second)

	// 06 M7 「两个控制面」: the old instance (epoch 1) is refused.
	st, body, _ := e.DoWith(e.ClientFor(e.PKI.Client), harness.ControllerID, 1, "PUT", "/v1/resources/Fake/f1", envelope(t, "f1", g1c+1, fakeSpec("old", 301)), nil)
	if st != http.StatusForbidden || harness.ErrorCode(body) != resources.CodeStaleController {
		t.Fatalf("old controller write: %d %s", st, body)
	}
	if n := countEvents(t, c2, resources.EvCPTakeoverDone); n != 1 {
		t.Fatalf("%d takeover events", n)
	}
}

func envelope(t *testing.T, name string, gen int64, spec any) json.RawMessage {
	t.Helper()
	b, _ := resources.Canonicalize(spec)
	env := resources.Envelope{APIVersion: resources.APIVersion, Kind: fake,
		Metadata: resources.Metadata{Name: name, Host: harness.Node, Generation: gen}, Spec: b}
	out, _ := json.Marshal(env)
	return out
}

func countEvents(t *testing.T, c *harness.Control, code string) int {
	t.Helper()
	var n int
	if err := c.DB.Pool.QueryRow(context.Background(), `SELECT count(*) FROM events WHERE code = $1`, code).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// tryAPI is Control.API that tolerates a broken connection (a crash in the
// handler).
func tryAPI(c *harness.Control, path string, body any) (int, error) {
	b, _ := json.Marshal(body)
	req, _ := http.NewRequest("POST", c.URL+path, strings.NewReader(string(b)))
	req.Header.Set("Authorization", "Bearer "+c.Token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	return resp.StatusCode, nil
}

func takeoverEnv(t *testing.T) (*harness.Env, *harness.Control, string) {
	e := harness.New(t)
	keysDir := e.ControlKeysDir()
	e.Start()
	c := e.StartControl(pgtest.URL(t), keysDir)
	c.Declare(resources.KindHostConfig, harness.Node, fixture.HostConfigSpec())
	g := c.Declare(fake, "f1", fakeSpec("", 301))
	c.WaitMirror(fake, "f1", "Ready", g, 30*time.Second)
	return e, c, keysDir
}

func takeover(t *testing.T, c *harness.Control) api.TakeoverResult {
	t.Helper()
	code, b := c.API("POST", "/api/v1/system/takeover", map[string]any{"confirm": "takeover"}, nil)
	if code != 200 {
		t.Fatalf("takeover %d %s", code, b)
	}
	var res api.TakeoverResult
	harness.MustJSON(t, b, &res)
	return res
}

// 05 §2.6: a crash after the key directory was written and before the
// database committed leaves the two apart; claudam-control starts read-only and
// a second takeover sets both to the epoch after the larger.
func TestTakeoverCrashBetweenKeysAndDatabase(t *testing.T) {
	e, c, keysDir := takeoverEnv(t)
	restore := faults.Set(func(p string) {
		if p == "takeover:keys-written" {
			panic(faults.Crash{Point: p})
		}
	})
	if code, err := tryAPI(c, "/api/v1/system/takeover", map[string]any{"confirm": "takeover"}); err == nil && code == 200 {
		t.Fatal("takeover went through the crash")
	}
	restore()
	c.Stop()

	c2 := e.StartControl(c.DBURL, keysDir)
	in := instance(t, c2)
	if in.ReadOnlyReason == nil || !strings.Contains(*in.ReadOnlyReason, "epoch mismatch") || in.Epoch != 1 {
		t.Fatalf("after the crash: %+v", in)
	}
	res := takeover(t, c2)
	if keys.EpochCount(res.Epoch) != 3 || res.Hosts[0].State != ccsync.TakeoverDone {
		t.Fatalf("second takeover %+v", res)
	}
	if in := instance(t, c2); in.Epoch != res.Epoch || in.ReadOnlyReason != nil {
		t.Fatalf("instance %+v", in)
	}
	g := c2.Declare(fake, "f1", fakeSpec("after", 301))
	c2.WaitMirror(fake, "f1", "Ready", g, 30*time.Second)
	// Repeating the takeover is harmless.
	if res := takeover(t, c2); keys.EpochCount(res.Epoch) != 4 || res.Hosts[0].State != ccsync.TakeoverDone || len(res.Hosts[0].Held) != 0 {
		t.Fatalf("third takeover %+v", res)
	}
}

// 03 §3.7: a host that cannot be reached stays write-blocked; the rest
// resumes; when it connects, the sync finishes its takeover first. A crash
// inside a host's transaction leaves it pending the same way.
func TestTakeoverOfflineHost(t *testing.T) {
	e, c, _ := takeoverEnv(t)
	ctx := context.Background()
	e.Stop()
	res := takeover(t, c)
	if res.Hosts[0].State != ccsync.TakeoverOffline {
		t.Fatalf("offline host %+v", res.Hosts[0])
	}
	if in := instance(t, c); in.ReadOnlyReason != nil || keys.EpochCount(in.Epoch) != 2 {
		t.Fatalf("instance %+v", in)
	}
	a, _ := c.DB.GetAgent(ctx, harness.Node)
	if a.WriteBlockedReason == nil || !strings.HasPrefix(*a.WriteBlockedReason, ccsync.TakeoverPendingPrefix) {
		t.Fatalf("write block %v", a.WriteBlockedReason)
	}
	g := c.Declare(fake, "f1", fakeSpec("queued", 301))

	// The first attempt after reconnecting crashes (claudam-control dies)
	// before its commit; the next claudam-control finishes it.
	hit := make(chan struct{})
	var once sync.Once
	restore := faults.Set(func(p string) {
		if p != "takeover:host-pre-commit" {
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
	e.Start()
	select {
	case <-hit:
	case <-time.After(30 * time.Second):
		t.Fatal("fault point never hit")
	}
	restore()
	c.Stop()
	// The block is still there (read with a connection of our own; the
	// stopped claudam-control closed its pool).
	db, err := pg.Open(ctx, c.DBURL)
	if err != nil {
		t.Fatal(err)
	}
	a, err = db.GetAgent(ctx, harness.Node)
	db.Close()
	if err != nil || a.WriteBlockedReason == nil {
		t.Fatalf("the crashed takeover cleared the block: %v", err)
	}
	keysDir := c.KeysDir
	c2 := e.StartControl(c.DBURL, keysDir)
	deadline := time.Now().Add(30 * time.Second)
	for countEvents(t, c2, resources.EvCPHostTakenOver) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the host was not taken over on reconnect")
		}
		time.Sleep(100 * time.Millisecond)
	}
	a, _ = c2.DB.GetAgent(ctx, harness.Node)
	if a.WriteBlockedReason != nil {
		t.Fatalf("still blocked: %s", *a.WriteBlockedReason)
	}
	c2.WaitMirror(fake, "f1", "Ready", g, 30*time.Second)
}

// 03 §3.7, R12 step 3: a resource deleted after the backup gives up what
// it held before the takeover imports one that reuses it. Here a Fake
// resource "holds" the slot VMIDs[0] through the hooks, as a tenant holds
// its slot. The restored instance's read-only session records the
// tombstone first (as on pve01); the takeover must still release
// the slot before importing. Once it is committed the service routes are
// read again (03 §4.11): a tenant that appears just then can be reached.
func TestTakeoverReusesReleasedSlot(t *testing.T) {
	ctx := context.Background()
	e := harness.New(t)
	keysDir := e.ControlKeysDir()
	e.Start()
	c := e.StartControl(pgtest.URL(t), keysDir)
	c.Declare(resources.KindHostConfig, harness.Node, fixture.HostConfigSpec())
	g1 := c.Declare(fake, "f1", fakeSpec("", 401))
	c.WaitMirror(fake, "f1", "Ready", g1, 30*time.Second)

	sql := restoredDump(t, c)

	// After the backup: f1 is deleted and removed from the agent, f2 takes
	// the same slot.
	ga := c.Declare(fake, "f1", harness.FakeSpec{State: resources.StateAbsent, VMIDs: []int{401, 402, 403}})
	c.WaitMirror(fake, "f1", "Deleted", ga, 30*time.Second)
	if code, b, _ := e.Do("DELETE", "/v1/resources/Fake/f1", nil, nil); code/100 != 2 {
		t.Fatalf("delete f1 on the agent: %d %s", code, b)
	}
	g2 := c.Declare(fake, "f2", fakeSpec("", 401))
	c.WaitMirror(fake, "f2", "Ready", g2, 30*time.Second)
	c.Stop()

	var mu sync.Mutex
	owner := map[int]string{401: "f1"} // as in the backup
	slotOf := func(spec []byte) int {
		var s harness.FakeSpec
		if json.Unmarshal(spec, &s) != nil || len(s.VMIDs) == 0 {
			return 0
		}
		return s.VMIDs[0]
	}
	var c2 *harness.Control
	routed := []bool{}
	tune := func(cfg *app.Config) {
		prev := cfg.TuneSync
		cfg.TuneSync = func(sc *ccsync.Config) {
			prev(sc)
			onImport, onPurged := sc.Hooks.OnImport, sc.Hooks.OnPurged
			sc.Hooks.OnImport = func(ctx context.Context, tx pgx.Tx, host, kind, name string, spec []byte) ([]any, string, error) {
				if kind == fake {
					mu.Lock()
					slot := slotOf(spec)
					if o := owner[slot]; o != "" && o != name {
						mu.Unlock()
						return nil, "slot belongs to " + o, nil
					}
					owner[slot] = name
					mu.Unlock()
				}
				if onImport == nil {
					return nil, "", nil
				}
				return onImport(ctx, tx, host, kind, name, spec)
			}
			after := sc.Hooks.AfterTakeover
			sc.Hooks.AfterTakeover = func(ctx context.Context, host string) {
				if _, err := c2.DB.Pool.Exec(ctx, `WITH r AS (INSERT INTO resources (host, kind, name, generation, spec, spec_bytes, spec_digest, delivered_generation)
					VALUES ($1, 'Tenant', 'aB3xQ9', 1, '{"state":"Present","gateway":{"egressAddress":"10.200.1.17/24"}}', '{}', 'sha256:x', 1))
					INSERT INTO tenants (id, host, phase, delivered_at, service_ports)
					VALUES ('aB3xQ9', $1, 'Ready', now(), '[{"port":3456,"protocol":"http","plainHttp":false,"note":""}]')`, host); err != nil {
					t.Error(err)
				}
				_, _, before := c2.App.Routes.Lookup("ab3xq9", 3456)
				after(ctx, host)
				up, _, ok := c2.App.Routes.Lookup("ab3xq9", 3456)
				mu.Lock()
				routed = append(routed, !before && ok && up.String() == "10.200.1.17:3456")
				mu.Unlock()
			}
			sc.Hooks.OnPurged = func(ctx context.Context, host, kind, name string) error {
				if kind == fake {
					mu.Lock()
					for s, o := range owner {
						if o == name {
							delete(owner, s)
						}
					}
					mu.Unlock()
				}
				if onPurged == nil {
					return nil
				}
				return onPurged(ctx, host, kind, name)
			}
		}
	}
	c2 = e.StartControl(pgtest.Restore(t, sql), keysDir, tune)
	// The read-only session records f1's tombstone before the takeover.
	deadline := time.Now().Add(15 * time.Second)
	for {
		r, err := c2.DB.GetResource(ctx, harness.Node, fake, "f1")
		if err == nil && r.DeletedAt != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("f1 not recorded as purged while read-only: %+v %v", r, err)
		}
		time.Sleep(200 * time.Millisecond)
	}

	code, b := c2.API("POST", "/api/v1/system/takeover", map[string]any{"confirm": "takeover"}, nil)
	if code != 200 {
		t.Fatalf("takeover %d %s", code, b)
	}
	var res api.TakeoverResult
	harness.MustJSON(t, b, &res)
	hr := res.Hosts[0]
	if hr.State != ccsync.TakeoverDone || len(hr.Conflicts) != 0 || len(hr.Imported) != 1 || hr.Imported[0].Name != "f2" {
		t.Fatalf("takeover result %s", b)
	}
	mu.Lock()
	defer mu.Unlock()
	if owner[401] != "f2" {
		t.Fatalf("slot owner %v", owner)
	}
	if len(routed) != 1 || !routed[0] {
		t.Fatalf("service routes after the takeover: %v", routed)
	}
}

// copyKeys copies a key directory with its file modes.
func copyKeys(t *testing.T, src string) string {
	t.Helper()
	dst := filepath.Join(t.TempDir(), "keys")
	err := filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		info, err := d.Info()
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), info.Mode().Perm())
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), b, info.Mode().Perm())
	})
	if err != nil {
		t.Fatal(err)
	}
	return dst
}

// waitReadOnly waits until c turns read-only because an agent refused it.
func waitReadOnly(t *testing.T, c *harness.Control, d time.Duration) pg.Instance {
	t.Helper()
	deadline := time.Now().Add(d)
	for {
		in := instance(t, c)
		if in.ReadOnlyReason != nil && strings.HasPrefix(*in.ReadOnlyReason, ccsync.ReadOnlyRefusedPrefix) {
			return in
		}
		if time.Now().After(deadline) {
			t.Fatalf("not read-only after a refusal: %+v", in)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// 03 §3.7, R12 step 5: two instances restored from the same state each take
// over. Their epochs differ (random suffix), so only one of them can write;
// the other is refused and turns read-only, and a single further takeover
// of it starts above the agent's epoch.
func TestTwoInstancesFromOneStateTakeOver(t *testing.T) {
	e, c, keysDir := takeoverEnv(t)
	sql := restoredDump(t, c)
	c.Stop()
	keysB := copyKeys(t, keysDir)
	a := e.StartControl(pgtest.Restore(t, sql), keysDir)
	b := e.StartControl(pgtest.Restore(t, sql), keysB)

	ra := takeover(t, a)
	rb := takeover(t, b)
	if ra.Hosts[0].State != ccsync.TakeoverDone {
		t.Fatalf("first takeover %+v", ra)
	}
	if keys.EpochCount(ra.Epoch) != 2 || keys.EpochCount(rb.Epoch) != 2 || ra.Epoch == rb.Epoch {
		t.Fatalf("epochs %s and %s: two takeovers from one state must differ", ra.EpochLabel, rb.EpochLabel)
	}
	winner, loser, loserRes := b, a, ra
	if rb.Epoch < ra.Epoch {
		// b came second with the smaller epoch: refused, with the agent's
		// epoch in the result; b keeps the host write-blocked.
		winner, loser, loserRes = a, b, rb
		h := rb.Hosts[0]
		if h.State != ccsync.TakeoverError || h.AgentEpoch != ra.Epoch || h.AgentEpochLabel != ra.EpochLabel {
			t.Fatalf("smaller second takeover %+v", h)
		}
	} else if rb.Hosts[0].State != ccsync.TakeoverDone {
		t.Fatalf("larger second takeover %+v", rb.Hosts[0])
	}

	// Only the winner's writes reach the agent.
	g := winner.Declare(fake, "f1", fakeSpec("winner", 301))
	winner.WaitMirror(fake, "f1", "Ready", g, 30*time.Second)
	loser.Declare(fake, "f1", fakeSpec("loser", 301))
	if loser == a {
		// a took over first and was overtaken: its delivery is refused.
		in := waitReadOnly(t, loser, 20*time.Second)
		if in.AgentEpoch != rb.Epoch {
			t.Fatalf("agent epoch %d, want %d", in.AgentEpoch, rb.Epoch)
		}
		if n := countEvents(t, loser, resources.EvCPEpochMismatch); n != 1 {
			t.Fatalf("%d epoch mismatch events", n)
		}
	}
	time.Sleep(2 * time.Second)
	if _, st, _ := e.Resource(fake, "f1"); st.ObservedGeneration != g {
		t.Fatalf("agent at generation %d, want the winner's %d", st.ObservedGeneration, g)
	}
	if in := instance(t, loser); in.AgentEpoch != winner.App.Keys.Inst().Epoch {
		t.Fatalf("loser did not note the agent's epoch: %+v", in)
	}

	// One more takeover of the loser goes above the agent in one go; the
	// former winner is now the stale one.
	r := takeover(t, loser)
	if r.Hosts[0].State != ccsync.TakeoverDone || r.Epoch <= winner.App.Keys.Inst().Epoch ||
		keys.EpochCount(r.Epoch) != keys.EpochCount(loserRes.Epoch)+1 {
		t.Fatalf("retake %+v (winner %s)", r, keys.EpochLabel(winner.App.Keys.Inst().Epoch))
	}
	winner.Declare(fake, "f1", fakeSpec("stale", 301))
	waitReadOnly(t, winner, 20*time.Second)
}

// 01 §7.1, R12 step 4: a refused action turns the control plane read-only
// like a refused resource; the agent's epoch is noted for the next takeover.
func TestStaleActionTurnsReadOnly(t *testing.T) {
	e, c, _ := takeoverEnv(t)
	e.Stop()
	if err := config.WriteController(e.Paths.ControllerJSON(), config.Controller{ControllerID: harness.ControllerID, Epoch: 7,
		Pins: []string{e.PKI.ClientPin}}); err != nil {
		t.Fatal(err)
	}
	e.Start()
	code, b := c.API("POST", "/api/v1/hosts/"+harness.Node+"/actions/run-checks", map[string]any{}, nil)
	if code != http.StatusAccepted {
		t.Fatalf("run-checks %d %s", code, b)
	}
	in := waitReadOnly(t, c, 30*time.Second)
	if in.AgentEpoch != 7 {
		t.Fatalf("agent epoch %d, want 7", in.AgentEpoch)
	}
	if n := countEvents(t, c, resources.EvCPEpochMismatch); n != 1 {
		t.Fatalf("%d epoch mismatch events", n)
	}
	if code, b := c.API("POST", "/api/v1/hosts/"+harness.Node+"/actions/run-checks", map[string]any{}, nil); code != http.StatusServiceUnavailable {
		t.Fatalf("action while read-only: %d %s", code, b)
	}
	// One takeover goes above the agent's 7.
	if r := takeover(t, c); r.Hosts[0].State != ccsync.TakeoverDone || keys.EpochCount(r.Epoch) != 8 || r.EpochLabel != keys.EpochLabel(r.Epoch) {
		t.Fatalf("takeover %+v", r)
	}
	if in := instance(t, c); in.ReadOnlyReason != nil {
		t.Fatalf("still read-only: %+v", in)
	}
}
