package resources_test

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"claudam/internal/resources"
	"claudam/internal/resources/fixture"
)

var update = flag.Bool("update", false, "rewrite golden digest files (only when a digest change is intended and migrated)")

func TestCanonicalize(t *testing.T) {
	cases := []struct{ in, want string }{
		{`{"b":1,"a":{"d":[1,2],"c":"x"}}`, `{"a":{"c":"x","d":[1,2]},"b":1}`},
		{` { "a" : true , "B" : null } `, `{"B":null,"a":true}`},
		{`{"s":"<&>"}`, `{"s":"<&>"}`},
		{`-0`, `0`},
		{`{"é":1,"z":2,"Z":3}`, `{"Z":3,"z":2,"é":1}`},
	}
	for _, c := range cases {
		got, err := resources.Canonicalize([]byte(c.in))
		if err != nil || string(got) != c.want {
			t.Errorf("Canonicalize(%s) = %s, %v; want %s", c.in, got, err, c.want)
		}
	}
	for _, bad := range []string{`{"a":1.5}`, `{"a":1e3}`, `[1,2`, `{"a":1} {}`} {
		if _, err := resources.Canonicalize([]byte(bad)); err == nil {
			t.Errorf("Canonicalize(%s) accepted", bad)
		}
	}
}

func TestSpecDigestOverReceivedBytes(t *testing.T) {
	env := fixture.Envelope(resources.KindTenant, fixture.TenantID, 4, fixture.TenantSpec())
	p, err := resources.ParseEnvelope(fixture.EnvelopeBytes(env))
	if err != nil {
		t.Fatal(err)
	}
	if p.SpecDigest != resources.Digest(env.Spec) {
		t.Fatal("digest not over received bytes")
	}
	// Non-canonical spec bytes are rejected rather than re-serialized.
	env.Spec = json.RawMessage(strings.Replace(string(env.Spec), `"slot":7`, `"slot": 7`, 1))
	if _, err := resources.ParseSpec(env); resources.CodeOf(err) != resources.CodeSchemaInvalidValue {
		t.Fatalf("non-canonical spec: %v", err)
	}
}

func TestParseExamples(t *testing.T) {
	for _, e := range []resources.Envelope{
		fixture.Envelope(resources.KindHostConfig, fixture.Node, 3, fixture.HostConfigSpec()),
		fixture.Envelope(resources.KindTemplate, "gw-2026.12.1", 1, fixture.GatewayTemplateSpec()),
		fixture.Envelope(resources.KindTemplate, "work-2026.12.1", 1, fixture.WorkTemplateSpec()),
		fixture.Envelope(resources.KindTenant, fixture.TenantID, 4, fixture.TenantSpec()),
		fixture.Envelope(resources.KindTemplate, fixture.AccessTemplateName, 1, fixture.AccessTemplateSpec()),
		fixture.Envelope(resources.KindAccessPoint, fixture.AccessPointName, 3, fixture.AccessPointSpec()),
	} {
		if _, err := resources.ParseEnvelope(fixture.EnvelopeBytes(e)); err != nil {
			t.Errorf("%s/%s: %v", e.Kind, e.Metadata.Name, err)
		}
	}
}

