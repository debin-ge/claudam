package invariants

import (
	"net/netip"
	"testing"
	"time"

	"claudam/internal/core"
	"claudam/internal/resources"
	"claudam/internal/resources/fixture"
)

var id = Identity{Node: "pve01", HostNumber: 1, PublicAddress: "203.0.113.121", WANBridge: "vmbr0",
	HostNetwork: netip.MustParsePrefix("203.0.113.64/26")}

func parse(t *testing.T, kind, name string, spec any) *resources.Parsed {
	t.Helper()
	p, err := resources.ParseEnvelope(fixture.EnvelopeBytes(fixture.Envelope(kind, name, 1, spec)))
	if err != nil {
		t.Fatalf("fixture does not parse: %v", err)
	}
	return p
}

func code(err error) string { return resources.CodeOf(err) }

func inv(err error) any {
	if e, ok := resources.AsError(err); ok {
		return e.Details["invariant"]
	}
	return nil
}

func TestFixturesPass(t *testing.T) {
	for _, p := range []*resources.Parsed{
		parse(t, resources.KindHostConfig, "pve01", fixture.HostConfigSpec()),
		parse(t, resources.KindTemplate, "gw-2026.12.1", fixture.GatewayTemplateSpec()),
		parse(t, resources.KindTenant, "aB3xQ9", fixture.TenantSpec()),
	} {
		if err := CheckDeclaration(id, p, nil, nil); err != nil {
			t.Fatalf("%s: %v", p.Kind, err)
		}
	}
}

// Invariant 2: identity mismatch is rejected.
func TestInv2Rejects(t *testing.T) {
	hc := fixture.HostConfigSpec()
	hc.Identity.WANBridge = "vmbr1"
	p := parse(t, resources.KindHostConfig, "pve01", hc)
	if err := CheckDeclaration(id, p, nil, nil); code(err) != resources.CodeInvariantViolation || inv(err) != 2 {
		t.Fatalf("got %v", err)
	}
	hc = fixture.HostConfigSpec()
	hc.Identity.PublicAddress = "203.0.113.122"
	hc.Firewall.LocalNetwork = "203.0.113.122/32"
	p = parse(t, resources.KindHostConfig, "pve01", hc)
	if err := CheckDeclaration(id, p, nil, nil); inv(err) != 2 {
		t.Fatalf("got %v", err)
	}
}

// Invariant 3: wrong metadata.host.
func TestInv3Rejects(t *testing.T) {
	env := fixture.Envelope(resources.KindTenant, "aB3xQ9", 1, fixture.TenantSpec())
	env.Metadata.Host = "metal-other"
	p, err := resources.ParseEnvelope(fixture.EnvelopeBytes(env))
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckDeclaration(id, p, nil, nil); code(err) != resources.CodeWrongHost {
		t.Fatalf("got %v", err)
	}
}

// Invariant 4: immutable field change.
func TestInv4Rejects(t *testing.T) {
	old := parse(t, resources.KindTenant, "aB3xQ9", fixture.TenantSpec())
	ts := fixture.TenantSpec()
	ts.Slot = 8
	ts.Work.VMID, ts.Gateway.VMID, ts.Gateway.EgressAddress = 11008, 12008, "10.200.1.18/24"
	p := parse(t, resources.KindTenant, "aB3xQ9", ts)
	if err := CheckDeclaration(id, p, old.Spec, nil); code(err) != resources.CodeImmutableFieldChanged {
		t.Fatalf("got %v", err)
	}
}

// Invariant 5: ranges and uniqueness.
func TestInv5Rejects(t *testing.T) {
	ts := fixture.TenantSpec()
	ts.Work.VMID = 21007
	if err := CheckDeclaration(id, parse(t, resources.KindTenant, "aB3xQ9", ts), nil, nil); inv(err) != 5 {
		t.Fatalf("vmid: %v", err)
	}
	ts = fixture.TenantSpec()
	ts.Gateway.EgressAddress = "10.200.1.99/24"
	if err := CheckDeclaration(id, parse(t, resources.KindTenant, "aB3xQ9", ts), nil, nil); inv(err) != 5 {
		t.Fatalf("egress: %v", err)
	}
	tpl := fixture.GatewayTemplateSpec()
	tpl.VMID = 29001
	if err := CheckDeclaration(id, parse(t, resources.KindTemplate, "gw-2026.12.1", tpl), nil, nil); inv(err) != 5 {
		t.Fatalf("template vmid: %v", err)
	}
	other := fixture.TenantSpec()
	p := parse(t, resources.KindTenant, "aB3xQ9", fixture.TenantSpec())
	if err := CheckDeclaration(id, p, nil, []Peer{{Name: "Zz9yX8", Spec: &other}}); code(err) != resources.CodeUniquenessConflict {
		t.Fatalf("unique: %v", err)
	}
}

