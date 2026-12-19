package fakehost

import (
	"os"
	"strings"
)

// The host nat table as iptables (legacy) shows it: user chains and
// PREROUTING, rules kept in the canonical form `iptables -S` prints
// (07 §2.16: -s, -d, -i, -o, -p, then the matches, then -j; /32 on a bare
// address; comments quoted). Only what the access point's port forward
// uses is simulated: iptables-restore -T nat -n, and iptables -t nat with
// -S, -C, -I, -A, -D, -F, -X.

type natTable struct {
	chains     map[string][]string // user chain → rules (the part after "-A <chain> ")
	prerouting []string
}

func newNAT() *natTable { return &natTable{chains: map[string][]string{}} }

func (n *natTable) clone() *natTable {
	c := &natTable{chains: map[string][]string{}, prerouting: append([]string(nil), n.prerouting...)}
	for k, v := range n.chains {
		c.chains[k] = append([]string(nil), v...)
	}
	return c
}

// canonRule renders a rule spec the way `iptables -S` prints it.
func canonRule(spec []string) (string, string) {
	var src, dst, in, out, proto string
	var matches, target []string
	for i := 0; i < len(spec); i++ {
		next := func() string {
			if i+1 < len(spec) {
				i++
				return spec[i]
			}
			return ""
		}
		switch spec[i] {
		case "-s":
			src = withMask(next())
		case "-d":
			dst = withMask(next())
		case "-i":
			in = next()
		case "-o":
			out = next()
		case "-p":
			proto = next()
		case "-m":
			matches = append(matches, "-m", next())
			for i+1 < len(spec) && spec[i+1] != "-m" && spec[i+1] != "-j" {
				prev := spec[i]
				v := next()
				if prev == "--comment" {
					v = quote(v)
				}
				matches = append(matches, v)
			}
		case "-j":
			target = append(target, "-j")
			target = append(target, spec[i+1:]...)
			i = len(spec)
		}
	}
	var parts []string
	for _, kv := range [][2]string{{"-s", src}, {"-d", dst}, {"-i", in}, {"-o", out}, {"-p", proto}} {
		if kv[1] != "" {
			parts = append(parts, kv[0], kv[1])
		}
	}
	parts = append(parts, matches...)
	parts = append(parts, target...)
	jump := ""
	if len(target) >= 2 {
		jump = target[1]
	}
	return strings.Join(parts, " "), jump
}

func withMask(a string) string {
	if a != "" && !strings.Contains(a, "/") {
		return a + "/32"
	}
	return a
}

// quote puts a comment in quotes as iptables -S does (one given already
// quoted keeps its quotes).
func quote(v string) string {
	if strings.HasPrefix(v, `"`) {
		return v
	}
	return `"` + v + `"`
}

func (h *Host) natTable() *natTable {
	if h.nat == nil {
		h.nat = newNAT()
	}
	return h.nat
}

// NAT returns `iptables -t nat -S` of a chain (nil when it does not exist).
func (h *Host) NAT(chain string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out, ok := h.natTable().show(chain)
	if !ok {
		return nil
	}
	return out
}

// AddNATRule appends a rule written in any order (someone else's rule, or
// a tampered one in the agent's chain).
func (h *Host) AddNATRule(chain string, spec ...string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := h.natTable()
	r, _ := canonRule(spec)
	if chain == "PREROUTING" {
		n.prerouting = append(n.prerouting, r)
		return
	}
	n.chains[chain] = append(n.chains[chain], r)
}

// FlushNAT empties the nat table, as a reboot does (nothing is saved).
func (h *Host) FlushNAT() {
	h.mu.Lock()
	h.nat = newNAT()
	h.mu.Unlock()
}

// SetForwarding writes an interface's forwarding switch.
func (h *Host) SetForwarding(iface, v string) {
	p := h.Abs("/proc/sys/net/ipv4/conf/" + iface)
	_ = os.MkdirAll(p, 0o755)
	_ = os.WriteFile(p+"/forwarding", []byte(v+"\n"), 0o644)
}

func (n *natTable) show(chain string) ([]string, bool) {
	if chain == "PREROUTING" {
		out := []string{"-P PREROUTING ACCEPT"}
		for _, r := range n.prerouting {
			out = append(out, "-A PREROUTING "+r)
		}
		return out, true
	}
	rules, ok := n.chains[chain]
	if !ok {
		return nil, false
	}
	out := []string{"-N " + chain}
	for _, r := range rules {
		out = append(out, "-A "+chain+" "+r)
	}
	return out, true
}

func (n *natTable) referenced(chain string) bool {
	for _, r := range n.prerouting {
		if strings.HasSuffix(r, "-j "+chain) {
			return true
		}
	}
	return false
}

const noChainMsg = "iptables: No chain/target/match by that name.\n"

