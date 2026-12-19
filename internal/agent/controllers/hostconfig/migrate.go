package hostconfig

// Moving the host's PVE objects to the new naming family (04 §15.4): the
// control plane sends a HostConfig whose sdn.zone, platform VNet and pools
// are the new family's (HostConfigSpec.InFamily); SDNReady, PoolsReady and
// ObjectsMigrated converge to it by the normal reconcile, no action.

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"claudam/internal/agent/executors/pve"
	"claudam/internal/agent/sdntx"
	"claudam/internal/agent/vmfw"
	"claudam/internal/core"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
)

const (
	opPoolsMove   = "host.pools.move"
	opPoolsDelete = "host.pools.delete"
	opMigrateVM   = "host.migrate.vm"
	opMigrateFW   = "host.migrate.fw"
)

// ---------- SDN (04 §15.4.1) ----------

// Keys PVE's SDN listings carry that are not options (07 §2.30).
var (
	zoneListKeys   = map[string]bool{"zone": true, "type": true, "digest": true, "state": true, "pending": true}
	vnetListKeys   = map[string]bool{"vnet": true, "zone": true, "type": true, "digest": true, "state": true, "pending": true}
	subnetListKeys = map[string]bool{"subnet": true, "id": true, "cidr": true, "zone": true, "network": true, "mask": true,
		"vnet": true, "type": true, "digest": true, "state": true, "pending": true}
)

// zoneOptionsCopied are the legacy zone's options the new zone takes over;
// any other option stops the migration (04 §15.4.1).
var zoneOptionsCopied = []string{"dns", "dnszone", "mtu", "nodes", "reversedns"}

// platVNetCopied are the platform VNet's keys plat takes over from ccplat.
var platVNetCopied = []string{"isolate-ports", "vlanaware"}

type legacySubnet struct {
	id, cidr, gateway string
	snat              bool
}

func (s legacySubnet) params() pve.Params {
	p := pve.Params{"subnet": s.cidr, "type": "subnet"}
	if s.gateway != "" {
		p["gateway"] = s.gateway
	}
	if s.snat {
		p["snat"] = 1
	}
	return p
}

// relabel turns a marker of the old family ("cc:…") into the new
// family's, the rest unchanged; ok is false for anything else.
func relabel(s string) (string, bool) {
	m, ok := core.ParseMarker(s)
	if !ok || !m.Family.Legacy {
		return "", false
	}
	rest, _ := strings.CutPrefix(strings.TrimSpace(s), core.CC.Mark(""))
	return core.Claudam.Mark(rest), true
}

func unsupported(format string, args ...any) error {
	return reconcile.Blocked(resources.ReasonLegacyZoneUnsupported, format, args...)
}

// legacyZone reads the pending SDN view and returns the platform's zone of
// the old family: cczone, when it holds gwout or ccplat. vnets are the
// VNets in it.
func legacyZone(ctx context.Context, pc *pve.Client) (zone map[string]string, vnets []map[string]string, all []map[string]string, err error) {
	zones, err := pc.SDNObjects(ctx, "zones", true)
	if err != nil {
		return nil, nil, nil, err
	}
	for _, z := range zones {
		if z["zone"] == core.LegacySDNZone && z["state"] != "deleted" {
			zone = z
		}
	}
	if zone == nil {
		return nil, nil, nil, nil
	}
	all, err = pc.SDNObjects(ctx, "vnets", true)
	if err != nil {
		return nil, nil, nil, err
	}
	held := false
	for _, v := range all {
		if v["zone"] != core.LegacySDNZone || v["state"] == "deleted" {
			continue
		}
		vnets = append(vnets, v)
		held = held || v["vnet"] == gwoutVNet || v["vnet"] == core.LegacyVNetPlat
	}
	if !held {
		return nil, nil, nil, nil
	}
	sort.Slice(vnets, func(i, j int) bool { return vnets[i]["vnet"] < vnets[j]["vnet"] })
	return zone, vnets, all, nil
}

