package accesspoint_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"strconv"
	"strings"
	gosync "sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"claudam/internal/control/accesspoint"
	"claudam/internal/control/ctltest"
	"claudam/internal/control/tenants"
	"claudam/internal/resources"
)

// fakeNet answers the checker's two probes: the reference port and the
// host key each account port presents.
type fakeNet struct {
	mu       gosync.Mutex
	refDown  bool
	keys     map[string]ssh.PublicKey // address → key presented
	fail     map[string]int           // address → attempts that fail before it answers
	calls    map[string]int
	refCalls int
}

func newNet() *fakeNet {
	return &fakeNet{keys: map[string]ssh.PublicKey{}, fail: map[string]int{}, calls: map[string]int{}}
}

func (f *fakeNet) hostKey(_ context.Context, addr string, _ time.Duration) (ssh.PublicKey, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls[addr]++
	if f.fail[addr] > 0 {
		f.fail[addr]--
		return nil, errors.New("connection refused")
	}
	k, ok := f.keys[addr]
	if !ok {
		return nil, errors.New("connection refused")
	}
	return k, nil
}

func (f *fakeNet) reference(_ context.Context, addr string, _ time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refCalls++
	if !strings.HasSuffix(addr, ":"+strconv.Itoa(accesspoint.ReferencePort)) {
		return errors.New("wrong reference port " + addr)
	}
	if f.refDown {
		return errors.New("timeout")
	}
	return nil
}

func (f *fakeNet) total() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		n += c
	}
	return n
}

func (f *fakeNet) set(addr string, k ssh.PublicKey) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if k == nil {
		delete(f.keys, addr)
	} else {
		f.keys[addr] = k
	}
}

func newChecker(e *ctltest.Env, n *fakeNet) *accesspoint.Checker {
	return &accesspoint.Checker{DB: e.DB, Vault: e.Vault, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		HostKey: n.hostKey, Reference: n.reference, Now: e.Now, Timeout: time.Second}
}