// iptablesNAT runs `iptables -w -t nat <args>`.
func (h *Host) iptablesNAT(args []string) ([]byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := h.natTable()
	if len(args) < 2 && !(len(args) == 1 && args[0] == "-S") {
		return nil, exitErr("iptables", 2, "bad arguments")
	}
	op, chain := args[0], ""
	if len(args) > 1 {
		chain = args[1]
	}
	switch op {
	case "-S":
		out, ok := n.show(chain)
		if !ok {
			return nil, exitErr("iptables", 1, noChainMsg)
		}
		return []byte(strings.Join(out, "\n") + "\n"), nil
	case "-C", "-D", "-A", "-I":
		spec := args[2:]
		if op == "-I" && len(spec) > 0 && spec[0] == "1" {
			spec = spec[1:]
		}
		r, jump := canonRule(spec)
		if chain != "PREROUTING" {
			if _, ok := n.chains[chain]; !ok {
				return nil, exitErr("iptables", 1, noChainMsg)
			}
		}
		if (op == "-A" || op == "-I") && jump != "DNAT" && jump != "ACCEPT" && jump != "RETURN" {
			if _, ok := n.chains[jump]; !ok {
				return nil, exitErr("iptables", 2, "iptables v1.8.11 (legacy): Couldn't load target `"+jump+"':No such file or directory\n")
			}
		}
		list := &n.prerouting
		if chain != "PREROUTING" {
			l := n.chains[chain]
			list = &l
			defer func() { n.chains[chain] = *list }()
		}
		idx := -1
		for i, x := range *list {
			if x == r {
				idx = i
				break
			}
		}
		switch op {
		case "-C":
			if idx < 0 {
				return nil, exitErr("iptables", 1, "iptables: Bad rule (does a matching rule exist in that chain?).\n")
			}
		case "-D":
			if idx < 0 {
				return nil, exitErr("iptables", 1, "iptables: Bad rule (does a matching rule exist in that chain?).\n")
			}
			*list = append((*list)[:idx], (*list)[idx+1:]...)
		case "-A":
			*list = append(*list, r)
		case "-I":
			*list = append([]string{r}, *list...)
		}
		return nil, nil
	case "-F":
		if _, ok := n.chains[chain]; !ok {
			return nil, exitErr("iptables", 1, noChainMsg)
		}
		n.chains[chain] = []string{}
		return nil, nil
	case "-X":
		rules, ok := n.chains[chain]
		switch {
		case !ok:
			return nil, exitErr("iptables", 1, noChainMsg)
		case n.referenced(chain):
			return nil, exitErr("iptables", 1, "iptables v1.8.11 (legacy): Couldn't delete chain `"+chain+"': Too many links\n")
		case len(rules) > 0:
			return nil, exitErr("iptables", 1, "iptables v1.8.11 (legacy): Couldn't delete chain `"+chain+"': Directory not empty\n")
		}
		delete(n.chains, chain)
		return nil, nil
	}
	return nil, exitErr("iptables", 2, "not simulated: iptables -t nat "+strings.Join(args, " "))
}

// iptablesRestoreNAT runs `iptables-restore -w -T nat -n`: the whole input
// applies or nothing does. A declared user chain that exists is flushed
// (legacy iptables-restore with --noflush), one that does not is created.
func (h *Host) iptablesRestoreNAT(stdin []byte) ([]byte, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := h.natTable().clone()
	inTable, committed := false, false
	for _, l := range strings.Split(string(stdin), "\n") {
		l = strings.TrimSpace(l)
		switch {
		case l == "" || strings.HasPrefix(l, "#"):
		case l == "*nat":
			inTable = true
		case !inTable:
			return nil, exitErr("iptables-restore", 1, "iptables-restore: line outside a table\n")
		case l == "COMMIT":
			committed = true
			inTable = false
		case strings.HasPrefix(l, ":"):
			name := strings.Fields(l[1:])[0]
			if name == "PREROUTING" {
				continue
			}
			n.chains[name] = []string{}
		default:
			f := splitArgs(l)
			if len(f) < 2 {
				return nil, exitErr("iptables-restore", 2, "iptables-restore: bad line\n")
			}
			switch f[0] {
			case "-F":
				if _, ok := n.chains[f[1]]; !ok {
					return nil, exitErr("iptables-restore", 1, "iptables-restore: No chain/target/match by that name.\n")
				}
				n.chains[f[1]] = []string{}
			case "-A":
				r, _ := canonRule(f[2:])
				if f[1] == "PREROUTING" {
					n.prerouting = append(n.prerouting, r)
				} else if _, ok := n.chains[f[1]]; ok {
					n.chains[f[1]] = append(n.chains[f[1]], r)
				} else {
					return nil, exitErr("iptables-restore", 1, "iptables-restore: No chain/target/match by that name.\n")
				}
			default:
				return nil, exitErr("iptables-restore", 2, "not simulated: "+l)
			}
		}
	}
	if !committed {
		return nil, exitErr("iptables-restore", 1, "iptables-restore: COMMIT expected\n")
	}
	h.nat = n
	return nil, nil
}

// splitArgs splits a rule line on spaces, keeping a quoted value whole
// (with its quotes, as canonRule keeps them).
func splitArgs(l string) []string {
	var out []string
	var cur strings.Builder
	inQ := false
	for _, r := range l {
		switch {
		case r == '"':
			inQ = !inQ
			cur.WriteRune(r)
		case r == ' ' && !inQ:
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
			}
		default:
			cur.WriteRune(r)
		}
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}
