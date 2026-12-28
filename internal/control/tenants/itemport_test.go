package tenants_test

import (
	"fmt"
	"strings"
	"testing"

	"claudam/internal/control/ctltest"
	"claudam/internal/control/scheduler"
	"claudam/internal/control/tenants"
	"claudam/internal/resources"
)

const portScript = "port=@SERVICE_PORT@\necho \"$port @SERVICE_PORT@\""

func markedPort(t *testing.T, tn tenants.Tenant) int {
	t.Helper()
	port := 0
	for _, p := range tn.Services {
		if p.Meridian {
			if port != 0 || p.Protocol != tenants.ProtocolHTTP || p.PlainHTTP || p.Frozen || p.Held {
				t.Fatalf("ports %+v", tn.Services)
			}
			port = p.Port
		}
	}
	return port
}

func provision(t *testing.T, e *ctltest.Env, key string, n int) []string {
	t.Helper()
	r, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: key, Count: n})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, b := range r.Tenants {
		out = append(out, b.ID)
	}
	return out
}

// An item that asks for a port gets one with the first declaration: random,
// marked as the Meridian, in the script and open on the gateway (08 rule
// 5.25). It is not routed to before the tenant is delivered.
func TestItemPortAtOpening(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	e.AddHost("metal-a", 1, ctltest.Capacity{Cores: 64, MemMiB: 256 * 1024, DiskGiB: 4000})
	e.AddGatewayTemplate("metal-a", ctltest.GatewayTemplate, 1, 4)
	e.AddProxies(10, 6)
	plain := provision(t, e, "k-plain", 1)[0]
	if s := e.Spec(plain); s.Gateway.Services != nil || len(e.Tenant(plain).Services) != 0 {
		t.Fatalf("a port nobody asked for: %+v", s.Gateway.Services)
	}
	e.PutSoftware("meridian", portScript, "true")
	seen := map[int]bool{}
	ids := provision(t, e, "k-port", 5)
	for _, id := range ids {
		tn, spec := e.Tenant(id), e.Spec(id)
		p := markedPort(t, tn)
		if p < 20000 || p > 29999 || len(tn.Services) != 1 {
			t.Fatalf("ports %+v", tn.Services)
		}
		if g := spec.Gateway.Services; g == nil || len(g.Ports) != 1 || g.Ports[0] != p {
			t.Fatalf("declared ports %+v, want %d", g, p)
		}
		if sw := spec.Work.Software; len(sw) != 2 || sw[1].Script != fmt.Sprintf("port=%d\necho \"$port %d\"", p, p) {
			t.Fatalf("declared items %+v", sw)
		}
		if e.Gen(id) != 1 || minRev(t, e, id) != resources.RevisionServicePorts {
			t.Fatalf("generation %d, revision %d", e.Gen(id), minRev(t, e, id))
		}
		if _, ok := e.Routes.MeridianAt(id); ok {
			t.Fatal("routed before delivery")
		}
		seen[p] = true
	}
	if len(seen) < 2 {
		t.Fatalf("not random: %v", seen)
	}
	e.Deliver("metal-a")
	e.ReportTenant(ids[0], ctltest.Report{Phase: resources.TenantReady, EverReady: true})
	// At once, not with the next look at the whole table.
	if _, ok := e.Routes.MeridianAt(ids[0]); !ok {
		t.Fatal("not routed after delivery")
	}
}

// While the port cannot be opened the tenant waits and says why; it goes
// through once that is put right.
func TestItemPortWaits(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	e.PutSoftware("meridian", portScript, "true")
	e.AddHost("metal-a", 1, ctltest.Capacity{Cores: 64, MemMiB: 256 * 1024, DiskGiB: 4000})
	e.AddGatewayTemplate("metal-a", ctltest.GatewayTemplate, 1, 3)
	e.AddProxies(10, 1)
	e.SetAgentRevision("metal-a", resources.RevisionServicePorts-1)
	e.Sched.ServiceDomain = ""
	id := provision(t, e, "k-w", 1)[0]
	step := func(reason string) {
		t.Helper()
		if err := e.Sched.Reschedule(e.Ctx); err != nil {
			t.Fatal(err)
		}
		e.WantPhase(id, tenants.Unschedulable, reason)
		if len(e.Tenant(id).Services) != 0 || e.Count(`SELECT count(*) FROM proxies WHERE state = 'Free'`) != 1 {
			t.Fatal("something was taken")
		}
	}
	step(tenants.ReasonServicesDisabled)
	e.Sched.ServiceDomain = ctltest.ServiceDomain
	step(tenants.ReasonAgentTooOld)
	e.SetAgentRevision("metal-a", resources.RevisionServicePorts)
	step(tenants.ReasonGatewayTemplateTooOld)
	e.AddGatewayTemplate("metal-a", ctltest.GatewayTemplate, 1, 4)
	if err := e.Sched.Reschedule(e.Ctx); err != nil {
		t.Fatal(err)
	}
	e.WantPhase(id, tenants.Scheduled, "")
	if markedPort(t, e.Tenant(id)) == 0 {
		t.Fatal("no port")
	}
}