// SDNMigration observes SDN and returns the one transaction that moves
// the platform's VNets from the old family's zone into the new one (04
// §15.4.1), or nil when there is no such zone. It refuses (Blocked) what
// it cannot move without changing more than the platform's bridges. The
// rehearsal program (test/sdnrehearse) runs it too.
func SDNMigration(ctx context.Context, pc *pve.Client, owner reconcile.Owner) (*sdntx.Change, error) {
	zone, vnets, all, err := legacyZone(ctx, pc)
	if err != nil || zone == nil {
		return nil, err
	}
	zones, err := pc.SDNObjects(ctx, "zones", true)
	if err != nil {
		return nil, err
	}
	for _, z := range zones {
		if z["zone"] == core.SDNZone && z["state"] != "deleted" {
			return nil, reconcile.Blocked(resources.BlockedOwnershipConflict, "SDN zone %s already exists next to %s; the agent did not create it", core.SDNZone, core.LegacySDNZone)
		}
	}
	for _, v := range all {
		if v["vnet"] == core.VNetPlat && v["state"] != "deleted" {
			return nil, reconcile.Blocked(resources.BlockedOwnershipConflict, "VNet %s already exists in zone %s; the agent did not create it", core.VNetPlat, v["zone"])
		}
	}
	if zone["state"] != "" {
		return nil, reconcile.Blocked(sdntx.ReasonForeignPending, "SDN zone %s has unapplied changes", core.LegacySDNZone)
	}
	if zone["type"] != "simple" {
		return nil, unsupported("SDN zone %s has type %s, not simple", core.LegacySDNZone, zone["type"])
	}
	zp := pve.Params{"zone": core.SDNZone, "type": "simple"}
	for _, k := range pve.SortedKeys(zone) {
		v := zone[k]
		switch {
		case zoneListKeys[k] || v == "":
		case slices.Contains(zoneOptionsCopied, k):
			zp[k] = v
		default:
			return nil, unsupported("SDN zone %s has %s=%s; the migration only moves zones without IPAM, DHCP or VRF options", core.LegacySDNZone, k, v)
		}
	}
	writes := []sdntx.Write{{Method: http.MethodPost, Path: "zones", Params: zp}}
	var touched, present, lingering []string
	subnets := map[string][]legacySubnet{}
	var plat map[string]string
	for _, v := range vnets {
		name := v["vnet"]
		if v["state"] != "" {
			return nil, reconcile.Blocked(sdntx.ReasonForeignPending, "VNet %s has unapplied changes", name)
		}
		if name == core.LegacyVNetPlat {
			for _, k := range pve.SortedKeys(v) {
				if !vnetListKeys[k] && k != "alias" && !slices.Contains(platVNetCopied, k) && v[k] != "" {
					return nil, unsupported("VNet %s has %s=%s, which the migration does not carry over", name, k, v[k])
				}
			}
			plat = v
		}
		subs, err := pc.Subnets(ctx, name)
		if err != nil {
			return nil, err
		}
		for _, s := range subs {
			if s["state"] == "deleted" {
				continue
			}
			if s["state"] != "" {
				return nil, reconcile.Blocked(sdntx.ReasonForeignPending, "a subnet of VNet %s has unapplied changes", name)
			}
			for _, k := range pve.SortedKeys(s) {
				val := s[k]
				switch {
				case subnetListKeys[k] || k == "gateway" || k == "snat":
				case k == "dhcp-range" && (val == "" || val == "[]" || val == "null"):
				case val != "":
					return nil, unsupported("subnet %s of VNet %s has %s=%s; the migration only moves subnets without DHCP or DNS options", s["subnet"], name, k, val)
				}
			}
			subnets[name] = append(subnets[name], legacySubnet{id: s["subnet"], cidr: s["cidr"], gateway: s["gateway"], snat: s["snat"] == "1"})
		}
		sort.Slice(subnets[name], func(i, j int) bool { return subnets[name][i].id < subnets[name][j].id })
		touched = append(touched, name)
	}
	dropSubnets := func(name string) {
		for _, s := range subnets[name] {
			writes = append(writes, sdntx.Write{Method: http.MethodDelete, Path: "vnets/" + name + "/subnets/" + s.id})
		}
	}
	addSubnets := func(vnet string, from []legacySubnet) {
		for _, s := range from {
			writes = append(writes, sdntx.Write{Method: http.MethodPost, Path: "vnets/" + vnet + "/subnets", Params: s.params()})
		}
	}
	// Every VNet but ccplat changes zone; a subnet's id carries the zone,
	// and PVE changes a VNet's zone only without subnets (07 §2.30).
	for _, v := range vnets {
		name := v["vnet"]
		if name == core.LegacyVNetPlat {
			continue
		}
		dropSubnets(name)
		p := pve.Params{"zone": core.SDNZone}
		if a, ok := relabel(v["alias"]); ok {
			p["alias"] = a
		}
		writes = append(writes, sdntx.Write{Method: http.MethodPut, Path: "vnets/" + name, Params: p})
		addSubnets(name, subnets[name])
		present = append(present, name)
	}
	// ccplat becomes plat: deleted and created anew, so one network is
	// never on two bridges at once.
	if plat != nil {
		dropSubnets(core.LegacyVNetPlat)
		writes = append(writes, sdntx.Write{Method: http.MethodDelete, Path: "vnets/" + core.LegacyVNetPlat})
		p := pve.Params{"vnet": core.VNetPlat, "zone": core.SDNZone}
		for _, k := range platVNetCopied {
			if plat[k] == "1" {
				p[k] = 1
			}
		}
		if a, ok := relabel(plat["alias"]); ok {
			p["alias"] = a
		} else if plat["alias"] != "" {
			p["alias"] = plat["alias"]
		}
		writes = append(writes, sdntx.Write{Method: http.MethodPost, Path: "vnets", Params: p})
		addSubnets(core.VNetPlat, subnets[core.LegacyVNetPlat])
		touched = append(touched, core.VNetPlat)
		present = append(present, core.VNetPlat)
		// The access point's NIC is still on ccplat, so the reload keeps
		// its bridge in the kernel; ObjectsMigrated moves the NIC and
		// sweeps it (04 §15.4.1, §15.4.3, 07 §2.31).
		lingering = append(lingering, core.LegacyVNetPlat)
	}
	// Last: PVE refuses to delete a zone that still has VNets.
	writes = append(writes, sdntx.Write{Method: http.MethodDelete, Path: "zones/" + core.LegacySDNZone})
	return &sdntx.Change{Owner: owner, VNets: touched, Writes: writes, Present: present, Lingering: lingering}, nil
}

