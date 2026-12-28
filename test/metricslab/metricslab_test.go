//go:build metricslab

// Package metricslab replays rrddata recorded on a real host through the
// whole path of the work VM monitoring (M14-19, 06 「真机」 before the
// upgrade): the simulated PVE answers with the recorded bytes, the real
// agent program reads them, claudam-control forwards them on PostgreSQL.
// Nothing touches the real host. The recordings live outside the
// repository (.local/rrd/, CLAUDE.md 「真机」): CLAUDAM_RRD_DIR holds
// <timeframe>-<cf>.json for hour, day and week × AVERAGE and MAX, each the
// output of `pvesh get …/rrddata --output-format json`. The lab writes
// what claudam-control answered for each range to $CLAUDAM_RRD_DIR/out/
// and prints what it saw of PVE's buckets (07 §2.43, the two open items).
//
//	make metricslab RRD=.local/rrd
package metricslab

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"claudam/internal/resources"
	"claudam/internal/resources/fixture"
	"claudam/internal/store/pg/pgtest"
	"claudam/test/fakepve"
	"claudam/test/harness"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Stop()
	os.Exit(code)
}

var timeframes = []string{"hour", "day", "week"}

// whitelist is what the agent takes (03 §2.1); everything else PVE sends
// is reported, not used.
var whitelist = map[string]bool{"time": true, "cpu": true, "mem": true, "netin": true, "netout": true, "diskread": true,
	"diskwrite": true, "pressurecpusome": true, "pressureiosome": true, "pressurememorysome": true}

func load(t *testing.T, dir string) map[string][]map[string]any {
	rec := map[string][]map[string]any{}
	for _, tf := range timeframes {
		for _, cf := range []string{"AVERAGE", "MAX"} {
			b, err := os.ReadFile(filepath.Join(dir, tf+"-"+cf+".json"))
			if err != nil {
				t.Fatalf("recording: %v", err)
			}
			var rows []map[string]any
			if err := json.Unmarshal(b, &rows); err != nil {
				t.Fatalf("%s-%s.json is not a JSON array: %v", tf, cf, err)
			}
			rec[tf+"/"+cf] = rows
		}
	}
	return rec
}

// describe prints what PVE answered: bucket count, spacing, span, fields.
func describe(t *testing.T, key string, rows []map[string]any) {
	steps := map[int64]int{}
	fields := map[string]int{}
	var prev, first, last int64
	for i, r := range rows {
		tm, _ := r["time"].(float64)
		ts := int64(tm)
		if i == 0 {
			first = ts
		} else {
			steps[ts-prev]++
		}
		prev, last = ts, ts
		for k := range r {
			fields[k]++
		}
	}
	var names []string
	for k, n := range fields {
		mark := ""
		if !whitelist[k] {
			mark = "(unused)"
		}
		names = append(names, fmt.Sprintf("%s%s:%d", k, mark, n))
	}
	sort.Strings(names)
	t.Logf("PVE %-12s %4d buckets, spacing %v, %s .. %s\n    fields %s", key, len(rows), steps,
		time.Unix(first, 0).UTC().Format(time.RFC3339), time.Unix(last, 0).UTC().Format(time.RFC3339), strings.Join(names, " "))
}

func TestReplay(t *testing.T) {
	dir := os.Getenv("CLAUDAM_RRD_DIR")
	if dir == "" {
		t.Skip("set CLAUDAM_RRD_DIR to the recordings (make metricslab RRD=…)")
	}
	rec := load(t, dir)
	for _, tf := range timeframes {
		for _, cf := range []string{"AVERAGE", "MAX"} {
			describe(t, tf+"/"+cf, rec[tf+"/"+cf])
		}
	}

	e := harness.New(t)
	keysDir := e.ControlKeysDir()
	spec := fixture.TenantSpec()
	vmid := spec.Work.VMID
	e.PVE.AddVM(fakepve.VM{VMID: vmid, Name: "replayed-work-vm", Status: "running"})
	e.PVE.SetRRDReplay(vmid, rec)
	e.Start()
	c := e.StartControl(pgtest.URL(t), keysDir)
	c.Declare(resources.KindHostConfig, harness.Node, fixture.HostConfigSpec())
	gen := c.Declare(resources.KindTenant, fixture.TenantID, spec)
	// Created before any recording, so the control plane's cutoff at the
	// tenant's creation (03 §4.6) keeps every replayed bucket.
	if _, err := c.DB.Pool.Exec(t.Context(), `INSERT INTO tenants (id, host, slot, phase, note, created_at) VALUES ($1, $2, $3, 'Declared', 'metricslab', '2000-01-01T00:00:00Z')`,
		fixture.TenantID, harness.Node, spec.Slot); err != nil {
		t.Fatal(err)
	}
	// The agent has taken the declaration once the mirror shows its generation.
	deadline := time.Now().Add(30 * time.Second)
	for {
		s, err := c.DB.GetStatus(t.Context(), harness.Node, resources.KindTenant, fixture.TenantID)
		if err == nil && s.ObservedGeneration == gen {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the agent did not take the tenant: %+v %v\n%s", s, err, e.Logs())
		}
		time.Sleep(100 * time.Millisecond)
	}

	out := filepath.Join(dir, "out")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, rng := range []string{"30m", "1h", "24h", "3d", "7d"} {
		st, body := c.API("GET", "/api/v1/tenants/"+fixture.TenantID+"/metrics/work?range="+rng, nil, nil)
		if st != 200 {
			t.Fatalf("%s: %d %s", rng, st, body)
		}
		var m struct {
			VMID        int                  `json:"vmid"`
			Range       string               `json:"range"`
			StepSeconds int                  `json:"stepSeconds"`
			Points      []map[string]*float64 `json:"points"`
		}
		if err := json.Unmarshal(body, &m); err != nil {
			t.Fatalf("%s: %v", rng, err)
		}
		nulls := map[string]int{}
		peak := map[string]float64{}
		for _, p := range m.Points {
			for k, v := range p {
				if v == nil {
					nulls[k]++
				} else if *v > peak[k] {
					peak[k] = *v
				}
			}
		}
		t.Logf("control %-3s vmid %d, %d points every %d s; nulls %v; peaks %v", rng, m.VMID, len(m.Points), m.StepSeconds, nulls, peak)
		if m.VMID != vmid || m.Range != rng || len(m.Points) == 0 {
			t.Fatalf("%s: %s", rng, body)
		}
		for i := 1; i < len(m.Points); i++ {
			if *m.Points[i]["t"] <= *m.Points[i-1]["t"] {
				t.Fatalf("%s: times not ascending at %d", rng, i)
			}
		}
		if err := os.WriteFile(filepath.Join(out, rng+".json"), body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if w := e.PVE.Writes(); len(w) > 0 {
		t.Logf("writes the agent made to the simulated PVE meanwhile (its own reconcile of the fixture tenant, not the metrics): %d", len(w))
	}
}