// Invariant 6: proxy must be public.
func TestInv6Rejects(t *testing.T) {
	for _, a := range []string{"10.1.2.3", "127.0.0.1", "203.0.113.70", "10.200.1.5", "192.168.1.1"} {
		ts := fixture.TenantSpec()
		ts.Gateway.Proxy.Address = a
		p, err := resources.ParseEnvelope(fixture.EnvelopeBytes(fixture.Envelope(resources.KindTenant, "aB3xQ9", 1, ts)))
		if err != nil {
			continue // rejected even earlier by validation
		}
		if err := CheckDeclaration(id, p, nil, nil); inv(err) != 6 {
			t.Fatalf("%s: %v", a, err)
		}
	}
}

// Invariant 10: policy maxima.
func TestInv10Rejects(t *testing.T) {
	if err := Inv10Policies(resources.PoliciesSpec{RetryBudget: 21, DeleteQuotaPerHour: 3}); inv(err) != 10 {
		t.Fatal(err)
	}
	if err := Inv10Policies(resources.PoliciesSpec{RetryBudget: 8, DeleteQuotaPerHour: 11}); inv(err) != 10 {
		t.Fatal(err)
	}
}

// Invariant 13: unknown controller and stale epoch.
func TestInv13Rejects(t *testing.T) {
	reg := Controller{ID: "ctl-1", MaxEpoch: 3}
	if err := Inv13Controller(reg, "ctl-2", 3, false); code(err) != resources.CodeUnknownController {
		t.Fatal(err)
	}
	if err := Inv13Controller(reg, "ctl-1", 2, true); code(err) != resources.CodeStaleController {
		t.Fatal(err)
	}
	if err := Inv13Controller(reg, "ctl-1", 2, false); err != nil {
		t.Fatal("reads with an older epoch are allowed", err)
	}
}

// Invariant 1: rule set must keep 9443 and 8006 (and 22 when open).
func TestInv1Rejects(t *testing.T) {
	if err := Inv1FirewallRules(false, []int{9443}); inv(err) != 1 {
		t.Fatal(err)
	}
	if err := Inv1FirewallRules(true, []int{9443, 8006}); inv(err) != 1 {
		t.Fatal(err)
	}
	if err := Inv1FirewallRules(true, []int{9443, 8006, 22}); err != nil {
		t.Fatal(err)
	}
}

// Invariant 1 (06 M3 底线): an extra rule narrowing or touching 9443 is
// refused, whatever its form.
func TestInv1RejectsProtectedPorts(t *testing.T) {
	for _, r := range []resources.FirewallRule{
		{Iface: "vmbr0", Proto: "tcp", Source: "203.0.113.7/32", Dport: 9443, Comment: "narrow"},
		{Iface: "vmbr0", Proto: "tcp", Dport: 8006, Comment: "web"},
		{Iface: "vmbr0", Proto: "udp", Sport: 22, Comment: "ssh"},
	} {
		hc := fixture.HostConfigSpec()
		hc.Firewall.ExtraRules = append(hc.Firewall.ExtraRules, r)
		_, err := resources.ParseEnvelope(fixtureBytes(resources.KindHostConfig, "pve01", hc))
		if code(err) != resources.CodeInvariantViolation || inv(err) != 1 {
			t.Fatalf("%+v: got %v", r, err)
		}
	}
	// The base rule set itself always satisfies invariant 1.
	hc := fixture.HostConfigSpec()
	if err := Inv1HostFirewall(&hc); err != nil {
		t.Fatal(err)
	}
	if err := Inv1FirewallRules(true, []int{9443, 8006}); err == nil {
		t.Fatal("missing 22 accepted")
	}
}

// Invariant 7: a data disk pointing at the system disk is refused on receipt.
func TestInv7RejectsSystemDisk(t *testing.T) {
	hc := fixture.HostConfigSpec()
	local := id
	local.SystemDisks = []string{hc.Storage.DataDisks[0].DeviceByID}
	p := parse(t, resources.KindHostConfig, "pve01", hc)
	if err := CheckDeclaration(local, p, nil, nil); code(err) != resources.CodeInvariantViolation || inv(err) != 7 {
		t.Fatalf("got %v", err)
	}
	if err := CheckDeclaration(id, p, nil, nil); err != nil {
		t.Fatalf("other disks: %v", err)
	}
}

