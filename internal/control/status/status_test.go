package status_test

import (
	"os"
	"testing"

	"claudam/internal/control/ctltest"
	"claudam/internal/control/proxies"
	"claudam/internal/control/scheduler"
	"claudam/internal/control/status"
	"claudam/internal/control/tenants"
	"claudam/internal/guest/gwapi"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
	"claudam/internal/store/pg/pgtest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Stop()
	os.Exit(code)
}

// ---------- Decide (pure) ----------

func cond(ok bool, reason, proxy string, gen int64) *resources.Condition {
	c := ctltest.ProxyCond(ok, reason, proxy, "1.2.3.200")
	c.ObservedGeneration = gen
	return c
}

func TestDecide(t *testing.T) {
	const px = "1.2.3.10:1080"
	cur := func(in status.Input) status.Input {
		in.Generation, in.Delivered, in.HasStatus, in.Observed, in.CurrentProxy = 3, 3, true, 3, px
		return in
	}
	cases := []struct {
		name string
		in   status.Input
		want status.Decision
	}{
		{"scheduled waits for delivery", status.Input{Phase: tenants.Scheduled, Generation: 2, Delivered: 1}, status.Decision{}},
		{"scheduled delivered", status.Input{Phase: tenants.Scheduled, Generation: 2, Delivered: 2}, status.Decision{To: tenants.Declared}},
		{"swapping delivered", status.Input{Phase: tenants.ProxySwapping, Generation: 2, Delivered: 2}, status.Decision{To: tenants.Declared}},
		{"updating delivered", status.Input{Phase: tenants.Updating, Generation: 4, Delivered: 4}, status.Decision{To: tenants.Converging}},
		{"declared without status", status.Input{Phase: tenants.Declared, Generation: 2, Delivered: 2}, status.Decision{}},
		{"declared old status", status.Input{Phase: tenants.Declared, Generation: 2, Delivered: 2, HasStatus: true, Observed: 1, AgentPhase: resources.TenantReady}, status.Decision{}},
		{"declared current status", cur(status.Input{Phase: tenants.Declared, AgentPhase: resources.TenantProvisioning}), status.Decision{To: tenants.Converging}},
		{"ready", cur(status.Input{Phase: tenants.Converging, AgentPhase: resources.TenantReady}), status.Decision{To: tenants.Ready}},
		{"degraded", cur(status.Input{Phase: tenants.Ready, AgentPhase: resources.TenantDegraded}), status.Decision{To: tenants.Degraded}},
		{"degraded with reason", cur(status.Input{Phase: tenants.Ready, AgentPhase: resources.TenantDegraded, DegradedReason: "ProxyHealthy/ProxyUnreachable"}),
			status.Decision{To: tenants.Degraded, Reason: "ProxyHealthy/ProxyUnreachable"}},
		{"failed to degraded with reason", cur(status.Input{Phase: tenants.Failed, Reason: "CloneFailed", AgentPhase: resources.TenantDegraded, DegradedReason: "WorkPower/Missing"}),
			status.Decision{To: tenants.Degraded, Reason: "WorkPower/Missing"}},
		{"blocked", cur(status.Input{Phase: tenants.Converging, AgentPhase: resources.TenantBlocked, BlockedReason: "OwnershipConflict"}),
			status.Decision{To: tenants.Blocked, Reason: "OwnershipConflict"}},
		{"failed step", cur(status.Input{Phase: tenants.Converging, AgentPhase: resources.TenantFailed, FailReason: "CloneFailed"}),
			status.Decision{To: tenants.Failed, Reason: "CloneFailed"}},
		{"proxy failure swaps", cur(status.Input{Phase: tenants.Converging, AgentPhase: resources.TenantFailed,
			ProxyVerified: cond(false, gwapi.VerdictProxyAuthFailed, px, 3)}),
			status.Decision{ProxyFailure: true, Verdict: gwapi.VerdictProxyAuthFailed}},
		{"old-generation verdict ignored", cur(status.Input{Phase: tenants.Converging, AgentPhase: resources.TenantProvisioning,
			ProxyVerified: cond(false, gwapi.VerdictProxyAuthFailed, px, 2)}), status.Decision{To: tenants.Converging}},
		{"other proxy's verdict ignored", cur(status.Input{Phase: tenants.Converging, AgentPhase: resources.TenantProvisioning,
			ProxyVerified: cond(false, gwapi.VerdictProxyAuthFailed, "1.2.3.11:1080", 3)}), status.Decision{To: tenants.Converging}},
		{"local fault is not the proxy's", cur(status.Input{Phase: tenants.Converging, AgentPhase: resources.TenantBlocked, BlockedReason: "LocalFault",
			ProxyVerified: cond(false, gwapi.VerdictLocalFault, px, 3)}), status.Decision{To: tenants.Blocked, Reason: "LocalFault"}},
		{"after delivery no swap", cur(status.Input{Phase: tenants.Converging, EverReady: true, AgentPhase: resources.TenantDegraded,
			ProxyVerified: cond(false, gwapi.VerdictProxyUnreachable, px, 3)}), status.Decision{To: tenants.Degraded}},
		// R7 (07 §2.12): Blocked mirrored from a status that kept the
		// previous proxy's Blocked; the current proxy's failure swaps.
		{"blocked mirrored, proxy failure swaps", cur(status.Input{Phase: tenants.Blocked, Reason: resources.BlockedProxyCheckFailed,
			AgentPhase: resources.TenantBlocked, BlockedReason: resources.BlockedProxyCheckFailed,
			ProxyVerified: cond(false, gwapi.VerdictProxyAuthFailed, px, 3)}),
			status.Decision{ProxyFailure: true, Verdict: gwapi.VerdictProxyAuthFailed}},
		{"blocked mirrored, step redone", cur(status.Input{Phase: tenants.Blocked, Reason: resources.BlockedProxyCheckFailed,
			AgentPhase: resources.TenantBlocked, BlockedReason: resources.BlockedProxyCheckFailed,
			ProxyVerified: &resources.Condition{Type: resources.CondProxyVerified, Status: resources.CondFalse, Reason: resources.ReasonInProgress, ObservedGeneration: 3}}),
			status.Decision{To: tenants.Blocked, Reason: resources.BlockedProxyCheckFailed}},
		{"blocked after delivery no swap", cur(status.Input{Phase: tenants.Blocked, Reason: resources.BlockedProxyCheckFailed, EverReady: true,
			AgentPhase: resources.TenantBlocked, BlockedReason: resources.BlockedProxyCheckFailed,
			ProxyVerified: cond(false, gwapi.VerdictProxyUnreachable, px, 3)}),
			status.Decision{To: tenants.Blocked, Reason: resources.BlockedProxyCheckFailed}},
		{"held by breaker re-evaluated", cur(status.Input{Phase: tenants.Blocked, Reason: tenants.ReasonProxySwapSuspended, AgentPhase: resources.TenantFailed,
			ProxyVerified: cond(false, gwapi.VerdictProxyNoUDP, px, 3)}),
			status.Decision{ProxyFailure: true, Counted: true, Verdict: gwapi.VerdictProxyNoUDP}},
		{"swap limit stays", cur(status.Input{Phase: tenants.Failed, Reason: tenants.ReasonProxySwapLimit, AgentPhase: resources.TenantFailed,
			ProxyVerified: cond(false, gwapi.VerdictProxyNoUDP, px, 3)}), status.Decision{}},
		{"failed needs retry", cur(status.Input{Phase: tenants.Failed, Reason: "CloneFailed", AgentPhase: resources.TenantFailed, FailReason: "CloneFailed"}),
			status.Decision{To: tenants.Failed, Reason: "CloneFailed"}},
		{"failed after retry", cur(status.Input{Phase: tenants.Failed, Reason: "CloneFailed", AgentPhase: resources.TenantProvisioning}),
			status.Decision{To: tenants.Converging}},
		{"rejected stays", cur(status.Input{Phase: tenants.Failed, Reason: "Rejected:InvariantViolation", AgentPhase: resources.TenantFailed}), status.Decision{}},
		{"deleting", cur(status.Input{Phase: tenants.Deleting, Absent: true, AgentPhase: resources.TenantDeleting}), status.Decision{To: tenants.Deleting}},
		{"deleted", cur(status.Input{Phase: tenants.Deleting, Absent: true, AgentPhase: resources.TenantDeleted}), status.Decision{To: tenants.Deleted}},
		{"delete out of retries", cur(status.Input{Phase: tenants.Deleting, Absent: true, AgentPhase: resources.TenantFailed, FailReason: "ApplyFailed"}),
			status.Decision{To: tenants.Deleting, Reason: "Delete/ApplyFailed"}},
		{"delete failed, no reason", cur(status.Input{Phase: tenants.Deleting, Absent: true, AgentPhase: resources.TenantFailed}),
			status.Decision{To: tenants.Deleting, Reason: "Delete/DeleteFailed"}},
		{"delete held by quota", cur(status.Input{Phase: tenants.Deleting, Absent: true, AgentPhase: resources.TenantBlocked, BlockedReason: "DeleteQuotaExceeded"}),
			status.Decision{To: tenants.Deleting, Reason: "Delete/DeleteQuotaExceeded"}},
		{"pending deletion holds", cur(status.Input{Phase: tenants.PendingDeletion, AgentPhase: resources.TenantReady}), status.Decision{}},
	}
	for _, c := range cases {
		if got := status.Decide(c.in); got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
}

// ---------- flows on PostgreSQL ----------

var big = ctltest.Capacity{Cores: 300, MemMiB: 512000, DiskGiB: 10000}

func provision(t *testing.T, e *ctltest.Env, key string, n int) []string {
	t.Helper()
	r, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: key, Count: n})
	if err != nil || r.Unschedulable != 0 {
		t.Fatalf("%v %+v", err, r)
	}
	var out []string
	for _, b := range r.Tenants {
		out = append(out, b.ID)
	}
	return out
}

