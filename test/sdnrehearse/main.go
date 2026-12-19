//go:build sdnrehearse

// Command sdnrehearse runs the SDN segment of the move to the new naming
// family (04 §15.4.1) and, with -ap-vmid, the access point's part of
// ObjectsMigrated (04 §15.4.3) once against a real PVE node, for the
// rehearsal in the nested PVE before the real host (04 §15.4.7, 06 M11).
// It is built only with the sdnrehearse tag and is in no installed
// program.
//
// It plans the transaction as SDNReady does (hostconfig.SDNMigration),
// runs it through sdntx with every check of 04 §4.2 (interfaces.new,
// lock, dry-run diff, apply, the node's reload, vmbr0, bridges in the
// kernel), then prints zones, VNets, subnets and the kernel's bridges.
// ccplat stays in the kernel while a VM's NIC is on it (07 §2.31). With
// -ap-vmid it then moves that VM's NICs from ccplat to plat
// (hostconfig.MoveToPlat, the code ObjectsMigrated runs for the access
// point) and sweeps ccplat right after (sdntx.Manager.Sweep: one more SDN
// apply), and requires ccplat gone from the kernel. The kernel is read
// the agent's way (ip -j link show) and checked against
// /sys/class/net/<bridge>/brif. It keeps its own local database in a
// temporary directory and touches no pool and no other VM. The token is
// read from a file; it never appears on the command line or in the
// output.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"claudam/internal/agent/controllers/hostconfig"
	"claudam/internal/agent/executors/host"
	"claudam/internal/agent/executors/pve"
	"claudam/internal/agent/invariants"
	"claudam/internal/agent/sdntx"
	"claudam/internal/core"
	"claudam/internal/reconcile"
	"claudam/internal/store/sqlite"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "sdnrehearse:", err)
		os.Exit(1)
	}
}

func run() error {
	node := flag.String("node", "", "PVE node name")
	tokenFile := flag.String("token-file", "", "file holding the API token as USER@REALM!TOKENID=SECRET")
	fingerprint := flag.String("fingerprint", "", "SHA-256 fingerprint of the certificate on port 8006")
	publicAddress := flag.String("public-address", "", "the address of the WAN bridge")
	wanBridge := flag.String("wan-bridge", "vmbr0", "the WAN bridge")
	endpoint := flag.String("endpoint", "https://127.0.0.1:8006", "PVE API endpoint")
	apVMID := flag.Int("ap-vmid", 0, "after the SDN segment, move this VM's NICs from ccplat to plat and sweep ccplat (04 §15.4.3)")
	dryRun := flag.Bool("dry-run", false, "only print what the migration would write")
	flag.Parse()
	if *node == "" || *tokenFile == "" || *fingerprint == "" || *publicAddress == "" {
		flag.Usage()
		return errors.New("-node, -token-file, -fingerprint and -public-address are required")
	}
	id, secret, err := pve.LoadToken(*tokenFile)
	if err != nil {
		return fmt.Errorf("token: %w", err)
	}
	ctx := context.Background()
	pc := pve.New(pve.Config{Endpoint: *endpoint, Node: *node, TokenID: id, TokenSecret: secret,
		CertFingerprint: pve.NormalizeFingerprint(*fingerprint), RequestTimeout: 30 * time.Second})

	dir, err := os.MkdirTemp("", "sdnrehearse-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	db, err := sqlite.Open(filepath.Join(dir, "rehearse.db"), sqlite.Options{})
	if err != nil {
		return err
	}
	defer db.Close()
	clock := reconcile.NewRealClock()
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	eng := &reconcile.Engine{DB: db, Clock: clock, Tasks: pc, TaskPoll: time.Second}
	m := &sdntx.Manager{Root: "/", Node: *node, PVE: pc, Run: host.ExecRunner{Timeout: time.Minute}, DB: db, Engine: eng, Clock: clock, Log: log,
		Identity: invariants.Identity{Node: *node, PublicAddress: *publicAddress, WANBridge: *wanBridge}}
	r := &rehearsal{pc: pc, m: m}

	fmt.Println("== before")
	if err := r.show(ctx); err != nil {
		return err
	}
	if err := m.CheckUplink(ctx); err != nil {
		return fmt.Errorf("%s before the migration: %w", *wanBridge, err)
	}
	owner := reconcile.Owner{Kind: "Rehearsal", Name: *node}
	ch, err := hostconfig.SDNMigration(ctx, pc, owner)
	if err != nil {
		return fmt.Errorf("the migration is refused (%s): %w", reconcile.ReasonOf(err), err)
	}
	if ch == nil {
		fmt.Printf("no zone %s holding gwout or %s: the SDN segment is done\n", core.LegacySDNZone, core.LegacyVNetPlat)
	} else {
		fmt.Println("== the transaction")
		for i, w := range ch.Writes {
			fmt.Printf("%2d %-6s %s %s\n", i+1, w.Method, w.Path, params(w.Params))
		}
		fmt.Printf("VNets checked in the dry-run: %s; bridges after: present %s, may stay %s\n",
			strings.Join(ch.VNets, " "), strings.Join(ch.Present, " "), strings.Join(ch.Lingering, " "))
	}
	if *apVMID != 0 {
		cfg, ok, err := pc.VMConfig(ctx, *apVMID)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("VM %d does not exist", *apVMID)
		}
		p := hostconfig.NICsToPlat(cfg)
		if len(p) == 0 {
			fmt.Printf("VM %d: no NIC on %s\n", *apVMID, core.LegacyVNetPlat)
		}
		for _, k := range slices.Sorted(maps.Keys(p)) {
			fmt.Printf("VM %d: %s %s -> %v\n", *apVMID, k, cfg[k], p[k])
		}
	}
	if *dryRun {
		return nil
	}
	if ch != nil {
		start := time.Now()
		if err := settle(ctx, m, func() error { return m.Commit(ctx, *ch) }); err != nil {
			return fmt.Errorf("the transaction failed (%s): %w", reconcile.ReasonOf(err), err)
		}
		fmt.Printf("== applied in %s\n", time.Since(start).Round(time.Second))
	}
	if err := r.verifySDN(ctx); err != nil {
		return err
	}
	if *apVMID == 0 {
		fmt.Println("== verified (SDN segment)")
		return nil
	}
	fmt.Printf("== VM %d to %s, then sweep %s\n", *apVMID, core.VNetPlat, core.LegacyVNetPlat)
	start := time.Now()
	written, err := hostconfig.MoveToPlat(ctx, eng, pc, owner, *apVMID)
	if err != nil {
		return fmt.Errorf("moving the NICs of VM %d failed (%s): %w", *apVMID, reconcile.ReasonOf(err), err)
	}
	fmt.Printf("VM %d: wrote %s after %s\n", *apVMID, params(written), time.Since(start).Round(time.Millisecond))
	err = settle(ctx, m, func() error { return m.Sweep(ctx, owner, []string{core.LegacyVNetPlat}) })
	if err != nil {
		_ = r.show(ctx)
		return fmt.Errorf("sweeping %s failed (%s): %w", core.LegacyVNetPlat, reconcile.ReasonOf(err), err)
	}
	fmt.Printf("== NICs moved and %s swept in %s\n", core.LegacyVNetPlat, time.Since(start).Round(time.Second))
	if err := r.show(ctx); err != nil {
		return err
	}
	var bad []string
	if links, err := m.KernelLinks(ctx); err != nil {
		bad = append(bad, err.Error())
	} else {
		if _, ok := links[core.LegacyVNetPlat]; ok {
			bad = append(bad, "bridge "+core.LegacyVNetPlat+" is still in the kernel")
		}
		if _, ok := links[core.VNetPlat]; !ok {
			bad = append(bad, "bridge "+core.VNetPlat+" is not in the kernel")
		}
	}
	if err := m.CheckUplink(ctx); err != nil {
		bad = append(bad, err.Error())
	}
	bad = append(bad, r.mismatch...)
	if len(bad) > 0 {
		return errors.New("not verified: " + strings.Join(bad, "; "))
	}
	fmt.Println("== verified")
	return nil
}

