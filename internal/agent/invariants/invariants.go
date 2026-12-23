// Package invariants holds the agent's hard limits (01 §6.8). They are
// compiled in and cannot be relaxed by spec or policy. A declaration that
// violates one is rejected; an action that violates one is refused.
//
// Invariants 1, 7, 8, 9, 11 and 12, and the operation parts of 14 and 15,
// are checked where the corresponding operation is implemented (firewall,
// data disks, deletion, SDN, host actions, guest calls, the access point's
// port forward, accounts and VM firewall, the gateway's VM firewall) and
// expose their check functions here as well.
package invariants

import (
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"claudam/internal/core"
	"claudam/internal/resources"
)

// Identity is the local host identity from agent.yaml plus the live uplink
// network (invariant 2).
type Identity struct {
	Node          string
	HostNumber    int
	PublicAddress string
	WANBridge     string
	HostNetwork   netip.Prefix // uplink network of the WAN bridge, if known
	// SystemDisks are the /dev/disk/by-id names of disks holding the root
	// filesystem or an LVM physical volume (invariant 7). Nil when unknown.
	SystemDisks []string
}

func violation(n int, format string, args ...any) *resources.Error {
	return resources.Errf(resources.CodeInvariantViolation, format, args...).WithDetail("invariant", n)
}

// Inv2HostIdentity: HostConfig identity must equal agent.yaml.
func Inv2HostIdentity(id Identity, name string, hc *resources.HostConfigSpec) error {
	if name != id.Node {
		return violation(2, "HostConfig name %q is not this node %q", name, id.Node)
	}
	i := hc.Identity
	switch {
	case i.Node != id.Node:
		return violation(2, "identity.node %q differs from agent.yaml", i.Node).WithDetail("field", "spec.identity.node")
	case i.HostNumber != id.HostNumber:
		return violation(2, "identity.hostNumber %d differs from agent.yaml", i.HostNumber).WithDetail("field", "spec.identity.hostNumber")
	case i.WANBridge != id.WANBridge:
		return violation(2, "identity.wanBridge %q differs from agent.yaml", i.WANBridge).WithDetail("field", "spec.identity.wanBridge")
	case i.PublicAddress != id.PublicAddress:
		return violation(2, "identity.publicAddress %q differs from agent.yaml", i.PublicAddress).WithDetail("field", "spec.identity.publicAddress")
	}
	return nil
}

// Inv3Host: metadata.host must be this node.
func Inv3Host(id Identity, md resources.Metadata) error {
	if md.Host != id.Node {
		return resources.Errf(resources.CodeWrongHost, "resource is for host %q, this is %q", md.Host, id.Node).WithDetail("invariant", 3)
	}
	return nil
}

// Inv4Immutable: immutable fields must not change.
func Inv4Immutable(kind string, oldSpec, newSpec []byte) error {
	return resources.CheckMutability(kind, oldSpec, newSpec)
}

// Inv5Template: template VMID and build address inside this host's ranges.
func Inv5Template(id Identity, t *resources.TemplateSpec) error {
	lo, hi := core.TemplateVMIDRange(id.HostNumber)
	if t.VMID < lo || t.VMID > hi {
		return violation(5, "template vmid %d outside %d–%d", t.VMID, lo, hi).WithDetail("field", "spec.vmid")
	}
	ok := false
	for n := core.BuildAddrFirst; n <= core.BuildAddrLast; n++ {
		if t.BuildAddress == core.BuildAddress(id.HostNumber, n) {
			ok = true
		}
	}
	if !ok {
		return violation(5, "buildAddress %s outside this host's build range", t.BuildAddress).WithDetail("field", "spec.buildAddress")
	}
	return nil
}