func endpoint(e *ctltest.Env, id string) string {
	t := e.Tenant(id)
	return e.Proxy(*t.ProxyID).Endpoint()
}

// failProxy reports a proxy-side failure of the tenant's current proxy on
// the current generation.
func failProxy(e *ctltest.Env, id, verdict string) {
	e.ReportTenant(id, ctltest.Report{Phase: resources.TenantFailed, ProxyVerified: ctltest.ProxyCond(false, verdict, endpoint(e, id), "")})
}

// A failure swaps exactly once; the same report arriving again, or a
// delayed report of the old generation, swaps nothing more (01 §5.6
// 「不误换」).
func TestAutoSwapOnce(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	e.AddHost("metal-a", 1, big)
	e.AddProxies(10, 4)
	id := provision(t, e, "k", 1)[0]
	e.Deliver("metal-a")
	e.WantPhase(id, tenants.Declared, "")
	e.ReportTenant(id, ctltest.Report{Phase: resources.TenantProvisioning})
	e.WantPhase(id, tenants.Converging, "")

	first := *e.Tenant(id).ProxyID
	oldEP, oldGen := endpoint(e, id), e.Gen(id)
	failProxy(e, id, gwapi.VerdictProxyAuthFailed)
	tn := e.WantPhase(id, tenants.ProxySwapping, "*")
	if tn.ProxySwaps != 1 || *tn.ProxyID == first || e.Gen(id) != oldGen+1 {
		t.Fatalf("after swap %+v gen %d", tn, e.Gen(id))
	}
	if p := e.Proxy(first); p.State != proxies.Bad {
		t.Fatalf("old proxy %+v", p)
	}
	spec := e.Spec(id)
	if spec.Gateway.Proxy.Address+":1080" != endpoint(e, id) || spec.Gateway.Proxy.Credentials.Version < 2 {
		t.Fatalf("spec proxy %+v", spec.Gateway.Proxy)
	}
	// The old report again (old generation, old proxy): nothing.
	e.ReportTenant(id, ctltest.Report{Generation: oldGen, Phase: resources.TenantFailed,
		ProxyVerified: ctltest.ProxyCond(false, gwapi.VerdictProxyAuthFailed, oldEP, "")})
	if tn := e.Tenant(id); tn.ProxySwaps != 1 || tn.Phase != tenants.ProxySwapping {
		t.Fatalf("second swap %+v", tn)
	}
	e.Deliver("metal-a")
	e.WantPhase(id, tenants.Declared, "")
	// Delayed old-generation report after delivery: still nothing.
	e.ReportTenant(id, ctltest.Report{Generation: oldGen, Phase: resources.TenantFailed,
		ProxyVerified: ctltest.ProxyCond(false, gwapi.VerdictProxyAuthFailed, oldEP, "")})
	e.WantPhase(id, tenants.Declared, "")
	// The new proxy passes; the tenant becomes Ready and the egress IP is
	// recorded.
	e.ReportTenant(id, ctltest.Report{Phase: resources.TenantReady, EverReady: true,
		ProxyVerified: ctltest.ProxyCond(true, "Pass", endpoint(e, id), "1.2.3.250")})
	tn = e.WantPhase(id, tenants.Ready, "")
	if !tn.EverReady || tn.DeliveredAt == nil || tn.ProxySwaps != 1 {
		t.Fatalf("ready %+v", tn)
	}
	if p := e.Proxy(*tn.ProxyID); p.EgressIP == nil || *p.EgressIP != "1.2.3.250" {
		t.Fatalf("egress %+v", p)
	}
	if n := e.Events(resources.EvCPProxyMarkedBad); n != 1 {
		t.Fatalf("%d marked-bad events", n)
	}
	// After delivery a failing proxy is only reported, never swapped.
	failProxy(e, id, gwapi.VerdictProxyUnreachable)
	if tn := e.Tenant(id); tn.ProxySwaps != 1 {
		t.Fatalf("swapped after delivery %+v", tn)
	}
}