// settle runs fn; while the node reload is still running, recovery waits
// for it as the agent's next pass would (04 §4.2), and fn runs again.
func settle(ctx context.Context, m *sdntx.Manager, fn func() error) error {
	start := time.Now()
	err := fn()
	for reconcile.ClassOf(err) == reconcile.ClassInProgress && time.Since(start) < 10*time.Minute {
		time.Sleep(2 * time.Second)
		if err = m.Recover(ctx); err == nil {
			err = fn()
		}
	}
	return err
}

type rehearsal struct {
	pc *pve.Client
	m  *sdntx.Manager
	// mismatch: where ip -j link show and /sys/class/net disagree.
	mismatch []string
}

// verifySDN checks the end state of 04 §15.4.1 and prints it.
func (r *rehearsal) verifySDN(ctx context.Context) error {
	if err := r.show(ctx); err != nil {
		return err
	}
	var bad []string
	zones, err := r.pc.SDNObjects(ctx, "zones", true)
	if err != nil {
		return err
	}
	for _, z := range zones {
		if z["state"] != "" {
			bad = append(bad, "zone "+z["zone"]+" has unapplied changes")
		}
		if z["zone"] == core.LegacySDNZone {
			bad = append(bad, "zone "+core.LegacySDNZone+" is still there")
		}
	}
	vnets, err := r.pc.SDNObjects(ctx, "vnets", true)
	if err != nil {
		return err
	}
	in := map[string]string{}
	for _, v := range vnets {
		in[v["vnet"]] = v["zone"]
		if v["state"] != "" {
			bad = append(bad, "VNet "+v["vnet"]+" has unapplied changes")
		}
	}
	for _, v := range []string{core.VNetGwout, core.VNetPlat} {
		if in[v] != core.SDNZone {
			bad = append(bad, fmt.Sprintf("VNet %s is in zone %q, not %s", v, in[v], core.SDNZone))
		}
	}
	if _, ok := in[core.LegacyVNetPlat]; ok {
		bad = append(bad, "VNet "+core.LegacyVNetPlat+" is still there")
	}
	// PVE's listing is the configuration (07 §2.31).
	br, err := r.pc.Bridges(ctx)
	if err != nil {
		return err
	}
	if _, ok := br[core.LegacyVNetPlat]; ok {
		bad = append(bad, "bridge "+core.LegacyVNetPlat+" is still configured")
	}
	links, err := r.m.KernelLinks(ctx)
	if err != nil {
		return err
	}
	for v, zone := range in {
		if zone != core.SDNZone {
			continue
		}
		if _, ok := links[v]; !ok {
			bad = append(bad, "bridge "+v+" is not in the kernel")
		}
	}
	for _, v := range []string{core.VNetGwout, core.VNetPlat} {
		if addrs, err := r.m.BridgeAddrs(ctx, v); err != nil || len(addrs) == 0 {
			bad = append(bad, fmt.Sprintf("bridge %s has no address (%v)", v, err))
		}
	}
	if _, ok := links[core.LegacyVNetPlat]; ok {
		fmt.Printf("%s is still in the kernel with %s on it: expected while a VM's NIC is on it (04 §15.4.1)\n",
			core.LegacyVNetPlat, strings.Join(ports(links, core.LegacyVNetPlat), ", "))
	}
	if err := r.m.CheckUplink(ctx); err != nil {
		bad = append(bad, err.Error())
	}
	bad = append(bad, r.mismatch...)
	if len(bad) > 0 {
		return errors.New("not verified: " + strings.Join(bad, "; "))
	}
	return nil
}