// legacyZoneHeld reports whether the old family's zone still holds the
// platform's VNets.
func (c *Controller) legacyZoneHeld(ctx context.Context) (bool, error) {
	zone, _, _, err := legacyZone(ctx, c.A.PVE)
	return zone != nil, err
}

// ---------- pools (04 §15.4.2) ----------

// legacyPools pairs each pool of the old family with the new family's.
var legacyPools = [][2]string{
	{core.CC.PoolGateway(), core.Claudam.PoolGateway()},
	{core.CC.PoolTemplate(), core.Claudam.PoolTemplate()},
	{core.CC.PoolWork(), core.Claudam.PoolWork()},
}

// movePools moves the VMs of the old family's pools to the new ones and
// deletes the emptied old pools. The new pools exist by then.
func (c *Controller) movePools(ctx context.Context, owner reconcile.Owner, have map[string]bool) error {
	pc := c.A.PVE
	for _, pair := range legacyPools {
		old, nw := pair[0], pair[1]
		if !have[old] {
			continue
		}
		members, err := pc.PoolMembers(ctx, old)
		if err != nil {
			return err
		}
		// Read before every move: a VM already moved is no longer listed,
		// so a move sent before a crash is not sent again.
		for _, m := range members {
			if m["type"] != "qemu" && m["type"] != "lxc" {
				continue
			}
			vmid, err := strconv.Atoi(m["vmid"])
			if err != nil {
				return fmt.Errorf("pool %s lists %q without a VMID", old, m["id"])
			}
			if err := c.A.Engine.Do(ctx, reconcile.Op{Name: opPoolsMove, Owner: owner, ObjectType: "pool", ObjectID: nw + "/" + m["vmid"], NoIntent: true,
				Send: func(ctx context.Context) (string, error) { return "", pc.MoveToPool(ctx, nw, vmid) }}); err != nil {
				return err
			}
		}
		if members, err = pc.PoolMembers(ctx, old); err != nil {
			return err
		}
		if len(members) > 0 {
			var left []string
			for _, m := range members {
				left = append(left, m["id"])
			}
			sort.Strings(left)
			return reconcile.Blocked(resources.ReasonLegacyPoolNotEmpty, "pool %s still holds %s; the agent only moves VMs", old, strings.Join(left, ", "))
		}
		if err := c.A.Engine.Do(ctx, reconcile.Op{Name: opPoolsDelete, Owner: owner, ObjectType: "pool", ObjectID: old, NoIntent: true,
			Send: func(ctx context.Context) (string, error) { return "", pc.DeletePool(ctx, old) }}); err != nil {
			return err
		}
	}
	return nil
}

