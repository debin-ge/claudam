package resources_test

import (
	"testing"

	"claudam/internal/core"
	"claudam/internal/resources"
	"claudam/internal/resources/fixture"
)

// The one family change the mutability rules let through is the old family
// to the new, exactly as migrate-objects issues it (02 §2.1, 04 §15.4);
// everything else about sdn and pools stays immutable or append-only.
func TestFamilyMigrationMutability(t *testing.T) {
	enc := func(s resources.HostConfigSpec) []byte {
		t.Helper()
		b, err := resources.Canonicalize(s)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	old := fixture.LegacyHostConfigSpec()
	old.Pools = append(old.Pools, "keepme")
	for _, c := range []struct {
		name   string
		from   resources.HostConfigSpec
		to     func() resources.HostConfigSpec
		ok     bool
		reason string
	}{
		{"exact migration", old, func() resources.HostConfigSpec { return old.InFamily(core.Claudam) }, true, ""},
		{"migration and a mutable change", old, func() resources.HostConfigSpec {
			s := old.InFamily(core.Claudam)
			s.SSH.MaxAuthTries = 5
			return s
		}, true, ""},
		{"migration and a new pool", old, func() resources.HostConfigSpec {
			s := old.InFamily(core.Claudam)
			s.Pools = append(s.Pools, "zzz")
			return s
		}, true, ""},
		{"back to the old family", old.InFamily(core.Claudam), func() resources.HostConfigSpec { return old }, false, "pools"},
		{"zone only", old, func() resources.HostConfigSpec {
			s := old
			s.SDN.Zone = core.SDNZone
			return s
		}, false, "pools"},
		{"zone and pools only", old, func() resources.HostConfigSpec {
			s := old.InFamily(core.Claudam)
			s.SDN.VNets.Plat, s.SDN.VNets.Ccplat = nil, old.SDN.VNets.Ccplat
			return s
		}, false, "sdn"},
		{"old pools kept", old, func() resources.HostConfigSpec {
			s := old.InFamily(core.Claudam)
			s.Pools = old.Pools
			return s
		}, false, "pools"},
		{"another pool dropped", old, func() resources.HostConfigSpec {
			s := old.InFamily(core.Claudam)
			s.Pools = core.Claudam.Pools()
			return s
		}, false, "pools"},
		{"platform subnet changed", old, func() resources.HostConfigSpec {
			s := old.InFamily(core.Claudam)
			v := *s.SDN.VNets.Plat
			v.Gateway = "10.221.1.2"
			s.SDN.VNets.Plat = &v
			return s
		}, false, "sdn"},
		{"identity changed", old, func() resources.HostConfigSpec {
			s := old.InFamily(core.Claudam)
			s.Identity.HostNumber = 2
			return s
		}, false, "identity"},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := resources.CheckMutability(resources.KindHostConfig, enc(c.from), enc(c.to()))
			if c.ok {
				if err != nil {
					t.Fatalf("rejected: %v", err)
				}
				return
			}
			if resources.CodeOf(err) != resources.CodeImmutableFieldChanged {
				t.Fatalf("got %v", err)
			}
			e, _ := resources.AsError(err)
			if f := e.Details["field"]; !hasPrefix(f, c.reason) {
				t.Fatalf("field %v, want %s…", f, c.reason)
			}
		})
	}
}

func hasPrefix(v any, p string) bool {
	s, ok := v.(string)
	return ok && len(s) >= len(p) && s[:len(p)] == p
}
