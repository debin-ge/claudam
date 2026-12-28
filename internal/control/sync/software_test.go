package sync

import (
	"encoding/json"
	"io"
	"log/slog"
	"strings"
	"testing"

	"claudam/internal/control/agentclient"
	"claudam/internal/control/ctltest"
	"claudam/internal/control/scheduler"
	"claudam/internal/resources"
)

// A tenant with install items waits while the agent is not on its last
// confirmed version or this control plane is upgrading it; tenants
// without items go out regardless (03 §3.2, 04 §13 item 30). The agent is
// asked only when such a tenant is pending.
func TestSoftwareWaitsForConfirmedAgent(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	e.AddHost("metal-a", 1, ctltest.Capacity{Cores: 300, MemMiB: 512000, DiskGiB: 10000})
	e.AddProxies(10, 4)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := &hostSync{s: New(Config{DB: e.DB, Keys: e.Keys, Log: log, Hooks: Hooks{OnDelivered: e.Status.OnDelivered}}),
		name: "metal-a", log: log}

	e.NoSoftware()
	r, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k-plain", Count: 1})
	if err != nil {
		t.Fatal(err)
	}
	plain := r.Tenants[0].ID
	ag := newDeliverer()
	if err := h.deliver(e.Ctx, ag); err != nil {
		t.Fatal(err)
	}
	if ag.releases != 0 || !contains(ag.putRes, "Tenant/"+plain) {
		t.Fatalf("plain tenant: %d release reads, %v", ag.releases, ag.putRes)
	}

	e.PutSoftware("nodejs", "true\n", "true")
	r, err = e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k-sw", Count: 2})
	if err != nil || r.Unschedulable != 0 {
		t.Fatalf("%v %+v", err, r)
	}
	sw := []string{"Tenant/" + r.Tenants[0].ID, "Tenant/" + r.Tenants[1].ID}
	str := func(s string) json.RawMessage { b, _ := json.Marshal(s); return b }
	for _, st := range []agentclient.ReleaseState{
		{Running: str("1.1.0"), LastConfirmed: str("1.0.0"), State: resources.AgentTrial},
		{Running: str("1.1.0"), LastConfirmed: str("1.0.0"), State: resources.AgentRunning},
		{Running: str("1.0.0"), LastConfirmed: str("1.0.0"), State: resources.AgentRollingBack},
		{Running: str(""), LastConfirmed: str(""), State: resources.AgentRunning},
	} {
		ag = newDeliverer()
		ag.release = &st
		if err := h.deliver(e.Ctx, ag); err != nil {
			t.Fatal(err)
		}
		if ag.releases != 1 || contains(ag.putRes, sw[0]) || contains(ag.putRes, sw[1]) {
			t.Fatalf("%+v: %d release reads, delivered %v", st, ag.releases, ag.putRes)
		}
	}

	// Confirmed on the agent, but this control plane is upgrading it.
	if !h.s.BeginUpgrade("metal-a", "1.2.0") {
		t.Fatal("upgrade mark")
	}
	ag = newDeliverer()
	if err := h.deliver(e.Ctx, ag); err != nil {
		t.Fatal(err)
	}
	if contains(ag.putRes, sw[0]) || ag.releases != 0 {
		t.Fatalf("during upgrade: %v", ag.putRes)
	}
	h.s.EndUpgrade("metal-a")

	ag = newDeliverer()
	if err := h.deliver(e.Ctx, ag); err != nil {
		t.Fatal(err)
	}
	if ag.releases != 1 || strings.Join(ag.putRes, ",") != strings.Join(sw, ",") && strings.Join(ag.putRes, ",") != sw[1]+","+sw[0] {
		t.Fatalf("confirmed: %d release reads, delivered %v", ag.releases, ag.putRes)
	}
}