// ---------- VMs (04 §15.4.3) ----------

// vmMove is what ObjectsMigrated still changes on one VM.
type vmMove struct {
	vmid   int
	cfg    map[string]string
	marker core.Marker
	access bool        // the access point: written last (04 §15.4.3)
	params pve.Params  // the config keys to write; empty: none
	rules  []vmfw.Rule // the firewall rules to write; nil: none
}

var netKey = regexp.MustCompile(`^net[0-9]+$`)

// NICsToPlat returns the config keys that move the NICs of cfg on ccplat
// to plat, everything else on them kept (04 §15.4.3); empty when none is
// on ccplat.
func NICsToPlat(cfg map[string]string) pve.Params {
	p := pve.Params{}
	for k, v := range cfg {
		if !netKey.MatchString(k) {
			continue
		}
		if n, ok := bridgeTo(v, core.LegacyVNetPlat, core.VNetPlat); ok {
			p[k] = n
		}
	}
	return p
}

// renamed returns the new family's value when cur is exactly the old
// family's; values someone changed are left alone.
func renamed(p pve.Params, key, cur, old, nw string) {
	if cur == old {
		p[key] = nw
	}
}

// bridgeTo returns a net value with bridge=from replaced by bridge=to,
// everything else kept; ok is false when it is not on from.
func bridgeTo(v, from, to string) (string, bool) {
	parts := strings.Split(v, ",")
	for i, p := range parts {
		if p == "bridge="+from {
			parts[i] = "bridge=" + to
			return strings.Join(parts, ","), true
		}
	}
	return v, false
}

// relabelRules returns the VM firewall rules with the old family's comment
// prefix replaced, in order, or nil when no rule carries it.
//
// The rewrite adds the new rules on top in reverse order and then deletes
// the old ones bottom up (vmfw.Writer), so a crash in between leaves the
// last k relabelled rules on top of all n old ones (k < n), or all n
// relabelled rules on top of the first k old ones. The gateway's and the
// access point's rules all carry a marker, so both shapes are told apart
// by counting, and the original list is rewritten, not the mix: no rule
// ends up twice. Anything else is relabelled in place.
func relabelRules(have []vmfw.Rule) []vmfw.Rule {
	oldP, newP := core.CC.Mark(""), core.Claudam.Mark("")
	fix := func(rs []vmfw.Rule) []vmfw.Rule {
		out := slices.Clone(rs)
		for i := range out {
			if s, ok := strings.CutPrefix(out[i].Comment, oldP); ok {
				out[i].Comment = newP + s
			}
		}
		return out
	}
	top := 0
	for top < len(have) && strings.HasPrefix(have[top].Comment, newP) {
		top++
	}
	rest := have[top:]
	if len(rest) == 0 {
		return nil
	}
	if !slices.ContainsFunc(rest, func(r vmfw.Rule) bool { return !strings.HasPrefix(r.Comment, oldP) }) {
		a, b := have[:top], fix(rest)
		switch {
		case len(a) <= len(b) && slices.Equal(b[len(b)-len(a):], a):
			return b // stopped while adding
		case len(a) > len(b) && slices.Equal(a[:len(b)], b):
			return slices.Clone(a) // stopped while deleting
		}
	}
	if !slices.ContainsFunc(have, func(r vmfw.Rule) bool { return strings.HasPrefix(r.Comment, oldP) }) {
		return nil
	}
	return fix(have)
}

