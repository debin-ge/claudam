package probe_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"claudam/internal/agent/config"
	"claudam/internal/agent/executors/pve"
	"claudam/internal/agent/probe"
	"claudam/internal/faults"
	"claudam/test/fakehost"
	"claudam/test/fakepve"
)

const node = "pve01"

func trialEnv(t *testing.T) (probe.TrialEnv, *fakepve.Server, *fakehost.Host) {
	t.Helper()
	srv := fakepve.New(node, "claudam-agent@pve!agent=s3cret")
	srv.TaskDuration = 5 * time.Millisecond
	url, fp := srv.Start()
	t.Cleanup(srv.Close)
	pc := pve.New(pve.Config{Endpoint: url, Node: node, TokenID: "claudam-agent@pve!agent", TokenSecret: "s3cret",
		CertFingerprint: fp, RequestTimeout: 5 * time.Second, Poll: 5 * time.Millisecond})
	h := fakehost.New(t, srv)
	_ = os.MkdirAll(h.Abs("/var/lib/claudam-agent"), 0o700)
	y := &config.AgentYAML{Schema: 1, Node: node, HostNumber: 1, PublicAddress: "203.0.113.121", WANBridge: "vmbr0"}
	return probe.TrialEnv{Paths: config.Paths{Root: h.Root}, Y: y, PVE: pc, Run: h, Poll: 5 * time.Millisecond}, srv, h
}

func items(r *probe.TrialReport) map[int]probe.TrialItem {
	m := map[int]probe.TrialItem{}
	for _, it := range r.Items {
		m[it.Item] = it
	}
	return m
}

func TestTrialCreatesAndRemoves(t *testing.T) {
	env, srv, _ := trialEnv(t)
	r := probe.Trial(context.Background(), env)
	if r.Error != "" || !r.Completed || len(r.Leftovers) != 0 {
		t.Fatalf("report %+v", r)
	}
	it := items(r)
	for _, n := range []int{2, 8, 9, 10} {
		if _, ok := it[n]; !ok {
			t.Fatalf("item %d missing: %+v", n, r.Items)
		}
	}
	if it[2].Result != "Pass" || it[10].Result != "Pass" {
		t.Fatalf("items %+v", r.Items)
	}
	for _, b := range srv.Bridges() {
		if b != "vmbr0" {
			t.Fatalf("bridge %s left", b)
		}
	}
	if len(srv.VMIDs()) != 0 || srv.SDNHasPending() || srv.SDNLocked() {
		t.Fatal("trial left something behind")
	}
}

// Pending host network changes: nothing is created.
func TestTrialBlockedByInterfacesNew(t *testing.T) {
	env, srv, _ := trialEnv(t)
	srv.SetInterfacesNew(true)
	r := probe.Trial(context.Background(), env)
	if !strings.Contains(r.Error, "interfaces.new") || r.Completed {
		t.Fatalf("report %+v", r)
	}
	if len(srv.VMIDs()) != 0 || srv.SDNHasPending() || len(srv.SDNVNets()) != 0 {
		t.Fatal("objects created")
	}
}

// Killed after creating the VM: the next run removes everything first and
// then completes.
func TestTrialInterruptedIsCleanedUp(t *testing.T) {
	for _, pt := range []string{"sdn.apply:sent", "probe.trial.create:tracked", "probe.trial.destroy:sent"} {
		t.Run(pt, func(t *testing.T) {
			env, srv, _ := trialEnv(t)
			restore := faults.Set(faults.CrashAt(pt, 1))
			func() {
				defer func() {
					if r := recover(); r != nil {
						if _, ok := r.(faults.Crash); !ok {
							panic(r)
						}
					}
				}()
				probe.Trial(context.Background(), env)
			}()
			restore()
			srv.WaitIdle(2 * time.Second)
			r := probe.Trial(context.Background(), env)
			if r.Error != "" || !r.Completed {
				t.Fatalf("rerun %+v", r)
			}
			if len(srv.VMIDs()) != 0 || srv.SDNLocked() || len(srv.SDNVNets()) != 0 {
				t.Fatal("leftovers after the rerun")
			}
		})
	}
}
