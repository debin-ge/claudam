package core

import (
	"net/netip"
	"slices"
	"strings"
	"testing"
)

func TestIDAlphabet(t *testing.T) {
	if len(IDAlphabet) != 56 {
		t.Fatalf("alphabet has %d chars, want 56", len(IDAlphabet))
	}
	for _, c := range "0Oo1lI" {
		if strings.ContainsRune(IDAlphabet, c) {
			t.Fatalf("alphabet contains confusable %q", c)
		}
	}
	seen := map[rune]bool{}
	for _, c := range IDAlphabet {
		if seen[c] {
			t.Fatalf("duplicate %q", c)
		}
		seen[c] = true
	}
	for i := 0; i < 1000; i++ {
		id, err := NewTenantID()
		if err != nil || !ValidTenantID(id) {
			t.Fatalf("bad id %q %v", id, err)
		}
		if len(TenantVNet(id)) != 8 {
			t.Fatalf("vnet name %q not 8 chars", TenantVNet(id))
		}
	}
	if ValidTenantID("aB3xQ0") || ValidTenantID("aB3xQ") {
		t.Fatal("invalid id accepted")
	}
}

func TestIDUniqueCaseInsensitive(t *testing.T) {
	taken := map[string]bool{}
	for i := 0; i < 200; i++ {
		id, err := NewIDUnique(func(k string) (bool, error) { return taken[k], nil })
		if err != nil {
			t.Fatal(err)
		}
		if taken[IDKey(id)] {
			t.Fatalf("duplicate key %s", id)
		}
		taken[IDKey(id)] = true
	}
	if IDKey("aB3xQ9") != IDKey("Ab3XQ9") {
		t.Fatal("IDKey must be case-insensitive")
	}
}

func TestAddressingExample(t *testing.T) {
	// 07 §3.3: host 1, slot 7.
	cases := map[string]any{
		"work":     WorkVMID(1, 7) == 11007,
		"gw":       GatewayVMID(1, 7) == 12007,
		"platform": PlatformVMID(1) == 10100,
		"egress":   EgressAddress(1, 7) == "10.200.1.17/24",
		"gwout":    GwoutSubnet(1) == "10.200.1.0/24",
		"plat":     PlatSubnet(1) == "10.221.1.0/24",
		"pfaddr":   PlatformAddress(1) == "10.221.1.2",
		"build":    BuildAddress(1, 9) == "10.200.1.9/24",
	}
	for k, ok := range cases {
		if ok != true {
			t.Errorf("%s mismatch", k)
		}
	}
	lo, hi := TemplateVMIDRange(1)
	if lo != 19000 || hi != 19099 {
		t.Fatalf("template range %d-%d", lo, hi)
	}
	if r, s := ClassifyVMID(1, 12007); r != VMIDGateway || s != 7 {
		t.Fatal("classify gw")
	}
	if r, _ := ClassifyVMID(1, 100); r != VMIDOutside {
		t.Fatal("classify outside")
	}
	if Claudam.WorkVMName("aB3xQ9") != "claudam-work-aB3xQ9" || Claudam.GatewayVMName("aB3xQ9") != "claudam-gw-aB3xQ9" || TenantVNet("aB3xQ9") != "tnaB3xQ9" {
		t.Fatal("names")
	}
}

func TestProxyAddress(t *testing.T) {
	hostNet := netip.MustParsePrefix("203.0.113.64/26")
	good := []string{"1.2.3.161", "8.8.8.8"}
	bad := []string{"10.0.0.1", "192.168.1.1", "127.0.0.1", "172.16.5.5", "100.64.0.1", "203.0.113.121",
		"224.0.0.1", "255.255.255.255", "0.0.0.0", "::1", "2001:db8::1", "example.com", "169.254.1.1"}
	for _, a := range good {
		if err := CheckProxyAddress(a, 1, hostNet); err != nil {
			t.Errorf("%s rejected: %v", a, err)
		}
	}
	for _, a := range bad {
		if err := CheckProxyAddress(a, 1, hostNet); err == nil {
			t.Errorf("%s accepted", a)
		}
	}
}