func ports(links map[string]string, bridge string) []string {
	var out []string
	for name, master := range links {
		if master == bridge {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// show prints zones, VNets with their subnets, the platform's bridges as
// the kernel has them (addresses, ports, checked against sysfs) and the
// routes on them.
func (r *rehearsal) show(ctx context.Context) error {
	zones, err := r.pc.SDNObjects(ctx, "zones", true)
	if err != nil {
		return err
	}
	for _, z := range zones {
		fmt.Printf("zone %s type=%s%s\n", z["zone"], z["type"], state(z))
	}
	vnets, err := r.pc.SDNObjects(ctx, "vnets", true)
	if err != nil {
		return err
	}
	sort.Slice(vnets, func(i, j int) bool { return vnets[i]["vnet"] < vnets[j]["vnet"] })
	for _, v := range vnets {
		fmt.Printf("vnet %s zone=%s alias=%q isolate-ports=%s%s\n", v["vnet"], v["zone"], v["alias"], v["isolate-ports"], state(v))
		subs, err := r.pc.Subnets(ctx, v["vnet"])
		if err != nil {
			return err
		}
		for _, s := range subs {
			fmt.Printf("  subnet %s gateway=%s snat=%s%s\n", s["subnet"], s["gateway"], s["snat"], state(s))
		}
	}
	links, err := r.m.KernelLinks(ctx)
	if err != nil {
		return err
	}
	var names []string
	for b, master := range links {
		if master != "" {
			continue
		}
		if slices.Contains([]string{r.m.Identity.WANBridge, core.VNetGwout, core.VNetPlat, core.LegacyVNetPlat}, b) || strings.HasPrefix(b, "tn") {
			names = append(names, b)
		}
	}
	sort.Strings(names)
	for _, b := range names {
		addrs, err := r.m.BridgeAddrs(ctx, b)
		if err != nil {
			addrs = []string{"(" + err.Error() + ")"}
		}
		p := ports(links, b)
		fmt.Printf("bridge %s %s ports: %s\n", b, strings.Join(addrs, " "), strings.Join(p, " "))
		// The agent's reading against the kernel's sysfs (07 §2.31).
		var sys []string
		if es, err := os.ReadDir(filepath.Join("/sys/class/net", b, "brif")); err == nil {
			for _, e := range es {
				sys = append(sys, e.Name())
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		sort.Strings(sys)
		if !slices.Equal(p, sys) {
			msg := fmt.Sprintf("ports of %s: ip -j link show has %v, /sys/class/net/%s/brif has %v", b, p, b, sys)
			fmt.Println("MISMATCH " + msg)
			if !slices.Contains(r.mismatch, msg) {
				r.mismatch = append(r.mismatch, msg)
			}
		}
	}
	out, err := r.m.Run.Run(ctx, nil, "ip", "-4", "route", "show")
	if err != nil {
		return fmt.Errorf("ip route: %w", err)
	}
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		for _, b := range []string{core.VNetGwout, core.VNetPlat, core.LegacyVNetPlat} {
			if strings.Contains(l, " dev "+b+" ") || strings.HasSuffix(l, " dev "+b) {
				fmt.Println("route " + l)
			}
		}
	}
	return nil
}

func state(o map[string]string) string {
	if o["state"] == "" {
		return ""
	}
	return " state=" + o["state"]
}

func params(p pve.Params) string {
	keys := make([]string, 0, len(p))
	for k := range p {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []string
	for _, k := range keys {
		out = append(out, fmt.Sprintf("%s=%v", k, p[k]))
	}
	return strings.Join(out, " ")
}
