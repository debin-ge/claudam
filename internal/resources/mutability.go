package resources

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"

	"claudam/internal/core"
)

// Mutability marks (02 §1.3).
type Mutability int

const (
	Mutable Mutability = iota
	CreateOnly
	Immutable
	// Special rules, checked by dedicated code.
	IncreaseOnly    // integer that may only grow (incarnation)
	StateNoReturn   // Present -> Absent allowed, Absent -> Present not
	AppendOnlySet   // sorted set; new must be a superset of old (pools)
	AppendOnlyList  // list of named items; existing items unchanged and kept (dataDisks)
	TrueToFalseOnly // boolean that may go from true to false, not back (ssh.passwordAuthentication)
)

// FieldRule is one row of a mutability table. Path is a dotted path; the
// most specific (longest) matching rule wins.
type FieldRule struct {
	Path string
	Mut  Mutability
}

// TenantMutability is 02 §4.1 as data.
var TenantMutability = []FieldRule{
	{"state", StateNoReturn},
	{"slot", Immutable},
	{"storage", Immutable},
	{"templates", CreateOnly},
	{"network.vnet", Immutable},
	{"gateway.vmid", Immutable},
	{"gateway.incarnation", IncreaseOnly},
	{"gateway.sizes", CreateOnly},
	{"gateway.egressAddress", Immutable},
	{"gateway.innerAddress", Immutable},
	{"gateway.proxy.address", Mutable},
	{"gateway.proxy.port", Mutable},
	{"gateway.proxy.udp", Immutable},
	{"gateway.proxy.credentials", Mutable},
	{"gateway.limits", Mutable},
	{"gateway.relay.port", Immutable},
	{"gateway.relay.allowFrom", Immutable},
	{"gateway.dns.doh", Mutable},
	// The whole object: it is absent when no port is open (02 §4.4).
	{"gateway.services", Mutable},
	{"work.vmid", Immutable},
	{"work.incarnation", IncreaseOnly},
	{"work.sizes", CreateOnly},
	{"work.address", Immutable},
	{"work.power", Mutable},
	{"work.rootPasswordHash", CreateOnly},
	{"work.platformPublicKey", CreateOnly},
	{"work.diskLimits", Mutable},
	// Create-only like the password hash: a new list is adopted but no step
	// is redone, so a delivered work VM is never entered for it (02 §4.3).
	{"work.software", CreateOnly},
	{"work.meridian", CreateOnly},
	{"work.meridianPorts", Mutable},
}

// HostConfigMutability is 02 §2.1 as data.
var HostConfigMutability = []FieldRule{
	{"identity", Immutable},
	{"ssh.exposure", Immutable},
	{"ssh.passwordAuthentication", TrueToFalseOnly},
	{"ssh.maxAuthTries", Mutable},
	{"kernel.smt", Mutable},
	{"kernel.ipv6DefaultDisabled", Mutable},
	{"kernel.ksm", Immutable},
	{"services.rpcbind", Immutable},
	{"storage.local.content", Mutable},
	{"storage.dataDisks", AppendOnlyList},
	{"firewall.enabled", Mutable},
	{"firewall.localNetwork", Immutable},
	{"firewall.extraRules", Mutable},
	{"sdn", Immutable},
	{"pools", AppendOnlySet},
	{"capacity", Mutable},
	{"policies", Mutable},
}

// TemplateMutability is 02 §3.1: everything but state is immutable.
var TemplateMutability = []FieldRule{
	{"state", Mutable},
	{"role", Immutable},
	{"vmid", Immutable},
	{"storage", Immutable},
	{"buildAddress", Immutable},
	{"image", Immutable},
	{"recipe", Immutable},
	{"sizes", Immutable},
}

