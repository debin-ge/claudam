package tenant_test

import (
	"encoding/json"
	"os"
	"testing"

	"claudam/internal/agent/controllers/tenant"
	"claudam/internal/core"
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
	if got := tenant.DesiredGatewayFirewall(&s, core.Claudam, false).Digest(); got != want.Digest {
		t.Fatalf("gateway firewall digest of %s changed: %s, want %s", want.Fixture, got, want.Digest)
	}
}

// Rule 4 (recipe 3 gateways, 04 §5.5) only adds to the digest: without
// it the digest is the stored one above, with it the stored one below.
func TestGatewayFirewallICMPRule(t *testing.T) {
	s := fixture.TenantSpec()
	fw := tenant.DesiredGatewayFirewall(&s, core.Claudam, true)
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