func TestMarker(t *testing.T) {
	s := Claudam.TenantVMMarker("aB3xQ9", MarkerRoleWork, 1)
	if s != "claudam:tenant=aB3xQ9;role=work;inc=1" {
		t.Fatal(s)
	}
	m, ok := ParseMarker(s + ";extra=1")
	if !ok || m.Tenant != "aB3xQ9" || m.Role != "work" || m.Incarnation != 1 {
		t.Fatalf("%+v", m)
	}
	if m.Delivered != 0 {
		t.Fatalf("undelivered marker %+v", m)
	}
	d := Claudam.DeliveredWorkMarker("aB3xQ9", 2)
	if d != "claudam:tenant=aB3xQ9;role=work;inc=2;delivered=2" {
		t.Fatal(d)
	}
	if m, ok := ParseMarker(d); !ok || m.Incarnation != 2 || m.Delivered != 2 {
		t.Fatalf("delivered marker %+v", m)
	}
	if m2, _ := ParseMarker("claudam:tenant=ab3xq9;role=work;inc=1"); m2.Tenant == "aB3xQ9" {
		t.Fatal("marker ids must compare case-sensitively")
	}
	for _, bad := range []string{"tenant=aB3xQ9", "", "claudam:role=gw", "claudam:tenant=x;inc=notnum", "claudam:tenant=x;role=work;inc=1;delivered=yes"} {
		if _, ok := ParseMarker(bad); ok {
			t.Errorf("%q parsed", bad)
		}
	}
	if m, ok := ParseMarker("claudam:platform"); !ok || !m.Platform {
		t.Fatal("platform marker")
	}
	if m, ok := ParseMarker(Claudam.TemplateVMMarker("gw-2026.12.1", "gw")); !ok || m.Template != "gw-2026.12.1" {
		t.Fatal("template marker")
	}
	// The access point (04 §14.1).
	ap := Claudam.AccessPointVMMarker(3)
	if ap != "claudam:platform=ap;inc=3" {
		t.Fatal(ap)
	}
	if m, ok := ParseMarker(ap); !ok || !m.Platform || m.Role != MarkerRoleAccess || m.Incarnation != 3 || m.Tenant != "" || m.Template != "" {
		t.Fatalf("access point marker %+v", m)
	}
	if _, ok := ParseMarker("claudam:platform=ap;inc=x"); ok {
		t.Fatal("access point marker with a bad incarnation parsed")
	}
}

// TestCapacityExample reproduces the worked example in 07 §3.5: this host
// fits exactly 8 tenants (CPU and memory are both at the edge).
func TestCapacityExample(t *testing.T) {
	h := HostResources{Threads: 20, MemoryMiB: 64276, StorageGiB: map[string]int64{"local": 433, "data2": 439}}
	p := Policy{CPURatioPercent: 150, MemoryReserveMiB: 4096, MemoryMarginPercent: 10, VMOverheadMiB: 256,
		DiskReserveGiB: map[string]int64{"local": 50, "data2": 5},
		Platform:       VM{Name: "platform", Cores: 4, MemoryMiB: 8192, DiskGiB: map[string]int64{"local": 50}}}
	tenant := func(storage string) []VM {
		return []VM{
			{Name: "gw", Cores: 1, MemoryMiB: 512, DiskGiB: map[string]int64{storage: 2}},
			{Name: "work", Cores: 2, MemoryMiB: 4096, DiskGiB: map[string]int64{storage: 40}},
		}
	}
	var existing []VM
	n := 0
	for i := 0; i < 20; i++ {
		r := Admit(h, p, existing, nil, nil)
		st := PickStorage(r, []string{"local", "data2"})
		req := tenant(st)
		r = Admit(h, p, existing, nil, req)
		if !r.Admitted() {
			sf := r.Shortfalls()
			if len(sf) == 0 || (sf[0] != "cpu" && sf[0] != "memory") {
				t.Fatalf("unexpected shortfall %v", sf)
			}
			break
		}
		existing = append(existing, req...)
		n++
	}
	if n != 8 {
		t.Fatalf("admitted %d tenants, want 8", n)
	}
	r := Admit(h, p, nil, nil, nil)
	if r.CPU.Limit != 30 {
		t.Fatalf("cpu limit %d", r.CPU.Limit)
	}
	if r.Memory.Limit != 64276-4096-6427 {
		t.Fatalf("memory limit %d", r.Memory.Limit)
	}
	// A larger actual platform VM counts at its actual size.
	big := VM{Cores: 6, MemoryMiB: 4096, DiskGiB: map[string]int64{"local": 60}}
	r = Admit(h, p, nil, &big, nil)
	if r.CPU.Used != 6 || r.Memory.Used != 8192+256 || r.Storage["local"].Used != 60 {
		t.Fatalf("platform max: %+v", r)
	}
}

