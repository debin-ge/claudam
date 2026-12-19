package resources

import (
	"strconv"
	"strings"
)

// Host firewall rule set (04 §9.1). The control plane computes the digest
// for the FirewallApply precondition and the agent computes it for the
// transaction and drift checks, with this one implementation. The digest is
// persisted as the baseline, so it must not change between versions
// (02 §1.2): see testdata/firewall-digest.json.

// Rule comments: the naming family's prefix (08 rule 3.5) and these.
// Comments are not part of the digest.
const (
	FirewallBaseAgent = "base agent"
	FirewallBaseWeb   = "base web"
	FirewallBaseSSH   = "base ssh"
	FirewallExtraTag  = "extra"
	FirewallAlias     = "local_network"
)

// HostRule is one rule of host.fw in PVE's API vocabulary. Empty strings
// mean "not set".
type HostRule struct {
	Type     string // in | out
	Action   string // ACCEPT | DROP | REJECT
	Iface    string
	Proto    string
	Source   string
	Dest     string
	Sport    string
	Dport    string
	ICMPType string
	Enable   bool
	Comment  string // not part of the digest
}

// HostRuleSet is everything the transaction writes.
type HostRuleSet struct {
	Options map[string]string // enable, policy_in, policy_out
	Aliases map[string]string // local_network -> cidr
	Rules   []HostRule
}

// DigestOptions are the cluster options that take part in the digest.
var DigestOptions = []string{"enable", "policy_in", "policy_out"}

// DesiredHostFirewall builds the rule set for a spec: base rules first, then
// the extra rules in declaration order.
func DesiredHostFirewall(s *HostConfigSpec) HostRuleSet {
	enable := "0"
	if s.Firewall.Enabled {
		enable = "1"
	}
	rs := HostRuleSet{
		Options: map[string]string{"enable": enable, "policy_in": "DROP", "policy_out": "ACCEPT"},
		Aliases: map[string]string{FirewallAlias: s.Firewall.LocalNetwork},
	}
	br := s.Identity.WANBridge
	n := s.Names()
	base := func(port int, comment string) HostRule {
		return HostRule{Type: "in", Action: "ACCEPT", Iface: br, Proto: "tcp", Dport: strconv.Itoa(port), Enable: true, Comment: n.Mark(comment)}
	}
	rs.Rules = append(rs.Rules, base(9443, FirewallBaseAgent), base(8006, FirewallBaseWeb))
	if s.SSH.Exposure == "Open" {
		rs.Rules = append(rs.Rules, base(22, FirewallBaseSSH))
	}
	for _, r := range s.Firewall.ExtraRules {
		h := HostRule{Type: "in", Action: "ACCEPT", Iface: r.Iface, Proto: r.Proto, Source: r.Source, ICMPType: r.ICMPType,
			Enable: true, Comment: n.Mark(FirewallExtraTag) + " " + r.Comment}
		if r.Sport != 0 {
			h.Sport = strconv.Itoa(r.Sport)
		}
		if r.Dport != 0 {
			h.Dport = strconv.Itoa(r.Dport)
		}
		rs.Rules = append(rs.Rules, h)
	}
	return rs
}

// HostRuleFromPVE converts a rule as returned by GET .../firewall/rules.
func HostRuleFromPVE(m map[string]string) HostRule {
	en := true
	if v, ok := m["enable"]; ok && v != "" {
		en = v != "0"
	}
	return HostRule{Type: strings.ToLower(m["type"]), Action: strings.ToUpper(m["action"]), Iface: m["iface"],
		Proto: strings.ToLower(m["proto"]), Source: m["source"], Dest: m["dest"], Sport: m["sport"], Dport: m["dport"],
		ICMPType: m["icmp-type"], Enable: en, Comment: m["comment"]}
}

// AliasCIDRFromPVE normalizes an alias address as PVE returns it: PVE
// drops a full-length prefix when it parses the configuration (/32 for
// IPv4, /128 for IPv6; 07 §2.9), so a bare address gets it back. Other
// values are returned unchanged.
func AliasCIDRFromPVE(v string) string {
	if v == "" || strings.Contains(v, "/") {
		return v
	}
	if strings.Contains(v, ":") {
		return v + "/128"
	}
	if strings.Count(v, ".") == 3 {
		return v + "/32"
	}
	return v
}

// PVEParams renders a rule as POST parameters.
func (r HostRule) PVEParams() map[string]any {
	p := map[string]any{"type": r.Type, "action": r.Action}
	set := func(k, v string) {
		if v != "" {
			p[k] = v
		}
	}
	set("iface", r.Iface)
	set("proto", r.Proto)
	set("source", r.Source)
	set("dest", r.Dest)
	set("sport", r.Sport)
	set("dport", r.Dport)
	set("icmp-type", r.ICMPType)
	set("comment", r.Comment)
	if r.Enable {
		p["enable"] = 1
	} else {
		p["enable"] = 0
	}
	return p
}

// SameRule compares the digest-relevant fields.
func SameRule(a, b HostRule) bool {
	a.Comment, b.Comment = "", ""
	return a == b
}

// Digest returns the rule set digest (04 §9.1).
func (rs HostRuleSet) Digest() string {
	opts := map[string]any{}
	for _, k := range DigestOptions {
		opts[k] = rs.Options[k]
	}
	rules := make([]any, 0, len(rs.Rules))
	for _, r := range rs.Rules {
		en := "0"
		if r.Enable {
			en = "1"
		}
		rules = append(rules, map[string]any{"type": r.Type, "action": r.Action, "iface": r.Iface, "proto": r.Proto,
			"source": r.Source, "dest": r.Dest, "sport": r.Sport, "dport": r.Dport, "icmp-type": r.ICMPType, "enable": en})
	}
	b, err := Canonicalize(map[string]any{"options": opts, "aliases": map[string]any{FirewallAlias: rs.Aliases[FirewallAlias]}, "rules": rules})
	if err != nil {
		panic(err) // only strings: cannot fail
	}
	return Digest(b)
}

// FirewallDigest is the digest of the rule set a spec declares.
func FirewallDigest(s *HostConfigSpec) string { return DesiredHostFirewall(s).Digest() }

// AllowedTCPPorts lists the inbound TCP ports the rule set accepts without
// a source restriction on the WAN bridge (invariant 1).
func (rs HostRuleSet) AllowedTCPPorts(wan string) []int {
	var out []int
	for _, r := range rs.Rules {
		if r.Type == "in" && r.Action == "ACCEPT" && r.Enable && r.Proto == "tcp" && r.Iface == wan && r.Source == "" {
			if n, err := strconv.Atoi(r.Dport); err == nil {
				out = append(out, n)
			}
		}
	}
	return out
}