// Inv5Tenant: tenant VMIDs and addresses derive from this host's number.
func Inv5Tenant(id Identity, name string, t *resources.TenantSpec) error {
	h := id.HostNumber
	if t.Slot < core.MinSlot || t.Slot > core.MaxSlot {
		return violation(5, "slot %d out of range", t.Slot).WithDetail("field", "spec.slot")
	}
	if t.Work.VMID != core.WorkVMID(h, t.Slot) {
		return violation(5, "work.vmid %d is not %d", t.Work.VMID, core.WorkVMID(h, t.Slot)).WithDetail("field", "spec.work.vmid")
	}
	if t.Gateway.VMID != core.GatewayVMID(h, t.Slot) {
		return violation(5, "gateway.vmid %d is not %d", t.Gateway.VMID, core.GatewayVMID(h, t.Slot)).WithDetail("field", "spec.gateway.vmid")
	}
	if t.Gateway.EgressAddress != core.EgressAddress(h, t.Slot) {
		return violation(5, "gateway.egressAddress %s is not %s", t.Gateway.EgressAddress, core.EgressAddress(h, t.Slot)).WithDetail("field", "spec.gateway.egressAddress")
	}
	return nil
}

// Peer is another declaration on this host: a tenant (Spec) or an access
// point not yet purged (AccessPoint).
type Peer struct {
	Name        string
	Spec        *resources.TenantSpec
	AccessPoint *resources.AccessPointSpec
}

// Inv5Unique: slot, VMIDs, egress address and proxy are unique among this
// host's tenants (absent tenants still hold their slot until purged).
func Inv5Unique(name string, t *resources.TenantSpec, peers []Peer) error {
	for _, p := range peers {
		if p.Name == name || p.Spec == nil {
			continue
		}
		o := p.Spec
		conflict := ""
		switch {
		case o.Slot == t.Slot:
			conflict = "spec.slot"
		case o.Gateway.EgressAddress == t.Gateway.EgressAddress:
			conflict = "spec.gateway.egressAddress"
		case o.State == resources.StatePresent && t.State == resources.StatePresent &&
			o.Gateway.Proxy.Address == t.Gateway.Proxy.Address && o.Gateway.Proxy.Port == t.Gateway.Proxy.Port:
			conflict = "spec.gateway.proxy"
		}
		if conflict != "" {
			return resources.Errf(resources.CodeUniquenessConflict, "%s conflicts with tenant %s", conflict, p.Name).
				WithDetail("field", conflict).WithDetail("other", p.Name).WithDetail("invariant", 5)
		}
	}
	return nil
}

// Inv6Proxy: the proxy must be a public unicast address outside local and
// platform networks.
func Inv6Proxy(id Identity, t *resources.TenantSpec) error {
	if err := core.CheckProxyAddress(t.Gateway.Proxy.Address, id.HostNumber, id.HostNetwork); err != nil {
		return violation(6, "proxy address %s: %v", t.Gateway.Proxy.Address, err).WithDetail("field", "spec.gateway.proxy.address")
	}
	return nil
}

// Inv10Policies: policy values have hard maxima.
func Inv10Policies(p resources.PoliciesSpec) error {
	if p.RetryBudget > resources.RetryBudgetHardMax || p.RetryBudget < 1 {
		return violation(10, "retryBudget %d outside 1–%d", p.RetryBudget, resources.RetryBudgetHardMax).WithDetail("field", "spec.policies.retryBudget")
	}
	if p.DeleteQuotaPerHour > resources.DeleteQuotaHardMax || p.DeleteQuotaPerHour < 0 {
		return violation(10, "deleteQuotaPerHour %d outside 0–%d", p.DeleteQuotaPerHour, resources.DeleteQuotaHardMax).WithDetail("field", "spec.policies.deleteQuotaPerHour")
	}
	return nil
}

// Inv1FirewallRules: the host rule set must allow 9443 and 8006, and 22
// when SSH exposure is Open.
func Inv1FirewallRules(sshOpen bool, allowedTCPPorts []int) error {
	need := []int{9443, 8006}
	if sshOpen {
		need = append(need, 22)
	}
	for _, p := range need {
		if !slices.Contains(allowedTCPPorts, p) {
			return violation(1, "host firewall rule set must allow tcp/%d", p)
		}
	}
	return nil
}