// The cc naming family of hosts set up before the rename (08 rule 3.5):
// the names written there are exactly the old ones, and markers of both
// families parse.
func TestLegacyNames(t *testing.T) {
	n := CC
	got := []string{n.Zone(), n.PlatVNet(), n.PoolWork(), n.PoolGateway(), n.PoolTemplate(), n.WorkVMName("aB3xQ9"),
		n.GatewayVMName("aB3xQ9"), n.AccessVMName(), n.TemplateVMName("gw-2026.12.1"), n.TenantVMMarker("aB3xQ9", MarkerRoleGateway, 2),
		n.DeliveredWorkMarker("aB3xQ9", 1), n.AccessPointVMMarker(3), n.TemplateVMMarker("ap-2026.12.1", MarkerRoleAccess),
		n.TenantVNetMarker("aB3xQ9"), n.AccessNATChain(), n.AccessNATHookComment(), n.AccessNATRuleComment(), n.Mark("base agent")}
	want := []string{"cczone", "ccplat", "cc-work", "cc-gw", "cc-tpl", "cc-work-aB3xQ9",
		"cc-gw-aB3xQ9", "cc-ap", "cc-tpl-gw-2026-12-1", "cc:tenant=aB3xQ9;role=gw;inc=2",
		"cc:tenant=aB3xQ9;role=work;inc=1;delivered=1", "cc:platform=ap;inc=3", "cc:template=ap-2026.12.1;role=ap",
		"cc:tenant=aB3xQ9", "CC-AP", "cc:ap", "cc:ap-dnat", "cc:base agent"}
	if !slices.Equal(got, want) {
		t.Fatalf("legacy names\n got %q\nwant %q", got, want)
	}
	if !slices.Equal(n.Pools(), []string{"cc-gw", "cc-tpl", "cc-work"}) || !slices.Equal(Claudam.Pools(), []string{"claudam-gw", "claudam-tpl", "claudam-work"}) {
		t.Fatal("pools")
	}
	if FamilyOfZone("cczone") != CC || FamilyOfZone("claudam") != Claudam {
		t.Fatal("family of zone")
	}
	for _, s := range []string{"cc:tenant=aB3xQ9;role=work;inc=1;delivered=1", "claudam:tenant=aB3xQ9;role=work;inc=1;delivered=1"} {
		m, ok := ParseMarker(s)
		if !ok || m.Tenant != "aB3xQ9" || m.Delivered != 1 || m.Family.DeliveredWorkMarker("aB3xQ9", 1) != s {
			t.Fatalf("%q: %+v", s, m)
		}
	}
	if m, ok := ParseMarker("cc:platform"); !ok || !m.Platform || m.Family != CC {
		t.Fatal("legacy platform marker")
	}
	for _, bad := range []string{"ccx:tenant=a", "claudamx:tenant=a", "CC:tenant=a"} {
		if _, ok := ParseMarker(bad); ok {
			t.Errorf("%q parsed", bad)
		}
	}
	for name, fam := range map[string]Names{"cc-gw-x": CC, "claudam-gw-x": Claudam} {
		if f, ok := VMNameFamily(name); !ok || f != fam {
			t.Errorf("%s: %v %v", name, f, ok)
		}
	}
	if _, ok := VMNameFamily("ccgw"); ok {
		t.Error("ccgw has no platform prefix")
	}
}