// A Degraded tenant's reason is its first false health condition, and it
// follows the conditions while the tenant stays Degraded (01 §5.6; G2
// drill: the list showed an empty reason).
func TestDegradedReason(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	e.AddHost("metal-a", 1, big)
	e.AddProxies(10, 2)
	id := provision(t, e, "k", 1)[0]
	e.Deliver("metal-a")
	pass := ctltest.ProxyCond(true, "Pass", endpoint(e, id), "1.2.3.120")
	e.ReportTenant(id, ctltest.Report{Phase: resources.TenantReady, EverReady: true, ProxyVerified: pass})
	e.WantPhase(id, tenants.Ready, "")
	health := func(proxyOK, workOK bool) []resources.Condition {
		c := func(typ string, ok bool, reason string) resources.Condition {
			if ok {
				return resources.Condition{Type: typ, Status: resources.CondTrue, Reason: "Healthy"}
			}
			return resources.Condition{Type: typ, Status: resources.CondFalse, Reason: reason}
		}
		return []resources.Condition{c(resources.CondGatewayRunning, true, ""), c(resources.CondProxyHealthy, proxyOK, gwapi.VerdictProxyUnreachable),
			c(resources.CondWorkPower, workOK, "Missing")}
	}
	e.ReportTenant(id, ctltest.Report{Phase: resources.TenantDegraded, EverReady: true, ProxyVerified: pass, Health: health(false, true)})
	e.WantPhase(id, tenants.Degraded, "ProxyHealthy/ProxyUnreachable")
	e.ReportTenant(id, ctltest.Report{Phase: resources.TenantDegraded, EverReady: true, ProxyVerified: pass, Health: health(true, false)})
	e.WantPhase(id, tenants.Degraded, "WorkPower/Missing")
	e.ReportTenant(id, ctltest.Report{Phase: resources.TenantReady, EverReady: true, ProxyVerified: pass, Health: health(true, true)})
	e.WantPhase(id, tenants.Ready, "")
	if tn := e.Tenant(id); tn.ProxySwaps != 0 {
		t.Fatalf("swapped %+v", tn)
	}
}

