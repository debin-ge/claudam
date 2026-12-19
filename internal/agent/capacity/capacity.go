// Package capacity gathers the inputs of the admission function (01 §6.7)
// from the node: physical facts, the capacity policy of HostConfig and the
// footprint of every non-template VM. The Tenant controller admits with it
// and the HostConfig controller reports it (02 §2.2 status.capacity).
package capacity

import (
	"context"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"claudam/internal/agent/executors/pve"
	"claudam/internal/core"
	"claudam/internal/resources"
)

var diskKeyRE = regexp.MustCompile(`^(scsi|virtio|sata|ide)\d+$`)

// Footprint is a VM's resources from its config.
func Footprint(name string, cfg map[string]string) core.VM {
	vm := core.VM{Name: name, Cores: 1, MemoryMiB: 512, DiskGiB: map[string]int64{}}
	if n, err := strconv.Atoi(cfg["cores"]); err == nil && n > 0 {
		vm.Cores = n
	}
	if n, err := strconv.Atoi(cfg["sockets"]); err == nil && n > 0 {
		vm.Cores *= n
	}
	if n, err := strconv.ParseInt(cfg["memory"], 10, 64); err == nil && n > 0 {
		vm.MemoryMiB = n
	}
	for k, v := range cfg {
		if !diskKeyRE.MatchString(k) || strings.Contains(v, "media=cdrom") || strings.Contains(v, "cloudinit") {
			continue
		}
		first, _, _ := strings.Cut(v, ",")
		storage, _, ok := strings.Cut(first, ":")
		if !ok {
			continue
		}
		vm.DiskGiB[storage] += DiskGiB(v)
	}
	return vm
}

// DiskGiB reads the size= option of a disk value, rounded up to GiB
// (a bare number is bytes).
func DiskGiB(v string) int64 {
	for _, p := range strings.Split(v, ",") {
		k, s, ok := strings.Cut(p, "=")
		if !ok || k != "size" || s == "" {
			continue
		}
		unit := s[len(s)-1]
		n, err := strconv.ParseFloat(strings.TrimRight(s, "KMGTkmgt"), 64)
		if err != nil {
			return 0
		}
		switch unit {
		case 'T', 't':
			n *= 1024
		case 'M', 'm':
			n /= 1024
		case 'K', 'k':
			n /= 1024 * 1024
		case 'G', 'g':
		default:
			n /= 1024 * 1024 * 1024
		}
		return int64(n + 0.999)
	}
	return 0
}

// Policy turns HostConfig.spec.capacity into the admission policy.
func Policy(c resources.CapacitySpec) core.Policy {
	return core.Policy{CPURatioPercent: c.CPURatioPercent, MemoryReserveMiB: c.MemoryReserveMiB,
		MemoryMarginPercent: c.MemoryMarginPercent, VMOverheadMiB: c.VMOverheadMiB, DiskReserveGiB: c.DiskReserveGiB,
		Platform: core.VM{Name: "platform", Cores: c.PlatformReserve.Cores, MemoryMiB: c.PlatformReserve.MemoryMiB,
			DiskGiB: map[string]int64{c.PlatformReserve.Storage: c.PlatformReserve.DiskGiB}}}
}

// Inputs are the arguments of core.Admit for one node.
type Inputs struct {
	Host     core.HostResources
	Policy   core.Policy
	Existing []core.VM
	Platform *core.VM
}

// Threads maps PVE's thread count to the host's online one (Agent.Threads).
type Threads func(pveThreads int) (int, error)

// Gather reads the node. Only the storages listed take part in the disk
// dimension; VMs in skip are left out (a VM being replaced). threads
// counts online CPUs on the host (04 §4.5 Admitted).
func Gather(ctx context.Context, pc *pve.Client, threads Threads, spec *resources.HostConfigSpec, hostNumber int, storages []string, skip map[int]bool) (Inputs, error) {
	var in Inputs
	ns, err := pc.NodeStatus(ctx)
	if err != nil {
		return in, err
	}
	if ns.Threads, err = threads(ns.Threads); err != nil {
		return in, err
	}
	want := map[string]bool{}
	for _, s := range storages {
		want[s] = true
	}
	in.Host = core.HostResources{Threads: ns.Threads, MemoryMiB: ns.MemoryBytes / (1 << 20), StorageGiB: map[string]int64{}}
	for s := range want {
		st, err := pc.StorageStatus(ctx, s)
		if err != nil {
			return in, err
		}
		in.Host.StorageGiB[s] = st.Total / (1 << 30)
	}
	keep := func(vm core.VM) core.VM {
		for s := range vm.DiskGiB {
			if !want[s] {
				delete(vm.DiskGiB, s)
			}
		}
		return vm
	}
	in.Policy = Policy(spec.Capacity)
	in.Policy.Platform = keep(in.Policy.Platform)
	vms, err := pc.ListVMs(ctx)
	if err != nil {
		return in, err
	}
	pfID := core.PlatformVMID(hostNumber)
	for _, v := range vms {
		if v.Template || skip[v.VMID] {
			continue
		}
		cfg, ok, err := pc.VMConfig(ctx, v.VMID)
		if err != nil {
			return in, err
		}
		if !ok || cfg["template"] == "1" {
			continue
		}
		fp := keep(Footprint(strconv.Itoa(v.VMID), cfg))
		if v.VMID == pfID {
			in.Platform = &fp
			continue
		}
		in.Existing = append(in.Existing, fp)
	}
	return in, nil
}

// Admit evaluates request (restricted to the gathered storages).
func (in Inputs) Admit(request []core.VM) core.Result {
	req := make([]core.VM, len(request))
	for i, r := range request {
		d := map[string]int64{}
		for s, g := range r.DiskGiB {
			if _, ok := in.Host.StorageGiB[s]; ok {
				d[s] = g
			}
		}
		r.DiskGiB = d
		req[i] = r
	}
	return core.Admit(in.Host, in.Policy, in.Existing, in.Platform, req)
}

// Storages lists the storages HostConfig declares: local and the data disks.
func Storages(spec *resources.HostConfigSpec) []string {
	out := []string{"local"}
	for _, d := range spec.Storage.DataDisks {
		out = append(out, d.Name)
	}
	sort.Strings(out[1:])
	return out
}

// ReportOf turns an admission result without request into the report.
func ReportOf(r core.Result) resources.CapacityReport {
	out := resources.CapacityReport{CPU: resources.CapacityCPU{LimitCores: r.CPU.Limit, UsedCores: r.CPU.Used},
		Memory: resources.CapacityMemory{LimitMiB: r.Memory.Limit, UsedMiB: r.Memory.Used}, Storage: map[string]resources.CapacityStorage{}}
	for n, u := range r.Storage {
		out.Storage[n] = resources.CapacityStorage{LimitGiB: u.Limit, UsedGiB: u.Used}
	}
	return out
}
