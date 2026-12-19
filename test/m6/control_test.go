//go:build fakeresource

// Package m6 holds the end-to-end environment-fault test that needs
// claudam-control and an agent process (06 §4.3 「控制面每个请求都超时」). The
// other environment faults are tested in-process next to the code they
// exercise; see envfaults_test.go in each package (10 M6-08).
package m6

import (
	"context"
	"io"
	"net"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"claudam/internal/control/app"
	ccsync "claudam/internal/control/sync"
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

// relay forwards TCP to the agent. While black-holed it keeps accepting
// and reading but forwards nothing either way: every request times out.
type relay struct {
	ln    net.Listener
	to    string
	black atomic.Bool
	mu    sync.Mutex
	conns []net.Conn
}

func newRelay(t *testing.T, to string) *relay {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r := &relay{ln: ln, to: to}
	t.Cleanup(func() {
		_ = ln.Close()
		r.mu.Lock()
		for _, c := range r.conns {
			_ = c.Close()
		}
		r.mu.Unlock()
	})
	go r.serve()
	return r
}

func (r *relay) addr() string { return r.ln.Addr().String() }

func (r *relay) serve() {
	for {
		in, err := r.ln.Accept()
		if err != nil {
			return
		}
		r.mu.Lock()
		r.conns = append(r.conns, in)
		r.mu.Unlock()
		if r.black.Load() {
			go func() { _, _ = io.Copy(io.Discard, in) }()
			continue
		}
		out, err := net.Dial("tcp", r.to)
		if err != nil {
			_ = in.Close()
			continue
		}
		r.mu.Lock()
		r.conns = append(r.conns, out)
		r.mu.Unlock()
		go r.pipe(out, in)
		go r.pipe(in, out)
	}
}

// pipe copies src to dst, dropping everything while black-holed.
func (r *relay) pipe(dst, src net.Conn) {
	buf := make([]byte, 32<<10)
	for {
		n, err := src.Read(buf)
		if n > 0 && !r.black.Load() {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return
			}
		}
		if err != nil {
			_ = dst.Close()
			return
		}
	}
}

func countEvents(t *testing.T, c *harness.Control, code string) int {
	t.Helper()
	var n int
	if err := c.DB.Pool.QueryRow(context.Background(), `SELECT count(*) FROM events WHERE code = $1`, code).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func waitEvents(t *testing.T, c *harness.Control, code string, n int, d time.Duration) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if countEvents(t, c, code) >= n {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("fewer than %d %s events", n, code)
}

func fakeSpec(label string) harness.FakeSpec {
	return harness.FakeSpec{State: resources.StatePresent, VMIDs: []int{301, 302, 303}, Label: label}
}

// Every request from claudam-control to the agent times out (06 §4.3): the
// session ends with CP_HOST_OFFLINE within the request limit, the public
// API keeps answering, nothing in the database changes, the agent goes on
// by itself; when the network comes back the session resumes and the
// change made meanwhile is delivered.
func TestControlRequestsTimeOut(t *testing.T) {
	e := harness.New(t)
	keysDir := e.ControlKeysDir()
	e.Start()
	r := newRelay(t, "127.0.0.1:"+strconv.Itoa(e.Port))
	c := e.StartControl(pgtest.URL(t), keysDir, func(cfg *app.Config) {
		prev := cfg.TuneSync
		cfg.TuneSync = func(sc *ccsync.Config) {
			prev(sc)
			sc.AgentURL = func(pg.Host) string { return "https://" + r.addr() }
			sc.RequestTimeout = time.Second
			sc.PollWait = time.Second
		}
	})
	c.Declare(resources.KindHostConfig, harness.Node, fixture.HostConfigSpec())
	gen := c.Declare("Fake", "f1", fakeSpec(""))
	before := c.WaitMirror("Fake", "f1", "Ready", gen, 30*time.Second)
	waitEvents(t, c, resources.EvCPHostOnline, 1, 10*time.Second)

	r.black.Store(true)
	t0 := time.Now()
	waitEvents(t, c, resources.EvCPHostOffline, 1, 10*time.Second)
	if d := time.Since(t0); d > 5*time.Second {
		t.Fatalf("offline noticed after %s", d)
	}
	// The public API does not wait on the agent.
	start := time.Now()
	if st, b := c.API("GET", "/api/v1/status", nil, nil); st != 200 {
		t.Fatalf("status: %d %s", st, b)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("API took %s", d)
	}
	// A few reconnection rounds later the mirror is unchanged and the
	// agent itself still answers directly.
	time.Sleep(3 * time.Second)
	after, err := c.DB.GetStatus(context.Background(), harness.Node, "Fake", "f1")
	if err != nil || after.Phase != before.Phase || after.ObservedGeneration != before.ObservedGeneration {
		t.Fatalf("mirror changed while offline: %+v %v", after, err)
	}
	if st, _, _ := e.Do("GET", "/v1/info", nil, nil); st != 200 {
		t.Fatalf("agent info: %d", st)
	}
	gen2 := c.Declare("Fake", "f1", fakeSpec("blue"))

	r.black.Store(false)
	waitEvents(t, c, resources.EvCPHostOnline, 2, 90*time.Second)
	c.WaitMirror("Fake", "f1", "Ready", gen2, 30*time.Second)
}
