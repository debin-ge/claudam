package resources

import (
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"

	"claudam/internal/core"
)

// Validation of value ranges and formats (02 §2–4). Checks that depend on
// the local host (number ranges, uniqueness, proxy address against the host
// network) are invariants and live in internal/agent/invariants; the
// control plane runs them too before sending.

func invalid(field, format string, args ...any) *Error {
	e := Errf(CodeSchemaInvalidValue, field+": "+format, args...)
	return e.WithDetail("field", field)
}

var (
	templateNameRe = regexp.MustCompile(`^(gw|work|ap)-[0-9]{4}\.[0-9]{1,2}\.[0-9]{1,4}$`)
	nodeNameRe     = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)
	storageNameRe  = regexp.MustCompile(`^[a-z][a-z0-9_-]{1,30}$`)
	bridgeRe       = regexp.MustCompile(`^vmbr[0-9]{1,4}$`)
	ifaceRe        = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,15}$`)
	hexRe          = regexp.MustCompile(`^[0-9a-f]+$`)
	byIDRe         = regexp.MustCompile(`^[A-Za-z0-9._:+-]{1,200}$`)
	icmpTypeRe     = regexp.MustCompile(`^[a-z-]{1,40}$`)
	commentRe      = regexp.MustCompile(`^[A-Za-z0-9 ._:-]{0,64}$`)
)

// PVEContentTypes are the storage content types PVE knows.
var PVEContentTypes = []string{"backup", "images", "import", "iso", "rootdir", "snippets", "vztmpl"}

// ValidTemplateName reports whether name follows gw-/work-/ap-<year>.<month>.<n>.
func ValidTemplateName(name string) bool { return templateNameRe.MatchString(name) }

// ValidateName checks metadata.name for a kind.
func ValidateName(kind, name string) error {
	switch kind {
	case KindHostConfig:
		if !nodeNameRe.MatchString(name) {
			return invalid("metadata.name", "not a node name")
		}
	case KindTemplate:
		if !ValidTemplateName(name) {
			return invalid("metadata.name", "template name must be gw-, work- or ap-<year>.<month>.<n>")
		}
	case KindAccessPoint:
		if !core.ValidAccessPointName(name) {
			return invalid("metadata.name", "access point name must be ap-<n>")
		}
	case KindTenant:
		if !core.ValidTenantID(name) {
			return invalid("metadata.name", "not a tenant id")
		}
	default:
		if ek, ok := Extra(kind); ok {
			if !ek.NameRe(name) {
				return invalid("metadata.name", "invalid name")
			}
			return nil
		}
		return invalid("kind", "unknown kind %q", kind)
	}
	return nil
}

func sortedSet(field string, v []string) error {
	if !slices.IsSorted(v) {
		return invalid(field, "must be sorted")
	}
	for i := 1; i < len(v); i++ {
		if v[i] == v[i-1] {
			return invalid(field, "duplicate entry %q", v[i])
		}
	}
	return nil
}

func ipv4(field, s string) (netip.Addr, error) {
	a, err := netip.ParseAddr(s)
	if err != nil || !a.Is4() {
		return netip.Addr{}, invalid(field, "not an IPv4 address")
	}
	return a, nil
}

func prefix4(field, s string) (netip.Prefix, error) {
	p, err := netip.ParsePrefix(s)
	if err != nil || !p.Addr().Is4() {
		return netip.Prefix{}, invalid(field, "not an IPv4 prefix")
	}
	return p, nil
}

func rangeInt(field string, v, lo, hi int64) error {
	if v < lo || v > hi {
		return invalid(field, "must be between %d and %d", lo, hi)
	}
	return nil
}

func checksumOK(field, s string) error {
	alg, hex, ok := strings.Cut(s, ":")
	if !ok || !hexRe.MatchString(hex) {
		return invalid(field, "must be sha256:<hex> or sha512:<hex>")
	}
	switch {
	case alg == "sha256" && len(hex) == 64, alg == "sha512" && len(hex) == 128:
		return nil
	}
	return invalid(field, "must be sha256:<64 hex> or sha512:<128 hex>")
}

// ProtectedPorts may not appear in extra firewall rules (invariant 1).
var ProtectedPorts = []int{22, 8006, 9443}

// ValidateHostConfig checks a HostConfig spec.
func ValidateHostConfig(name string, s *HostConfigSpec) error {
	if s.Identity.Node != name {
		return invalid("identity.node", "must equal metadata.name")
	}
	if err := rangeInt("identity.hostNumber", int64(s.Identity.HostNumber), core.MinHostNumber, core.MaxHostNumber); err != nil {
		return err
	}
	if !bridgeRe.MatchString(s.Identity.WANBridge) {
		return invalid("identity.wanBridge", "not a bridge name")
	}
	if _, err := ipv4("identity.publicAddress", s.Identity.PublicAddress); err != nil {
		return err
	}
	if s.SSH.Exposure != "Open" {
		return invalid("ssh.exposure", "only Open is supported")
	}
	if err := rangeInt("ssh.maxAuthTries", int64(s.SSH.MaxAuthTries), 1, 10); err != nil {
		return err
	}
	if s.Kernel.SMT != "Off" && s.Kernel.SMT != "On" {
		return invalid("kernel.smt", "must be Off or On")
	}
	if s.Kernel.KSM != "Off" {
		return invalid("kernel.ksm", "must be Off")
	}
	if s.Services.Rpcbind != "Disabled" {
		return invalid("services.rpcbind", "must be Disabled")
	}
	lc := s.Storage.Local.Content
	if err := sortedSet("storage.local.content", lc); err != nil {
		return err
	}
	for _, c := range lc {
		if !slices.Contains(PVEContentTypes, c) {
			return invalid("storage.local.content", "unknown content type %q", c)
		}
	}
	for _, need := range []string{"images", "import", "iso"} {
		if !slices.Contains(lc, need) {
			return invalid("storage.local.content", "must contain %q", need)
		}
	}
	if len(s.Storage.DataDisks) > 4 {
		return invalid("storage.dataDisks", "at most 4 entries")
	}
	seen := map[string]bool{"local": true}
	for i, d := range s.Storage.DataDisks {
		f := "storage.dataDisks[" + itoa64(int64(i)) + "]"
		if !storageNameRe.MatchString(d.Name) || seen[d.Name] {
			return invalid(f+".name", "invalid or duplicate storage name")
		}
		seen[d.Name] = true
		if !byIDRe.MatchString(d.DeviceByID) {
			return invalid(f+".deviceById", "must be a name under /dev/disk/by-id/")
		}
		if d.SizeBytes <= 0 {
			return invalid(f+".sizeBytes", "must be positive")
		}
		if d.Filesystem != "ext4" && d.Filesystem != "xfs" {
			return invalid(f+".filesystem", "must be ext4 or xfs")
		}
		if len(d.Content) == 0 {
			return invalid(f+".content", "must not be empty")
		}
		if err := sortedSet(f+".content", d.Content); err != nil {
			return err
		}
	}
	if s.Firewall.LocalNetwork != s.Identity.PublicAddress+"/32" {
		return invalid("firewall.localNetwork", "must be identity.publicAddress/32")
	}
	if len(s.Firewall.ExtraRules) > 32 {
		return invalid("firewall.extraRules", "at most 32 rules")
	}
	for i, r := range s.Firewall.ExtraRules {
		if err := validateExtraRule("firewall.extraRules["+itoa64(int64(i))+"]", r); err != nil {
			return err
		}
	}
	// The zone, the platform VNet's key and the pools belong to one naming
	// family (08 rule 3.5).
	names := s.Names()
	if s.SDN.Zone != names.Zone() {
		return invalid("sdn.zone", "must be %q (or %q on a host not yet migrated)", core.SDNZone, core.LegacySDNZone)
	}
	h := s.Identity.HostNumber
	if err := vnetOK("sdn.vnets.gwout", s.SDN.VNets.Gwout, core.GwoutSubnet(h), core.GwoutGateway(h)); err != nil {
		return err
	}
	other := s.SDN.VNets.Ccplat
	if names.Legacy {
		other = s.SDN.VNets.Plat
	}
	if other != nil {
		return invalid("sdn.vnets."+names.Families()[1].PlatVNet(), "belongs to the other naming family than sdn.zone %q", s.SDN.Zone)
	}
	plat, pv, ok := s.Platform()
	if !ok {
		return invalid("sdn.vnets."+plat, "required")
	}
	if err := vnetOK("sdn.vnets."+plat, pv, core.PlatSubnet(h), core.PlatGateway(h)); err != nil {
		return err
	}
	if err := sortedSet("pools", s.Pools); err != nil {
		return err
	}
	for _, p := range names.Pools() {
		if !slices.Contains(s.Pools, p) {
			return invalid("pools", "must contain %q", p)
		}
	}
	for _, p := range names.Families()[1].Pools() {
		if slices.Contains(s.Pools, p) {
			return invalid("pools", "%q belongs to the other naming family than sdn.zone %q", p, s.SDN.Zone)
		}
	}
	c := s.Capacity
	if err := rangeInt("capacity.cpuRatioPercent", int64(c.CPURatioPercent), 50, 400); err != nil {
		return err
	}
	if c.MemoryReserveMiB < 0 || c.VMOverheadMiB < 0 {
		return invalid("capacity", "reserves must not be negative")
	}
	if err := rangeInt("capacity.memoryMarginPercent", int64(c.MemoryMarginPercent), 0, 50); err != nil {
		return err
	}
	for k, v := range c.DiskReserveGiB {
		if !seen[k] || v < 0 {
			return invalid("capacity.diskReserveGiB."+k, "unknown storage or negative reserve")
		}
	}
	pr := c.PlatformReserve
	if pr.Cores < 0 || pr.MemoryMiB < 0 || pr.DiskGiB < 0 || !seen[pr.Storage] {
		return invalid("capacity.platformReserve", "invalid platform reserve")
	}
	p := s.Policies
	if err := rangeInt("policies.retryBudget", int64(p.RetryBudget), 1, RetryBudgetHardMax); err != nil {
		return err
	}
	if err := rangeInt("policies.backoffMaxSeconds", int64(p.BackoffMaxSeconds), 60, 3600); err != nil {
		return err
	}
	if err := rangeInt("policies.deleteQuotaPerHour", int64(p.DeleteQuotaPerHour), 0, DeleteQuotaHardMax); err != nil {
		return err
	}
	return rangeInt("policies.flapLimitPerHour", int64(p.FlapLimitPerHour), 1, 20)
}

func vnetOK(field string, v VNetSpec, subnet, gw string) error {
	if v.Subnet != subnet {
		return invalid(field+".subnet", "must be %s", subnet)
	}
	if v.Gateway != gw {
		return invalid(field+".gateway", "must be %s", gw)
	}
	if !v.SNAT {
		return invalid(field+".snat", "must be true")
	}
	return nil
}

func validateExtraRule(f string, r FirewallRule) error {
	if !ifaceRe.MatchString(r.Iface) {
		return invalid(f+".iface", "not an interface name")
	}
	switch r.Proto {
	case "tcp", "udp":
		if r.ICMPType != "" {
			return invalid(f+".icmpType", "only allowed with icmp")
		}
		if r.Dport == 0 && r.Sport == 0 {
			return invalid(f+".dport", "tcp/udp rules need a port")
		}
	case "icmp":
		if r.Sport != 0 || r.Dport != 0 {
			return invalid(f, "icmp rules have no ports")
		}
		if r.ICMPType != "" && !icmpTypeRe.MatchString(r.ICMPType) {
			return invalid(f+".icmpType", "invalid ICMP type")
		}
	default:
		return invalid(f+".proto", "must be tcp, udp or icmp")
	}
	for _, port := range []int{r.Sport, r.Dport} {
		if port != 0 {
			if err := rangeInt(f, int64(port), 1, 65535); err != nil {
				return err
			}
		}
	}
	if slices.Contains(ProtectedPorts, r.Dport) || slices.Contains(ProtectedPorts, r.Sport) {
		e := Errf(CodeInvariantViolation, "%s: extra rules may not touch ports 22, 8006, 9443", f)
		return e.WithDetail("invariant", 1).WithDetail("field", f)
	}
	if r.Source != "" {
		if _, err := netip.ParsePrefix(r.Source); err != nil {
			if _, err := netip.ParseAddr(r.Source); err != nil {
				return invalid(f+".source", "not an address or prefix")
			}
		}
	}
	if !commentRe.MatchString(r.Comment) {
		return invalid(f+".comment", "only letters, digits, space and ._:- up to 64 characters")
	}
	return nil
}

// ValidateTemplate checks a Template spec.
func ValidateTemplate(name string, s *TemplateSpec) error {
	if s.State != StatePresent && s.State != StateAbsent {
		return invalid("state", "must be Present or Absent")
	}
	switch s.Role {
	case RoleGateway:
		if !strings.HasPrefix(name, "gw-") {
			return invalid("role", "gateway templates are named gw-…")
		}
		if s.Recipe.SingBox == nil {
			return invalid("recipe.singBox", "required for gateway templates")
		}
		if err := checksumOK("recipe.singBox.checksum", s.Recipe.SingBox.Checksum); err != nil {
			return err
		}
		if !strings.HasPrefix(s.Recipe.SingBox.URL, "https://") {
			return invalid("recipe.singBox.url", "must be https")
		}
	case RoleWork, RoleAccess:
		prefix := map[string]string{RoleWork: "work-", RoleAccess: "ap-"}[s.Role]
		if !strings.HasPrefix(name, prefix) {
			return invalid("role", "%s templates are named %s…", s.Role, prefix)
		}
		if s.Recipe.SingBox != nil {
			return invalid("recipe.singBox", "only for gateway templates")
		}
	default:
		return invalid("role", "must be Gateway, Work or Access")
	}
	if s.VMID%10000 < core.TemplateVMIDFirst || s.VMID%10000 > core.TemplateVMIDLast || s.VMID < 10000 {
		return invalid("vmid", "must be host×10000 + 9000..9099")
	}
	if s.Storage != "local" {
		return invalid("storage", "templates live on local")
	}
	bp, err := prefix4("buildAddress", s.BuildAddress)
	if err != nil {
		return err
	}
	last := bp.Addr().As4()[3]
	if bp.Bits() != 24 || last < core.BuildAddrFirst || last > core.BuildAddrLast {
		return invalid("buildAddress", "must be .2 to .9 of gwout, /24")
	}
	if !strings.HasPrefix(s.Image.URL, "https://") {
		return invalid("image.url", "must be https")
	}
	if err := checksumOK("image.checksum", s.Image.Checksum); err != nil {
		return err
	}
	if !strings.HasSuffix(s.Image.Filename, ".qcow2") || strings.ContainsAny(s.Image.Filename, "/\\ ") || len(s.Image.Filename) > 120 {
		return invalid("image.filename", "must be a plain file name ending in .qcow2")
	}
	if s.Recipe.Version < 1 {
		return invalid("recipe.version", "must be positive")
	}
	return sizesOK("sizes", s.Sizes)
}

func sizesOK(f string, z Sizes) error {
	if err := rangeInt(f+".cores", int64(z.Cores), 1, 64); err != nil {
		return err
	}
	if err := rangeInt(f+".memoryMiB", z.MemoryMiB, 128, 1<<20); err != nil {
		return err
	}
	return rangeInt(f+".diskGiB", z.DiskGiB, 1, 16384)
}

// ValidateTenant checks a Tenant spec.
func ValidateTenant(name string, s *TenantSpec) error {
	if s.State != StatePresent && s.State != StateAbsent {
		return invalid("state", "must be Present or Absent")
	}
	if err := rangeInt("slot", int64(s.Slot), core.MinSlot, core.MaxSlot); err != nil {
		return err
	}
	if !storageNameRe.MatchString(s.Storage) {
		return invalid("storage", "not a storage name")
	}
	if !ValidTemplateName(s.Templates.Gateway) || !strings.HasPrefix(s.Templates.Gateway, "gw-") {
		return invalid("templates.gateway", "not a gateway template name")
	}
	if !ValidTemplateName(s.Templates.Work) || !strings.HasPrefix(s.Templates.Work, "work-") {
		return invalid("templates.work", "not a work template name")
	}
	if s.Network.VNet != core.TenantVNet(name) {
		return invalid("network.vnet", "must be tn<id>")
	}
	g := s.Gateway
	if g.Incarnation < 1 {
		return invalid("gateway.incarnation", "must be positive")
	}
	if err := sizesOK("gateway.sizes", g.Sizes); err != nil {
		return err
	}
	if _, err := prefix4("gateway.egressAddress", g.EgressAddress); err != nil {
		return err
	}
	if g.InnerAddress != core.InnerGatewayAddress {
		return invalid("gateway.innerAddress", "must be %s", core.InnerGatewayAddress)
	}
	if _, err := ipv4("gateway.proxy.address", g.Proxy.Address); err != nil {
		return err
	}
	if err := rangeInt("gateway.proxy.port", int64(g.Proxy.Port), 1, 65535); err != nil {
		return err
	}
	if !g.Proxy.UDP {
		return invalid("gateway.proxy.udp", "must be true")
	}
	if g.Proxy.Credentials.Name != core.ProxySecretName(name) || g.Proxy.Credentials.Version < 1 {
		return invalid("gateway.proxy.credentials", "must reference proxy-<id> with a positive version")
	}
	if err := rangeInt("gateway.limits.maxConnections", int64(g.Limits.MaxConnections), 64, 8192); err != nil {
		return err
	}
	if err := rangeInt("gateway.limits.newTcpPerSecond", int64(g.Limits.NewTCPPerSecond), 1, 100000); err != nil {
		return err
	}
	if err := rangeInt("gateway.limits.newUdpPerSecond", int64(g.Limits.NewUDPPerSecond), 1, 100000); err != nil {
		return err
	}
	if g.Relay.Port != core.RelayPort {
		return invalid("gateway.relay.port", "must be %d", core.RelayPort)
	}
	if _, err := ipv4("gateway.relay.allowFrom", g.Relay.AllowFrom); err != nil {
		return err
	}
	doh, err := ipv4("gateway.dns.doh", g.DNS.DoH)
	if err != nil {
		return err
	}
	if !core.IsPublicUnicast(doh) {
		return invalid("gateway.dns.doh", "must be a public address")
	}
	if g.Services != nil {
		if err := validateServicePorts("gateway.services.ports", g.Services.Ports); err != nil {
			return err
		}
	}
	w := s.Work
	if w.Incarnation < 1 {
		return invalid("work.incarnation", "must be positive")
	}
	if err := sizesOK("work.sizes", w.Sizes); err != nil {
		return err
	}
	if w.Address != core.InnerWorkAddress {
		return invalid("work.address", "must be %s", core.InnerWorkAddress)
	}
	switch w.Power {
	case PowerUnmanaged, PowerRunning, PowerStopped:
	default:
		return invalid("work.power", "must be Unmanaged, Running or Stopped")
	}
	if NeedsMeridianKey(w.Software) && w.Meridian == nil {
		return invalid("work.meridian", "missing Meridian instance binding")
	}
	for i, port := range w.MeridianPorts {
		if _, why := core.CheckServicePorts([]int{port}); why != "" || i > 0 && port <= w.MeridianPorts[i-1] {
			return invalid("work.meridianPorts", "invalid or unsorted protected ports")
		}
	}
	if m := w.Meridian; m != nil {
		if _, ok := MeridianItem(w.Software, m.Port); !ok || !slices.Contains(w.MeridianPorts, m.Port) || !meridianIssue.MatchString(m.Issue) {
			return invalid("work.meridian", "requires the verified installer and its protected port")
		}
		if m.Key.Name != core.MeridianSecretName(name) || m.Key.Version < 1 {
			return invalid("work.meridian.key", "must reference meridian-<id> with a positive version")
		}
		if _, why := core.CheckServicePorts([]int{m.Port}); why != "" {
			return invalid("work.meridian.port", "%s", why)
		}
	}
	if w.RootPasswordHash.Name != core.WorkPasswordSecretName(name) || w.RootPasswordHash.Version < 1 {
		return invalid("work.rootPasswordHash", "must reference workpw-<id> with a positive version")
	}
	if !strings.HasPrefix(w.PlatformPublicKey, "ssh-ed25519 ") || strings.ContainsAny(w.PlatformPublicKey, "\n\r") || len(w.PlatformPublicKey) > 200 {
		return invalid("work.platformPublicKey", "must be one ssh-ed25519 public key line")
	}
	d := w.DiskLimits
	for _, v := range []struct {
		f      string
		sus, b int
	}{
		{"iopsRead", d.IOPSRead, d.BurstIOPSRead}, {"iopsWrite", d.IOPSWrite, d.BurstIOPSWrite},
		{"mbpsRead", d.MBpsRead, d.BurstMBpsRead}, {"mbpsWrite", d.MBpsWrite, d.BurstMBpsWrite},
	} {
		if v.sus < 1 || v.b < v.sus {
			return invalid("work.diskLimits."+v.f, "must be positive and not above its burst value")
		}
	}
	if d.BurstSeconds < 1 {
		return invalid("work.diskLimits.burstSeconds", "must be positive")
	}
	return ValidateSoftware("work.software", w.Software)
}

// validateServicePorts checks gateway.services.ports (02 §4.4): never
// empty, ascending, and only ports invariant 15 allows.
func validateServicePorts(field string, ports []int) error {
	if len(ports) == 0 {
		return invalid(field, "must not be empty; leave gateway.services out when no port is open")
	}
	if i, why := core.CheckServicePorts(ports); why != "" {
		return Errf(CodeInvariantViolation, "%s[%d]: %s", field, i, why).
			WithDetail("invariant", 15).WithDetail("field", fmt.Sprintf("%s[%d]", field, i))
	}
	if !slices.IsSorted(ports) {
		return invalid(field, "must be in ascending order")
	}
	return nil
}

// inv14 is an invariant 14 violation found while validating (01 §6.8):
// the agent rejects it with InvariantViolation, like invariant 1 in the
// host's extra rules.
func inv14(field, format string, args ...any) *Error {
	e := Errf(CodeInvariantViolation, field+": "+format, args...)
	return e.WithDetail("invariant", 14).WithDetail("field", field)
}

// ValidateAccessPoint checks an AccessPoint spec (02 §10.1). That the VMID
// and address are this host's is invariant 14 and needs the local
// identity (internal/agent/invariants).
func ValidateAccessPoint(name string, s *AccessPointSpec) error {
	if s.State != StatePresent && s.State != StateAbsent {
		return invalid("state", "must be Present or Absent")
	}
	h := s.VMID / 10000
	if s.VMID%10000 != 100 || h < core.MinHostNumber || h > core.MaxHostNumber {
		return invalid("vmid", "must be host×10000 + 100")
	}
	if s.Incarnation < 1 {
		return invalid("incarnation", "must be positive")
	}
	if !ValidTemplateName(s.Template) || !strings.HasPrefix(s.Template, "ap-") {
		return invalid("template", "not an access point template name")
	}
	if s.Storage != "local" {
		return invalid("storage", "the access point lives on local")
	}
	if err := sizesOK("sizes", s.Sizes); err != nil {
		return err
	}
	if s.Address != core.AccessPointAddress(h) {
		return invalid("address", "must be %s, the access point address of the VMID's host", core.AccessPointAddress(h))
	}
	if err := core.CheckAccessBasePort(s.Exposure.BasePort); err != nil {
		return inv14("exposure.basePort", "%v", err)
	}
	if len(s.Accounts) > core.MaxSlot {
		return invalid("accounts", "at most %d entries", core.MaxSlot)
	}
	for i, a := range s.Accounts {
		f := fmt.Sprintf("accounts[%d]", i)
		if !core.ValidTenantID(a.Tenant) {
			return invalid(f+".tenant", "not a tenant id")
		}
		if i > 0 {
			switch prev := s.Accounts[i-1].Tenant; {
			case a.Tenant == prev:
				return inv14(f+".tenant", "a group has at most one account")
			case a.Tenant < prev:
				return invalid("accounts", "must be sorted by tenant")
			}
		}
		if a.WorkIncarnation < 1 {
			return invalid(f+".workIncarnation", "must be positive")
		}
		if err := CheckPublicKeyLine(a.WorkHostKey, []string{KeyTypeEd25519}); err != nil {
			return invalid(f+".workHostKey", "%v", err)
		}
		if len(a.AuthorizedKeys) != 1 {
			return invalid(f+".authorizedKeys", "must have exactly one entry")
		}
		for j, k := range a.AuthorizedKeys {
			if err := CheckPublicKeyLine(k, AuthorizedKeyTypes); err != nil {
				return invalid(fmt.Sprintf("%s.authorizedKeys[%d]", f, j), "%v", err)
			}
		}
		for _, r := range []struct {
			field string
			ref   SecretRef
			want  string
		}{
			{f + ".platformKey", a.PlatformKey, core.PlatformKeySecretName(a.Tenant)},
			{f + ".hostKey", a.HostKey, core.AccessHostKeySecretName(a.Tenant)},
		} {
			if r.ref.Name != r.want {
				return inv14(r.field, "must reference this group's own key %s", r.want)
			}
			if r.ref.Version < 1 {
				return invalid(r.field+".version", "must be positive")
			}
		}
	}
	return nil
}
