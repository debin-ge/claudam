package host_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"claudam/internal/agent/config"
	"claudam/internal/agent/executors/host"
	"claudam/internal/agent/invariants"
	"claudam/internal/core"
	"claudam/internal/resources"
	"claudam/internal/resources/fixture"
	"claudam/test/fakehost"
	"claudam/test/fakepve"
)

var natID = invariants.Identity{Node: "pve01", HostNumber: 1, PublicAddress: "203.0.113.121", WANBridge: "vmbr0"}

func newNAT(t *testing.T) *fakehost.Host {
	t.Helper()
	return fakehost.New(t, fakepve.New("pve01", "claudam-agent@pve!agent=s3cret"))
}

// Someone else's nat rules: the SDN's SNAT lives in POSTROUTING (not
// simulated), so a foreign PREROUTING rule and chain stand in for them.
func foreignNAT(h *fakehost.Host) {
	h.AddNATRule("PREROUTING", "-i", "vmbr0", "-p", "tcp", "-m", "tcp", "--dport", "8080", "-j", "DNAT", "--to-destination", "10.99.0.5")
	h.AddNATRule("OTHER", "-s", "10.0.0.0/8", "-j", "RETURN")
}

// The rule as 07 §2.16 read it back in the sandbox (public address of
// this host instead of the documentation address).
var wantChain = []string{
	"-N CLAUDAM-AP",
	`-A CLAUDAM-AP -d 203.0.113.121/32 -i vmbr0 -p tcp -m tcp --dport 20001:20240 -m comment --comment "claudam:ap-dnat" -j DNAT --to-destination 10.221.1.2`,
}

const wantHook = `-A PREROUTING -m comment --comment "claudam:ap" -j CLAUDAM-AP`

func TestWriteForward(t *testing.T) {
	h := newNAT(t)
	foreignNAT(h)
	ctx := context.Background()
	ap := fixture.AccessPointSpec()
	if got := host.ForwardLines(host.Forward(natID, &ap, core.Claudam)); !slices.Equal(got, wantChain) {
		t.Fatalf("expected lines %q", got)
	}
	st, err := host.ReadNAT(ctx, h, core.Claudam)
	if err != nil || st.Present() {
		t.Fatalf("before: %+v %v", st, err)
	}
	if ok, diff := st.InSync(host.Forward(natID, &ap, core.Claudam)); ok || len(diff) != 2 {
		t.Fatalf("empty table in sync: %v", diff)
	}
	for i := 0; i < 2; i++ { // a second write changes nothing
		if err := host.WriteForward(ctx, h, natID, &ap, core.Claudam); err != nil {
			t.Fatal(err)
		}
		if got := h.NAT("CLAUDAM-AP"); !slices.Equal(got, wantChain) {
			t.Fatalf("chain %q", got)
		}
		pre := h.NAT("PREROUTING")
		// The hook goes first (-I PREROUTING 1); the other rule stays.
		if strings.Join(pre, "\n") != "-P PREROUTING ACCEPT\n"+wantHook+"\n"+
			"-A PREROUTING -i vmbr0 -p tcp -m tcp --dport 8080 -j DNAT --to-destination 10.99.0.5" {
			t.Fatalf("PREROUTING %q", pre)
		}
		if got := h.NAT("OTHER"); len(got) != 2 {
			t.Fatalf("someone else's chain touched: %q", got)
		}
	}
	st, err = host.ReadNAT(ctx, h, core.Claudam)
	if ok, diff := st.InSync(host.Forward(natID, &ap, core.Claudam)); err != nil || !ok {
		t.Fatalf("after: %v %v", diff, err)
	}
	// The chain is written before the hook is checked or added.
	calls := h.Calls()
	restore, hook := slices.Index(calls, "iptables-restore -w -T nat -n"), -1
	for i, c := range calls {
		if strings.HasPrefix(c, "iptables -w -t nat -I PREROUTING 1 ") {
			hook = i
		}
	}
	if restore < 0 || hook < restore {
		t.Fatalf("order: %q", calls)
	}
	for _, c := range calls {
		if strings.Contains(c, "-t filter") || strings.Contains(c, "-t raw") || strings.HasPrefix(c, "sysctl") {
			t.Fatalf("touched more than the nat table: %s", c)
		}
	}
}

