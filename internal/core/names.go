package core

import (
	"fmt"
	"strings"
)

// Names derived from a tenant id (07 §3.2) that do not depend on the
// naming family.

func TenantVNet(id string) string             { return "tn" + id }
func ProxySecretName(id string) string        { return "proxy-" + id }
func MeridianSecretName(id string) string     { return "meridian-" + id }
func WorkPasswordSecretName(id string) string { return "workpw-" + id }

// Names is a host's naming family (08 rule 3.5): the names of the PVE
// objects the agent owns on that host, its ownership markers and its rule
// comments. Hosts set up before the rename to claudam keep the cc family
// until their objects are migrated; a host's HostConfig says which family
// it is in (sdn.zone, FamilyOfZone). The agent writes the names of its
// host's family and recognises both.
type Names struct {
	// Legacy selects the cc family.
	Legacy bool
}

// The two families.
var (
	Claudam = Names{}
	CC      = Names{Legacy: true}
)

// SDN zone and platform VNet names of the two families (02 §2.1).
const (
	SDNZone        = "claudam"
	LegacySDNZone  = "cczone"
	VNetPlat       = "plat"
	LegacyVNetPlat = "ccplat"
)

// FamilyOfZone is the family an sdn.zone belongs to.
func FamilyOfZone(zone string) Names { return Names{Legacy: zone == LegacySDNZone} }

// Prefix is the family's name: "cc" or "claudam".
func (n Names) Prefix() string {
	if n.Legacy {
		return "cc"
	}
	return "claudam"
}

// Zone is the SDN zone, PlatVNet the platform VNet.
func (n Names) Zone() string {
	if n.Legacy {
		return LegacySDNZone
	}
	return SDNZone
}

func (n Names) PlatVNet() string {
	if n.Legacy {
		return LegacyVNetPlat
	}
	return VNetPlat
}

// Resource pools (04 §3.3).
func (n Names) PoolWork() string     { return n.Prefix() + "-work" }
func (n Names) PoolGateway() string  { return n.Prefix() + "-gw" }
func (n Names) PoolTemplate() string { return n.Prefix() + "-tpl" }

// Pools returns the sorted pool list required on every host.
func (n Names) Pools() []string { return []string{n.PoolGateway(), n.PoolTemplate(), n.PoolWork()} }

// VM names (07 §3.2, 04 §5.3, §14.1).
func (n Names) WorkVMName(id string) string    { return n.Prefix() + "-work-" + id }
func (n Names) GatewayVMName(id string) string { return n.Prefix() + "-gw-" + id }
func (n Names) AccessVMName() string           { return n.Prefix() + "-ap" }

// TemplateVMName is the PVE name of a template or its build VM, dots
// replaced by hyphens (04 §5.3).
func (n Names) TemplateVMName(templateName string) string {
	return n.Prefix() + "-tpl-" + strings.ReplaceAll(templateName, ".", "-")
}

// Mark prefixes s with the family's marker prefix ("cc:", "claudam:"):
// ownership markers and rule comments (04 §5.4).
func (n Names) Mark(s string) string { return n.Prefix() + ":" + s }

// TenantVMMarker returns "<p>:tenant=<id>;role=<role>;inc=<n>".
func (n Names) TenantVMMarker(id, role string, inc int64) string {
	return n.Mark(fmt.Sprintf("tenant=%s;role=%s;inc=%d", id, role, inc))
}

// DeliveredWorkMarker returns the work VM marker of a delivered
// incarnation: "<p>:tenant=<id>;role=work;inc=<n>;delivered=<n>" (04 §7.4).
func (n Names) DeliveredWorkMarker(id string, inc int64) string {
	return fmt.Sprintf("%s;delivered=%d", n.TenantVMMarker(id, MarkerRoleWork, inc), inc)
}

// AccessPointVMMarker returns the access point VM's marker
// "<p>:platform=ap;inc=<n>" (04 §14.1).
func (n Names) AccessPointVMMarker(inc int64) string {
	return n.Mark(fmt.Sprintf("platform=%s;inc=%d", MarkerRoleAccess, inc))
}

// TemplateVMMarker returns "<p>:template=<name>;role=<role>".
func (n Names) TemplateVMMarker(name, role string) string {
	return n.Mark(fmt.Sprintf("template=%s;role=%s", name, role))
}

// TenantVNetMarker returns "<p>:tenant=<id>".
func (n Names) TenantVNetMarker(id string) string { return n.Mark("tenant=" + id) }

// PlatformMarker is the alias of the platform VNets.
func (n Names) PlatformMarker() string { return n.Mark("platform") }

// AccessNATChain is the agent's own chain in the host nat table, and
// AccessNATHookComment / AccessNATRuleComment the comments on its hook in
// PREROUTING and on its one DNAT rule (04 §14.4).
func (n Names) AccessNATChain() string       { return strings.ToUpper(n.Prefix()) + "-AP" }
func (n Names) AccessNATHookComment() string { return n.Mark("ap") }
func (n Names) AccessNATRuleComment() string { return n.Mark("ap-dnat") }

// Families lists both families, the host's own first.
func (n Names) Families() []Names { return []Names{n, {Legacy: !n.Legacy}} }

// VMNameFamily reports which family's platform prefix a VM name starts
// with ("cc-" or "claudam-").
func VMNameFamily(name string) (Names, bool) {
	for _, f := range Claudam.Families() {
		if strings.HasPrefix(name, f.Prefix()+"-") {
			return f, true
		}
	}
	return Names{}, false
}

// PlatformVNetName reports whether a VNet name follows the platform's
// naming rules: tenant VNets (tn…), the platform VNets of either family
// and gwout, and the cc… / cl… names the probe's trial writes use
// (04 §10.3).
func PlatformVNetName(name string) bool {
	return strings.HasPrefix(name, "tn") || strings.HasPrefix(name, "cc") || strings.HasPrefix(name, "cl") ||
		name == VNetPlat || name == VNetGwout
}
