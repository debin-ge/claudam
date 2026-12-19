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
	if got := tenant.DesiredGatewayFirewall(&s, core.Claudam).Digest(); got != want.Digest {
		t.Fatalf("gateway firewall digest of %s changed: %s, want %s", want.Fixture, got, want.Digest)
	}
}