// Inv1HostFirewall checks the rule set a HostConfig declares.
func Inv1HostFirewall(hc *resources.HostConfigSpec) error {
	rs := resources.DesiredHostFirewall(hc)
	return Inv1FirewallRules(hc.SSH.Exposure == "Open", rs.AllowedTCPPorts(hc.Identity.WANBridge))
}

// Inv7DataDisks: a data disk may never be a system disk. Blankness and size
// are checked on the host before anything is written (DataDiskReady).
func Inv7DataDisks(id Identity, hc *resources.HostConfigSpec) error {
	for i, d := range hc.Storage.DataDisks {
		if slices.Contains(id.SystemDisks, d.DeviceByID) {
			return violation(7, "data disk %s is a system disk", d.DeviceByID).
				WithDetail("field", fmt.Sprintf("spec.storage.dataDisks[%d].deviceById", i))
		}
	}
	return nil
}

// DeleteTarget describes an object about to be deleted (invariant 8).
type DeleteTarget struct {
	What string // for the message, e.g. "VM 12007"
	// Evidence: the object carries our ownership marker, or a Pending or
	// Committed intent record points at it (01 §4.5).
	Evidence bool
	// Absent: the owning declaration is state Absent.
	Absent bool
	// ObjectIncarnation and SpecIncarnation: an object whose incarnation
	// is behind the spec may be deleted for a rebuild. Zero when the
	// object has no incarnation (VNet, firewall file).
	ObjectIncarnation, SpecIncarnation int64
}

// Inv8Delete: only objects with ownership evidence whose declaration is
// Absent, or whose incarnation is behind the spec, may be deleted.
func Inv8Delete(t DeleteTarget) error {
	if !t.Evidence {
		return violation(8, "%s has no ownership evidence", t.What)
	}
	if t.Absent {
		return nil
	}
	if t.SpecIncarnation > 0 && t.ObjectIncarnation < t.SpecIncarnation {
		return nil
	}
	return violation(8, "%s is neither declared Absent nor behind its incarnation", t.What)
}

// Inv9SDNApply: nothing may be pending on the host or (from others) in SDN
// before an SDN apply.
func Inv9SDNApply(interfacesNewExists, foreignSDNPending bool) error {
	switch {
	case interfacesNewExists:
		return violation(9, "/etc/network/interfaces.new exists: the host has unapplied network changes")
	case foreignSDNPending:
		return violation(9, "SDN has unapplied changes from someone else")
	}
	return nil
}

// Inv9Uplink: after an SDN apply the WAN bridge must still carry the public
// address and the default route.
func Inv9Uplink(id Identity, bridgeAddrs []string, defaultDev string) error {
	if defaultDev != id.WANBridge {
		return violation(9, "default route is on %q, not %q", defaultDev, id.WANBridge)
	}
	for _, a := range bridgeAddrs {
		if p, err := netip.ParsePrefix(a); err == nil && p.Addr().String() == id.PublicAddress {
			return nil
		}
		if a == id.PublicAddress {
			return nil
		}
	}
	return violation(9, "%s no longer carries %s", id.WANBridge, id.PublicAddress)
}

// Controller is the registration the agent knows.
type Controller struct {
	ID       string
	MaxEpoch int64
}

// Inv13Controller: write requests must come from the registered controller
// with an epoch not lower than the highest seen. Reads need only the id.
func Inv13Controller(reg Controller, id string, epoch int64, write bool) error {
	if id != reg.ID {
		return resources.Errf(resources.CodeUnknownController, "controller %q is not registered", id).WithDetail("invariant", 13)
	}
	if write && epoch < reg.MaxEpoch {
		return resources.Errf(resources.CodeStaleController, "epoch %d is lower than %d", epoch, reg.MaxEpoch).
			WithDetail("invariant", 13).WithDetail("epoch", reg.MaxEpoch)
	}
	return nil
}