func mutate(t *testing.T, spec any, f func(m map[string]any)) []byte {
	t.Helper()
	b, _ := json.Marshal(spec)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	f(m)
	out, err := resources.Canonicalize(m)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestStrictParsing(t *testing.T) {
	cases := []struct {
		name string
		f    func(m map[string]any)
		code string
	}{
		{"unknown top", func(m map[string]any) { m["extra"] = 1 }, resources.CodeSchemaUnknownField},
		{"unknown nested", func(m map[string]any) { m["gateway"].(map[string]any)["foo"] = "x" }, resources.CodeSchemaUnknownField},
		{"missing", func(m map[string]any) { delete(m["work"].(map[string]any), "power") }, resources.CodeSchemaMissingField},
		{"null is missing", func(m map[string]any) { m["storage"] = nil }, resources.CodeSchemaMissingField},
		{"wrong type", func(m map[string]any) { m["slot"] = "7" }, resources.CodeSchemaInvalidValue},
		{"range", func(m map[string]any) { m["slot"] = 241 }, resources.CodeSchemaInvalidValue},
		{"udp false", func(m map[string]any) { m["gateway"].(map[string]any)["proxy"].(map[string]any)["udp"] = false }, resources.CodeSchemaInvalidValue},
		{"vnet name", func(m map[string]any) { m["network"].(map[string]any)["vnet"] = "tnother" }, resources.CodeSchemaInvalidValue},
		{"burst below", func(m map[string]any) {
			m["work"].(map[string]any)["diskLimits"].(map[string]any)["burstIopsRead"] = 1
		}, resources.CodeSchemaInvalidValue},
	}
	for _, c := range cases {
		spec := mutate(t, fixture.TenantSpec(), c.f)
		env := resources.Envelope{APIVersion: resources.APIVersion, Kind: resources.KindTenant,
			Metadata: resources.Metadata{Name: fixture.TenantID, Host: fixture.Node, Generation: 1}, Spec: spec}
		_, err := resources.ParseSpec(env)
		if got := resources.CodeOf(err); got != c.code {
			t.Errorf("%s: got %q (%v), want %s", c.name, got, err, c.code)
		}
	}
	// Floats are rejected even when the rest is canonical.
	spec, _ := resources.EncodeSpec(fixture.TenantSpec())
	env := resources.Envelope{APIVersion: resources.APIVersion, Kind: resources.KindTenant,
		Metadata: resources.Metadata{Name: fixture.TenantID, Host: fixture.Node, Generation: 1},
		Spec:     json.RawMessage(strings.Replace(string(spec), `"slot":7`, `"slot":7.5`, 1))}
	if _, err := resources.ParseSpec(env); resources.CodeOf(err) != resources.CodeSchemaInvalidValue {
		t.Fatalf("float: %v", err)
	}
	// Envelope-level unknown field.
	b := []byte(`{"apiVersion":"claudam/v1","kind":"Tenant","metadata":{"name":"aB3xQ9","host":"pve01","generation":1},"spec":{},"status":{}}`)
	if _, err := resources.ParseEnvelope(b); resources.CodeOf(err) != resources.CodeSchemaUnknownField {
		t.Fatalf("status in envelope: %v", err)
	}
}

func TestHostConfigValidation(t *testing.T) {
	cases := []struct {
		name string
		f    func(m map[string]any)
		code string
	}{
		{"protected port", func(m map[string]any) {
			fw := m["firewall"].(map[string]any)
			fw["extraRules"] = []any{map[string]any{"iface": "vmbr0", "proto": "tcp", "dport": 22, "comment": "x"}}
		}, resources.CodeInvariantViolation},
		{"retry budget hard max", func(m map[string]any) { m["policies"].(map[string]any)["retryBudget"] = 21 }, resources.CodeSchemaInvalidValue},
		{"delete quota hard max", func(m map[string]any) { m["policies"].(map[string]any)["deleteQuotaPerHour"] = 11 }, resources.CodeSchemaInvalidValue},
		{"local content", func(m map[string]any) {
			m["storage"].(map[string]any)["local"].(map[string]any)["content"] = []any{"images", "iso"}
		}, resources.CodeSchemaInvalidValue},
		{"gwout subnet", func(m map[string]any) {
			m["sdn"].(map[string]any)["vnets"].(map[string]any)["gwout"].(map[string]any)["subnet"] = "10.200.2.0/24"
		}, resources.CodeSchemaInvalidValue},
	}
	for _, c := range cases {
		spec := mutate(t, fixture.HostConfigSpec(), c.f)
		env := resources.Envelope{APIVersion: resources.APIVersion, Kind: resources.KindHostConfig,
			Metadata: resources.Metadata{Name: fixture.Node, Host: fixture.Node, Generation: 1}, Spec: spec}
		if _, err := resources.ParseSpec(env); resources.CodeOf(err) != c.code {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

// 08 rule 3.5: a HostConfig is in one naming family, the one its zone
// names; the other family's platform VNet or pools are refused.
func TestHostConfigNamingFamily(t *testing.T) {
	vnets := func(m map[string]any) map[string]any { return m["sdn"].(map[string]any)["vnets"].(map[string]any) }
	cases := []struct {
		name   string
		legacy bool
		f      func(m map[string]any)
		ok     bool
	}{
		{"claudam", false, func(map[string]any) {}, true},
		{"cc", true, func(map[string]any) {}, true},
		{"claudam zone, ccplat", false, func(m map[string]any) { v := vnets(m); v["ccplat"] = v["plat"]; delete(v, "plat") }, false},
		{"claudam zone, both", false, func(m map[string]any) { v := vnets(m); v["ccplat"] = v["plat"] }, false},
		{"cc zone, plat", true, func(m map[string]any) { v := vnets(m); v["plat"] = v["ccplat"]; delete(v, "ccplat") }, false},
		{"no platform VNet", false, func(m map[string]any) { delete(vnets(m), "plat") }, false},
		{"claudam zone, cc pool", false, func(m map[string]any) { m["pools"] = append(m["pools"].([]any), "cc-work") }, false},
		{"cc zone, claudam pool", true, func(m map[string]any) { m["pools"] = append(m["pools"].([]any), "claudam-gw") }, false},
		{"cc zone, a pool missing", true, func(m map[string]any) { m["pools"] = m["pools"].([]any)[1:] }, false},
		{"other zone", false, func(m map[string]any) { m["sdn"].(map[string]any)["zone"] = "zone2" }, false},
	}
	for _, c := range cases {
		base := fixture.HostConfigSpec()
		if c.legacy {
			base = fixture.LegacyHostConfigSpec()
		}
		spec := mutate(t, base, c.f)
		env := resources.Envelope{APIVersion: resources.APIVersion, Kind: resources.KindHostConfig,
			Metadata: resources.Metadata{Name: fixture.Node, Host: fixture.Node, Generation: 1}, Spec: spec}
		_, err := resources.ParseSpec(env)
		if (err == nil) != c.ok {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

func tenantWithServices(ports ...int) resources.TenantSpec {
	s := fixture.TenantSpec()
	s.Gateway.Services = &resources.TenantServicesSpec{Ports: ports}
	return s
}

// Golden digests: the inputs digest of every step for fixed inputs. These
// values must never change across agent versions (02 §1.2). A failing test
// here means an upgrade would redo steps on every running tenant.
func TestGoldenStepDigests(t *testing.T) {
	type golden struct {
		Spec    json.RawMessage   `json:"spec"`
		Digests map[string]string `json:"digests"`
	}
	for _, g := range []struct {
		kind string
		file string
		spec any
	}{
		{resources.KindTenant, "tenant-step-digests.json", fixture.TenantSpec()},
		{resources.KindTenant, "tenant-services-step-digests.json", tenantWithServices(3456, 8080)},
		{resources.KindHostConfig, "hostconfig-step-digests.json", fixture.HostConfigSpec()},
		{resources.KindTemplate, "template-step-digests.json", fixture.GatewayTemplateSpec()},
		{resources.KindAccessPoint, "accesspoint-step-digests.json", fixture.AccessPointSpec()},
	} {
		path := filepath.Join("testdata", g.file)
		spec, _ := resources.EncodeSpec(g.spec)
		if *update {
			d, err := resources.StepDigests(g.kind, spec)
			if err != nil {
				t.Fatal(err)
			}
			b, _ := json.MarshalIndent(golden{spec, d}, "", "  ")
			if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var want golden
		if err := json.Unmarshal(raw, &want); err != nil {
			t.Fatal(err)
		}
		// Digest the stored spec bytes, not the fixture: the fixture may evolve.
		got, err := resources.StepDigests(g.kind, want.Spec)
		if err != nil {
			t.Fatal(err)
		}
		for step, d := range want.Digests {
			if got[step] != d {
				t.Errorf("%s %s digest changed: %s != %s", g.kind, step, got[step], d)
			}
		}
	}
}

func TestNewInputFieldAbsentDoesNotChangeDigest(t *testing.T) {
	spec, _ := resources.EncodeSpec(fixture.TenantSpec())
	a, _ := resources.InputsDigest(spec, []string{"gateway.proxy.address"})
	b, _ := resources.InputsDigest(spec, []string{"gateway.proxy.address", "gateway.proxy.futureField"})
	if a != b {
		t.Fatal("absent new input changed the digest")
	}
}

// TestRedoScope covers the table in 01 §5.5.
func TestRedoScope(t *testing.T) {
	base, _ := resources.EncodeSpec(fixture.TenantSpec())
	old, _ := resources.StepDigests(resources.KindTenant, base)
	cases := []struct {
		name string
		f    func(s *resources.TenantSpec)
		want []string
	}{
		{"proxy address", func(s *resources.TenantSpec) { s.Gateway.Proxy.Address = "1.2.3.162" },
			[]string{"GatewayConfigured", "GatewayFirewalled", "ProxyVerified"}},
		{"credentials only", func(s *resources.TenantSpec) { s.Gateway.Proxy.Credentials.Version = 3 },
			[]string{"GatewayConfigured", "ProxyVerified"}},
		{"gateway incarnation", func(s *resources.TenantSpec) { s.Gateway.Incarnation = 2 },
			[]string{"GatewayConfigured", "GatewayCreated", "GatewayFirewalled", "ProxyVerified"}},
		{"work incarnation", func(s *resources.TenantSpec) { s.Work.Incarnation = 2 },
			[]string{"WorkBooted", "WorkCreated", "WorkSoftwareInstalled", "WorkVerified"}},
		// work.software is in no step's inputs (02 §4.3): adding, changing
		// or dropping it redoes nothing.
		{"software added", func(s *resources.TenantSpec) { s.Work.Software = fixture.SoftwareItems() }, nil},
		{"service port opened", func(s *resources.TenantSpec) { *s = tenantWithServices(3456) },
			[]string{"GatewayConfigured", "GatewayFirewalled", "ProxyVerified"}},
		{"disk limits", func(s *resources.TenantSpec) { s.Work.DiskLimits.IOPSRead = 100 }, nil},
		{"template", func(s *resources.TenantSpec) { s.Templates.Gateway = "gw-2026.12.2" }, nil},
		{"power", func(s *resources.TenantSpec) { s.Work.Power = "Running" }, nil},
		{"limits", func(s *resources.TenantSpec) { s.Gateway.Limits.MaxConnections = 4096 },
			[]string{"GatewayConfigured", "ProxyVerified"}},
	}
	for _, c := range cases {
		s := fixture.TenantSpec()
		c.f(&s)
		nb, _ := resources.EncodeSpec(s)
		redo, err := resources.StepsToRedo(resources.KindTenant, old, nb)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for k := range redo {
			got = append(got, k)
		}
		slices.Sort(got)
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: redo %v, want %v", c.name, got, c.want)
		}
	}
}

func TestTenantMutability(t *testing.T) {
	base, _ := resources.EncodeSpec(fixture.TenantSpec())
	cases := []struct {
		name string
		f    func(s *resources.TenantSpec)
		ok   bool
	}{
		{"slot", func(s *resources.TenantSpec) { s.Slot = 8 }, false},
		{"storage", func(s *resources.TenantSpec) { s.Storage = "local" }, false},
		{"vnet", func(s *resources.TenantSpec) { s.Network.VNet = "tnzzzzzz" }, false},
		{"gw vmid", func(s *resources.TenantSpec) { s.Gateway.VMID = 12008 }, false},
		{"egress", func(s *resources.TenantSpec) { s.Gateway.EgressAddress = "10.200.1.18/24" }, false},
		{"udp", func(s *resources.TenantSpec) { s.Gateway.Proxy.UDP = false }, false},
		{"relay", func(s *resources.TenantSpec) { s.Gateway.Relay.AllowFrom = "10.221.1.3" }, false},
		{"work address", func(s *resources.TenantSpec) { s.Work.Address = "10.210.0.3/30" }, false},
		{"incarnation down", func(s *resources.TenantSpec) { s.Gateway.Incarnation = 0 }, false},
		{"incarnation up", func(s *resources.TenantSpec) { s.Gateway.Incarnation = 2 }, true},
		{"proxy", func(s *resources.TenantSpec) { s.Gateway.Proxy.Address = "1.2.3.4"; s.Gateway.Proxy.Port = 1 }, true},
		{"create only sizes", func(s *resources.TenantSpec) { s.Work.Sizes.Cores = 4 }, true},
		{"create only key", func(s *resources.TenantSpec) { s.Work.PlatformPublicKey = "ssh-ed25519 AAAA x" }, true},
		{"absent", func(s *resources.TenantSpec) { s.State = "Absent" }, true},
		{"doh", func(s *resources.TenantSpec) { s.Gateway.DNS.DoH = "9.9.9.9" }, true},
		{"software added", func(s *resources.TenantSpec) { s.Work.Software = fixture.SoftwareItems() }, true},
		{"service port opened", func(s *resources.TenantSpec) { *s = tenantWithServices(3456) }, true},
	}
	for _, c := range cases {
		s := fixture.TenantSpec()
		c.f(&s)
		nb, _ := resources.EncodeSpec(s)
		err := resources.CheckMutability(resources.KindTenant, base, nb)
		if (err == nil) != c.ok {
			t.Errorf("%s: err=%v want ok=%v", c.name, err, c.ok)
		}
		if err != nil && resources.CodeOf(err) != resources.CodeImmutableFieldChanged {
			t.Errorf("%s: code %s", c.name, resources.CodeOf(err))
		}
	}
	// Absent cannot go back.
	s := fixture.TenantSpec()
	s.State = "Absent"
	ab, _ := resources.EncodeSpec(s)
	if err := resources.CheckMutability(resources.KindTenant, ab, base); err == nil {
		t.Fatal("Absent -> Present accepted")
	}
}

func TestHostConfigMutability(t *testing.T) {
	base, _ := resources.EncodeSpec(fixture.HostConfigSpec())
	cases := []struct {
		name string
		f    func(s *resources.HostConfigSpec)
		ok   bool
	}{
		{"identity", func(s *resources.HostConfigSpec) { s.Identity.HostNumber = 2 }, false},
		{"ksm", func(s *resources.HostConfigSpec) { s.Kernel.KSM = "On" }, false},
		{"smt", func(s *resources.HostConfigSpec) { s.Kernel.SMT = "On" }, true},
		{"maxAuthTries", func(s *resources.HostConfigSpec) { s.SSH.MaxAuthTries = 4 }, true},
		{"pool add", func(s *resources.HostConfigSpec) { s.Pools = append(s.Pools, "claudam-x") }, true},
		{"pool remove", func(s *resources.HostConfigSpec) { s.Pools = s.Pools[1:] }, false},
		{"disk add", func(s *resources.HostConfigSpec) {
			s.Storage.DataDisks = append(s.Storage.DataDisks, resources.DataDiskSpec{Name: "data3", DeviceByID: "x", SizeBytes: 1, Filesystem: "xfs", Content: []string{"images"}})
		}, true},
		{"disk change", func(s *resources.HostConfigSpec) { s.Storage.DataDisks[0].Filesystem = "xfs" }, false},
		{"disk remove", func(s *resources.HostConfigSpec) { s.Storage.DataDisks = nil }, false},
		{"sdn", func(s *resources.HostConfigSpec) { s.SDN.Zone = "other" }, false},
		{"extra rules", func(s *resources.HostConfigSpec) { s.Firewall.ExtraRules = nil }, true},
		{"capacity", func(s *resources.HostConfigSpec) { s.Capacity.CPURatioPercent = 120 }, true},
		// 02 §2.1: password login may be closed later, never reopened.
		{"password reopen", func(s *resources.HostConfigSpec) { s.SSH.PasswordAuthentication = true }, false},
	}
	for _, c := range cases {
		s := fixture.HostConfigSpec()
		c.f(&s)
		nb, _ := resources.EncodeSpec(s)
		err := resources.CheckMutability(resources.KindHostConfig, base, nb)
		if (err == nil) != c.ok {
			t.Errorf("%s: err=%v want ok=%v", c.name, err, c.ok)
		}
	}
	open := fixture.HostConfigSpec()
	open.SSH.PasswordAuthentication = true
	if err := resources.ValidateHostConfig("pve01", &open); err != nil {
		t.Fatalf("password login allowed: %v", err)
	}
	ob, _ := resources.EncodeSpec(open)
	if err := resources.CheckMutability(resources.KindHostConfig, ob, base); err != nil {
		t.Fatalf("closing password login: %v", err)
	}
	if d1, d2 := resources.Digest(ob), resources.Digest(base); d1 == d2 {
		t.Fatal("digest ignores passwordAuthentication")
	}
}

func TestTemplateMutability(t *testing.T) {
	base, _ := resources.EncodeSpec(fixture.GatewayTemplateSpec())
	s := fixture.GatewayTemplateSpec()
	s.State = "Absent"
	nb, _ := resources.EncodeSpec(s)
	if err := resources.CheckMutability(resources.KindTemplate, base, nb); err != nil {
		t.Fatal(err)
	}
	s = fixture.GatewayTemplateSpec()
	s.Image.Filename = "other.qcow2"
	nb, _ = resources.EncodeSpec(s)
	if err := resources.CheckMutability(resources.KindTemplate, base, nb); err == nil {
		t.Fatal("template image change accepted")
	}
}

// Every leaf of every spec must be covered by a mutability rule.
func TestMutabilityTablesCoverAllFields(t *testing.T) {
	for kind, spec := range map[string]any{
		resources.KindTenant: fixture.TenantSpec(), resources.KindHostConfig: fixture.HostConfigSpec(),
		resources.KindTemplate: fixture.GatewayTemplateSpec(), resources.KindAccessPoint: fixture.AccessPointSpec(),
	} {
		b, _ := json.Marshal(spec)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		var walk func(v any, p string)
		walk = func(v any, p string) {
			if _, ok := v.(map[string]any); ok && p != "" && resources.RuleFor(kind, p).Path == p {
				return
			}
			if mm, ok := v.(map[string]any); ok {
				for k, e := range mm {
					np := k
					if p != "" {
						np = p + "." + k
					}
					walk(e, np)
				}
				return
			}
			if resources.RuleFor(kind, p).Path == "" {
				t.Errorf("%s: no mutability rule for %s", kind, p)
			}
		}
		walk(m, "")
	}
}

func TestTenantPhasePriority(t *testing.T) {
	type in = resources.TenantPhaseInput
	cases := []struct {
		in   in
		want string
	}{
		{in{Absent: true, DeleteDone: true, Blocked: true}, "Deleted"},
		{in{Absent: true, Blocked: true}, "Blocked"},
		{in{Absent: true, Failed: true}, "Failed"},
		{in{Absent: true, PrereqMissing: true, StepsIncomplete: true}, "Deleting"},
		{in{Blocked: true, Failed: true}, "Blocked"},
		{in{Failed: true, PrereqMissing: true}, "Failed"},
		{in{PrereqMissing: true, StepsIncomplete: true}, "Pending"},
		{in{StepsIncomplete: true}, "Provisioning"},
		{in{StepsIncomplete: true, EverReady: true}, "Updating"},
		{in{HealthFalse: true, EverReady: true}, "Degraded"},
		{in{EverReady: true}, "Ready"},
	}
	for i, c := range cases {
		if got := resources.TenantPhase(c.in); got != c.want {
			t.Errorf("case %d: %s, want %s", i, got, c.want)
		}
	}
}

func TestHostConfigPhase(t *testing.T) {
	var conds []resources.Condition
	for _, d := range resources.HostConfigConditions {
		st, r := resources.CondTrue, resources.ReasonDone
		if d.Class == resources.ClassHealth {
			r = resources.ReasonHealthy
		}
		conds = append(conds, resources.Condition{Type: d.Type, Class: d.Class, Status: st, Reason: r})
	}
	in := resources.HostPhaseInput{Conditions: conds}
	if resources.HostConfigPhase(in) != "Ready" {
		t.Fatal("ready")
	}
	set := func(typ, status string) []resources.Condition {
		out := slices.Clone(conds)
		for i := range out {
			if out[i].Type == typ {
				out[i].Status = status
			}
		}
		return out
	}
	if resources.HostConfigPhase(resources.HostPhaseInput{Conditions: set("NoOrphans", "False")}) != "Ready" {
		t.Fatal("report-only condition degraded the host")
	}
	if resources.HostConfigPhase(resources.HostPhaseInput{Conditions: set("TimeSynced", "False")}) != "Degraded" {
		t.Fatal("degraded")
	}
	if resources.HostConfigPhase(resources.HostPhaseInput{Conditions: set("SDNReady", "False")}) != "Converging" {
		t.Fatal("converging")
	}
	if resources.HostConfigPhase(resources.HostPhaseInput{Paused: true, Maintenance: true}) != "Maintenance" {
		t.Fatal("maintenance first")
	}
}

func TestTemplatePhase(t *testing.T) {
	c := []resources.Condition{{Type: "ImageDownloaded", Status: "True"}, {Type: "BuildVMCreated", Status: "False"}}
	if got := resources.TemplatePhase(resources.TemplatePhaseInput{Conditions: c}); got != "Building" {
		t.Fatal(got)
	}
	if got := resources.TemplatePhase(resources.TemplatePhaseInput{PrereqMissing: true}); got != "Pending" {
		t.Fatal(got)
	}
}

func TestReasonTables(t *testing.T) {
	if !resources.ReasonAllowed("Tenant", "ProxyVerified", "False", "ProxyNoUDP") {
		t.Fatal("ProxyNoUDP")
	}
	if !resources.ReasonAllowed("Tenant", "GatewayCreated", "False", "RetryBudgetExhausted") {
		t.Fatal("generic step reason")
	}
	if resources.ReasonAllowed("Tenant", "GatewayRunning", "False", "RetryBudgetExhausted") {
		t.Fatal("health conditions have no retry budget")
	}
	if !resources.ReasonAllowed("HostConfig", "SDNReady", "True", "Done") || resources.ReasonAllowed("HostConfig", "PVEHealthy", "True", "Done") {
		t.Fatal("true reasons")
	}
	// Every step table entry is a step condition.
	for _, kind := range []string{"Tenant", "HostConfig"} {
		for _, s := range resources.StepTable(kind) {
			d, ok := resources.CondDefOf(kind, s.Step)
			if !ok || d.Class != resources.ClassStep {
				t.Errorf("%s step %s is not a step condition", kind, s.Step)
			}
		}
	}
	for code := range resources.EventLevels {
		if strings.ToUpper(code) != code {
			t.Errorf("event code %s not upper case", code)
		}
	}
}

func TestGuestTimeouts(t *testing.T) {
	want := map[string]int{"claudam-gw-status": 15, "claudam-gw-restart-services": 60, "claudam-gw-apply": 120, "work-probe": 120,
		"claudam-gw-selfcheck": 150, "cloud-init-wait": 300, "template-install": 300, "anything-else": 120,
		"work-install-start": 30, "work-install-status": 15}
	for k, v := range want {
		if int(resources.GuestCallTimeout(k).Seconds()) != v {
			t.Errorf("%s: %v", k, resources.GuestCallTimeout(k))
		}
	}
	if resources.StepBackoff(1, 0).Seconds() != 5 || resources.StepBackoff(4, 0).Seconds() != 40 || resources.StepBackoff(20, 0).Seconds() != 600 {
		t.Fatal("backoff")
	}
}

// The host firewall rule digest is persisted as the baseline: a fixed rule
// set must always give the committed value (02 §1.2, 06 M3).
func TestGoldenFirewallDigest(t *testing.T) {
	type golden struct {
		Spec   json.RawMessage `json:"spec"`
		Digest string          `json:"digest"`
	}
	path := filepath.Join("testdata", "firewall-digest.json")
	if *update {
		spec, _ := resources.EncodeSpec(fixture.HostConfigSpec())
		var s resources.HostConfigSpec
		_ = json.Unmarshal(spec, &s)
		b, _ := json.MarshalIndent(golden{spec, resources.FirewallDigest(&s)}, "", "  ")
		if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var g golden
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	var s resources.HostConfigSpec
	if err := json.Unmarshal(g.Spec, &s); err != nil {
		t.Fatal(err)
	}
	if got := resources.FirewallDigest(&s); got != g.Digest {
		t.Fatalf("firewall digest changed: %s, committed %s", got, g.Digest)
	}
	// Reading the same rules back from PVE gives the same digest; comments
	// and options outside the three do not count.
	rs := resources.DesiredHostFirewall(&s)
	var back resources.HostRuleSet
	back.Options = map[string]string{"enable": "1", "policy_in": "DROP", "policy_out": "ACCEPT", "log_ratelimit": "x"}
	back.Aliases = map[string]string{"local_network": s.Firewall.LocalNetwork, "other": "10.0.0.0/8"}
	for _, r := range rs.Rules {
		m := map[string]string{}
		for k, v := range r.PVEParams() {
			m[k] = fmt.Sprint(v)
		}
		m["comment"] = "changed"
		back.Rules = append(back.Rules, resources.HostRuleFromPVE(m))
	}
	if back.Digest() != g.Digest {
		t.Fatal("read-back digest differs")
	}
	back.Rules[0].Dport = "9444"
	if back.Digest() == g.Digest {
		t.Fatal("a changed port does not change the digest")
	}
}

// PVE drops a full-length prefix from aliases (07 §2.9); the digest
// compares with the declared /32.
func TestAliasCIDRFromPVE(t *testing.T) {
	for in, want := range map[string]string{
		"203.0.113.121":    "203.0.113.121/32",
		"203.0.113.121/32": "203.0.113.121/32",
		"10.0.0.0/8":       "10.0.0.0/8",
		"2001:db8::1":      "2001:db8::1/128",
		"2001:db8::/64":    "2001:db8::/64",
		"":                 "",
		"dc/other":         "dc/other",
	} {
		if got := resources.AliasCIDRFromPVE(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// TestServicePorts is 02 §4.4: what gateway.services.ports may hold, that
// opening, changing and closing ports are all allowed changes, and that a
// tenant without the field is, byte for byte and digest for digest, what it
// was before the field existed.
func TestServicePorts(t *testing.T) {
	spec := func(ports ...int) []byte {
		s := fixture.TenantSpec()
		if ports != nil {
			s.Gateway.Services = &resources.TenantServicesSpec{Ports: ports}
		}
		b, err := resources.EncodeSpec(s)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	parse := func(raw []byte) (*resources.Parsed, error) {
		return resources.ParseEnvelope(fixture.EnvelopeBytes(fixture.Envelope(resources.KindTenant, "aB3xQ9", 1, json.RawMessage(raw))))
	}
	eight := []int{1024, 3001, 3002, 3003, 3004, 3005, 3006, 65535}
	for _, ok := range [][]int{{3456}, {3456, 8080}, eight} {
		p, err := parse(spec(ok...))
		if err != nil {
			t.Fatalf("%v: %v", ok, err)
		}
		if !slices.Equal(p.Tenant.Gateway.ServicePorts(), ok) {
			t.Fatalf("%v read back as %v", ok, p.Tenant.Gateway.ServicePorts())
		}
	}
	none := string(spec())
	with := func(services string) []byte {
		return []byte(strings.Replace(none, `"gateway":{`, `"gateway":{"services":`+services+`,`, 1))
	}
	for name, c := range map[string]struct {
		services, code string
	}{
		"empty list":    {`{"ports":[]}`, resources.CodeSchemaInvalidValue},
		"not sorted":    {`{"ports":[8080,3456]}`, resources.CodeSchemaInvalidValue},
		"nine":          {`{"ports":[3001,3002,3003,3004,3005,3006,3007,3008,3009]}`, resources.CodeInvariantViolation},
		"twice":         {`{"ports":[3456,3456]}`, resources.CodeInvariantViolation},
		"low":           {`{"ports":[1023]}`, resources.CodeInvariantViolation},
		"high":          {`{"ports":[65536]}`, resources.CodeInvariantViolation},
		"gateway's own": {`{"ports":[2222]}`, resources.CodeInvariantViolation},
	} {
		if _, err := parse(with(c.services)); resources.CodeOf(err) != c.code {
			t.Errorf("%s: %v, want %s", name, err, c.code)
		}
	}
	for name, services := range map[string]string{
		"no ports": `{}`, "unknown field": `{"ports":[3456],"allowFrom":"10.200.1.1"}`, "text": `{"ports":["3456"]}`,
	} {
		if _, err := parse(with(services)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if strings.Contains(none, "services") {
		t.Fatalf("a tenant with no port open carries the field: %s", none)
	}

	for name, c := range map[string][2][]byte{
		"open": {spec(), spec(3456)}, "add": {spec(3456), spec(3456, 8080)},
		"remove": {spec(3456, 8080), spec(8080)}, "close all": {spec(3456), spec()},
	} {
		if err := resources.CheckMutability(resources.KindTenant, c[0], c[1]); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		old, err := resources.StepDigests(resources.KindTenant, c[0])
		if err != nil {
			t.Fatal(err)
		}
		redo, err := resources.StepsToRedo(resources.KindTenant, old, c[1])
		if err != nil {
			t.Fatal(err)
		}
		if len(redo) != 3 || !redo[resources.CondGatewayFirewalled] || !redo[resources.CondGatewayConfigured] || !redo[resources.CondProxyVerified] {
			t.Errorf("%s redoes %v", name, redo)
		}
	}
}
