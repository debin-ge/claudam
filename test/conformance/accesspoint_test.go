package conformance

import (
	"context"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"claudam/internal/agent/controllers/accesspoint"
	"claudam/internal/agent/executors/pve"
	"claudam/internal/agent/vmconf"
	"claudam/internal/agent/vmfw"
	"claudam/internal/core"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
	"claudam/test/fakepve"
)

// TestAccessPointReadBack reads back the access point VM through the PVE
// interfaces M8 started to use (06 §3, 10 M8-07; 07 §2.19): the VM sits in
// no pool (cloned without pool), net0 is on plat with the firewall on,
// plat is applied, and the VM firewall's two rules (the outbound one
// included) read back to the digest the agent computes.
//
// Against the real PVE it only reads, and skips until an access point has
// been built there. Against the fake the access point is first built with
// the agent's own calls.
func TestAccessPointReadBack(t *testing.T) {
	for _, tg := range targets(t) {
		t.Run(tg.name, func(t *testing.T) {
			ctx := context.Background()
			c := tg.c
			if tg.srv != nil {
				buildAccessPoint(t, ctx, tg.srv, c)
			}
			vmid, cfg, found := findAccessPoint(t, ctx, c)
			if !found {
				t.Skip("no access point VM on this host yet")
			}
			host := (vmid - 100) / 10000
			if host < core.MinHostNumber || host > core.MaxHostNumber || core.PlatformVMID(host) != vmid {
				t.Fatalf("access point on VMID %d, not a platform VMID", vmid)
			}

			net := map[string]string{}
			for _, part := range strings.Split(cfg["net0"], ",") {
				k, v, _ := strings.Cut(part, "=")
				net[k] = v
			}
			if net["bridge"] != core.VNetPlat || net["firewall"] != "1" || vmconf.NetMAC(cfg["net0"]) == "" {
				t.Fatalf("net0 %q", cfg["net0"])
			}
			br, err := c.Bridges(ctx)
			if err != nil {
				t.Fatalf("bridges: %v", err)
			}
			if _, ok := br[core.VNetPlat]; !ok {
				t.Fatalf("%s is not applied: %v", core.VNetPlat, br)
			}

			pools, err := c.Pools(ctx)
			if err != nil {
				t.Fatalf("pools: %v", err)
			}
			if !pools[core.Claudam.PoolTemplate()] {
				t.Fatalf("pool %s not visible: %v", core.Claudam.PoolTemplate(), pools)
			}
			for id := range pools {
				for _, m := range poolMembers(t, ctx, c, id) {
					if int(pve.Int(m["vmid"])) == vmid {
						t.Fatalf("access point is a member of pool %s: %v", id, m)
					}
				}
			}

			spec := resources.AccessPointSpec{Address: core.AccessPointAddress(host)}
			obs, err := vmfw.Observe(ctx, c, vmid, accesspoint.DesiredFirewall(host, &spec, core.Claudam).Options)
			if err != nil {
				t.Fatalf("firewall: %v", err)
			}
			if len(obs.Rules) != 2 {
				t.Fatalf("rules %+v", obs.Rules)
			}
			lo, hi, ok := strings.Cut(obs.Rules[0].DPort, ":")
			first, err1 := strconv.Atoi(lo)
			last, err2 := strconv.Atoi(hi)
			base := first - core.MinSlot
			if !ok || err1 != nil || err2 != nil || last-first != core.MaxSlot-core.MinSlot || core.CheckAccessBasePort(base) != nil {
				t.Fatalf("inbound rule port %q", obs.Rules[0].DPort)
			}
			if out := obs.Rules[1]; out.Type != "out" || out.Dest != core.GwoutSubnet(host) || out.DPort != strconv.Itoa(core.RelayPort) {
				t.Fatalf("outbound rule %+v", out)
			}
			spec.Exposure.BasePort = base
			want := accesspoint.DesiredFirewall(host, &spec, core.Claudam)
			if obs.Digest() != want.Digest() || !vmfw.SameRules(obs.Rules, want.Rules) {
				t.Fatalf("firewall read back\n got %+v\nwant %+v", obs, want)
			}
		})
	}
}

// findAccessPoint finds the VM named claudam-ap carrying the access point
// marker.
func findAccessPoint(t *testing.T, ctx context.Context, c *pve.Client) (int, map[string]string, bool) {
	t.Helper()
	vms, err := c.ListVMs(ctx)
	if err != nil {
		t.Fatalf("vms: %v", err)
	}
	vmid, apCfg := 0, map[string]string(nil)
	for _, vm := range vms {
		if vm.Name != core.Claudam.AccessVMName() || vm.Template {
			continue
		}
		cfg, found, err := c.VMConfig(ctx, vm.VMID)
		if err != nil || !found {
			t.Fatalf("config of %d: %v %v", vm.VMID, found, err)
		}
		if m, ok := core.ParseMarker(cfg["description"]); !ok || !m.Platform || m.Role != core.MarkerRoleAccess {
			continue
		}
		if vmid != 0 {
			t.Fatalf("two access point VMs: %d and %d", vmid, vm.VMID)
		}
		vmid, apCfg = vm.VMID, cfg
	}
	return vmid, apCfg, vmid != 0
}