// objectsPlan lists the VMs still to migrate: every VM with a marker of
// either family (04 §15.4.3).
func (c *Controller) objectsPlan(ctx context.Context) ([]vmMove, error) {
	pc := c.A.PVE
	vms, err := pc.ListVMs(ctx)
	if err != nil {
		return nil, err
	}
	sort.Slice(vms, func(i, j int) bool { return vms[i].VMID < vms[j].VMID })
	var out []vmMove
	for _, v := range vms {
		cfg, ok, err := pc.VMConfig(ctx, v.VMID)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		m, ok := core.ParseMarker(cfg["description"])
		if !ok {
			continue
		}
		mv := vmMove{vmid: v.VMID, cfg: cfg, marker: m, params: pve.Params{}}
		if d, ok := relabel(cfg["description"]); ok {
			mv.params["description"] = d
		}
		fw := false
		switch {
		case m.Platform && m.Role == core.MarkerRoleAccess:
			renamed(mv.params, "name", cfg["name"], core.CC.AccessVMName(), core.Claudam.AccessVMName())
			renamed(mv.params, "tags", cfg["tags"], core.CC.AccessVMName(), core.Claudam.AccessVMName())
			maps.Copy(mv.params, NICsToPlat(cfg))
			mv.access, fw = true, true
		case m.Template != "":
			renamed(mv.params, "name", cfg["name"], core.CC.TemplateVMName(m.Template), core.Claudam.TemplateVMName(m.Template))
			renamed(mv.params, "tags", cfg["tags"], core.CC.PoolTemplate(), core.Claudam.PoolTemplate())
		case m.Tenant != "" && m.Role == core.MarkerRoleGateway:
			renamed(mv.params, "name", cfg["name"], core.CC.GatewayVMName(m.Tenant), core.Claudam.GatewayVMName(m.Tenant))
			renamed(mv.params, "tags", cfg["tags"], core.CC.PoolGateway(), core.Claudam.PoolGateway())
			fw = true
		}
		// Work VMs: the description only; the name is the guest's
		// hostname (07 §2.28).
		if fw {
			raw, err := pc.FirewallRules(ctx, pc.VMFirewallScope(v.VMID))
			if err != nil {
				return nil, err
			}
			have := make([]vmfw.Rule, 0, len(raw))
			for _, r := range raw {
				have = append(have, vmfw.RuleFromPVE(r))
			}
			mv.rules = relabelRules(have)
		}
		if len(mv.params) > 0 || mv.rules != nil {
			out = append(out, mv)
		}
	}
	return out, nil
}

// waitSDN: VMs to migrate move after the SDN segment (the access point's
// NIC goes to plat, which must be in the kernel for the hotplug).
func (c *Controller) waitSDN(ctx context.Context) error {
	held, err := c.legacyZoneHeld(ctx)
	if err != nil {
		return err
	}
	if held {
		return reconcile.InProgress("waiting for SDNReady: zone %s still holds the platform's VNets", core.LegacySDNZone)
	}
	up, _, err := c.SDN.KernelBridge(ctx, core.VNetPlat)
	if err != nil {
		return err
	}
	if !up {
		return reconcile.InProgress("waiting for SDNReady: bridge %s is not up", core.VNetPlat)
	}
	return nil
}

// checkObjects: nothing left to change on the VMs and no ccplat bridge in
// the kernel (04 §15.4.3).
func (c *Controller) checkObjects(ctx context.Context, spec *resources.HostConfigSpec) (bool, error) {
	if spec.Names().Legacy {
		return true, nil
	}
	plan, err := c.objectsPlan(ctx)
	if err != nil {
		return false, err
	}
	if len(plan) == 0 {
		there, _, err := c.SDN.KernelBridge(ctx, core.LegacyVNetPlat)
		if err != nil || !there {
			return err == nil, err
		}
	}
	return false, c.waitSDN(ctx)
}