// CheckDeclaration runs every invariant that can be decided when a
// resource is received (1, 2, 3, 4, 5, 6, 7 for system disks, 10, the
// declaration parts of 14 and 15). oldSpec is nil for new resources.
func CheckDeclaration(id Identity, p *resources.Parsed, oldSpec []byte, peers []Peer) error {
	if err := Inv3Host(id, p.Metadata); err != nil {
		return err
	}
	if oldSpec != nil {
		if err := Inv4Immutable(p.Kind, oldSpec, p.Spec); err != nil {
			return err
		}
	}
	switch {
	case p.HostConfig != nil:
		if err := Inv2HostIdentity(id, p.Metadata.Name, p.HostConfig); err != nil {
			return err
		}
		if err := Inv1HostFirewall(p.HostConfig); err != nil {
			return err
		}
		if err := Inv7DataDisks(id, p.HostConfig); err != nil {
			return err
		}
		return Inv10Policies(p.HostConfig.Policies)
	case p.Template != nil:
		return Inv5Template(id, p.Template)
	case p.Tenant != nil:
		if err := Inv5Tenant(id, p.Metadata.Name, p.Tenant); err != nil {
			return err
		}
		if err := Inv5Unique(p.Metadata.Name, p.Tenant, peers); err != nil {
			return err
		}
		if err := Inv15ServicePorts(p.Tenant.Gateway.ServicePorts()); err != nil {
			return err
		}
		if p.Tenant.State == resources.StatePresent {
			return Inv6Proxy(id, p.Tenant)
		}
	case p.AccessPoint != nil:
		if err := Inv14AccessPoint(id, p.AccessPoint); err != nil {
			return err
		}
		return Inv14Single(p.Metadata.Name, peers)
	}
	return nil
}

// String renders an identity for logs.
func (id Identity) String() string { return fmt.Sprintf("%s(#%d)", id.Node, id.HostNumber) }

// Guest Agent limits (07 §2.1, 02 §9).
const (
	GuestOutputLimit = 64 * 1024
	GuestInputLimit  = 64 * 1024
)

// Inv12GuestCall: every Guest Agent call has a hard timeout no longer than
// its kind's (02 §9) and an output limit; after delivery a work VM is not
// called unless the call was asked for explicitly (Verify includeWork,
// 04 §7.4).
func Inv12GuestCall(kind string, timeout time.Duration, outputLimit, inputLen int, deliveredWork, explicit bool) error {
	if timeout <= 0 || timeout > resources.GuestCallTimeout(kind) {
		return violation(12, "guest call %s without a hard timeout within %s", kind, resources.GuestCallTimeout(kind))
	}
	if outputLimit <= 0 || outputLimit > GuestOutputLimit {
		return violation(12, "guest call %s without an output limit", kind)
	}
	if inputLen > GuestInputLimit {
		return violation(12, "guest call %s input is %d bytes, over %d", kind, inputLen, GuestInputLimit)
	}
	if deliveredWork && !(explicit && kind == resources.GuestCallWorkProbe) {
		return violation(12, "guest call %s to a delivered work VM", kind)
	}
	return nil
}

// HostBusy is what invariant 11 looks at before a host action.
type HostBusy struct {
	Tenants     []string // phase Provisioning, Updating or Deleting
	Templates   []string // phase Downloading or Building
	FirewallTx  string   // open firewall transaction
	OtherAction string   // the other host action, Accepted or Running
}

// Inv11HostAction: host actions keep a minimum interval (Reboot 30 min,
// UpgradePackages 60 min) and are refused while something is in flight.
// sinceLast is the time since the last action of the same kind started
// (negative: never).
func Inv11HostAction(kind string, sinceLast time.Duration, busy HostBusy) error {
	min := resources.HostRebootMinInterval
	if kind == resources.ActionUpgradePackages {
		min = resources.HostUpgradeMinInterval
	}
	switch {
	case sinceLast >= 0 && sinceLast < min:
		return violation(11, "%s ran %s ago; the minimum interval is %s", kind, sinceLast.Round(time.Second), min)
	case len(busy.Tenants) > 0:
		return violation(11, "tenants are being provisioned, updated or deleted: %v", busy.Tenants)
	case len(busy.Templates) > 0:
		return violation(11, "templates are being built: %v", busy.Templates)
	case busy.FirewallTx != "":
		return violation(11, "firewall transaction %s is open", busy.FirewallTx)
	case busy.OtherAction != "":
		return violation(11, "host action %s is in progress", busy.OtherAction)
	}
	return nil
}

