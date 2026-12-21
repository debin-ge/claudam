// Package vmfw reads, digests and writes the VM firewall of one of the
// platform's own VMs: a tenant's gateway (04 §5.5) and the access point
// (04 §14.2). Both are written the same way; the rules only differ.
package vmfw

import (
	"context"
	"sort"
	"strconv"

	"claudam/internal/agent/executors/pve"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
)

// IPFilterSet is the ipset PVE's ipfilter option reads for net0.
const IPFilterSet = "ipfilter-net0"

// Rule is one VM firewall rule as compared and digested.
type Rule struct {
	Type   string `json:"type"`
	Action string `json:"action"`
	Iface  string `json:"iface"`
	Proto  string `json:"proto"`
	Source string `json:"source"`
	Dest   string `json:"dest"`
	DPort  string `json:"dport"`
	// ICMPType is left out of the digest when empty, so rules without it
	// keep the digest they had before the field (02 §1.2, 04 §5.5).
	ICMPType string `json:"icmpType,omitempty"`
	Enable   bool   `json:"enable"`
	Comment  string `json:"-"`
}

// Firewall is a VM firewall: options, the ipfilter set's members and the
// rules in order.
type Firewall struct {
	Options map[string]string `json:"options"`
	IPSet   []string          `json:"ipset"`
	Rules   []Rule            `json:"rules"`
}

// Digest is the rules digest of 04 §5.5: options, ipset members and the
// rules by position (type, action, iface, proto, source, destination,
// port, enabled), canonical JSON, SHA-256. It is stored and compared
// across versions (tenant testdata/gateway-fw-digest.json, accesspoint
// testdata/ap-fw-digest.json).
func (f Firewall) Digest() string {
	set := append([]string(nil), f.IPSet...)
	sort.Strings(set)
	rules := f.Rules
	if rules == nil {
		rules = []Rule{}
	}
	if set == nil {
		set = []string{}
	}
	b, err := resources.Canonicalize(map[string]any{"options": f.Options, "ipset": set, "rules": rules})
	if err != nil {
		return ""
	}
	return resources.Digest(b)
}

// RuleFromPVE reads a rule as GET …/firewall/rules returns it.
func RuleFromPVE(m map[string]string) Rule {
	return Rule{Type: m["type"], Action: m["action"], Iface: m["iface"], Proto: m["proto"], Source: m["source"],
		Dest: m["dest"], DPort: m["dport"], ICMPType: m["icmp-type"], Enable: m["enable"] == "1", Comment: m["comment"]}
}

// Params is the POST …/firewall/rules body of a rule.
func (r Rule) Params() pve.Params {
	p := pve.Params{"type": r.Type, "action": r.Action, "iface": r.Iface, "proto": r.Proto, "enable": 0, "comment": r.Comment}
	if r.Enable {
		p["enable"] = 1
	}
	for k, v := range map[string]string{"source": r.Source, "dest": r.Dest, "dport": r.DPort, "icmp-type": r.ICMPType} {
		if v != "" {
			p[k] = v
		}
	}
	return p
}

// Observe reads a VM's firewall in the same shape; only the option names
// in options are kept.
func Observe(ctx context.Context, pc *pve.Client, vmid int, options map[string]string) (Firewall, error) {
	scope := pc.VMFirewallScope(vmid)
	var f Firewall
	opts, err := pc.FirewallOptions(ctx, scope)
	if err != nil {
		return f, err
	}
	f.Options = map[string]string{}
	for k := range options {
		f.Options[k] = opts[k]
	}
	sets, err := pc.IPSets(ctx, scope)
	if err != nil {
		return f, err
	}
	f.IPSet = sets[IPFilterSet]
	rules, err := pc.FirewallRules(ctx, scope)
	if err != nil {
		return f, err
	}
	for _, r := range rules {
		f.Rules = append(f.Rules, RuleFromPVE(r))
	}
	return f, nil
}

// Writer writes one VM's firewall through the engine.
type Writer struct {
	Engine *reconcile.Engine
	PVE    *pve.Client
	Op     string
	Owner  reconcile.Owner
	VMID   int
	// There runs before every write and fails when the VM is no longer
	// the caller's: the VM firewall API does not check, and a write after
	// the VM is gone recreates its file (04 §4.7, 07 §2.13).
	There func(ctx context.Context) error
	// Check, when set, vets the firewall about to be written (invariant
	// 14 for the access point); an error stops before any write.
	Check func(want Firewall) error
}