// A tampered chain and a doubled hook are put back to one rule and one
// hook; a changed basePort rewrites the rule.
func TestWriteForwardRepairs(t *testing.T) {
	h := newNAT(t)
	ctx := context.Background()
	ap := fixture.AccessPointSpec()
	if err := host.WriteForward(ctx, h, natID, &ap, core.Claudam); err != nil {
		t.Fatal(err)
	}
	h.AddNATRule("CLAUDAM-AP", "-p", "tcp", "-j", "DNAT", "--to-destination", "10.99.0.9")
	h.AddNATRule("PREROUTING", "-m", "comment", "--comment", "claudam:ap", "-j", "CLAUDAM-AP")
	st, _ := host.ReadNAT(ctx, h, core.Claudam)
	if ok, diff := st.InSync(host.Forward(natID, &ap, core.Claudam)); ok || strings.Join(diff, ";") != "chain CLAUDAM-AP modified;2 hooks" {
		t.Fatalf("diff %v", diff)
	}
	if err := host.WriteForward(ctx, h, natID, &ap, core.Claudam); err != nil {
		t.Fatal(err)
	}
	if st, _ := host.ReadNAT(ctx, h, core.Claudam); st.Hooks != 1 || !slices.Equal(st.Chain, wantChain) {
		t.Fatalf("not repaired: %+v", st)
	}
	ap.Exposure.BasePort = 21000
	if err := host.WriteForward(ctx, h, natID, &ap, core.Claudam); err != nil {
		t.Fatal(err)
	}
	if got := h.NAT("CLAUDAM-AP"); !strings.Contains(got[1], "--dport 21001:21240") || len(got) != 2 {
		t.Fatalf("basePort change: %q", got)
	}
}

// Invariant 14 is checked before anything is written.
func TestWriteForwardInvariant(t *testing.T) {
	for name, edit := range map[string]func(ap *resources.AccessPointSpec){
		"address":  func(ap *resources.AccessPointSpec) { ap.Address = "10.221.1.3/24" },
		"basePort": func(ap *resources.AccessPointSpec) { ap.Exposure.BasePort = 2000 },
	} {
		t.Run(name, func(t *testing.T) {
			h := newNAT(t)
			ap := fixture.AccessPointSpec()
			edit(&ap)
			err := host.WriteForward(context.Background(), h, natID, &ap, core.Claudam)
			if resources.CodeOf(err) != resources.CodeInvariantViolation {
				t.Fatalf("got %v", err)
			}
			for _, c := range h.Calls() {
				if strings.HasPrefix(c, "iptables") {
					t.Fatalf("ran %s", c)
				}
			}
		})
	}
	// A WAN bridge other than agent.yaml's is not the host's.
	ap := fixture.AccessPointSpec()
	f := host.Forward(natID, &ap, core.Claudam)
	f.InIface = "vmbr1"
	if err := invariants.Inv14Forward(natID, &ap, f); resources.CodeOf(err) != resources.CodeInvariantViolation {
		t.Fatalf("foreign bridge: %v", err)
	}
}

func TestRemoveForward(t *testing.T) {
	h := newNAT(t)
	foreignNAT(h)
	ctx := context.Background()
	ap := fixture.AccessPointSpec()
	// Nothing there: nothing done.
	if err := host.RemoveForward(ctx, h, core.Claudam); err != nil {
		t.Fatal(err)
	}
	if err := host.WriteForward(ctx, h, natID, &ap, core.Claudam); err != nil {
		t.Fatal(err)
	}
	h.AddNATRule("PREROUTING", "-m", "comment", "--comment", "claudam:ap", "-j", "CLAUDAM-AP")
	for i := 0; i < 2; i++ {
		if err := host.RemoveForward(ctx, h, core.Claudam); err != nil {
			t.Fatal(err)
		}
		if st, _ := host.ReadNAT(ctx, h, core.Claudam); st.Present() {
			t.Fatalf("left: %+v", st)
		}
	}
	if pre := h.NAT("PREROUTING"); len(pre) != 2 || len(h.NAT("OTHER")) != 2 {
		t.Fatalf("someone else's rules touched: %q %q", pre, h.NAT("OTHER"))
	}
}

func TestForwardingSwitches(t *testing.T) {
	h := newNAT(t)
	p := config.Paths{Root: h.Root}
	if v, ok := host.Forwarding(p, "vmbr0", core.Claudam); !ok || v["vmbr0"] != "1" || v["plat"] != "1" {
		t.Fatalf("%v %v", v, ok)
	}
	h.SetForwarding("plat", "0")
	if v, ok := host.Forwarding(p, "vmbr0", core.Claudam); ok || v["plat"] != "0" {
		t.Fatalf("%v %v", v, ok)
	}
	if v, ok := host.Forwarding(p, "vmbr9", core.Claudam); ok || v["vmbr9"] != "" {
		t.Fatalf("missing bridge: %v %v", v, ok)
	}
}