// Swaps stop at the limit: Failed/ProxySwapLimit.
func TestSwapLimit(t *testing.T) {
	e := ctltest.New(t, 2, 100)
	e.AddHost("metal-a", 1, big)
	e.AddProxies(10, 5)
	id := provision(t, e, "k", 1)[0]
	for i := range 3 {
		e.Deliver("metal-a")
		e.ReportTenant(id, ctltest.Report{Phase: resources.TenantProvisioning})
		e.WantPhase(id, tenants.Converging, "")
		failProxy(e, id, gwapi.VerdictProxyUnreachable)
		if i < 2 {
			e.WantPhase(id, tenants.ProxySwapping, "*")
		}
	}
	tn := e.WantPhase(id, tenants.Failed, tenants.ReasonProxySwapLimit)
	if tn.ProxySwaps != 2 {
		t.Fatalf("%d swaps", tn.ProxySwaps)
	}
}

// Four failures in a row on a host trip the breaker: the proxies of the
// streak become Suspect, swaps stop, the tenant waits Blocked; resuming
// re-evaluates it and swaps once.
func TestBreaker(t *testing.T) {
	e := ctltest.New(t, 5, 4)
	e.AddHost("metal-a", 1, big)
	e.AddProxies(10, 8)
	ids := provision(t, e, "k", 4)
	e.Deliver("metal-a")
	var streak []int64
	for _, id := range ids {
		e.ReportTenant(id, ctltest.Report{Phase: resources.TenantProvisioning})
		streak = append(streak, *e.Tenant(id).ProxyID)
	}
	for _, id := range ids[:3] {
		failProxy(e, id, gwapi.VerdictProxyUnreachable)
		e.WantPhase(id, tenants.ProxySwapping, "*")
	}
	failProxy(e, ids[3], gwapi.VerdictProxyUnreachable)
	e.WantPhase(ids[3], tenants.Blocked, tenants.ReasonProxySwapSuspended)
	for _, p := range streak {
		if st := e.Proxy(p).State; st != proxies.Suspect {
			t.Fatalf("proxy %d is %s", p, st)
		}
	}
	if e.Events(resources.EvCPProxySwapSuspended) != 1 {
		t.Fatal("no suspension event")
	}
	// The periodic re-evaluation keeps it waiting.
	if err := e.Status.ReevaluateAll(e.Ctx); err != nil {
		t.Fatal(err)
	}
	e.WantPhase(ids[3], tenants.Blocked, tenants.ReasonProxySwapSuspended)
	if err := proxies.Resume(e.Ctx, e.DB, "metal-a"); err != nil {
		t.Fatal(err)
	}
	if err := e.Status.Evaluate(e.Ctx, ids[3]); err != nil {
		t.Fatal(err)
	}
	tn := e.WantPhase(ids[3], tenants.ProxySwapping, "*")
	if tn.ProxySwaps != 1 {
		t.Fatalf("%d swaps", tn.ProxySwaps)
	}
	// The failure was counted once, not again at the re-evaluation.
	if n := e.Events(resources.EvCPProxyMarkedBad); n != 4 {
		t.Fatalf("%d marked-bad events", n)
	}
}