// ---------- Invariant 14: the platform access point (01 §6.8) ----------

// Inv14AccessPoint: the access point's VMID and address are this host's
// one, the external range lies within 1024–32767 and holds no reserved
// port, each group has at most one account, and an account refers only to
// its own group's two keys. Validation rejects most of this already; the
// invariant checks it again so that no path can skip it.
func Inv14AccessPoint(id Identity, ap *resources.AccessPointSpec) error {
	h := id.HostNumber
	if ap.VMID != core.PlatformVMID(h) {
		return violation(14, "vmid %d is not this host's access point VMID %d", ap.VMID, core.PlatformVMID(h)).WithDetail("field", "spec.vmid")
	}
	if ap.Address != core.AccessPointAddress(h) {
		return violation(14, "address %s is not this host's access point address %s", ap.Address, core.AccessPointAddress(h)).WithDetail("field", "spec.address")
	}
	if err := core.CheckAccessBasePort(ap.Exposure.BasePort); err != nil {
		return violation(14, "exposure.basePort %d: %v", ap.Exposure.BasePort, err).WithDetail("field", "spec.exposure.basePort")
	}
	seen := map[string]bool{}
	for i, a := range ap.Accounts {
		f := fmt.Sprintf("spec.accounts[%d]", i)
		if seen[a.Tenant] {
			return violation(14, "group %s has more than one account", a.Tenant).WithDetail("field", f+".tenant")
		}
		seen[a.Tenant] = true
		if a.PlatformKey.Name != core.PlatformKeySecretName(a.Tenant) {
			return violation(14, "account %s refers to platform key %s, not its own", a.Tenant, a.PlatformKey.Name).WithDetail("field", f+".platformKey")
		}
		if a.HostKey.Name != core.AccessHostKeySecretName(a.Tenant) {
			return violation(14, "account %s refers to host key %s, not its own", a.Tenant, a.HostKey.Name).WithDetail("field", f+".hostKey")
		}
	}
	return nil
}

// Inv14Single: a host has at most one access point not yet purged
// (02 §1.1). peers are the other AccessPoint declarations.
func Inv14Single(name string, peers []Peer) error {
	for _, p := range peers {
		if p.AccessPoint != nil && p.Name != name {
			return resources.Errf(resources.CodeUniquenessConflict, "access point %s is not purged yet", p.Name).
				WithDetail("field", "metadata.name").WithDetail("other", p.Name).WithDetail("invariant", 14)
		}
	}
	return nil
}

// APForward is the one rule the agent keeps in its own nat chain (04
// §14.4). The executor renders the rule from this value and nothing else.
type APForward struct {
	Table   string
	Chain   string
	InIface string
	Dest    string // the public address as a /32
	Proto   string
	DPort   string // "lo:hi"
	// ToDestination is an address without a port: the port is not
	// rewritten, it selects the group's sshd on the access point.
	ToDestination string
}

