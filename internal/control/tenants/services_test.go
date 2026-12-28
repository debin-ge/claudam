package tenants_test

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"claudam/internal/control/ctltest"
	"claudam/internal/control/scheduler"
	"claudam/internal/control/tenants"
	"claudam/internal/core"
	"claudam/internal/resources"
)

func ports(nums ...int) []tenants.PortSetting {
	out := []tenants.PortSetting{}
	for _, n := range nums {
		out = append(out, tenants.PortSetting{Port: n, Protocol: tenants.ProtocolHTTP})
	}
	return out
}

// again is the list that leaves the open ports as they are.
func again(list []tenants.ServicePort) []tenants.PortSetting {
	var out []tenants.PortSetting
	for _, p := range list {
		out = append(out, tenants.PortSetting{Port: p.Port, Protocol: p.Protocol, PlainHTTP: p.PlainHTTP, Note: p.Note})
	}
	return out
}

// svcReady is a delivered tenant whose gateway template can serve ports.
func svcReady(t *testing.T) (*ctltest.Env, string) {
	t.Helper()
	e := setup(t)
	e.AddGatewayTemplate("metal-a", ctltest.GatewayTemplate, 1, 4)
	return e, ready(t, e)
}

// open lists the ports the route table leads to for id.
func open(e *ctltest.Env, id string, of ...int) string {
	var out []string
	for _, p := range of {
		if up, sp, ok := e.Routes.Lookup(core.IDKey(id), p); ok {
			out = append(out, fmt.Sprintf("%s/%s/%v", up, sp.Protocol, sp.PlainHTTP))
		}
	}
	return strings.Join(out, " ")
}

func reasonOf(t *testing.T, err error) (reason, template string) {
	t.Helper()
	re := wantCode(t, err, resources.CodeConflict)
	reason, _ = re.Details["reason"].(string)
	template, _ = re.Details["template"].(string)
	return reason, template
}