func apKey(t *testing.T, e *ctltest.Env, id string) ssh.PublicKey {
	t.Helper()
	line, err := tenants.AccessHostPublicKey(e.Ctx, e.DB.Pool, e.Vault, id)
	if err != nil || line == "" {
		t.Fatalf("%q %v", line, err)
	}
	k, _, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func addrOf(e *ctltest.Env, id string) string {
	return "203.0.113.121:" + strconv.Itoa(port(e, id))
}

func stored(t *testing.T, e *ctltest.Env) *tenants.ExternalCheck {
	t.Helper()
	c, err := tenants.GetExternalCheck(e.Ctx, e.DB.Pool, host)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

type event struct {
	Level, Kind, Name string
	Details           map[string]any
}

func events(t *testing.T, e *ctltest.Env, code string) []event {
	t.Helper()
	rows, err := e.DB.Pool.Query(e.Ctx, `SELECT level, resource_kind, resource_name, details FROM events WHERE code = $1 ORDER BY id`, code)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []event
	for rows.Next() {
		var ev event
		var d []byte
		if err := rows.Scan(&ev.Level, &ev.Kind, &ev.Name, &d); err != nil {
			t.Fatal(err)
		}
		_ = json.Unmarshal(d, &ev.Details)
		out = append(out, ev)
	}
	return out
}

func otherKey(t *testing.T) ssh.PublicKey {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	k, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// One account through Pass, Unreachable, Inconclusive, Pass and
// HostKeyMismatch: results are stored, and only a change between passing
// and failing is an event, against the last conclusive result.
func TestCheckResultsAndEvents(t *testing.T) {
	e := setup(t)
	ids := withActive(t, e, 1)
	id := ids[0]
	n := newNet()
	c := newChecker(e, n)

	// Not Active yet: nothing to check.
	if err := c.CheckHost(e.Ctx, host, nil); err != nil || n.total() != 0 {
		t.Fatalf("%v %d", err, n.total())
	}
	if got := stored(t, e); got == nil || len(got.Accounts) != 0 {
		t.Fatalf("%+v", got)
	}
	reportAccounts(e, true, map[string]string{id: resources.AccountActive})
	addr := addrOf(e, id)

	step := func(name, want string, unreachable, reachable int) {
		t.Helper()
		if err := c.CheckHost(e.Ctx, host, nil); err != nil {
			t.Fatal(name, err)
		}
		got := stored(t, e)
		if got == nil || got.Accounts[id] != want || !got.At.Equal(e.Now()) {
			t.Fatalf("%s: stored %+v, want %s", name, got, want)
		}
		if u, r := len(events(t, e, resources.EvCPAccessUnreachable)), len(events(t, e, resources.EvCPAccessReachable)); u != unreachable || r != reachable {
			t.Fatalf("%s: events unreachable %d reachable %d, want %d %d", name, u, r, unreachable, reachable)
		}
	}
	n.set(addr, apKey(t, e, id))
	step("pass", accesspoint.ResultPass, 0, 0)
	n.set(addr, nil)
	step("unreachable", accesspoint.ResultUnreachable, 1, 0)
	if n.calls[addr] != 1+accesspoint.CheckAttempts {
		t.Fatalf("attempts %d", n.calls[addr])
	}
	step("still unreachable", accesspoint.ResultUnreachable, 1, 0)
	n.refDown = true
	step("inconclusive", accesspoint.ResultInconclusive, 1, 0)
	n.refDown = false
	n.set(addr, apKey(t, e, id))
	n.fail[addr] = 1 // the first attempt fails, the second answers
	step("pass on the second attempt", accesspoint.ResultPass, 1, 1)
	n.set(addr, otherKey(t))
	step("mismatch", accesspoint.ResultHostKeyMismatch, 2, 1)

	evs := events(t, e, resources.EvCPAccessUnreachable)
	last := evs[len(evs)-1]
	if last.Kind != resources.KindAccessPoint || last.Name != "ap-1" || last.Level != resources.LevelWarning ||
		last.Details["host"] != host || last.Details["tenant"] != id || last.Details["port"] != float64(port(e, id)) || last.Details["result"] != accesspoint.ResultHostKeyMismatch {
		t.Fatalf("event %+v", last)
	}
	if r := events(t, e, resources.EvCPAccessReachable)[0]; r.Level != resources.LevelInfo || r.Details["result"] != accesspoint.ResultPass {
		t.Fatalf("event %+v", r)
	}

	// A new checker (a restart) takes its baseline from the stored result:
	// still failing is no new event.
	c2 := newChecker(e, n)
	if err := c2.CheckHost(e.Ctx, host, nil); err != nil {
		t.Fatal(err)
	}
	if u := len(events(t, e, resources.EvCPAccessUnreachable)); u != 2 {
		t.Fatalf("restart repeated the event: %d", u)
	}

	// The access point gone: the stored result is cleared.
	if _, err := e.AccessPoints.Delete(e.Ctx, host); err != nil {
		t.Fatal(err)
	}
	if err := c.CheckHost(e.Ctx, host, nil); err != nil || stored(t, e) != nil {
		t.Fatalf("%v %+v", err, stored(t, e))
	}
}

// An account without a baseline counts as passing: its first failure is
// an event; an Inconclusive baseline is no baseline.
func TestCheckNoBaseline(t *testing.T) {
	e := setup(t)
	ids := withActive(t, e, 2)
	a, b := ids[0], ids[1]
	reportAccounts(e, true, map[string]string{a: resources.AccountActive, b: resources.AccountActive})
	raw, _ := json.Marshal(tenants.ExternalCheck{At: e.Now(), Accounts: map[string]string{a: accesspoint.ResultInconclusive, b: accesspoint.ResultUnreachable}})
	if _, err := e.DB.Pool.Exec(e.Ctx, `UPDATE hosts SET ap_external_check = $2 WHERE name = $1`, host, raw); err != nil {
		t.Fatal(err)
	}
	n := newNet()
	if err := newChecker(e, n).CheckHost(e.Ctx, host, nil); err != nil {
		t.Fatal(err)
	}
	evs := events(t, e, resources.EvCPAccessUnreachable)
	if len(evs) != 1 || evs[0].Details["tenant"] != a {
		t.Fatalf("events %+v", evs)
	}
}

// A status change checks what it calls for: accounts that just became
// Active, all of them when the forward just became done, nothing when
// nothing changed; the other accounts keep their results.
func TestCheckOnChange(t *testing.T) {
	e := setup(t)
	ids := withActive(t, e, 2)
	a, b := ids[0], ids[1]
	n := newNet()
	n.set(addrOf(e, a), apKey(t, e, a))
	n.set(addrOf(e, b), apKey(t, e, b))
	c := newChecker(e, n)

	reportAccounts(e, false, map[string]string{a: resources.AccountActive, b: resources.AccountPending})
	if e.APChanged[host] == 0 {
		t.Fatal("status mirror did not report the change")
	}
	if err := c.OnChange(e.Ctx, host); err != nil {
		t.Fatal(err)
	}
	if n.calls[addrOf(e, a)] != 1 || n.calls[addrOf(e, b)] != 0 {
		t.Fatalf("calls %v", n.calls)
	}
	if err := c.OnChange(e.Ctx, host); err != nil || n.total() != 1 {
		t.Fatalf("no change checked again: %v %v", err, n.calls)
	}
	reportAccounts(e, false, map[string]string{a: resources.AccountActive, b: resources.AccountActive})
	if err := c.OnChange(e.Ctx, host); err != nil {
		t.Fatal(err)
	}
	if n.calls[addrOf(e, a)] != 1 || n.calls[addrOf(e, b)] != 1 {
		t.Fatalf("calls %v", n.calls)
	}
	if got := stored(t, e); got.Accounts[a] != accesspoint.ResultPass || got.Accounts[b] != accesspoint.ResultPass {
		t.Fatalf("results of the others dropped: %+v", got)
	}
	reportAccounts(e, true, map[string]string{a: resources.AccountActive, b: resources.AccountActive})
	if err := c.OnChange(e.Ctx, host); err != nil {
		t.Fatal(err)
	}
	if n.calls[addrOf(e, a)] != 2 || n.calls[addrOf(e, b)] != 2 {
		t.Fatalf("forward done did not check all: %v", n.calls)
	}
	// An account no longer Active leaves the stored results at the next
	// partial round.
	reportAccounts(e, true, map[string]string{a: resources.AccountActive})
	if err := c.CheckHost(e.Ctx, host, map[string]bool{a: true}); err != nil {
		t.Fatal(err)
	}
	if got := stored(t, e); len(got.Accounts) != 1 || got.Accounts[a] != accesspoint.ResultPass {
		t.Fatalf("%+v", got)
	}
}

// Run checks everything at start and the queued hosts as they come.
func TestCheckRun(t *testing.T) {
	e := setup(t)
	ids := withActive(t, e, 2)
	a, b := ids[0], ids[1]
	reportAccounts(e, true, map[string]string{a: resources.AccountActive})
	n := newNet()
	n.set(addrOf(e, a), apKey(t, e, a))
	n.set(addrOf(e, b), apKey(t, e, b))
	c := newChecker(e, n)
	c.Interval = time.Hour
	ctx, cancel := context.WithCancel(e.Ctx)
	done := make(chan struct{})
	go func() { c.Run(ctx); close(done) }()
	waitFor(t, func() bool { return n.total() == 1 })
	// A newly Active account is checked on the queued change.
	reportAccounts(e, true, map[string]string{a: resources.AccountActive, b: resources.AccountActive})
	c.Changed(host)
	waitFor(t, func() bool { return n.total() == 2 })
	cancel()
	<-done
	if n.calls[addrOf(e, b)] != 1 {
		t.Fatalf("calls %v", n.calls)
	}
}

// With CLAUDAM_EXTERNAL_CHECKS=off nothing is probed and the stored
// results are cleared (03 §3.2a, 06 M12 "外部确认的开关").
func TestCheckOff(t *testing.T) {
	e := setup(t)
	ids := withActive(t, e, 1)
	a := ids[0]
	reportAccounts(e, true, map[string]string{a: resources.AccountActive})
	n := newNet()
	n.set(addrOf(e, a), apKey(t, e, a))
	newChecker(e, n).CheckAll(e.Ctx)
	if got := stored(t, e); got == nil || got.Accounts[a] != accesspoint.ResultPass {
		t.Fatalf("checks on: %+v", got)
	}
	n.mu.Lock()
	probes, refs := n.calls[addrOf(e, a)], n.refCalls
	n.mu.Unlock()

	off := newChecker(e, n)
	off.Off = true
	off.CheckAll(e.Ctx)
	if err := off.CheckHost(e.Ctx, host, map[string]bool{a: true}); err != nil {
		t.Fatal(err)
	}
	if err := off.OnChange(e.Ctx, host); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { off.Run(e.Ctx); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Run with the checks off did not return")
	}
	off.Changed(host)
	if got := stored(t, e); got != nil {
		t.Fatalf("stored result kept: %+v", got)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.calls[addrOf(e, a)] != probes || n.refCalls != refs {
		t.Fatalf("probed with the checks off: %v, %d reference calls", n.calls, n.refCalls)
	}
	if evs := events(t, e, resources.EvCPAccessUnreachable); len(evs) != 0 {
		t.Fatalf("events %+v", evs)
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// sshServer serves SSH key exchanges with the given host key signers
// until the test ends.
func sshServer(t *testing.T, signers ...ssh.Signer) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	cfg := &ssh.ServerConfig{NoClientAuth: true}
	for _, s := range signers {
		cfg.AddHostKey(s)
	}
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_, _, _, _ = ssh.NewServerConn(conn, cfg)
			}()
		}
	}()
	return l.Addr().String()
}

// ReadHostKey reads the ed25519 host key from a real SSH key exchange and
// fails on servers without one, closed ports and silent ones.
func TestReadHostKey(t *testing.T) {
	_, edPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	edS, err := ssh.NewSignerFromKey(edPriv)
	if err != nil {
		t.Fatal(err)
	}
	ecPriv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ecS, err := ssh.NewSignerFromKey(ecPriv)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	k, err := accesspoint.ReadHostKey(ctx, sshServer(t, ecS, edS), 5*time.Second)
	if err != nil || string(k.Marshal()) != string(edS.PublicKey().Marshal()) {
		t.Fatalf("%v %v", k, err)
	}
	if k, err := accesspoint.ReadHostKey(ctx, sshServer(t, ecS), 5*time.Second); err == nil {
		t.Fatalf("read %v from a server without ed25519", k)
	}

	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := closed.Addr().String()
	closed.Close()
	if _, err := accesspoint.ReadHostKey(ctx, addr, time.Second); err == nil {
		t.Fatal("closed port answered")
	}
	if err := accesspoint.DialReference(ctx, addr, time.Second); err == nil {
		t.Fatal("closed reference port answered")
	}

	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer silent.Close()
	go func() {
		for {
			c, err := silent.Accept()
			if err != nil {
				return
			}
			defer c.Close()
		}
	}()
	start := time.Now()
	if _, err := accesspoint.ReadHostKey(ctx, silent.Addr().String(), 300*time.Millisecond); err == nil || time.Since(start) > 5*time.Second {
		t.Fatalf("silent server: %v after %v", err, time.Since(start))
	}
	if err := accesspoint.DialReference(ctx, silent.Addr().String(), time.Second); err != nil {
		t.Fatal(err)
	}
}