// Write makes the VM firewall equal to want. The ipset goes first (ipfilter
// with an empty set drops everything); rule changes add the new rules on
// top first and delete the old ones after, so with policy DROP nothing is
// open in between (04 §4.5); the options last.
func (w Writer) Write(ctx context.Context, want Firewall) error {
	if w.Check != nil {
		if err := w.Check(want); err != nil {
			return err
		}
	}
	a := w.PVE
	scope := a.VMFirewallScope(w.VMID)
	have, err := Observe(ctx, a, w.VMID, want.Options)
	if err != nil {
		return err
	}
	do := func(send func(ctx context.Context) error) error { return w.do(ctx, send) }
	if len(have.IPSet) == 0 {
		sets, err := a.IPSets(ctx, scope)
		if err != nil {
			return err
		}
		if _, exists := sets[IPFilterSet]; !exists {
			if err := do(func(ctx context.Context) error { return a.CreateIPSet(ctx, scope, IPFilterSet) }); err != nil {
				return err
			}
		}
	}
	for _, m := range want.IPSet {
		if !contains(have.IPSet, m) {
			if err := do(func(ctx context.Context) error { return a.AddIPSetMember(ctx, scope, IPFilterSet, m) }); err != nil {
				return err
			}
		}
	}
	for _, m := range have.IPSet {
		if !contains(want.IPSet, m) {
			if err := do(func(ctx context.Context) error { return a.DeleteIPSetMember(ctx, scope, IPFilterSet, m) }); err != nil {
				return err
			}
		}
	}
	if err := w.writeRules(ctx, have.Rules, want.Rules); err != nil {
		return err
	}
	var opts pve.Params
	for k, v := range want.Options {
		if have.Options[k] != v {
			if opts == nil {
				opts = pve.Params{}
			}
			if n, err := strconv.Atoi(v); err == nil {
				opts[k] = n
			} else {
				opts[k] = v
			}
		}
	}
	if opts != nil {
		return do(func(ctx context.Context) error { return a.SetFirewallOptions(ctx, scope, opts) })
	}
	return nil
}

// WriteRules makes the VM firewall's rules equal to want, comments
// included, the same way Write does; the ipset and the options are left
// alone. The family migration rewrites rule comments with it (04 §15.4.3).
func (w Writer) WriteRules(ctx context.Context, want []Rule) error {
	rules, err := w.PVE.FirewallRules(ctx, w.PVE.VMFirewallScope(w.VMID))
	if err != nil {
		return err
	}
	have := make([]Rule, 0, len(rules))
	for _, r := range rules {
		have = append(have, RuleFromPVE(r))
	}
	return w.writeRules(ctx, have, want)
}

func (w Writer) writeRules(ctx context.Context, have, want []Rule) error {
	if SameRules(have, want) {
		return nil
	}
	a, scope := w.PVE, w.PVE.VMFirewallScope(w.VMID)
	// PVE puts every new rule at position 0 (07 §2.9): add the wanted
	// rules in reverse order so they end up on top in order, then delete
	// everything below them, bottom up.
	for i := len(want) - 1; i >= 0; i-- {
		p := want[i].Params()
		if err := w.do(ctx, func(ctx context.Context) error { return a.AddFirewallRule(ctx, scope, p) }); err != nil {
			return err
		}
	}
	for pos := len(have) + len(want) - 1; pos >= len(want); pos-- {
		if err := w.do(ctx, func(ctx context.Context) error { return a.DeleteFirewallRule(ctx, scope, pos) }); err != nil {
			return err
		}
	}
	return nil
}

// do sends one write through the engine after checking the VM is still
// the caller's: the VM may go between two writes.
func (w Writer) do(ctx context.Context, send func(ctx context.Context) error) error {
	if err := w.There(ctx); err != nil {
		return err
	}
	err := w.Engine.Do(ctx, reconcile.Op{Name: w.Op, Owner: w.Owner, ObjectType: "vm", ObjectID: strconv.Itoa(w.VMID), NoIntent: true,
		Send: func(ctx context.Context) (string, error) { return "", send(ctx) }})
	if err != nil && reconcile.ClassOf(err) == reconcile.ClassTransient && reconcile.ReasonOf(err) == "" {
		return reconcile.Wrap(reconcile.ClassTransient, "ApplyFailed", err)
	}
	return err
}

// SameRules compares two rule lists including their comments.
func SameRules(a, b []Rule) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