// An empty pool holds the tenant as Blocked/NoFreeProxy; a new proxy
// lets the re-evaluation swap.
func TestNoFreeProxy(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	e.AddHost("metal-a", 1, big)
	e.AddProxies(10, 1)
	id := provision(t, e, "k", 1)[0]
	e.Deliver("metal-a")
	e.ReportTenant(id, ctltest.Report{Phase: resources.TenantProvisioning})
	failProxy(e, id, gwapi.VerdictProxyNoUDP)
	e.WantPhase(id, tenants.Blocked, tenants.ReasonNoFreeProxy)
	e.AddProxies(50, 1)
	if err := e.Status.ReevaluateAll(e.Ctx); err != nil {
		t.Fatal(err)
	}
	e.WantPhase(id, tenants.ProxySwapping, "*")
}

// The first pass of a proxy whose egress IP another tenant already uses
// is a duplicate: marked Duplicate and swapped.
func TestEgressDuplicate(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	e.AddHost("metal-a", 1, big)
	e.AddProxies(10, 3)
	ids := provision(t, e, "k", 2)
	e.Deliver("metal-a")
	e.ReportTenant(ids[0], ctltest.Report{Phase: resources.TenantReady, EverReady: true,
		ProxyVerified: ctltest.ProxyCond(true, "Pass", endpoint(e, ids[0]), "1.2.3.99")})
	e.WantPhase(ids[0], tenants.Ready, "")
	p1 := *e.Tenant(ids[1]).ProxyID
	e.ReportTenant(ids[1], ctltest.Report{Phase: resources.TenantProvisioning,
		ProxyVerified: ctltest.ProxyCond(true, "Pass", endpoint(e, ids[1]), "1.2.3.99")})
	e.WantPhase(ids[1], tenants.ProxySwapping, "*")
	if st := e.Proxy(p1).State; st != proxies.Duplicate {
		t.Fatalf("proxy is %s", st)
	}
}