// Inv14Forward: the forward matches only the WAN bridge, this host's
// public address and this access point's range, and goes to the access
// point's address with the port unchanged.
func Inv14Forward(id Identity, ap *resources.AccessPointSpec, f APForward) error {
	if err := core.CheckAccessBasePort(ap.Exposure.BasePort); err != nil {
		return violation(14, "port forward for basePort %d: %v", ap.Exposure.BasePort, err)
	}
	switch {
	case f.Table != "nat" || !agentNATChain(f.Chain):
		return violation(14, "port forward in table %q chain %q: only nat %s or %s is the agent's", f.Table, f.Chain,
			core.Claudam.AccessNATChain(), core.CC.AccessNATChain())
	case f.InIface != id.WANBridge:
		return violation(14, "port forward matches interface %q, not %q", f.InIface, id.WANBridge)
	case f.Dest != id.PublicAddress+"/32":
		return violation(14, "port forward matches destination %q, not %s/32", f.Dest, id.PublicAddress)
	case f.Proto != "tcp":
		return violation(14, "port forward matches protocol %q, not tcp", f.Proto)
	case f.DPort != core.AccessPortSpan(ap.Exposure.BasePort):
		return violation(14, "port forward matches ports %q, not %s", f.DPort, core.AccessPortSpan(ap.Exposure.BasePort))
	case f.ToDestination != core.PlatformAddress(id.HostNumber):
		return violation(14, "port forward goes to %q, not %s with the port unchanged", f.ToDestination, core.PlatformAddress(id.HostNumber))
	}
	return nil
}

// Inv14NATHook: outside its own chain the agent adds exactly one rule to
// the host nat table, the jump from PREROUTING to its chain.
func Inv14NATHook(table, chain, jump string) error {
	if table != "nat" || chain != "PREROUTING" || !agentNATChain(jump) {
		return violation(14, "nat hook %s/%s -j %s: only nat PREROUTING -j %s or %s is allowed", table, chain, jump,
			core.Claudam.AccessNATChain(), core.CC.AccessNATChain())
	}
	return nil
}

// agentNATChain: the agent's own nat chain has its naming family's name
// (08 rule 3.5); a host being migrated briefly has both.
func agentNATChain(c string) bool {
	return c == core.Claudam.AccessNATChain() || c == core.CC.AccessNATChain()
}

// APAccountWrite is what the agent writes into the access point for one
// group (claudam-ap account put, 04 §14.8).
type APAccountWrite struct {
	Tenant       string
	Port         int
	RelayAddress string // address without prefix
	RelayPort    int
	PlatformKey  resources.SecretRef
	HostKey      resources.SecretRef
}

// Inv14Account: an account is written only for a group with its own Tenant
// declaration; its port is basePort plus that group's slot, its relay
// address and port are that group's, and its keys are the group's own as
// declared.
func Inv14Account(id Identity, ap *resources.AccessPointSpec, tenant Peer, w APAccountWrite) error {
	t := tenant.Spec
	if t == nil || tenant.Name != w.Tenant {
		return violation(14, "account %s without its own Tenant declaration", w.Tenant)
	}
	acc, ok := ap.Account(w.Tenant)
	if !ok {
		return violation(14, "account %s is not declared", w.Tenant)
	}
	if t.Slot < core.MinSlot || t.Slot > core.MaxSlot {
		return violation(14, "account %s: slot %d out of range", w.Tenant, t.Slot)
	}
	if want := core.AccessPort(ap.Exposure.BasePort, t.Slot); w.Port != want {
		return violation(14, "account %s on port %d, not %d (basePort + slot %d)", w.Tenant, w.Port, want, t.Slot)
	}
	egress := core.EgressAddress(id.HostNumber, t.Slot)
	if t.Gateway.EgressAddress != egress || w.RelayAddress != hostIP(egress) {
		return violation(14, "account %s relays to %s, not its own gateway %s", w.Tenant, w.RelayAddress, hostIP(egress))
	}
	if w.RelayPort != t.Gateway.Relay.Port || w.RelayPort != core.RelayPort {
		return violation(14, "account %s relays to port %d, not %d", w.Tenant, w.RelayPort, core.RelayPort)
	}
	if w.PlatformKey != acc.PlatformKey || w.PlatformKey.Name != core.PlatformKeySecretName(w.Tenant) {
		return violation(14, "account %s uses platform key %s, not its own", w.Tenant, w.PlatformKey.Name)
	}
	if w.HostKey != acc.HostKey || w.HostKey.Name != core.AccessHostKeySecretName(w.Tenant) {
		return violation(14, "account %s uses host key %s, not its own", w.Tenant, w.HostKey.Name)
	}
	return nil
}