// AccessPointMutability is 02 §10.1 as data. The entries of accounts are
// replaced as a whole list: adding, removing and changing accounts are all
// allowed.
var AccessPointMutability = []FieldRule{
	{"state", StateNoReturn},
	{"vmid", Immutable},
	{"incarnation", IncreaseOnly},
	{"template", CreateOnly},
	{"storage", Immutable},
	{"sizes", CreateOnly},
	{"address", Immutable},
	{"exposure.basePort", Mutable},
	{"accounts", Mutable},
}

// MutabilityTable returns the table for a kind.
func MutabilityTable(kind string) []FieldRule {
	switch kind {
	case KindTenant:
		return TenantMutability
	case KindHostConfig:
		return HostConfigMutability
	case KindTemplate:
		return TemplateMutability
	case KindAccessPoint:
		return AccessPointMutability
	}
	if ek, ok := Extra(kind); ok {
		return ek.Mutability
	}
	return nil
}

// RuleFor returns the most specific rule matching path. Unlisted paths are
// immutable: a field nobody classified must not change silently.
func RuleFor(kind, path string) FieldRule {
	best := FieldRule{Path: "", Mut: Immutable}
	for _, r := range MutabilityTable(kind) {
		if path == r.Path || strings.HasPrefix(path, r.Path+".") {
			if len(r.Path) > len(best.Path) {
				best = r
			}
		}
	}
	return best
}

// CheckMutability compares two specs of the same resource and returns an
// ImmutableFieldChanged error for the first forbidden change.
func CheckMutability(kind string, oldSpec, newSpec []byte) error {
	o, err := decodeGeneric(oldSpec)
	if err != nil {
		return err
	}
	n, err := decodeGeneric(newSpec)
	if err != nil {
		return err
	}
	if kind == KindTenant {
		var before, after struct {
			Work struct {
				Incarnation   int64
				Meridian      *MeridianSpec
				MeridianPorts []int
			}
		}
		if err := json.Unmarshal(oldSpec, &before); err != nil {
			return err
		}
		if err := json.Unmarshal(newSpec, &after); err != nil {
			return err
		}
		if before.Work.Incarnation == after.Work.Incarnation {
			if before.Work.Meridian != nil && !reflect.DeepEqual(before.Work.Meridian, after.Work.Meridian) {
				return immErr("work.meridian", "cannot change an instance binding before replacement")
			}
			for _, p := range before.Work.MeridianPorts {
				if _, ok := slices.BinarySearch(after.Work.MeridianPorts, p); !ok {
					return immErr("work.meridianPorts", "cannot remove protected ports before replacement")
				}
			}
		}
	}
	if kind == KindHostConfig {
		// The one family change allowed: the old family to the new, as
		// migrate-objects issues it (02 §2.1, 04 §15.4). The old spec is
		// moved to the new family first and the rest is checked as usual.
		o = migratedFamily(o, n)
	}
	var changed []string
	diffPaths(o, n, "", kind, &changed)
	sort.Strings(changed)
	for _, p := range changed {
		r := RuleFor(kind, p)
		ov, _ := lookup(o, p)
		nv, _ := lookup(n, p)
		if err := checkRule(r, p, ov, nv); err != nil {
			return err
		}
	}
	return nil
}

func immErr(p, why string) error {
	return Errf(CodeImmutableFieldChanged, "%s: %s", p, why).WithDetail("field", p)
}

