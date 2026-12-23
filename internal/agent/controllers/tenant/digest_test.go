package tenant_test

import (
	"encoding/json"
	"os"
	"testing"

	"claudam/internal/agent/controllers/tenant"
	"claudam/internal/core"
	"claudam/internal/resources"
	"claudam/internal/resources/fixture"
)

// The VM firewall rules digest is stored and compared across agent
// versions (02 §1.2; 10 §M5-03): fixed inputs, fixed output.
func TestGatewayFirewallDigestStable(t *testing.T) {
	var want struct {
		Fixture string `json:"fixture"`
		Digest  string `json:"digest"`
	}
	b, err := os.ReadFile("testdata/gateway-fw-digest.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &want); err != nil {
		t.Fatal(err)
	}
	s := fixture.TenantSpec()
	if got := tenant.DesiredGatewayFirewall(&s, core.Claudam, 1, tenant.GatewayCaps{}).Digest(); got != want.Digest {
		t.Fatalf("gateway firewall digest of %s changed: %s, want %s", want.Fixture, got, want.Digest)
	}
}

// Rule 4 (recipe 3 gateways, 04 §5.5) only adds to the digest: without
// it the digest is the stored one above, with it the stored one below.
func TestGatewayFirewallICMPRule(t *testing.T) {
	s := fixture.TenantSpec()
	fw := tenant.DesiredGatewayFirewall(&s, core.Claudam, 1, tenant.GatewayCaps{ICMP: true})
	last := fw.Rules[len(fw.Rules)-1]
	if len(fw.Rules) != 4 || last.Type != "out" || last.Proto != "icmp" || last.ICMPType != "echo-request" || last.Iface != "net0" ||
		last.Dest != "" || last.Comment != "claudam:icmp" {
		t.Fatalf("rule 4: %+v", fw.Rules)
	}
	if p := last.Params(); p["icmp-type"] != "echo-request" || p["dport"] != nil {
		t.Fatalf("rule 4 params: %v", p)
	}
	const want = "sha256:0e5fc3c805a88b382bda643721325cd8b3c328cc66a5157c26009a809209953b"
	if got := fw.Digest(); got != want {
		t.Fatalf("gateway firewall digest with rule 4 changed: %s, want %s", got, want)
	}
}

// Rule 5 (recipe 4 gateways with service ports open, 04 §5.5) only adds to
// the digest: a recipe 4 gateway without open ports has the digest of a
// recipe 3 one, and a gateway that cannot forward ports has no rule 5.
func TestGatewayFirewallServiceRule(t *testing.T) {
	s := fixture.TenantSpec()
	recipe3 := tenant.DesiredGatewayFirewall(&s, core.Claudam, 1, tenant.GatewayCaps{ICMP: true}).Digest()
	recipe4 := tenant.GatewayCaps{ICMP: true, Services: true}
	if got := tenant.DesiredGatewayFirewall(&s, core.Claudam, 1, recipe4).Digest(); got != recipe3 {
		t.Fatalf("no port open: %s, want recipe 3's %s", got, recipe3)
	}
	s.Gateway.Services = &resources.TenantServicesSpec{Ports: []int{3456, 8080}}
	if got := tenant.DesiredGatewayFirewall(&s, core.Claudam, 1, tenant.GatewayCaps{ICMP: true}).Digest(); got != recipe3 {
		t.Fatalf("rule 5 on a gateway that cannot forward: %s", got)
	}
	fw := tenant.DesiredGatewayFirewall(&s, core.Claudam, 1, recipe4)
	want := tenant.VMRule{Type: "in", Action: "ACCEPT", Iface: "net0", Proto: "tcp", Source: "10.200.1.1", DPort: "3456,8080", Enable: true, Comment: "claudam:svc"}
	if len(fw.Rules) != 5 || fw.Rules[4] != want {
		t.Fatalf("rule 5: %+v", fw.Rules)
	}
	const digest = "sha256:843b9e96ba5ff791c3bc26bb233a40d69ecf0cfad49b443073a3fa1cc005139a"
	if got := fw.Digest(); got != digest {
		t.Fatalf("gateway firewall digest with rule 5 changed: %s, want %s", got, digest)
	}
	// The source follows the host number, nothing in the declaration.
	if fw := tenant.DesiredGatewayFirewall(&s, core.Claudam, 7, recipe4); fw.Rules[4].Source != "10.200.7.1" {
		t.Fatalf("rule 5 on host 7: %+v", fw.Rules[4])
	}
}
