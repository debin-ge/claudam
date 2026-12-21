package resources_test

import (
	"testing"

	"claudam/internal/resources"
	"claudam/internal/version"
)

// TestMinSchemaRevision is 03 §3.2a as a table: only the access point, the
// Access template and SSHPrivateKey secrets need revision 2.
func TestMinSchemaRevision(t *testing.T) {
	for _, c := range []struct {
		kind, spec string
		want       int
	}{
		// A HostConfig of the cc naming family is what agents before
		// revision 4 know; the claudam family needs 4 (08 rule 3.5).
		{resources.KindHostConfig, `{"sdn":{"zone":"cczone"}}`, 1},
		{resources.KindHostConfig, `{"sdn":{"zone":"claudam"}}`, 4},
		{resources.KindTenant, `{"state":"Present"}`, 1},
		{resources.KindTemplate, `{"role":"Gateway"}`, 1},
		{resources.KindTemplate, `{"role":"Gateway","recipe":{"version":1}}`, 1},
		{resources.KindTemplate, `{"role":"Gateway","recipe":{"version":2}}`, 4},
		// Recipe 3 gateways let ping out (08 rule 5.19).
		{resources.KindTemplate, `{"role":"Gateway","recipe":{"version":3}}`, 6},
		{resources.KindTemplate, `{"role":"Access","recipe":{"version":3}}`, 4},
		{resources.KindTemplate, `{"role":"Work"}`, 1},
		{resources.KindTemplate, `{"role":"Access"}`, 2},
		{resources.KindTemplate, `{"role":"Access","recipe":{"version":1}}`, 2},
		{resources.KindTemplate, `{"role":"Access","recipe":{"version":2}}`, 4},
		{resources.KindTemplate, `not json`, 1},
		{resources.KindAccessPoint, `{}`, 2},
		// A tenant needs revision 3 only when it carries install items
		// (02 §4.3); without them it stays at 1.
		{resources.KindTenant, `{"work":{"vmid":11007}}`, 1},
		{resources.KindTenant, `{"work":{"software":[{"name":"nodejs"}]}}`, 3},
		{resources.KindTenant, `{"work":{"software":[]}}`, 1},
	} {
		if got := resources.MinSchemaRevision(c.kind, []byte(c.spec)); got != c.want {
			t.Errorf("%s %s: %d, want %d", c.kind, c.spec, got, c.want)
		}
	}
	for typ, want := range map[string]int{resources.SecretProxyCredentials: 1, resources.SecretPasswordHash: 1, resources.SecretSSHPrivateKey: 2} {
		if got := resources.SecretMinSchemaRevision(typ); got != want {
			t.Errorf("secret %s: %d, want %d", typ, got, want)
		}
	}
	// The agent built from this tree knows everything the control plane
	// from this tree declares, install items included (M10-05).
	if version.SchemaRevision < resources.RevisionWorkSoftware {
		t.Fatalf("version.SchemaRevision %d is below RevisionWorkSoftware %d", version.SchemaRevision, resources.RevisionWorkSoftware)
	}
}