func writes(t *testing.T, e *ctltest.Env, id string) (n int) {
	t.Helper()
	if err := e.DB.Pool.QueryRow(e.Ctx, `SELECT (SELECT count(*) FROM resource_history WHERE name = $1) + (SELECT count(*) FROM tenant_history WHERE tenant_id = $1)`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// PUT services (03 §4.6, 05 §2.6): a changed set of ports is a new
// generation with the numbers only; settings alone are not; the same list
// again writes nothing; the route table follows each of them.
func TestSetServicePorts(t *testing.T) {
	e, id := svcReady(t)
	gen := e.Gen(id)
	egress := netip.MustParsePrefix(e.Spec(id).Gateway.EgressAddress).Addr().String()
	before, _ := json.Marshal(e.Spec(id))

	g, err := e.Tenants.SetServicePorts(e.Ctx, id, []tenants.PortSetting{
		{Port: 8080, Protocol: tenants.ProtocolH2C, Note: "接口"}, {Port: 3456, Protocol: tenants.ProtocolHTTP}})
	if err != nil || g != gen+1 {
		t.Fatalf("%v %d", err, g)
	}
	if sp := e.Spec(id).Gateway.Services; sp == nil || !slices.Equal(sp.Ports, []int{3456, 8080}) || minRev(t, e, id) != resources.RevisionServicePorts {
		t.Fatalf("spec %+v rev %d", sp, minRev(t, e, id))
	}
	e.WantPhase(id, tenants.Updating, "")
	var raw string
	if err := e.DB.Pool.QueryRow(e.Ctx, `SELECT service_ports::text FROM tenants WHERE id = $1`, id).Scan(&raw); err != nil ||
		raw != `[{"note": "", "port": 3456, "protocol": "http", "plainHttp": false}, {"note": "接口", "port": 8080, "protocol": "h2c", "plainHttp": false}]` {
		t.Fatalf("%v %s", err, raw)
	}
	if got := open(e, id, 3456, 8080, 9000); got != egress+":3456/http/false "+egress+":8080/h2c/false" {
		t.Fatalf("routes %q", got)
	}

	// The same list in another order: nothing is written.
	n := writes(t, e, id)
	var at, at2 time.Time
	_ = e.DB.Pool.QueryRow(e.Ctx, `SELECT updated_at FROM tenants WHERE id = $1`, id).Scan(&at)
	if g, err = e.Tenants.SetServicePorts(e.Ctx, id, again(e.Tenant(id).Services)); err != nil || g != gen+1 {
		t.Fatalf("%v %d", err, g)
	}
	_ = e.DB.Pool.QueryRow(e.Ctx, `SELECT updated_at FROM tenants WHERE id = $1`, id).Scan(&at2)
	if writes(t, e, id) != n || !at.Equal(at2) {
		t.Fatal("an unchanged list wrote something")
	}

	// Settings alone: no generation, in force at once.
	if g, err = e.Tenants.SetServicePorts(e.Ctx, id, []tenants.PortSetting{{Port: 3456, Protocol: tenants.ProtocolHTTPS, Note: "x"}, {Port: 8080, Protocol: tenants.ProtocolH2C}}); err != nil || g != gen+1 || writes(t, e, id) != n {
		t.Fatalf("%v %d", err, g)
	}
	if got := open(e, id, 3456); got != egress+":3456/https/false" {
		t.Fatalf("routes %q", got)
	}

	// Closing one, then all: the field goes and the declaration is what it
	// was before the first port.
	if g, err = e.Tenants.SetServicePorts(e.Ctx, id, ports(8080)); err != nil || g != gen+2 || open(e, id, 3456) != "" {
		t.Fatalf("%v %d %q", err, g, open(e, id, 3456))
	}
	if g, err = e.Tenants.SetServicePorts(e.Ctx, id, nil); err != nil || g != gen+3 || minRev(t, e, id) != resources.RevisionWorkSoftware {
		t.Fatalf("%v %d", err, g)
	}
	after, _ := json.Marshal(e.Spec(id))
	if string(after) != string(before) || len(e.Tenant(id).Services) != 0 || open(e, id, 3456, 8080) != "" {
		t.Fatalf("not back to before:\n%s\n%s", before, after)
	}

	// With install items the revision goes back to theirs, not to 1.
	if _, err := e.Tenants.SetServicePorts(e.Ctx, id, ports(3456)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Tenants.Apply(e.Ctx, id, tenants.Patch{Software: list("nodejs")}); err != nil || minRev(t, e, id) != resources.RevisionServicePorts {
		t.Fatalf("%v %d", err, minRev(t, e, id))
	}
	if _, err := e.Tenants.SetServicePorts(e.Ctx, id, ports()); err != nil || minRev(t, e, id) != resources.RevisionWorkSoftware {
		t.Fatalf("%v %d", err, minRev(t, e, id))
	}
}

// What a list may hold (02 §4.4): each fault names its item.
func TestSetServicePortsInvalid(t *testing.T) {
	e, id := svcReady(t)
	gen := e.Gen(id)
	one := func(p tenants.PortSetting) []tenants.PortSetting {
		return []tenants.PortSetting{{Port: 3456, Protocol: "http"}, p}
	}
	for name, c := range map[string]struct {
		list  []tenants.PortSetting
		field string
	}{
		"low":      {one(tenants.PortSetting{Port: 1023, Protocol: "http"}), "ports[1].port"},
		"high":     {one(tenants.PortSetting{Port: 65536, Protocol: "http"}), "ports[1].port"},
		"zero":     {ports(0), "ports[0].port"},
		"gateway":  {one(tenants.PortSetting{Port: 7890, Protocol: "http"}), "ports[1].port"},
		"twice":    {ports(8080, 3456, 8080), "ports[2].port"},
		"nine":     {ports(3001, 3002, 3003, 3004, 3005, 3006, 3007, 3008, 3009), "ports"},
		"protocol": {one(tenants.PortSetting{Port: 8080, Protocol: "tcp"}), "ports[1].protocol"},
		"empty":    {one(tenants.PortSetting{Port: 8080}), "ports[1].protocol"},
		"long":     {one(tenants.PortSetting{Port: 8080, Protocol: "http", Note: strings.Repeat("长", 101)}), "ports[1].note"},
		"control":  {one(tenants.PortSetting{Port: 8080, Protocol: "http", Note: "a\nb"}), "ports[1].note"},
	} {
		_, err := e.Tenants.SetServicePorts(e.Ctx, id, c.list)
		if re := wantCode(t, err, resources.CodeSchemaInvalidValue); re.Details["field"] != c.field {
			t.Errorf("%s: field %v, want %s", name, re.Details["field"], c.field)
		}
	}
	if e.Gen(id) != gen || len(e.Tenant(id).Services) != 0 {
		t.Fatal("a refused list changed something")
	}
	if _, err := e.Tenants.SetServicePorts(e.Ctx, id, []tenants.PortSetting{{Port: 65535, Protocol: "http", Note: strings.Repeat("长", 100)}, {Port: 1024, Protocol: "http"}}); err != nil {
		t.Fatal(err)
	}
}

// The table of 02 §7.4: every reason, in its order, the first that holds;
// closing ports and changing their settings is never stopped by it.
func TestSetServicePortsBlocked(t *testing.T) {
	e := setup(t)
	e.AddGatewayTemplate("metal-a", ctltest.GatewayTemplate, 1, 3)
	r, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k-blocked", Count: 1})
	if err != nil || r.Unschedulable != 0 {
		t.Fatalf("%v %+v", err, r)
	}
	id := r.Tenants[0].ID
	e.SetAgentRevision("metal-a", resources.RevisionServicePorts-1)
	e.Tenants.ServiceDomain = ""
	plain := []tenants.PortSetting{{Port: 3456, Protocol: "http", PlainHTTP: true}}

	// Everything is wrong at once; each step repairs the reason just seen.
	want := func(reason, template string) {
		t.Helper()
		_, err := e.Tenants.SetServicePorts(e.Ctx, id, plain)
		if r, tpl := reasonOf(t, err); r != reason || tpl != template {
			t.Fatalf("reason %s %q, want %s %q", r, tpl, reason, template)
		}
		v, err := e.Tenants.ServicesView(e.Ctx, e.DB.Pool, e.Tenant(id))
		if err != nil {
			t.Fatal(err)
		}
		if reason == tenants.ReasonPlainHTTPUnavailable {
			if v.Blocked != nil || v.PlainHTTPAvailable {
				t.Fatalf("view %+v", v)
			}
		} else if v.Blocked == nil || v.Blocked.Reason != reason || v.Blocked.Template != template {
			t.Fatalf("view %+v, want %s", v.Blocked, reason)
		}
	}
	want(tenants.ReasonServicesDisabled, "")
	e.Tenants.ServiceDomain = ctltest.ServiceDomain
	want(tenants.ReasonNotDelivered, "")
	e.Deliver("metal-a")
	e.ReportTenant(id, ctltest.Report{Phase: resources.TenantReady, EverReady: true,
		ProxyVerified: ctltest.ProxyCond(true, "Pass", e.Proxy(*e.Tenant(id).ProxyID).Endpoint(), "1.2.3.240")})
	e.WantPhase(id, tenants.Ready, "")
	want(tenants.ReasonAgentTooOld, "")
	// The revision alone is not enough: an agent on trial can go back.
	e.SetAgentRevision("metal-a", resources.RevisionServicePorts)
	trial := resources.AgentStatus{Version: "2.0.0", SchemaRevision: resources.RevisionServicePorts, State: resources.AgentRunning, LastConfirmed: "1.0.0"}
	e.SetAgentStatus("metal-a", trial)
	want(tenants.ReasonAgentTooOld, "")
	trial.LastConfirmed = "2.0.0"
	e.SetAgentStatus("metal-a", trial)
	want(tenants.ReasonGatewayTemplateTooOld, ctltest.GatewayTemplate)
	e.AddGatewayTemplate("metal-a", "gw-2026.12.22", 1, 4)
	if _, err := e.Tenants.RebuildGateway(e.Ctx, id, "gw-2026.12.22"); err != nil {
		t.Fatal(err)
	}
	want(tenants.ReasonPlainHTTPUnavailable, "")
	if len(e.Tenant(id).Services) != 0 {
		t.Fatal("a refused list was stored")
	}
	openPort80(t, e, "metal-a", true)
	if _, err := e.Tenants.SetServicePorts(e.Ctx, id, append(slices.Clone(plain), ports(8080)...)); err != nil {
		t.Fatal(err)
	}

	// Now everything goes wrong again. What is open can still be changed
	// and closed, and plainHttp stays where it was chosen before.
	openPort80(t, e, "metal-a", false)
	e.Tenants.ServiceDomain = ""
	e.SetAgentRevision("metal-a", resources.RevisionServicePorts-1)
	changed := []tenants.PortSetting{{Port: 3456, Protocol: "h2c", PlainHTTP: true, Note: "n"}, {Port: 8080, Protocol: "http"}}
	if _, err := e.Tenants.SetServicePorts(e.Ctx, id, changed); err != nil {
		t.Fatal(err)
	}
	changed[1].PlainHTTP = true
	if r, _ := reasonOf(t, mustErr(e.Tenants.SetServicePorts(e.Ctx, id, changed))); r != tenants.ReasonPlainHTTPUnavailable {
		t.Fatalf("reason %s", r)
	}
	if r, _ := reasonOf(t, mustErr(e.Tenants.SetServicePorts(e.Ctx, id, ports(3456, 9000)))); r != tenants.ReasonServicesDisabled {
		t.Fatalf("reason %s", r)
	}
	for _, l := range [][]tenants.PortSetting{ports(8080), ports()} {
		if _, err := e.Tenants.SetServicePorts(e.Ctx, id, l); err != nil {
			t.Fatal(err)
		}
	}
}

// openPort80 puts a rule for port 80 into the host's declaration or takes
// it out, and reports it confirmed.
func openPort80(t *testing.T, e *ctltest.Env, host string, on bool) {
	t.Helper()
	editHost(t, e, host, func(s *resources.HostConfigSpec) {
		s.Firewall.ExtraRules = slices.DeleteFunc(s.Firewall.ExtraRules, func(r resources.FirewallRule) bool { return r.Dport == 80 })
		if on {
			s.Firewall.ExtraRules = append(s.Firewall.ExtraRules, resources.FirewallRule{Iface: "vmbr0", Proto: "tcp", Dport: 80, Comment: "http"})
		}
	})
	confirmHost(t, e, host, 0, resources.CondTrue, false)
}

func editHost(t *testing.T, e *ctltest.Env, host string, fn func(*resources.HostConfigSpec)) {
	t.Helper()
	res, err := e.DB.GetResource(e.Ctx, host, resources.KindHostConfig, host)
	if err != nil {
		t.Fatal(err)
	}
	var spec resources.HostConfigSpec
	if err := json.Unmarshal(res.SpecBytes, &spec); err != nil {
		t.Fatal(err)
	}
	fn(&spec)
	b, err := resources.Canonicalize(spec)
	if err != nil {
		t.Fatal(err)
	}
	e.PutHostConfig(host, b)
}

// confirmHost reports the firewall section; back is how many generations
// the report is behind.
func confirmHost(t *testing.T, e *ctltest.Env, host string, back int64, status string, pending bool) {
	t.Helper()
	res, err := e.DB.GetResource(e.Ctx, host, resources.KindHostConfig, host)
	if err != nil {
		t.Fatal(err)
	}
	st, err := e.DB.GetStatus(e.Ctx, host, resources.KindHostConfig, host)
	if err != nil {
		t.Fatal(err)
	}
	var hs resources.HostConfigStatus
	if err := json.Unmarshal(st.Status, &hs); err != nil {
		t.Fatal(err)
	}
	gen := res.Generation - back
	hs.ObservedGeneration = gen
	hs.Firewall.PendingChange = pending
	hs.Conditions = []resources.Condition{{Type: resources.CondFirewallConfirmed, Class: resources.ClassStep, Status: status, ObservedGeneration: gen}}
	e.ReportStatus(host, resources.KindHostConfig, host, gen, resources.HostReady, hs)
}

// plainHttpAvailable (03 §4.6): the declared rule for port 80 on the
// public bridge without a source, and the firewall in force is that one.
func TestPlainHTTPAvailable(t *testing.T) {
	e, id := svcReady(t)
	want := func(what string, ok bool) {
		t.Helper()
		v, err := e.Tenants.ServicesView(e.Ctx, e.DB.Pool, e.Tenant(id))
		if err != nil || v.PlainHTTPAvailable != ok {
			t.Fatalf("%s: %v %v", what, err, v.PlainHTTPAvailable)
		}
	}
	want("no rule", false)
	openPort80(t, e, "metal-a", true)
	want("open", true)
	confirmHost(t, e, "metal-a", 0, resources.CondTrue, true)
	want("a change is pending", false)
	confirmHost(t, e, "metal-a", 0, resources.CondFalse, false)
	want("not confirmed", false)
	confirmHost(t, e, "metal-a", 1, resources.CondTrue, false)
	want("confirmed for the declaration before", false)
	for name, r := range map[string]resources.FirewallRule{
		"udp":          {Iface: "vmbr0", Proto: "udp", Dport: 80, Comment: "x"},
		"other bridge": {Iface: "gwout", Proto: "tcp", Dport: 80, Comment: "x"},
		"one source":   {Iface: "vmbr0", Proto: "tcp", Dport: 80, Source: "203.0.113.0/24", Comment: "x"},
		"other port":   {Iface: "vmbr0", Proto: "tcp", Dport: 8080, Comment: "x"},
	} {
		editHost(t, e, "metal-a", func(s *resources.HostConfigSpec) { s.Firewall.ExtraRules = []resources.FirewallRule{r} })
		confirmHost(t, e, "metal-a", 0, resources.CondTrue, false)
		want(name, false)
	}
}

// live (03 §4.6): the agent adopted this generation and both gateway steps
// are True at it.
func TestServicesLive(t *testing.T) {
	e, id := svcReady(t)
	if _, err := e.Tenants.SetServicePorts(e.Ctx, id, ports(3456)); err != nil {
		t.Fatal(err)
	}
	report := func(observed, fw, cfg int64, cfgStatus string) {
		t.Helper()
		st := resources.TenantStatus{EverReady: true, CommonStatus: resources.CommonStatus{ObservedGeneration: observed, Phase: resources.TenantProvisioning,
			Conditions: []resources.Condition{
				{Type: resources.CondGatewayFirewalled, Class: resources.ClassStep, Status: resources.CondTrue, ObservedGeneration: fw},
				{Type: resources.CondGatewayConfigured, Class: resources.ClassStep, Status: cfgStatus, ObservedGeneration: cfg}}}}
		b, _ := json.Marshal(st)
		e.ReportTenantStatus(id, resources.TenantProvisioning, b)
	}
	want := func(live bool) {
		t.Helper()
		v, err := e.Tenants.ServicesView(e.Ctx, e.DB.Pool, e.Tenant(id))
		if err != nil || len(v.Ports) != 1 || v.Ports[0].Live != live ||
			v.Ports[0].URL != "https://"+core.IDKey(id)+"3456."+ctltest.ServiceDomain {
			t.Fatalf("%v %+v", err, v)
		}
	}
	g := e.Gen(id)
	want(false)
	report(g-1, g-1, g-1, resources.CondTrue)
	want(false)
	report(g, g, g-1, resources.CondTrue)
	want(false)
	report(g, g, g, resources.CondFalse)
	want(false)
	report(g, g, g, resources.CondTrue)
	want(true)
	// Without the domain there is no address to show.
	e.Tenants.ServiceDomain = ""
	if v, err := e.Tenants.ServicesView(e.Ctx, e.DB.Pool, e.Tenant(id)); err != nil || v.Ports[0].URL != "" {
		t.Fatalf("%v %+v", err, v)
	}
}

// A tenant being deleted is unreachable at once and reachable again after
// undelete; purging forgets the ports (03 §4.6).
func TestServicesDeletion(t *testing.T) {
	e, id := svcReady(t)
	if _, err := e.Tenants.SetServicePorts(e.Ctx, id, ports(3456)); err != nil {
		t.Fatal(err)
	}
	reachable := func(want bool) {
		t.Helper()
		if got := open(e, id, 3456) != ""; got != want {
			t.Fatalf("reachable %v, want %v", got, want)
		}
		// The full read agrees with what the change stored.
		if err := e.Routes.Reload(e.Ctx); err != nil {
			t.Fatal(err)
		}
		if got := open(e, id, 3456) != ""; got != want {
			t.Fatalf("reachable %v after a full read, want %v", got, want)
		}
	}
	reachable(true)
	if _, err := e.Tenants.Destroy(e.Ctx, id, time.Hour); err != nil {
		t.Fatal(err)
	}
	reachable(false)
	if len(e.Tenant(id).Services) != 1 {
		t.Fatal("ports lost while the deletion is pending")
	}
	if r, _ := reasonOf(t, mustErr(e.Tenants.SetServicePorts(e.Ctx, id, nil))); r != "" {
		t.Fatalf("reason %q", r)
	}
	if v, err := e.Tenants.ServicesView(e.Ctx, e.DB.Pool, e.Tenant(id)); err != nil || v.Blocked != nil || len(v.Ports) != 1 {
		t.Fatalf("%v %+v", err, v)
	}
	if _, err := e.Tenants.Undelete(e.Ctx, id); err != nil {
		t.Fatal(err)
	}
	reachable(true)

	if _, err := e.Tenants.Destroy(e.Ctx, id, time.Second); err != nil {
		t.Fatal(err)
	}
	e.Advance(2 * time.Second)
	if err := e.Tenants.ExpireDeletions(e.Ctx); err != nil {
		t.Fatal(err)
	}
	e.WantPhase(id, tenants.Deleting, "")
	reachable(false)
	if err := e.Status.OnPurged(e.Ctx, "metal-a", resources.KindTenant, id); err != nil {
		t.Fatal(err)
	}
	if tn := e.WantPhase(id, tenants.Purged, ""); len(tn.Services) != 0 {
		t.Fatalf("services %+v", tn.Services)
	}
	reachable(false)
}

// rebuild-gateway keeps the ports and refuses a template that cannot serve
// them; without open ports the old template is fine.
func TestRebuildGatewayWithPorts(t *testing.T) {
	e, id := svcReady(t)
	e.AddGatewayTemplate("metal-a", "gw-2026.12.2", 1, 3)
	if _, err := e.Tenants.SetServicePorts(e.Ctx, id, ports(3456)); err != nil {
		t.Fatal(err)
	}
	gen := e.Gen(id)
	if r, tpl := reasonOf(t, mustErr(e.Tenants.RebuildGateway(e.Ctx, id, "gw-2026.12.2"))); r != tenants.ReasonGatewayTemplateTooOld || tpl != "gw-2026.12.2" || e.Gen(id) != gen {
		t.Fatalf("%s %s", r, tpl)
	}
	if _, err := e.Tenants.RebuildGateway(e.Ctx, id, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Tenants.ResetWork(e.Ctx, id, ""); err != nil {
		t.Fatal(err)
	}
	if sp := e.Spec(id).Gateway; sp.Services == nil || sp.Incarnation != 2 || len(e.Tenant(id).Services) != 1 || open(e, id, 3456) == "" {
		t.Fatalf("ports lost: %+v", sp)
	}
	if _, err := e.Tenants.SetServicePorts(e.Ctx, id, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Tenants.RebuildGateway(e.Ctx, id, "gw-2026.12.2"); err != nil {
		t.Fatal(err)
	}
}

// A takeover takes the port numbers from the agent's declaration (03 §3.7):
// known ports keep their settings, new ones get the defaults and stay closed
// until the operator says what they are, ports the declaration does not have
// go.
func TestImportServices(t *testing.T) {
	e, id := svcReady(t)
	if _, err := e.Tenants.SetServicePorts(e.Ctx, id, []tenants.PortSetting{{Port: 3456, Protocol: "h2c", Note: "kept"}, {Port: 8080, Protocol: "http"}}); err != nil {
		t.Fatal(err)
	}
	spec := e.Spec(id)
	doImport := func(p ...int) {
		t.Helper()
		spec.Gateway.Services = nil
		if len(p) > 0 {
			spec.Gateway.Services = &resources.TenantServicesSpec{Ports: p}
		}
		b, err := resources.Canonicalize(spec)
		if err != nil {
			t.Fatal(err)
		}
		if err := e.DB.Tx(e.Ctx, func(tx pgx.Tx) error {
			_, err := tenants.Import(e.Ctx, tx, "metal-a", id, b)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	doImport(3456, 9000)
	want := []tenants.ServicePort{{Port: 3456, Protocol: "h2c", Note: "kept"}, {Port: 9000, Protocol: "http", Held: true}}
	if got := e.Tenant(id).Services; !slices.Equal(got, want) {
		t.Fatalf("services %+v", got)
	}
	if err := e.Routes.Reload(e.Ctx); err != nil || open(e, id, 8080, 9000) != "" || open(e, id, 3456) == "" {
		t.Fatalf("%v %q", err, open(e, id, 8080, 9000))
	}
	doImport()
	if got := e.Tenant(id).Services; len(got) != 0 {
		t.Fatalf("services %+v", got)
	}
}

// If a tenant cannot be read again after a change, its ports go rather
// than stay open; the next full read brings them back.
func TestRoutesFailClosed(t *testing.T) {
	e, id := svcReady(t)
	if _, err := e.Tenants.SetServicePorts(e.Ctx, id, ports(3456)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.DB.Pool.Exec(e.Ctx, `ALTER TABLE tenants RENAME TO tenants_away`); err != nil {
		t.Fatal(err)
	}
	if open(e, id, 3456) == "" {
		t.Fatal("a lookup read the database")
	}
	if err := e.Routes.Reload(e.Ctx); err == nil || open(e, id, 3456) == "" {
		t.Fatalf("a failed full read emptied the table: %v", err)
	}
	e.Routes.Refresh(e.Ctx, id)
	if open(e, id, 3456) != "" {
		t.Fatal("still open")
	}
	if _, err := e.DB.Pool.Exec(e.Ctx, `ALTER TABLE tenants_away RENAME TO tenants`); err != nil {
		t.Fatal(err)
	}
	if err := e.Routes.Reload(e.Ctx); err != nil || open(e, id, 3456) == "" {
		t.Fatalf("not back: %v", err)
	}
}