func (c *Controller) applyObjects(ctx context.Context, owner reconcile.Owner, spec *resources.HostConfigSpec) error {
	if spec.Names().Legacy {
		return nil
	}
	plan, err := c.objectsPlan(ctx)
	if err != nil {
		return err
	}
	if err := c.waitSDN(ctx); err != nil {
		return err
	}
	// The access point last: moving its NIC to plat cuts it off until the
	// sweep below has removed ccplat (04 §15.4.1, 07 §2.31), so nothing
	// else runs in between.
	sort.SliceStable(plan, func(i, j int) bool { return !plan[i].access && plan[j].access })
	pc := c.A.PVE
	var busy *resources.VMBusy
	apBusy := false
	for _, mv := range plan {
		// A locked VM or one with an active task is in progress (04 §4.1):
		// not touched this round.
		b, err := pc.Busy(ctx, mv.vmid, mv.cfg)
		if err != nil {
			return err
		}
		if b != nil {
			if busy == nil {
				busy = b
			}
			apBusy = apBusy || mv.access
			continue
		}
		if err := writeVM(ctx, c.A.Engine, pc, owner, mv, c.sameVM(mv.vmid, mv.marker)); err != nil {
			return err
		}
	}
	// A busy access point still has its NIC on ccplat.
	if !apBusy {
		if err := c.SDN.Sweep(ctx, owner, []string{core.LegacyVNetPlat}); err != nil {
			return err
		}
	}
	if busy != nil {
		return pve.BusyError(busy)
	}
	return nil
}

// writeVM writes what the migration changes on one VM (04 §15.4.3): the
// VM firewall's comments first, then the config in one PUT carrying the
// digest read (PVE refuses when it changed since, 07 §2.30). there, when
// set, runs before every write.
func writeVM(ctx context.Context, eng *reconcile.Engine, pc *pve.Client, owner reconcile.Owner, mv vmMove, there func(context.Context) error) error {
	if mv.rules != nil {
		// Only the comments differ: the rules themselves are the ones the
		// VM has, so nothing opens or closes.
		w := vmfw.Writer{Engine: eng, PVE: pc, Op: opMigrateFW, Owner: owner, VMID: mv.vmid, There: there}
		if err := w.WriteRules(ctx, mv.rules); err != nil {
			return err
		}
	}
	if len(mv.params) == 0 {
		return nil
	}
	p := maps.Clone(mv.params)
	if d := mv.cfg["digest"]; d != "" {
		p["digest"] = d
	}
	return eng.Do(ctx, reconcile.Op{Name: opMigrateVM, Owner: owner, ObjectType: "vm", ObjectID: strconv.Itoa(mv.vmid), NoIntent: true,
		Send: func(ctx context.Context) (string, error) {
			if there != nil {
				if err := there(ctx); err != nil {
					return "", err
				}
			}
			return "", pc.SetConfig(ctx, mv.vmid, p)
		}})
}

// MoveToPlat moves the NICs of VM vmid that are on ccplat to plat the way
// ObjectsMigrated moves the access point's (04 §15.4.3), and returns the
// config keys it wrote, none when no NIC is on ccplat. A locked or busy
// VM is in progress. The rehearsal program (test/sdnrehearse) runs it on
// a stand-in VM, followed by sdntx.Manager.Sweep as applyObjects does.
func MoveToPlat(ctx context.Context, eng *reconcile.Engine, pc *pve.Client, owner reconcile.Owner, vmid int) (pve.Params, error) {
	cfg, ok, err := pc.VMConfig(ctx, vmid)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("VM %d does not exist", vmid)
	}
	mv := vmMove{vmid: vmid, cfg: cfg, access: true, params: NICsToPlat(cfg)}
	if len(mv.params) == 0 {
		return mv.params, nil
	}
	if b, err := pc.Busy(ctx, vmid, cfg); err != nil {
		return nil, err
	} else if b != nil {
		return nil, pve.BusyError(b)
	}
	return mv.params, writeVM(ctx, eng, pc, owner, mv, nil)
}

// sameVM checks, before each write, that the VM still carries the marker
// it was planned with, in either family's spelling.
func (c *Controller) sameVM(vmid int, want core.Marker) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		cfg, ok, err := c.A.PVE.VMConfig(ctx, vmid)
		if err != nil {
			return err
		}
		m, mine := core.ParseMarker(cfg["description"])
		if !ok || !mine || m.Platform != want.Platform || !maps.Equal(m.Raw, want.Raw) {
			return reconcile.Transient("", "VM %d is no longer the VM the migration planned for", vmid)
		}
		return nil
	}
}
