package agent

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"claudam/internal/agent/executors/pve"
	"claudam/internal/agent/server"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
	"claudam/test/fakepve"
)

const metricsVMID = 11007

type metricsEnv struct {
	a   *Agent
	srv *fakepve.Server
	clk *reconcile.FakeClock
	db  *sqlite.DB
}

func newMetricsEnv(t *testing.T) *metricsEnv {
	t.Helper()
	clk := reconcile.NewFakeClock(time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC))
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "agent.db"), sqlite.Options{Now: clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	srv := fakepve.New("pve01", "claudam-agent@pve!agent=s3cret")
	url, fp := srv.Start()
	t.Cleanup(srv.Close)
	srv.SetRRDNow(time.Unix(1767000000, 0))
	c := pve.New(pve.Config{Endpoint: url, Node: "pve01", TokenID: "claudam-agent@pve!agent", TokenSecret: "s3cret",
		CertFingerprint: fp, RequestTimeout: 5 * time.Second, Poll: 10 * time.Millisecond})
	e := &metricsEnv{a: &Agent{DB: db, clock: clk, log: slog.Default(), PVE: c}, srv: srv, clk: clk, db: db}
	srv.AddVM(fakepve.VM{VMID: metricsVMID, Name: "claudam-work-Zk7mP2", Status: "running"})
	e.putTenant(t, "Zk7mP2", resources.StatePresent, metricsVMID, "Ready")
	return e
}

