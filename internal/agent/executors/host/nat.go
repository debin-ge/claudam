package host

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"strings"

	"claudam/internal/agent/config"
	"claudam/internal/agent/invariants"
	"claudam/internal/core"
	"claudam/internal/resources"
)

// The access point's port forward in the host nat table (04 §14.4): one
// DNAT rule in the agent's own chain and one hook jumping to it from
// PREROUTING. The chain and the comments are named after the host's naming
// family (CLAUDAM-AP, or CC-AP on a host not yet migrated; 08 rule 3.5).
// Nothing else in the nat table is read or written, nothing is saved to a
// file, and every write is vetted by invariant 14 here, so no caller can
// skip it.

// natHook is the hook's match and target as written and as `iptables -S`
// prints it (07 §2.16).
func natHook(n core.Names) []string {
	return []string{"-m", "comment", "--comment", n.AccessNATHookComment(), "-j", n.AccessNATChain()}
}

// natHookLine is the hook as `iptables -t nat -S PREROUTING` prints it.
func natHookLine(n core.Names) string {
	return `-A PREROUTING -m comment --comment "` + n.AccessNATHookComment() + `" -j ` + n.AccessNATChain()
}

// chainNames is the family a forward's chain belongs to.
func chainNames(chain string) core.Names {
	return core.Names{Legacy: chain == core.CC.AccessNATChain()}
}

// Forward is the rule of an access point on this host: the chain of the
// host's naming family, the WAN bridge and public address from agent.yaml,
// the range from exposure.basePort, the target from spec.address without a
// port.
func Forward(id invariants.Identity, ap *resources.AccessPointSpec, n core.Names) invariants.APForward {
	to := ap.Address
	if p, err := netip.ParsePrefix(ap.Address); err == nil {
		to = p.Addr().String()
	}
	return invariants.APForward{Table: "nat", Chain: n.AccessNATChain(), InIface: id.WANBridge, Dest: id.PublicAddress + "/32",
		Proto: "tcp", DPort: core.AccessPortSpan(ap.Exposure.BasePort), ToDestination: to}
}

// restoreInput is the iptables-restore input replacing the chain's
// content (04 §14.4, the written form).
func restoreInput(f invariants.APForward) []byte {
	return []byte(fmt.Sprintf("*nat\n:%[1]s - [0:0]\n-F %[1]s\n-A %[1]s -i %[2]s -d %[3]s -p %[4]s -m %[4]s --dport %[5]s -m comment --comment \"%[6]s\" -j DNAT --to-destination %[7]s\nCOMMIT\n",
		f.Chain, f.InIface, f.Dest, f.Proto, f.DPort, chainNames(f.Chain).AccessNATRuleComment(), f.ToDestination))
}

// ForwardLines is what `iptables -t nat -S <chain>` prints for the rule:
// the chain line, then the rule in iptables' own order (07 §2.16).
func ForwardLines(f invariants.APForward) []string {
	return []string{"-N " + f.Chain,
		fmt.Sprintf(`-A %s -d %s -i %s -p %s -m %s --dport %s -m comment --comment "%s" -j DNAT --to-destination %s`,
			f.Chain, f.Dest, f.InIface, f.Proto, f.Proto, f.DPort, chainNames(f.Chain).AccessNATRuleComment(), f.ToDestination)}
}

// NATState is the port forward as read back.
type NATState struct {
	// Chain is `-S <chain>`, nil when the chain does not exist.
	Chain []string
	// Hooks counts the hook lines in PREROUTING.
	Hooks int
}

// InSync reports whether the state is exactly f: the chain holds the one
// rule and PREROUTING one hook. diff names what differs.
func (s NATState) InSync(f invariants.APForward) (bool, []string) {
	var diff []string
	want := ForwardLines(f)
	switch {
	case s.Chain == nil:
		diff = append(diff, "chain "+f.Chain+" missing")
	case strings.Join(s.Chain, "\n") != strings.Join(want, "\n"):
		diff = append(diff, "chain "+f.Chain+" modified")
	}
	switch {
	case s.Hooks == 0:
		diff = append(diff, "hook missing")
	case s.Hooks > 1:
		diff = append(diff, fmt.Sprintf("%d hooks", s.Hooks))
	}
	return len(diff) == 0, diff
}