// Invariant 8: deletion needs ownership evidence and Absent or an older
// incarnation.
func TestInv8Delete(t *testing.T) {
	for name, tc := range map[string]struct {
		t  DeleteTarget
		ok bool
	}{
		"absent, owned":               {DeleteTarget{What: "VM 12007", Evidence: true, Absent: true}, true},
		"absent, not owned":           {DeleteTarget{What: "VM 12007", Absent: true}, false},
		"older incarnation":           {DeleteTarget{What: "VM 12007", Evidence: true, ObjectIncarnation: 1, SpecIncarnation: 2}, true},
		"older, not owned":            {DeleteTarget{What: "VM 12007", ObjectIncarnation: 1, SpecIncarnation: 2}, false},
		"current incarnation":         {DeleteTarget{What: "VM 12007", Evidence: true, ObjectIncarnation: 2, SpecIncarnation: 2}, false},
		"newer incarnation":           {DeleteTarget{What: "VM 12007", Evidence: true, ObjectIncarnation: 3, SpecIncarnation: 2}, false},
		"present without incarnation": {DeleteTarget{What: "VNet tnaB3xQ9", Evidence: true}, false},
	} {
		err := Inv8Delete(tc.t)
		if tc.ok != (err == nil) || (!tc.ok && inv(err) != 8) {
			t.Fatalf("%s: got %v", name, err)
		}
	}
}

// Invariant 9: pending host or foreign SDN changes, and a broken uplink.
func TestInv9(t *testing.T) {
	if inv(Inv9SDNApply(true, false)) != 9 || inv(Inv9SDNApply(false, true)) != 9 || Inv9SDNApply(false, false) != nil {
		t.Fatal("pending checks")
	}
	if err := Inv9Uplink(id, []string{"203.0.113.121/26"}, "vmbr0"); err != nil {
		t.Fatal(err)
	}
	if inv(Inv9Uplink(id, []string{"10.0.0.1/24"}, "vmbr0")) != 9 || inv(Inv9Uplink(id, []string{"203.0.113.121/26"}, "eno1")) != 9 {
		t.Fatal("uplink checks")
	}
}

func fixtureBytes(kind, name string, spec any) []byte {
	return fixture.EnvelopeBytes(fixture.Envelope(kind, name, 1, spec))
}

// Invariant 12: hard timeout, output limit, input limit, delivered work VMs.
func TestInv12GuestCall(t *testing.T) {
	ok := func(kind string) error {
		return Inv12GuestCall(kind, resources.GuestCallTimeout(kind), GuestOutputLimit, 100, false, false)
	}
	if ok(resources.GuestCallGWApply) != nil || ok("unlisted") != nil || ok(resources.GuestCallWorkInstallStart) != nil || ok(resources.GuestCallWorkInstallStatus) != nil {
		t.Fatal("valid calls refused")
	}
	for name, err := range map[string]error{
		"no timeout":      Inv12GuestCall(resources.GuestCallGWStatus, 0, GuestOutputLimit, 0, false, false),
		"timeout too big": Inv12GuestCall(resources.GuestCallGWStatus, 16*time.Second, GuestOutputLimit, 0, false, false),
		"no limit":        Inv12GuestCall(resources.GuestCallGWApply, time.Second, 0, 0, false, false),
		"limit too big":   Inv12GuestCall(resources.GuestCallGWApply, time.Second, GuestOutputLimit+1, 0, false, false),
		"input too big":   Inv12GuestCall(resources.GuestCallGWApply, time.Second, GuestOutputLimit, GuestInputLimit+1, false, false),
		"delivered work":  Inv12GuestCall(resources.GuestCallWorkProbe, time.Second, GuestOutputLimit, 0, true, false),
		"delivered other": Inv12GuestCall(resources.GuestCallCloudInitWait, time.Second, GuestOutputLimit, 0, true, true),
		// The install calls (04 §7.3a) never go into a delivered work VM,
		// even asked for explicitly.
		"delivered install start":           Inv12GuestCall(resources.GuestCallWorkInstallStart, time.Second, GuestOutputLimit, 0, true, false),
		"delivered install status":          Inv12GuestCall(resources.GuestCallWorkInstallStatus, time.Second, GuestOutputLimit, 0, true, false),
		"delivered install start explicit":  Inv12GuestCall(resources.GuestCallWorkInstallStart, time.Second, GuestOutputLimit, 0, true, true),
		"delivered install status explicit": Inv12GuestCall(resources.GuestCallWorkInstallStatus, time.Second, GuestOutputLimit, 0, true, true),
		"install start timeout too big":     Inv12GuestCall(resources.GuestCallWorkInstallStart, 31*time.Second, GuestOutputLimit, 0, false, false),
		"install status timeout too big":    Inv12GuestCall(resources.GuestCallWorkInstallStatus, 16*time.Second, GuestOutputLimit, 0, false, false),
	} {
		if inv(err) != 12 {
			t.Fatalf("%s: got %v", name, err)
		}
	}
	if Inv12GuestCall(resources.GuestCallWorkProbe, time.Second, GuestOutputLimit, 0, true, true) != nil {
		t.Fatal("explicit Verify includeWork refused")
	}
}