// A reset keeps the Meridian port the tenant has, whoever opened it; a
// tenant without one gets one, or the reset is refused with nothing changed.
func TestItemPortOnReset(t *testing.T) {
	e, id := svcReady(t)
	reset := func() error {
		_, err := e.Tenants.ResetWork(e.Ctx, id, "")
		return err
	}
	refused := func(reason string) {
		t.Helper()
		before, inc := e.Gen(id), e.Spec(id).Work.Incarnation
		re, ok := resources.AsError(reset())
		if !ok || re.Code != resources.CodeConflict || re.Details["reason"] != reason {
			t.Fatalf("%v, want %s", re, reason)
		}
		if e.Gen(id) != before || e.Spec(id).Work.Incarnation != inc {
			t.Fatal("a refused reset changed something")
		}
	}
	e.PutSoftware("meridian", portScript, "true")
	e.Tenants.ServiceDomain = ""
	refused(tenants.ReasonServicesDisabled)
	e.Tenants.ServiceDomain = ctltest.ServiceDomain

	var full []tenants.PortSetting
	for p := range 8 {
		full = append(full, tenants.PortSetting{Port: 8000 + p, Protocol: tenants.ProtocolHTTP})
	}
	if _, err := e.Tenants.SetServicePorts(e.Ctx, id, full); err != nil {
		t.Fatal(err)
	}
	refused(tenants.ReasonServicePortsFull)
	if _, err := e.Tenants.SetServicePorts(e.Ctx, id, full[:1]); err != nil {
		t.Fatal(err)
	}
	if err := reset(); err != nil {
		t.Fatal(err)
	}
	p := markedPort(t, e.Tenant(id))
	spec := e.Spec(id)
	if p < 20000 || len(e.Tenant(id).Services) != 2 || len(spec.Gateway.Services.Ports) != 2 ||
		!strings.Contains(spec.Work.Software[1].Script, fmt.Sprintf("port=%d\n", p)) {
		t.Fatalf("ports %+v, spec %+v", e.Tenant(id).Services, spec.Work.Software)
	}
	if err := reset(); err != nil {
		t.Fatal(err)
	}
	if got := markedPort(t, e.Tenant(id)); got != p {
		t.Fatalf("port %d after a second reset, was %d", got, p)
	}

	// The operator's own choice of a port is kept as well.
	yes := true
	if _, err := e.Tenants.SetServicePorts(e.Ctx, id, []tenants.PortSetting{{Port: 3456, Protocol: tenants.ProtocolHTTP, Meridian: &yes}}); err != nil {
		t.Fatal(err)
	}
	if err := reset(); err != nil {
		t.Fatal(err)
	}
	if spec = e.Spec(id); markedPort(t, e.Tenant(id)) != 3456 || !strings.Contains(spec.Work.Software[1].Script, "port=3456\n") {
		t.Fatalf("%+v", spec.Work.Software)
	}
}

// A handover waits for a reset, and with an item that asks for a port the
// reset opens one while the handover is under way. That is the new owner's:
// it holds nothing up, and nobody has a key for it (05 §2.8).
func TestItemPortInHandover(t *testing.T) {
	e, id := owned(t)
	e.PutSoftware("meridian", portScript, "true")
	setOwner(t, e, id, who("b"), true)
	remade(t, e, id)
	accounts(e, "", true)
	wantCleanup(t, e, id, cDone, cDone, cPending)
	reset(t, e, id)
	p := markedPort(t, e.Tenant(id))
	if p < 20000 || len(e.Tenant(id).Services) != 1 {
		t.Fatalf("ports %+v", e.Tenant(id).Services)
	}
	wantCleanup(t, e, id, cDone, cPending, cPending) // the gateway has not opened it yet
	remade(t, e, id)
	wantOwner(t, e, id, tenants.Assigned, "b", "", 3)
	if got := markedPort(t, e.Tenant(id)); got != p {
		t.Fatalf("port %d, was %d", got, p)
	}
	if n := e.Count(`SELECT count(*) FROM meridian_keys WHERE tenant_id = $1`, id); n != 0 {
		t.Fatalf("%d keys", n)
	}
}

// A port that install items opened on the old work VM during a handover
// holds it up until the reset, which keeps the port.
func TestItemPortHandoverBeforeReset(t *testing.T) {
	e, id := owned(t)
	setOwner(t, e, id, who("b"), true)
	e.PutSoftware("meridian", portScript, "true")
	names := []string{"nodejs", "meridian"}
	if _, err := e.Tenants.Apply(e.Ctx, id, tenants.Patch{Software: &names}); err != nil {
		t.Fatal(err)
	}
	p := markedPort(t, e.Tenant(id))
	remade(t, e, id)
	accounts(e, "", true)
	wantCleanup(t, e, id, cDone, cPending, cPending) // opened on the old work VM
	reset(t, e, id)
	remade(t, e, id)
	wantOwner(t, e, id, tenants.Assigned, "b", "", 3)
	if got := markedPort(t, e.Tenant(id)); got != p || p == 0 {
		t.Fatalf("port %d, was %d", got, p)
	}
}