// Present reports whether anything of the forward is left.
func (s NATState) Present() bool { return s.Chain != nil || s.Hooks > 0 }

func iptables(ctx context.Context, run Runner, args ...string) ([]byte, error) {
	return run.Run(ctx, nil, "iptables", append([]string{"-w", "-t", "nat"}, args...)...)
}

// noChain reports `iptables -S <chain>` failing because the chain is not
// there ("No chain/target/match by that name.", exit 1).
func noChain(err error) bool {
	var ee *ExitError
	return errors.As(err, &ee) && ee.Code == 1 && strings.Contains(ee.Stderr, "No chain")
}

// ReadNAT reads family n's chain and counts its hooks.
func ReadNAT(ctx context.Context, run Runner, n core.Names) (NATState, error) {
	var s NATState
	out, err := iptables(ctx, run, "-S", n.AccessNATChain())
	switch {
	case noChain(err):
	case err != nil:
		return s, err
	default:
		s.Chain = lines(out)
	}
	out, err = iptables(ctx, run, "-S", "PREROUTING")
	if err != nil {
		return s, err
	}
	for _, l := range lines(out) {
		if l == natHookLine(n) {
			s.Hooks++
		}
	}
	return s, nil
}

func lines(b []byte) []string {
	out := []string{}
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// WriteForward replaces the content of family n's chain with the rule of
// ap, then adds the hook if it is not there (the chain first: the hook
// never points at half a chain), and removes hooks beyond the first.
func WriteForward(ctx context.Context, run Runner, id invariants.Identity, ap *resources.AccessPointSpec, n core.Names) error {
	f := Forward(id, ap, n)
	if err := invariants.Inv14Forward(id, ap, f); err != nil {
		return err
	}
	if _, err := run.Run(ctx, restoreInput(f), "iptables-restore", "-w", "-T", "nat", "-n"); err != nil {
		return err
	}
	if err := invariants.Inv14NATHook("nat", "PREROUTING", n.AccessNATChain()); err != nil {
		return err
	}
	_, err := iptables(ctx, run, append([]string{"-C", "PREROUTING"}, natHook(n)...)...)
	var ee *ExitError
	switch {
	case err == nil:
	case errors.As(err, &ee) && ee.Code == 1:
		if _, err := iptables(ctx, run, append([]string{"-I", "PREROUTING", "1"}, natHook(n)...)...); err != nil {
			return err
		}
	default:
		return err
	}
	s, err := ReadNAT(ctx, run, n)
	if err != nil {
		return err
	}
	for ; s.Hooks > 1; s.Hooks-- {
		if _, err := iptables(ctx, run, append([]string{"-D", "PREROUTING"}, natHook(n)...)...); err != nil {
			return err
		}
	}
	return nil
}

// RemoveForward takes family n's hooks out, then flushes and deletes its
// chain (04 §14.5 step 1). What is already gone is skipped.
func RemoveForward(ctx context.Context, run Runner, n core.Names) error {
	s, err := ReadNAT(ctx, run, n)
	if err != nil {
		return err
	}
	for ; s.Hooks > 0; s.Hooks-- {
		if _, err := iptables(ctx, run, append([]string{"-D", "PREROUTING"}, natHook(n)...)...); err != nil {
			return err
		}
	}
	if s.Chain == nil {
		return nil
	}
	if _, err := iptables(ctx, run, "-F", n.AccessNATChain()); err != nil {
		return err
	}
	_, err = iptables(ctx, run, "-X", n.AccessNATChain())
	return err
}

// Forwarding reads the per-interface forwarding switches the port forward
// needs (04 §14.4): the WAN bridge and the platform VNet plat (ccplat in
// the cc family). ok is true when both read "1"; values holds what was
// read ("" when unreadable). The agent never writes them.
func Forwarding(p config.Paths, wanBridge string, n core.Names) (values map[string]string, ok bool) {
	values = map[string]string{}
	ok = true
	for _, ifc := range []string{wanBridge, n.PlatVNet()} {
		b, err := os.ReadFile(p.Abs("/proc/sys/net/ipv4/conf/" + ifc + "/forwarding"))
		v := strings.TrimSpace(string(b))
		if err != nil {
			v = ""
		}
		values[ifc] = v
		ok = ok && v == "1"
	}
	return values, ok
}