// Invariant 11: a host action too soon after the last one, or while
// anything is in flight, is refused.
func TestInv11Rejects(t *testing.T) {
	cases := []struct {
		kind  string
		since time.Duration
		busy  HostBusy
	}{
		{resources.ActionReboot, 29 * time.Minute, HostBusy{}},
		{resources.ActionUpgradePackages, 59 * time.Minute, HostBusy{}},
		{resources.ActionReboot, -1, HostBusy{Tenants: []string{"aB3xQ9"}}},
		{resources.ActionReboot, -1, HostBusy{Templates: []string{"gw-2026.12.1"}}},
		{resources.ActionUpgradePackages, -1, HostBusy{FirewallTx: "tx1"}},
		{resources.ActionUpgradePackages, -1, HostBusy{OtherAction: "Reboot"}},
	}
	for _, c := range cases {
		if err := Inv11HostAction(c.kind, c.since, c.busy); inv(err) != 11 || code(err) != resources.CodeInvariantViolation {
			t.Fatalf("%+v: %v", c, err)
		}
	}
	for _, ok := range []struct {
		kind  string
		since time.Duration
	}{{resources.ActionReboot, -1}, {resources.ActionReboot, 30 * time.Minute}, {resources.ActionUpgradePackages, time.Hour}} {
		if err := Inv11HostAction(ok.kind, ok.since, HostBusy{}); err != nil {
			t.Fatalf("%+v: %v", ok, err)
		}
	}
}

// ---------- Invariant 14: the platform access point ----------

func apParse(t *testing.T, s resources.AccessPointSpec) *resources.Parsed {
	t.Helper()
	return parse(t, resources.KindAccessPoint, fixture.AccessPointName, s)
}

func TestInv14FixturePasses(t *testing.T) {
	if err := CheckDeclaration(id, apParse(t, fixture.AccessPointSpec()), nil, nil); err != nil {
		t.Fatal(err)
	}
	ts := fixture.TenantSpec()
	if err := Inv14Account(id, ptr(fixture.AccessPointSpec()), Peer{Name: fixture.TenantID, Spec: &ts}, goodWrite()); err != nil {
		t.Fatal(err)
	}
	if err := Inv14Forward(id, ptr(fixture.AccessPointSpec()), goodForward()); err != nil {
		t.Fatal(err)
	}
	if err := Inv14NATHook("nat", "PREROUTING", "CLAUDAM-AP"); err != nil {
		t.Fatal(err)
	}
	if err := Inv14APFirewall(id, "DROP", goodAPFirewall()); err != nil {
		t.Fatal(err)
	}
}

func ptr[T any](v T) *T { return &v }

// VMID and address: only this host's access point. A declaration for host
// 2 is valid on its own and must be refused on host 1.
func TestInv14RejectsOtherHost(t *testing.T) {
	s := fixture.AccessPointSpec()
	s.VMID, s.Address = 20100, "10.221.2.2/24"
	if err := CheckDeclaration(id, apParse(t, s), nil, nil); inv(err) != 14 || code(err) != resources.CodeInvariantViolation {
		t.Fatalf("host 2 access point: %v", err)
	}
	// Each field alone, past validation.
	s = fixture.AccessPointSpec()
	s.VMID = 20100
	if err := Inv14AccessPoint(id, &s); inv(err) != 14 {
		t.Fatalf("vmid: %v", err)
	}
	s = fixture.AccessPointSpec()
	s.Address = "10.221.1.3/24"
	if err := Inv14AccessPoint(id, &s); inv(err) != 14 {
		t.Fatalf("address: %v", err)
	}
}

// The external range: within 1024–32767, none of the reserved ports.
func TestInv14RejectsPortRange(t *testing.T) {
	for _, b := range []int{0, 1000, 2100, 7900, 9300, 32600, 40000} {
		s := fixture.AccessPointSpec()
		s.Exposure.BasePort = b
		if _, err := resources.ParseEnvelope(fixture.EnvelopeBytes(fixture.Envelope(resources.KindAccessPoint, fixture.AccessPointName, 1, s))); inv(err) != 14 {
			t.Errorf("basePort %d on receipt: %v", b, err)
		}
		if err := Inv14AccessPoint(id, &s); inv(err) != 14 {
			t.Errorf("basePort %d: %v", b, err)
		}
		if err := Inv14Forward(id, &s, goodForward()); inv(err) != 14 {
			t.Errorf("basePort %d forward: %v", b, err)
		}
	}
}