func (e *metricsEnv) putTenant(t *testing.T, name, state string, vmid int, phase string) {
	t.Helper()
	spec, _ := json.Marshal(map[string]any{"state": state, "work": map[string]any{"vmid": vmid}})
	if err := e.db.Tx(context.Background(), func(tx *sqlite.Tx) error {
		if err := tx.PutResource(sqlite.Resource{Kind: resources.KindTenant, Name: name, Generation: 1, SpecBytes: spec, SpecDigest: "sha256:x"}); err != nil {
			return err
		}
		_, _, err := tx.WriteStatus(resources.KindTenant, name, 1, phase, []byte(`{}`))
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func (e *metricsEnv) get(t *testing.T, name, rng string) (WorkMetrics, error) {
	t.Helper()
	v, err := e.a.WorkMetrics(context.Background(), name, rng)
	if err != nil {
		return WorkMetrics{}, err
	}
	return v.(WorkMetrics), nil
}

func ptr(f float64) *float64 { return &f }

// Each range asks PVE for the right timeframe (07 §2.43) and keeps only
// the points inside it (03 §2.1).
func TestWorkMetricsRanges(t *testing.T) {
	cases := []struct {
		rng, timeframe string
		step, points   int
	}{
		{"30m", "hour", 60, 30},
		{"1h", "hour", 60, 60},
		{"24h", "day", 60, 1440},
		{"3d", "week", 1800, 144},
		{"7d", "week", 1800, 336},
	}
	for _, c := range cases {
		t.Run(c.rng, func(t *testing.T) {
			e := newMetricsEnv(t)
			e.srv.SetRRD(metricsVMID, func(ts int64, cf string, step int) map[string]any {
				return map[string]any{"cpu": 0.5}
			})
			m, err := e.get(t, "Zk7mP2", c.rng)
			if err != nil {
				t.Fatal(err)
			}
			if m.StepSeconds != c.step || len(m.Points) != c.points || m.VMID != metricsVMID || m.Range != c.rng {
				t.Fatalf("got step %d, %d points, vmid %d, range %s", m.StepSeconds, len(m.Points), m.VMID, m.Range)
			}
			for i := 1; i < len(m.Points); i++ {
				if m.Points[i].T-m.Points[i-1].T != int64(c.step) {
					t.Fatalf("points not %d s apart at %d", c.step, i)
				}
			}
		})
	}
}

// The timeframe sent to PVE, checked on the request itself.
func TestWorkMetricsTimeframeParam(t *testing.T) {
	for rng, tf := range map[string]string{"30m": "hour", "1h": "hour", "24h": "day", "3d": "week", "7d": "week"} {
		e := newMetricsEnv(t)
		got := map[string]bool{}
		e.srv.SetRRD(metricsVMID, func(ts int64, cf string, step int) map[string]any {
			got[cf+"/"+map[int]string{60: "60", 1800: "1800"}[step]] = true
			return map[string]any{"cpu": 0.1}
		})
		if _, err := e.get(t, "Zk7mP2", rng); err != nil {
			t.Fatal(err)
		}
		step := map[string]string{"hour": "60", "day": "60", "week": "1800"}[tf]
		if !got["AVERAGE/"+step] || !got["MAX/"+step] || len(got) != 2 {
			t.Fatalf("%s: reads %v, want AVERAGE and MAX at %s s", rng, got, step)
		}
	}
}

// Fields are whitelisted; unusable values become null; AVERAGE and MAX
// are joined by time.
func TestWorkMetricsFields(t *testing.T) {
	e := newMetricsEnv(t)
	e.srv.SetRRD(metricsVMID, func(ts int64, cf string, step int) map[string]any {
		if cf == "MAX" {
			return map[string]any{"cpu": 0.9}
		}
		switch (ts / 60) % 4 {
		case 0: // a normal bucket
			return map[string]any{"cpu": 0.25, "mem": 2147483648, "memhost": 1, "netin": 100.5, "netout": 50, "diskread": 0, "diskwrite": 4096,
				"pressurecpusome": 1.5, "pressureiosome": 2.5, "pressurememorysome": 0, "maxcpu": 4, "secret": "x"}
		case 1: // bad values
			return map[string]any{"cpu": -1, "mem": "NaN", "netin": "12", "netout": true, "diskread": map[string]any{}, "diskwrite": "Inf"}
		case 2: // VM stopped: nothing
			return nil
		}
		return map[string]any{"cpu": "0.5"}
	})
	m, err := e.get(t, "Zk7mP2", "1h")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(m)
	for _, bad := range []string{"memhost", "maxcpu", "secret"} {
		if strings.Contains(string(b), bad) {
			t.Fatalf("answer carries %q: %s", bad, b)
		}
	}
	seen := map[int64]bool{}
	for _, p := range m.Points {
		k := (p.T / 60) % 4
		seen[k] = true
		switch k {
		case 0:
			want := MetricPoint{T: p.T, CPU: ptr(0.25), CPUMax: ptr(0.9), Mem: ptr(2147483648), NetIn: ptr(100.5), NetOut: ptr(50),
				DiskRead: ptr(0), DiskWrite: ptr(4096), PSICPU: ptr(1.5), PSIIO: ptr(2.5), PSIMem: ptr(0)}
			if g, w := mustJSON(p), mustJSON(want); g != w {
				t.Fatalf("normal bucket\n got %s\nwant %s", g, w)
			}
		case 1:
			want := MetricPoint{T: p.T, CPUMax: ptr(0.9), NetIn: ptr(12)}
			if g, w := mustJSON(p), mustJSON(want); g != w {
				t.Fatalf("bad values\n got %s\nwant %s", g, w)
			}
		case 2:
			if p.CPU != nil || p.Mem != nil || p.CPUMax == nil {
				t.Fatalf("stopped bucket: %s", mustJSON(p))
			}
		}
	}
	if len(seen) != 4 {
		t.Fatalf("bucket kinds seen: %v", seen)
	}
	if !strings.Contains(string(b), `"cpu":null`) {
		t.Fatalf("missing values are not null: %s", b)
	}
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// Reading the history writes nothing to PVE, changes no status and logs
// no event (03 §2.1; 06 M14-19 「只读」).
func TestWorkMetricsReadOnly(t *testing.T) {
	e := newMetricsEnv(t)
	ctx := context.Background()
	seq := func() int64 {
		var s int64
		if err := e.db.View(ctx, func(tx *sqlite.Tx) error {
			st, err := tx.GetStatus(resources.KindTenant, "Zk7mP2")
			s = st.StatusSeq
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := seq()
	evBefore, _ := e.a.Events(ctx, 0, 100)
	for _, rng := range []string{"30m", "1h", "24h", "3d", "7d"} {
		if _, err := e.get(t, "Zk7mP2", rng); err != nil {
			t.Fatal(err)
		}
	}
	if w := e.srv.Writes(); len(w) != 0 {
		t.Fatalf("writes to PVE: %v", w)
	}
	if seq() != before {
		t.Fatal("status sequence changed")
	}
	evAfter, _ := e.a.Events(ctx, 0, 100)
	if mustJSON(evBefore) != mustJSON(evAfter) {
		t.Fatalf("events changed: %s -> %s", mustJSON(evBefore), mustJSON(evAfter))
	}
}

func TestWorkMetricsNotFound(t *testing.T) {
	e := newMetricsEnv(t)
	e.putTenant(t, "Abs3nt", resources.StateAbsent, 11008, "Deleting")
	e.putTenant(t, "D3leted", resources.StatePresent, 11009, resources.TenantDeleted)
	e.putTenant(t, "NoVM22", resources.StatePresent, 11010, "Provisioning")
	reason := func(err error) (int, string) {
		var he *server.HTTPError
		if errors.As(err, &he) {
			r, _ := he.Err.Details["reason"].(string)
			return he.Status, r
		}
		if errors.Is(err, server.ErrNotFound) {
			return 404, ""
		}
		if re, ok := resources.AsError(err); ok {
			return 0, re.Code
		}
		return -1, err.Error()
	}
	cases := []struct {
		name, rng string
		status    int
		reason    string
	}{
		{"Nope99", "1h", 404, ""},
		{"Abs3nt", "1h", 404, ""},
		{"D3leted", "1h", 404, ""},
		{"NoVM22", "1h", 404, "NoWorkVM"},
		{"Zk7mP2", "2h", 0, resources.CodeSchemaInvalidValue},
		{"Zk7mP2", "", 0, resources.CodeSchemaInvalidValue},
	}
	for _, c := range cases {
		_, err := e.get(t, c.name, c.rng)
		if err == nil {
			t.Fatalf("%s %s: no error", c.name, c.rng)
		}
		if s, r := reason(err); s != c.status || r != c.reason {
			t.Fatalf("%s %s: got %d %q (%v), want %d %q", c.name, c.rng, s, r, err, c.status, c.reason)
		}
	}
	if e.srv.RequestCount() != 1 { // only the status read for NoVM22
		t.Fatalf("PVE requests: %d", e.srv.RequestCount())
	}
}

// Within 15 s the same tenant and range is read from PVE once; another
// range or a later request reads again (03 §2.1).
func TestWorkMetricsCache(t *testing.T) {
	e := newMetricsEnv(t)
	reads := 0
	e.srv.OnRequest(http.MethodGet, `/rrddata$`, func() { reads++ }, -1)
	for i := 0; i < 3; i++ {
		if _, err := e.get(t, "Zk7mP2", "1h"); err != nil {
			t.Fatal(err)
		}
	}
	if reads != 2 {
		t.Fatalf("rrddata reads: %d, want 2 (AVERAGE and MAX once)", reads)
	}
	if _, err := e.get(t, "Zk7mP2", "24h"); err != nil {
		t.Fatal(err)
	}
	if reads != 4 {
		t.Fatalf("another range: %d reads", reads)
	}
	e.clk.Advance(14 * time.Second)
	if _, err := e.get(t, "Zk7mP2", "1h"); err != nil {
		t.Fatal(err)
	}
	if reads != 4 {
		t.Fatalf("within 15 s: %d reads", reads)
	}
	// Wall time going back changes nothing; the monotonic clock decides.
	e.clk.SetWall(e.clk.Now().Add(-time.Hour))
	if _, err := e.get(t, "Zk7mP2", "1h"); err != nil {
		t.Fatal(err)
	}
	if reads != 4 {
		t.Fatalf("after wall clock jump: %d reads", reads)
	}
	e.clk.Advance(time.Second)
	if _, err := e.get(t, "Zk7mP2", "1h"); err != nil {
		t.Fatal(err)
	}
	if reads != 6 {
		t.Fatalf("after 15 s: %d reads", reads)
	}
	// A new process does not reuse the answers of the last one.
	e.clk.Restart()
	if _, err := e.get(t, "Zk7mP2", "1h"); err != nil {
		t.Fatal(err)
	}
	if reads != 8 {
		t.Fatalf("after restart: %d reads", reads)
	}
}

// PVE accepting the request and never answering ends in an error within
// the read timeout, and the answer is not cached.
func TestWorkMetricsTimeout(t *testing.T) {
	old := metricsReadTimeout
	metricsReadTimeout = 300 * time.Millisecond
	t.Cleanup(func() { metricsReadTimeout = old })
	e := newMetricsEnv(t)
	e.srv.Intercept(http.MethodGet, `/rrddata$`, fakepve.AcceptNoResponse, 0, "", 1)
	start := time.Now()
	if _, err := e.get(t, "Zk7mP2", "1h"); err == nil {
		t.Fatal("no error")
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("took %v", d)
	}
	if _, err := e.get(t, "Zk7mP2", "1h"); err != nil {
		t.Fatalf("after the hang: %v", err)
	}
}

// The work VM was removed from PVE while its history file stays.
func TestWorkMetricsVMGone(t *testing.T) {
	e := newMetricsEnv(t)
	e.srv.RemoveVM(metricsVMID)
	_, err := e.get(t, "Zk7mP2", "1h")
	var he *server.HTTPError
	if !errors.As(err, &he) || he.Status != 404 || he.Err.Details["reason"] != "NoWorkVM" {
		t.Fatalf("got %v", err)
	}
}
