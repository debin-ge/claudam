package tenant_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"claudam/internal/core"
	"claudam/internal/guest/gwapi"
	"claudam/internal/resources"
)

func (e *env) openPorts(ports ...int) {
	e.spec.Gateway.Services = nil
	if len(ports) > 0 {
		e.spec.Gateway.Services = &resources.TenantServicesSpec{Ports: ports}
	}
	e.declare()
}

// wantServices checks rule 5 and the apply input for the ports given.
func (e *env) wantServices(ports ...int) {
	e.t.Helper()
	in := e.g.applied[gwID]
	_, rules, _ := e.srv.FirewallScope(fmt.Sprintf("vm:%d", gwID))
	if len(ports) == 0 {
		if in.Services != nil || len(rules) != 4 {
			e.t.Fatalf("no port open: input %+v, rules %v", in.Services, rules)
		}
		return
	}
	if in.Services == nil || in.Services.AllowFrom != core.GwoutGateway(1) || !slices.Equal(in.Services.Ports, ports) {
		e.t.Fatalf("apply input services %+v, want %v", in.Services, ports)
	}
	list := strings.Trim(strings.ReplaceAll(fmt.Sprint(ports), " ", ","), "[]")
	if len(rules) != 5 || rules[4]["type"] != "in" || rules[4]["action"] != "ACCEPT" || rules[4]["iface"] != "net0" || rules[4]["proto"] != "tcp" ||
		rules[4]["source"] != "10.200.1.1" || rules[4]["dport"] != list || rules[4]["comment"] != "claudam:svc" {
		e.t.Fatalf("firewall rules %v, want rule 5 for %s", rules, list)
	}
}

// 08 rule 5.20: opening, changing and closing service ports on a delivered
// tenant redoes the gateway's firewall, its configuration and the proxy
// check, and never touches the work VM.
func TestServicePorts(t *testing.T) {
	e := newEnvRecipe(t, core.Claudam, 4)
	e.declare()
	e.converge(60)
	e.wantPhase(resources.TenantReady)
	e.wantServices()
	digest := e.status().Gateway.ConfigDigest
	workCalls := e.g.count(fmt.Sprintf("%d ", workID))
	for i, ports := range [][]int{{3456}, {3456, 8080}, {8080, 40000}, nil} {
		before, checks := len(e.srv.Writes()), e.g.count("selfcheck")
		e.openPorts(ports...)
		e.converge(40)
		e.wantPhase(resources.TenantReady)
		e.wantServices(ports...)
		for _, w := range e.srv.Writes()[before:] {
			if !strings.Contains(w, fmt.Sprintf("/qemu/%d/firewall/rules", gwID)) && !strings.Contains(w, fmt.Sprintf("/qemu/%d/agent/", gwID)) {
				t.Fatalf("%v: unexpected write %s", ports, w)
			}
		}
		if n := e.g.count("selfcheck"); n != checks+1 {
			t.Fatalf("%v: selfcheck ran %d times", ports, n-checks)
		}
		st := e.status()
		if st.Gateway.ConfigDigest == digest != (i == 3) {
			t.Fatalf("%v: config digest %s, without ports %s", ports, st.Gateway.ConfigDigest, digest)
		}
		// Settled: nothing more is written.
		before, applies := len(e.srv.Writes()), e.g.count("claudam-gw apply")
		e.converge(3)
		if len(e.srv.Writes()) != before || e.g.count("claudam-gw apply") != applies {
			t.Fatalf("%v: not settled: %v", ports, e.srv.Writes()[before:])
		}
	}
	if n := e.g.count(fmt.Sprintf("%d ", workID)); n != workCalls {
		t.Fatalf("work VM guest calls %d → %d", workCalls, n)
	}
}

// A gateway of recipe 3 cannot forward ports: ApplyRejected, claudam-gw is
// not called for it, no rule 5 and no further attempts. A rebuild from a
// recipe 4 template settles it, and so does closing the ports.
func TestServicePortsOldGateway(t *testing.T) {
	e := newEnvRecipe(t, core.Claudam, 3)
	e.declare()
	e.converge(60)
	e.wantPhase(resources.TenantReady)
	applies := e.g.count("claudam-gw apply")
	e.openPorts(3456)
	e.converge(20)
	c := e.cond(resources.CondGatewayConfigured)
	if c.Status != resources.CondFalse || c.Reason != "ApplyRejected" || !strings.Contains(c.Message, "recipe 3") {
		t.Fatalf("GatewayConfigured %+v", c)
	}
	if n := e.g.count("claudam-gw apply"); n != applies {
		t.Fatalf("claudam-gw apply ran %d times", n-applies)
	}
	if _, rules, _ := e.srv.FirewallScope(fmt.Sprintf("vm:%d", gwID)); len(rules) != 4 {
		t.Fatalf("rules %v", rules)
	}
	failures := e.events(resources.EvTenantStepFailed)
	e.converge(10)
	if n := e.events(resources.EvTenantStepFailed); n != failures {
		t.Fatalf("tried again: %d failures, then %d", failures, n)
	}
	e.openPorts()
	e.converge(40)
	e.wantPhase(resources.TenantReady)
	e.wantServices()
}

// Crash at each fault point of the two operations while a port is opened,
// and while it is closed: after a restart the gateway holds exactly what is
// declared (04 §4.5).
func TestServicePortsCrashPoints(t *testing.T) {
	// Both operations are synchronous: they have no :tracked point.
	for _, pt := range []string{
		"tenant.gw.fw:pre", "tenant.gw.fw:sent", "tenant.gw.fw:done",
		"tenant.gw.apply:pre", "tenant.gw.apply:sent", "tenant.gw.apply:done",
		"tenant.gw.selfcheck:pre", "tenant.gw.selfcheck:done",
	} {
		t.Run(pt, func(t *testing.T) {
			e := newEnvRecipe(t, core.Claudam, gwapi.ServicesRecipeVersion)
			e.declare()
			e.converge(60)
			e.wantPhase(resources.TenantReady)
			for _, ports := range [][]int{{3456, 8080}, {8080}, nil} {
				before := len(e.srv.Writes())
				e.openPorts(ports...)
				if !e.crashDuring(pt, 40) {
					t.Fatalf("%v: point %s never reached", ports, pt)
				}
				e.restart()
				e.converge(60)
				e.wantPhase(resources.TenantReady)
				e.wantServices(ports...)
				for _, w := range e.srv.Writes()[before:] {
					if strings.Contains(w, fmt.Sprintf("/qemu/%d/", workID)) {
						t.Fatalf("%v: work VM written: %s", ports, w)
					}
				}
			}
		})
	}
}

// The proxy check runs again whenever the gateway was rebuilt or configured
// again (02 §5), not only when the proxy changed.
func TestProxyCheckedAfterGatewayChange(t *testing.T) {
	e := newEnv(t)
	e.declare()
	e.converge(60)
	for name, change := range map[string]func(){
		"limits":          func() { e.spec.Gateway.Limits.MaxConnections = 1024 },
		"gateway rebuilt": func() { e.spec.Gateway.Incarnation++ },
	} {
		checks := e.g.count("selfcheck")
		change()
		e.declare()
		e.converge(60)
		e.wantPhase(resources.TenantReady)
		if n := e.g.count("selfcheck") - checks; n != 1 {
			t.Fatalf("%s: the selfcheck ran %d times", name, n)
		}
	}
}