// At most one account per group; keys only the group's own.
func TestInv14RejectsAccounts(t *testing.T) {
	s := fixture.AccessPointSpec()
	s.Accounts = append(s.Accounts, fixture.AccessAccount())
	if err := Inv14AccessPoint(id, &s); inv(err) != 14 {
		t.Fatalf("two accounts: %v", err)
	}
	for _, f := range []func(a *resources.AccessAccount){
		func(a *resources.AccessAccount) { a.PlatformKey.Name = "platkey-Zz9yX8" },
		func(a *resources.AccessAccount) { a.HostKey.Name = "aphost-Zz9yX8" },
		func(a *resources.AccessAccount) { a.HostKey.Name = "platkey-aB3xQ9" },
		func(a *resources.AccessAccount) { a.PlatformKey.Name = "proxy-aB3xQ9" },
	} {
		s := fixture.AccessPointSpec()
		f(&s.Accounts[0])
		if err := Inv14AccessPoint(id, &s); inv(err) != 14 {
			t.Errorf("%+v: %v", s.Accounts[0], err)
		}
		if _, err := resources.ParseEnvelope(fixture.EnvelopeBytes(fixture.Envelope(resources.KindAccessPoint, fixture.AccessPointName, 1, s))); inv(err) != 14 {
			t.Errorf("on receipt %+v: %v", s.Accounts[0], err)
		}
	}
}

// One access point not yet purged per host.
func TestInv14RejectsSecondAccessPoint(t *testing.T) {
	other := fixture.AccessPointSpec()
	other.State = resources.StateAbsent
	peers := []Peer{{Name: "ap-1", AccessPoint: &other}}
	p := parse(t, resources.KindAccessPoint, "ap-2", fixture.AccessPointSpec())
	if err := CheckDeclaration(id, p, nil, peers); code(err) != resources.CodeUniquenessConflict || inv(err) != 14 {
		t.Fatalf("second access point: %v", err)
	}
	// The same name again is an update, not a second one.
	p = parse(t, resources.KindAccessPoint, "ap-1", fixture.AccessPointSpec())
	if err := CheckDeclaration(id, p, nil, peers); err != nil {
		t.Fatal(err)
	}
	// Tenants are not access points.
	ts := fixture.TenantSpec()
	p = parse(t, resources.KindAccessPoint, "ap-2", fixture.AccessPointSpec())
	if err := CheckDeclaration(id, p, nil, []Peer{{Name: fixture.TenantID, Spec: &ts}}); err != nil {
		t.Fatal(err)
	}
}

func goodForward() APForward {
	return APForward{Table: "nat", Chain: "CLAUDAM-AP", InIface: "vmbr0", Dest: "203.0.113.121/32", Proto: "tcp",
		DPort: "20001:20240", ToDestination: "10.221.1.2"}
}