func checkRule(r FieldRule, p string, ov, nv any) error {
	switch r.Mut {
	case Mutable, CreateOnly:
		return nil
	case Immutable:
		return immErr(p, "field is immutable")
	case IncreaseOnly:
		oi, ok1 := asInt(ov)
		ni, ok2 := asInt(nv)
		if !ok1 || !ok2 || ni < oi {
			return immErr(p, "may only increase")
		}
		return nil
	case StateNoReturn:
		if ov == StateAbsent && nv != StateAbsent {
			return immErr(p, "cannot change back from Absent")
		}
		return nil
	case TrueToFalseOnly:
		if ov == false && nv != false {
			return immErr(p, "may only change from true to false")
		}
		return nil
	case AppendOnlySet:
		os, ns := asStrings(ov), asStrings(nv)
		have := map[string]bool{}
		for _, s := range ns {
			have[s] = true
		}
		for _, s := range os {
			if !have[s] {
				return immErr(p, fmt.Sprintf("entry %q may not be removed", s))
			}
		}
		return nil
	case AppendOnlyList:
		oa, _ := ov.([]any)
		na, _ := nv.([]any)
		byName := map[string]any{}
		for _, e := range na {
			if m, ok := e.(map[string]any); ok {
				if name, ok := m["name"].(string); ok {
					byName[name] = e
				}
			}
		}
		for _, e := range oa {
			m, _ := e.(map[string]any)
			name, _ := m["name"].(string)
			ne, ok := byName[name]
			if !ok {
				return immErr(p, fmt.Sprintf("item %q may not be removed", name))
			}
			if !reflect.DeepEqual(e, ne) {
				return immErr(p, fmt.Sprintf("item %q may not be changed", name))
			}
		}
		return nil
	}
	return immErr(p, "unknown rule")
}

// diffPaths collects the paths whose values differ. Descent stops at the
// path of a rule (rules apply to whole subtrees) and at arrays.
func diffPaths(o, n any, path, kind string, out *[]string) {
	if reflect.DeepEqual(o, n) {
		return
	}
	if path != "" {
		if r := RuleFor(kind, path); r.Path == path {
			*out = append(*out, path)
			return
		}
	}
	om, ok1 := o.(map[string]any)
	nm, ok2 := n.(map[string]any)
	if !ok1 || !ok2 {
		*out = append(*out, path)
		return
	}
	keys := map[string]bool{}
	for k := range om {
		keys[k] = true
	}
	for k := range nm {
		keys[k] = true
	}
	for k := range keys {
		diffPaths(om[k], nm[k], joinPath(path, k), kind, out)
	}
}

func decodeGeneric(b []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, Errf(CodeSchemaInvalidValue, "invalid JSON: %v", err)
	}
	return v, nil
}

func asInt(v any) (int64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	i, err := n.Int64()
	return i, err == nil
}

func asStrings(v any) []string {
	a, _ := v.([]any)
	out := make([]string, 0, len(a))
	for _, e := range a {
		if s, ok := e.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// migratedFamily returns old moved to the claudam family when old is a cc
// HostConfig and newSpec a claudam one (the zone; the platform VNet key,
// its value kept; the family's three pools replaced, other pools kept,
// the set sorted), on the generic decoded JSON so that nothing else is
// rewritten. Any other pair comes back unchanged, so moving back or a
// partial move still fails the sdn and pools rules.
func migratedFamily(oldSpec, newSpec any) any {
	zoneOf := func(v any) string {
		m, _ := v.(map[string]any)
		sdn, _ := m["sdn"].(map[string]any)
		z, _ := sdn["zone"].(string)
		return z
	}
	if zoneOf(oldSpec) != core.LegacySDNZone || zoneOf(newSpec) != core.SDNZone {
		return oldSpec
	}
	o, err := decodeGeneric(mustJSON(oldSpec))
	if err != nil {
		return oldSpec
	}
	m := o.(map[string]any)
	sdn := m["sdn"].(map[string]any)
	sdn["zone"] = core.SDNZone
	if vn, ok := sdn["vnets"].(map[string]any); ok {
		if v, ok := vn[core.LegacyVNetPlat]; ok {
			delete(vn, core.LegacyVNetPlat)
			vn[core.VNetPlat] = v
		}
	}
	if pools, ok := m["pools"].([]any); ok {
		var out []string
		for _, p := range pools {
			if s, ok := p.(string); ok && !slices.Contains(core.CC.Pools(), s) && !slices.Contains(core.Claudam.Pools(), s) {
				out = append(out, s)
			}
		}
		out = append(out, core.Claudam.Pools()...)
		sort.Strings(out)
		list := make([]any, len(out))
		for i, s := range out {
			list[i] = s
		}
		m["pools"] = list
	}
	return m
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}