// The first Ready of a user's tenant queues one mail, in the step that
// records the delivery; later ones, a tenant of nobody and one being handed
// over queue none (12 §6).
func TestDeliveryNotice(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	e.AddHost("metal-a", 1, big)
	e.AddProxies(10, 4)
	e.AddUser("a", 5)
	e.AddUser("b", 5)
	ids := provision(t, e, "k", 3)
	a, b := "a", "b"
	for _, id := range ids[:2] {
		if _, err := e.Tenants.SetOwner(e.Ctx, id, &a); err != nil {
			t.Fatal(err)
		}
	}
	if pending, err := e.Tenants.SetOwner(e.Ctx, ids[1], &b); err != nil || !pending {
		t.Fatalf("%v %v", pending, err)
	}
	e.Deliver("metal-a")
	for range 2 {
		for _, id := range ids {
			e.ReportTenant(id, ctltest.Report{Phase: resources.TenantReady, EverReady: true, ProxyVerified: ctltest.ProxyCond(true, "Pass", endpoint(e, id), "1.2.3.250")})
			e.WantPhase(id, tenants.Ready, "")
			e.ReportTenant(id, ctltest.Report{Phase: resources.TenantDegraded, EverReady: true})
		}
	}
	if n := e.Count(`SELECT count(*) FROM mail_outbox`); n != 1 {
		t.Fatalf("%d mails", n)
	}
	if n := e.Count(`SELECT count(*) FROM mail_outbox WHERE user_id = 'a' AND kind = $1 AND data->>'environment' = $2`, pg.NoticeDelivered, ids[0]); n != 1 {
		t.Fatal("not the mail about the delivery")
	}
}

func TestBreakerIgnoresReassignedProxy(t *testing.T) {
	e := ctltest.New(t, 4, 2)
	e.AddHost("metal-a", 1, big)
	e.AddProxies(10, 5)
	ids := provision(t, e, "old", 2)
	e.Deliver("metal-a")
	for _, id := range ids {
		e.ReportTenant(id, ctltest.Report{Phase: resources.TenantProvisioning})
	}
	old := *e.Tenant(ids[0]).ProxyID
	failProxy(e, ids[0], gwapi.VerdictProxyUnreachable)
	free := proxies.Free
	if _, err := proxies.Patch(e.Ctx, e.DB, old, &free, nil); err != nil {
		t.Fatal(err)
	}
	next := provision(t, e, "new", 1)[0]
	if *e.Tenant(next).ProxyID != old {
		t.Fatal("expected the operator-restored proxy")
	}
	failProxy(e, ids[1], gwapi.VerdictProxyUnreachable)
	e.WantPhase(ids[1], tenants.Blocked, tenants.ReasonProxySwapSuspended)
	if p := e.Proxy(old); p.State != proxies.Assigned || p.TenantID == nil || *p.TenantID != next {
		t.Fatalf("breaker disturbed another assignment: %+v", p)
	}
}

// Before live references were checked, a restored proxy could be assigned
// again while a blocked tenant still pointed to it.
func TestProxyStaleFailureCannotChangeNewAssignment(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	e.AddHost("metal-a", 1, big)
	e.AddProxies(10, 3)
	id := provision(t, e, "old", 1)[0]
	e.Deliver("metal-a")
	pid := *e.Tenant(id).ProxyID
	e.Exec(`UPDATE proxies SET tenant_id = 'other' WHERE id = $1`, pid)
	failProxy(e, id, gwapi.VerdictProxyUnreachable)
	if e.Proxy(pid).State != proxies.Assigned || e.Tenant(id).ProxySwaps != 0 {
		t.Fatal("stale failure marked another assignment bad")
	}
}