// The forward: only the WAN bridge, the public address and the range; to
// the access point's address with the port unchanged; only in CLAUDAM-AP.
func TestInv14RejectsForward(t *testing.T) {
	ap := fixture.AccessPointSpec()
	for name, f := range map[string]func(f *APForward){
		"filter table":      func(f *APForward) { f.Table = "filter" },
		"raw table":         func(f *APForward) { f.Table = "raw" },
		"prerouting chain":  func(f *APForward) { f.Chain = "PREROUTING" },
		"sdn chain":         func(f *APForward) { f.Chain = "POSTROUTING" },
		"any interface":     func(f *APForward) { f.InIface = "" },
		"second nic":        func(f *APForward) { f.InIface = "enp3s0f1" },
		"plat":              func(f *APForward) { f.InIface = "plat" },
		"any destination":   func(f *APForward) { f.Dest = "" },
		"bare address":      func(f *APForward) { f.Dest = "203.0.113.121" },
		"wider destination": func(f *APForward) { f.Dest = "203.0.113.64/26" },
		"udp":               func(f *APForward) { f.Proto = "udp" },
		"all ports":         func(f *APForward) { f.DPort = "" },
		"ssh":               func(f *APForward) { f.DPort = "22" },
		"wider range":       func(f *APForward) { f.DPort = "20000:20240" },
		"other range":       func(f *APForward) { f.DPort = "21001:21240" },
		"port rewrite":      func(f *APForward) { f.ToDestination = "10.221.1.2:22" },
		"gateway target":    func(f *APForward) { f.ToDestination = "10.200.1.17" },
		"other host":        func(f *APForward) { f.ToDestination = "10.221.2.2" },
		"with prefix":       func(f *APForward) { f.ToDestination = "10.221.1.2/24" },
	} {
		fw := goodForward()
		f(&fw)
		if err := Inv14Forward(id, &ap, fw); inv(err) != 14 {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A new basePort moves the allowed range with it.
	ap.Exposure.BasePort = 21000
	fw := goodForward()
	fw.DPort = "21001:21240"
	if err := Inv14Forward(id, &ap, fw); err != nil {
		t.Fatal(err)
	}
}

// Outside CLAUDAM-AP only the PREROUTING hook.
func TestInv14RejectsNATHook(t *testing.T) {
	for _, c := range [][3]string{
		{"nat", "POSTROUTING", "CLAUDAM-AP"},
		{"nat", "PREROUTING", "DNAT"},
		{"nat", "PREROUTING", "MASQUERADE"},
		{"filter", "INPUT", "CLAUDAM-AP"},
		{"raw", "PREROUTING", "CLAUDAM-AP"},
	} {
		if err := Inv14NATHook(c[0], c[1], c[2]); inv(err) != 14 {
			t.Errorf("%v: %v", c, err)
		}
	}
}

func goodWrite() APAccountWrite {
	a := fixture.AccessAccount()
	return APAccountWrite{Tenant: fixture.TenantID, Port: 20007, RelayAddress: "10.200.1.17", RelayPort: 2222,
		PlatformKey: a.PlatformKey, HostKey: a.HostKey}
}

// An account: basePort + its own slot; relay only from its own Tenant;
// only its own keys as declared.
func TestInv14RejectsAccountWrite(t *testing.T) {
	ap := fixture.AccessPointSpec()
	ts := fixture.TenantSpec()
	self := Peer{Name: fixture.TenantID, Spec: &ts}
	for name, f := range map[string]func(w *APAccountWrite){
		"other slot's port":    func(w *APAccountWrite) { w.Port = 20008 },
		"base port":            func(w *APAccountWrite) { w.Port = 20000 },
		"ssh port":             func(w *APAccountWrite) { w.Port = 22 },
		"other gateway":        func(w *APAccountWrite) { w.RelayAddress = "10.200.1.18" },
		"work vm":              func(w *APAccountWrite) { w.RelayAddress = "10.210.0.2" },
		"outside":              func(w *APAccountWrite) { w.RelayAddress = "1.1.1.1" },
		"relay port":           func(w *APAccountWrite) { w.RelayPort = 22 },
		"other platform key":   func(w *APAccountWrite) { w.PlatformKey.Name = "platkey-Zz9yX8" },
		"other host key":       func(w *APAccountWrite) { w.HostKey.Name = "aphost-Zz9yX8" },
		"undeclared version":   func(w *APAccountWrite) { w.HostKey.Version = 2 },
		"other tenant's write": func(w *APAccountWrite) { w.Tenant = "Zz9yX8" },
	} {
		w := goodWrite()
		f(&w)
		if err := Inv14Account(id, &ap, self, w); inv(err) != 14 {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The Tenant must be the account's own.
	other := fixture.TenantSpec()
	other.Slot, other.Gateway.EgressAddress = 8, "10.200.1.18/24"
	if err := Inv14Account(id, &ap, Peer{Name: "Zz9yX8", Spec: &other}, goodWrite()); inv(err) != 14 {
		t.Fatalf("another group's Tenant: %v", err)
	}
	if err := Inv14Account(id, &ap, Peer{Name: fixture.TenantID}, goodWrite()); inv(err) != 14 {
		t.Fatalf("no Tenant: %v", err)
	}
	// A Tenant whose egress address is not its slot's is not trusted.
	bad := fixture.TenantSpec()
	bad.Gateway.EgressAddress = "10.200.1.99/24"
	w := goodWrite()
	w.RelayAddress = "10.200.1.99"
	if err := Inv14Account(id, &ap, Peer{Name: fixture.TenantID, Spec: &bad}, w); inv(err) != 14 {
		t.Fatalf("egress off its slot: %v", err)
	}
	// Not declared at all.
	ap.Accounts = nil
	if err := Inv14Account(id, &ap, self, goodWrite()); inv(err) != 14 {
		t.Fatalf("undeclared account: %v", err)
	}
	// The port follows basePort.
	ap = fixture.AccessPointSpec()
	ap.Exposure.BasePort = 21000
	w = goodWrite()
	w.Port = 21007
	if err := Inv14Account(id, &ap, self, w); err != nil {
		t.Fatal(err)
	}
}

func goodAPFirewall() []APFirewallRule {
	return []APFirewallRule{
		{Type: "in", Action: "ACCEPT", Proto: "tcp", DPort: "20001:20240", Enable: true},
		{Type: "out", Action: "ACCEPT", Proto: "tcp", Dest: "10.200.1.0/24", DPort: "2222", Enable: true},
	}
}

// The VM firewall lets out only tcp to this host's gwout on the relay port.
func TestInv14RejectsAPFirewall(t *testing.T) {
	for name, extra := range map[string]APFirewallRule{
		"anywhere":       {Type: "out", Action: "ACCEPT", Enable: true},
		"dns":            {Type: "out", Action: "ACCEPT", Proto: "udp", DPort: "53", Enable: true},
		"udp relay":      {Type: "out", Action: "ACCEPT", Proto: "udp", Dest: "10.200.1.0/24", DPort: "2222", Enable: true},
		"gwout ssh":      {Type: "out", Action: "ACCEPT", Proto: "tcp", Dest: "10.200.1.0/24", DPort: "22", Enable: true},
		"gwout any port": {Type: "out", Action: "ACCEPT", Proto: "tcp", Dest: "10.200.1.0/24", Enable: true},
		"other gwout":    {Type: "out", Action: "ACCEPT", Proto: "tcp", Dest: "10.200.2.0/24", DPort: "2222", Enable: true},
		"wider dest":     {Type: "out", Action: "ACCEPT", Proto: "tcp", Dest: "10.200.0.0/16", DPort: "2222", Enable: true},
		"host":           {Type: "out", Action: "ACCEPT", Proto: "tcp", Dest: "10.221.1.1", DPort: "8006", Enable: true},
		"group":          {Type: "group", Action: "anything", Enable: true},
		"odd action":     {Type: "out", Action: "accept", Proto: "tcp", Dest: "1.1.1.1", Enable: true},
	} {
		if err := Inv14APFirewall(id, "DROP", append(goodAPFirewall(), extra)); inv(err) != 14 {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := Inv14APFirewall(id, "ACCEPT", goodAPFirewall()); inv(err) != 14 {
		t.Fatal("policy_out ACCEPT accepted")
	}
	// Disabled rules and drops do not let anything out.
	ok := append(goodAPFirewall(),
		APFirewallRule{Type: "out", Action: "ACCEPT", Enable: false},
		APFirewallRule{Type: "out", Action: "DROP", Proto: "tcp", Dest: "0.0.0.0/0", Enable: true})
	if err := Inv14APFirewall(id, "DROP", ok); err != nil {
		t.Fatal(err)
	}
}

// Invariant 4 and the family migration (04 §15.4): the agent takes the
// generation moving a cc HostConfig to the claudam family, and nothing
// else that touches sdn: moving back, or a migration carrying an
// immutable change, is rejected.
func TestInv4FamilyMigration(t *testing.T) {
	old := fixture.LegacyHostConfigSpec()
	prev := parse(t, resources.KindHostConfig, "pve01", old)
	if err := CheckDeclaration(id, parse(t, resources.KindHostConfig, "pve01", old.InFamily(core.Claudam)), prev.Spec, nil); err != nil {
		t.Fatalf("migration rejected: %v", err)
	}
	back := parse(t, resources.KindHostConfig, "pve01", old.InFamily(core.Claudam))
	if err := CheckDeclaration(id, prev, back.Spec, nil); code(err) != resources.CodeImmutableFieldChanged {
		t.Fatalf("back to cc: %v", err)
	}
	moved := old.InFamily(core.Claudam)
	v := *moved.SDN.VNets.Plat
	v.IsolatePorts = !v.IsolatePorts
	moved.SDN.VNets.Plat = &v
	if err := CheckDeclaration(id, parse(t, resources.KindHostConfig, "pve01", moved), prev.Spec, nil); code(err) != resources.CodeImmutableFieldChanged {
		t.Fatalf("migration with another sdn change: %v", err)
	}
}

// Invariant 15 on receipt: a declaration that opens a port it may not is
// rejected although no control plane checked it.
func TestInv15RejectsPorts(t *testing.T) {
	for name, ports := range map[string][]int{
		"below 1024":   {1023},
		"zero":         {0},
		"negative":     {-1},
		"above 65535":  {65536},
		"self test":    {1080},
		"relay":        {2222},
		"dns":          {5353},
		"redirect":     {7890},
		"tproxy":       {7891},
		"second is no": {3456, 7890},
		"twice":        {3456, 3456},
		"nine":         {3001, 3002, 3003, 3004, 3005, 3006, 3007, 3008, 3009},
	} {
		ts := fixture.TenantSpec()
		ts.Gateway.Services = &resources.TenantServicesSpec{Ports: ports}
		_, err := resources.ParseEnvelope(fixture.EnvelopeBytes(fixture.Envelope(resources.KindTenant, "aB3xQ9", 1, ts)))
		if code(err) != resources.CodeInvariantViolation || inv(err) != 15 {
			t.Errorf("%s: parse: %v", name, err)
		}
		if err := Inv15ServicePorts(ports); inv(err) != 15 {
			t.Errorf("%s: check: %v", name, err)
		}
		// The check on receipt does not rest on the parser having run.
		good := parse(t, resources.KindTenant, "aB3xQ9", fixture.TenantSpec())
		good.Tenant.Gateway.Services = ts.Gateway.Services
		if err := CheckDeclaration(id, good, nil, nil); inv(err) != 15 {
			t.Errorf("%s: receipt: %v", name, err)
		}
	}
	ts := fixture.TenantSpec()
	ts.Gateway.Services = &resources.TenantServicesSpec{Ports: []int{1024, 3456, 7892, 65535}}
	if err := CheckDeclaration(id, parse(t, resources.KindTenant, "aB3xQ9", ts), nil, nil); err != nil {
		t.Fatal(err)
	}
}

func goodGatewayFirewall() []GatewayFirewallRule {
	return []GatewayFirewallRule{
		{Type: "out", Action: "ACCEPT", Iface: "net0", Proto: "tcp", DPort: "443", Enable: true},
		{Type: "in", Action: "ACCEPT", Iface: "net0", Proto: "tcp", Source: "10.221.1.2", DPort: "2222", Enable: true},
		{Type: "in", Action: "ACCEPT", Iface: "net0", Proto: "tcp", Source: "10.200.1.1", DPort: "3456,8080", Enable: true},
	}
}

// Invariant 15 on writing: the gateway's VM firewall lets in nothing but
// the relay port and, from this host only, the ports the tenant opened.
func TestInv15RejectsGatewayFirewall(t *testing.T) {
	ts := fixture.TenantSpec()
	ts.Gateway.Services = &resources.TenantServicesSpec{Ports: []int{3456, 8080}}
	if err := Inv15GatewayFirewall(id, &ts, "DROP", goodGatewayFirewall()); err != nil {
		t.Fatal(err)
	}
	in := func(r GatewayFirewallRule) GatewayFirewallRule {
		r.Type, r.Enable = "in", true
		return r
	}
	for name, extra := range map[string]GatewayFirewallRule{
		"any source":      in(GatewayFirewallRule{Action: "ACCEPT", Iface: "net0", Proto: "tcp", DPort: "3456,8080"}),
		"whole gwout":     in(GatewayFirewallRule{Action: "ACCEPT", Iface: "net0", Proto: "tcp", Source: "10.200.1.0/24", DPort: "3456,8080"}),
		"another gateway": in(GatewayFirewallRule{Action: "ACCEPT", Iface: "net0", Proto: "tcp", Source: "10.200.1.18", DPort: "3456,8080"}),
		"another host":    in(GatewayFirewallRule{Action: "ACCEPT", Iface: "net0", Proto: "tcp", Source: "10.200.2.1", DPort: "3456,8080"}),
		"port not open":   in(GatewayFirewallRule{Action: "ACCEPT", Iface: "net0", Proto: "tcp", Source: "10.200.1.1", DPort: "3456,8080,9000"}),
		"every port":      in(GatewayFirewallRule{Action: "ACCEPT", Iface: "net0", Proto: "tcp", Source: "10.200.1.1"}),
		"udp":             in(GatewayFirewallRule{Action: "ACCEPT", Iface: "net0", Proto: "udp", Source: "10.200.1.1", DPort: "3456,8080"}),
		"tenant side":     in(GatewayFirewallRule{Action: "ACCEPT", Iface: "net1", Proto: "tcp", Source: "10.200.1.1", DPort: "3456,8080"}),
		"relay from host": in(GatewayFirewallRule{Action: "ACCEPT", Iface: "net0", Proto: "tcp", Source: "10.200.1.1", DPort: "2222"}),
		"odd action":      in(GatewayFirewallRule{Action: "accept", Iface: "net0", Proto: "tcp", Source: "1.1.1.1"}),
		"security group":  {Type: "group", Action: "anything", Enable: true},
	} {
		if err := Inv15GatewayFirewall(id, &ts, "DROP", append(goodGatewayFirewall(), extra)); inv(err) != 15 {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := Inv15GatewayFirewall(id, &ts, "ACCEPT", goodGatewayFirewall()); inv(err) != 15 {
		t.Fatalf("policy_in ACCEPT accepted: %v", err)
	}
	// The rule left behind once every port is closed is a violation too.
	none := fixture.TenantSpec()
	if err := Inv15GatewayFirewall(id, &none, "DROP", goodGatewayFirewall()); inv(err) != 15 {
		t.Fatalf("rule without ports: %v", err)
	}
	// A disabled rule lets nothing in.
	off := append(goodGatewayFirewall(), GatewayFirewallRule{Type: "in", Action: "ACCEPT", Enable: false})
	if err := Inv15GatewayFirewall(id, &ts, "DROP", off); err != nil {
		t.Fatal(err)
	}
}