func hostIP(prefix string) string {
	if p, err := netip.ParsePrefix(prefix); err == nil {
		return p.Addr().String()
	}
	return prefix
}

// APFirewallRule is the part of a PVE VM firewall rule invariant 14 reads.
type APFirewallRule struct {
	Type   string // in | out | group
	Action string
	Proto  string
	Dest   string
	DPort  string
	Enable bool
}

// Inv14APFirewall: outbound, the access point's VM firewall drops by
// default and lets through only tcp to this host's gwout subnet on the
// relay port. A compromised access point then reaches nothing but the
// gateways' relay ports (04 §14.2).
func Inv14APFirewall(id Identity, policyOut string, rules []APFirewallRule) error {
	if policyOut != "DROP" && policyOut != "REJECT" {
		return violation(14, "access point policy_out %q: must be DROP", policyOut)
	}
	for i, r := range rules {
		if !r.Enable {
			continue
		}
		switch r.Type {
		case "in":
			continue
		case "out":
		default:
			return violation(14, "access point firewall rule %d has type %q", i, r.Type)
		}
		if r.Action == "DROP" || r.Action == "REJECT" {
			continue // anything else counts as letting through
		}
		if r.Action != "ACCEPT" || r.Proto != "tcp" || r.Dest != core.GwoutSubnet(id.HostNumber) || r.DPort != strconv.Itoa(core.RelayPort) {
			return violation(14, "access point firewall rule %d lets out %s to %q port %q: only tcp to %s port %d",
				i, r.Proto, r.Dest, r.DPort, core.GwoutSubnet(id.HostNumber), core.RelayPort)
		}
	}
	return nil
}

// Inv15ServicePorts: the ports a tenant opens to the outside. Parsing a
// declaration checks the same (resources.ValidateTenant); this is for
// everything that acts on ports after that.
func Inv15ServicePorts(ports []int) error {
	if i, why := core.CheckServicePorts(ports); why != "" {
		return violation(15, "gateway.services.ports[%d]: %s", i, why)
	}
	return nil
}

// GatewayFirewallRule is the part of a PVE VM firewall rule invariant 15
// reads.
type GatewayFirewallRule struct {
	Type   string // in | out | group
	Action string
	Iface  string
	Proto  string
	Source string
	DPort  string
	Enable bool
}

// Inv15GatewayFirewall: inbound, a gateway's VM firewall drops by default
// and lets in only the relay port, and the tenant's open service ports from
// this host's gwout address. The address comes from the host number in
// agent.yaml, never from the declaration.
func Inv15GatewayFirewall(id Identity, t *resources.TenantSpec, policyIn string, rules []GatewayFirewallRule) error {
	if policyIn != "DROP" && policyIn != "REJECT" {
		return violation(15, "gateway policy_in %q: must be DROP", policyIn)
	}
	ports := t.Gateway.ServicePorts()
	if err := Inv15ServicePorts(ports); err != nil {
		return err
	}
	var open []string
	for _, p := range ports {
		open = append(open, strconv.Itoa(p))
	}
	host := core.GwoutGateway(id.HostNumber)
	for i, r := range rules {
		if !r.Enable {
			continue
		}
		switch r.Type {
		case "out":
			continue
		case "in":
		default:
			return violation(15, "gateway firewall rule %d has type %q", i, r.Type)
		}
		if r.Action == "DROP" || r.Action == "REJECT" {
			continue // anything else counts as letting through
		}
		base := r.Action == "ACCEPT" && r.Iface == "net0" && r.Proto == "tcp"
		relay := r.Source == t.Gateway.Relay.AllowFrom && r.DPort == strconv.Itoa(core.RelayPort)
		service := len(open) > 0 && r.Source == host && r.DPort == strings.Join(open, ",")
		if !base || !relay && !service {
			return violation(15, "gateway firewall rule %d lets in %s from %q to port %q: only tcp to the relay port, and from %s to the open service ports",
				i, r.Proto, r.Source, r.DPort, host)
		}
	}
	return nil
}