// poolMembers lists a pool's VMs the way 07 §2.19 says: with poolid and
// type=qemu; the members are on the single entry returned.
func poolMembers(t *testing.T, ctx context.Context, c *pve.Client, pool string) []map[string]any {
	t.Helper()
	var raw []map[string]any
	if err := c.Get(ctx, "/pools", url.Values{"poolid": {pool}, "type": {"qemu"}}, &raw); err != nil {
		t.Fatalf("pool %s: %v", pool, err)
	}
	if len(raw) != 1 || pve.Str(raw[0]["poolid"]) != pool {
		t.Fatalf("pool %s: %v", pool, raw)
	}
	list, ok := raw[0]["members"].([]any)
	if !ok {
		t.Fatalf("pool %s has no members array: %v", pool, raw[0])
	}
	var out []map[string]any
	for _, m := range list {
		mm, ok := m.(map[string]any)
		if !ok || pve.Str(mm["type"]) != "qemu" {
			t.Fatalf("pool %s member %v", pool, m)
		}
		out = append(out, mm)
	}
	return out
}

// buildAccessPoint builds host 1's access point in the fake with the
// calls the agent makes: plat through the SDN lock, the template as the
// Template controller leaves it, the clone without pool, net0 on plat,
// and the VM firewall through vmfw.Writer.
func buildAccessPoint(t *testing.T, ctx context.Context, srv *fakepve.Server, c *pve.Client) {
	t.Helper()
	const host = 1
	must := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("build %s: %v", what, err)
		}
	}
	must("pool", c.CreatePool(ctx, core.Claudam.PoolTemplate()))
	tok, err := c.SDNLock(ctx)
	must("sdn lock", err)
	must("zone", c.SDNCreate(ctx, "zones", pve.Params{"zone": "claudam", "type": "simple"}, tok))
	must("vnet", c.SDNCreate(ctx, "vnets", pve.Params{"vnet": core.VNetPlat, "zone": "claudam"}, tok))
	must("subnet", c.SDNCreate(ctx, "vnets/"+core.VNetPlat+"/subnets", pve.Params{"subnet": core.PlatSubnet(host), "type": "subnet",
		"gateway": core.PlatGateway(host), "snat": 1}, tok))
	upid, err := c.SDNApply(ctx, tok)
	waitTask(t, ctx, c, "sdn apply", upid, err)

	tpl, _ := core.TemplateVMIDRange(host)
	disk := "local:" + strconv.Itoa(tpl) + "/base-" + strconv.Itoa(tpl) + "-disk-0.qcow2"
	srv.AddVolume("local", fakepve.Volume{VolID: disk, VMID: tpl, Size: 4 << 30, Format: "qcow2", Content: "images"})
	srv.AddVM(fakepve.VM{VMID: tpl, Name: "claudam-tpl-ap-2026-12-1", Template: true, Pool: core.Claudam.PoolTemplate(), Config: map[string]string{
		"description": core.Claudam.TemplateVMMarker("ap-2026.12.1", core.MarkerRoleAccess), "template": "1", "cores": "1", "memory": "512",
		"scsi0": disk + ",discard=on,iothread=1,ssd=1,size=4G", "scsihw": "virtio-scsi-single", "agent": "enabled=1"}})

	vmid := core.PlatformVMID(host)
	upid, err = c.Clone(ctx, tpl, vmid, core.Claudam.AccessVMName(), core.Claudam.AccessPointVMMarker(1), "", "local")
	waitTask(t, ctx, c, "clone", upid, err)
	cfg, found, err := c.VMConfig(ctx, vmid)
	if err != nil || !found {
		t.Fatalf("build: clone config %v %v", found, err)
	}
	must("net0", c.SetConfig(ctx, vmid, pve.Params{"net0": vmconf.NetValue(cfg["net0"], core.VNetPlat, true)}))

	db, err := sqlite.Open(filepath.Join(t.TempDir(), "agent.db"), sqlite.Options{})
	must("db", err)
	t.Cleanup(func() { db.Close() })
	eng := &reconcile.Engine{DB: db, Clock: reconcile.NewRealClock(), Tasks: c, TaskPoll: 10 * time.Millisecond}
	spec := resources.AccessPointSpec{Address: core.AccessPointAddress(host), Exposure: resources.ExposureSpec{BasePort: core.AccessBasePortDefault}}
	w := vmfw.Writer{Engine: eng, PVE: c, Op: "conformance.ap.fw", Owner: reconcile.Owner{Kind: resources.KindAccessPoint, Name: "pve01"},
		VMID: vmid, There: func(context.Context) error { return nil }}
	must("firewall", w.Write(ctx, accesspoint.DesiredFirewall(host, &spec, core.Claudam)))
}

func waitTask(t *testing.T, ctx context.Context, c *pve.Client, what, upid string, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("build %s: %v", what, err)
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		st, err := c.TaskStatus(ctx, upid)
		if err != nil {
			t.Fatalf("build %s task: %v", what, err)
		}
		if !st.Running {
			if st.ExitStatus != "OK" {
				t.Fatalf("build %s: task ended %q", what, st.ExitStatus)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("build %s: task did not finish", what)
		}
	}
}
