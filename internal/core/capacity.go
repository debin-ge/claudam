package core

import "sort"

// Capacity admission (01 §6.7, 07 §3.5). The control-plane scheduler and the
// agent's Admitted step call exactly this function.

// HostResources are the physical facts of a host.
type HostResources struct {
	Threads   int
	MemoryMiB int64
	// StorageGiB maps storage name to capacity in GiB.
	StorageGiB map[string]int64
}

// Policy mirrors HostConfig.spec.capacity.
type Policy struct {
	CPURatioPercent     int
	MemoryReserveMiB    int64
	MemoryMarginPercent int
	VMOverheadMiB       int64
	DiskReserveGiB      map[string]int64
	Platform            VM // reserved platform access point
}

// VM is the resource footprint of one non-template VM.
type VM struct {
	Name      string
	Cores     int
	MemoryMiB int64
	// DiskGiB maps storage name to the nominal size of the VM's disks there.
	DiskGiB map[string]int64
}

// Usage is one dimension of the admission result.
type Usage struct {
	Limit     int64 `json:"limit"`
	Used      int64 `json:"used"`
	Requested int64 `json:"requested"`
}

// Fits reports whether used + requested fits the limit.
func (u Usage) Fits() bool { return u.Used+u.Requested <= u.Limit }

// Free is the remaining room before the request.
func (u Usage) Free() int64 { return u.Limit - u.Used }

// Result is the outcome of an admission check.
type Result struct {
	CPU     Usage            `json:"cpu"`
	Memory  Usage            `json:"memory"`
	Storage map[string]Usage `json:"storage"`
}

// Admitted reports whether every dimension fits.
func (r Result) Admitted() bool {
	if !r.CPU.Fits() || !r.Memory.Fits() {
		return false
	}
	for _, u := range r.Storage {
		if !u.Fits() {
			return false
		}
	}
	return true
}

// Shortfalls lists the failing dimensions as "cpu", "memory", "disk:<name>".
func (r Result) Shortfalls() []string {
	var out []string
	if !r.CPU.Fits() {
		out = append(out, "cpu")
	}
	if !r.Memory.Fits() {
		out = append(out, "memory")
	}
	names := make([]string, 0, len(r.Storage))
	for n := range r.Storage {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if !r.Storage[n].Fits() {
			out = append(out, "disk:"+n)
		}
	}
	return out
}

// CPULimit = ⌊threads × ratio⌋.
func CPULimit(threads, ratioPercent int) int64 {
	return int64(threads) * int64(ratioPercent) / 100
}

// MemoryLimitMiB = physical − reserve − physical × margin.
func MemoryLimitMiB(physMiB, reserveMiB int64, marginPercent int) int64 {
	return physMiB - reserveMiB - physMiB*int64(marginPercent)/100
}

// Admit evaluates request against existing VMs. platform is the actual
// platform access point VM if it exists (nil otherwise); it is accounted as
// the larger of the reserve and the actual footprint per dimension.
func Admit(h HostResources, p Policy, existing []VM, platform *VM, request []VM) Result {
	res := Result{
		CPU:     Usage{Limit: CPULimit(h.Threads, p.CPURatioPercent)},
		Memory:  Usage{Limit: MemoryLimitMiB(h.MemoryMiB, p.MemoryReserveMiB, p.MemoryMarginPercent)},
		Storage: map[string]Usage{},
	}
	for name, capGiB := range h.StorageGiB {
		res.Storage[name] = Usage{Limit: capGiB - p.DiskReserveGiB[name]}
	}
	add := func(dst *Usage, v int64) { dst.Used += v }
	addDisk := func(disks map[string]int64, requested bool) {
		for name, g := range disks {
			u := res.Storage[name]
			if requested {
				u.Requested += g
			} else {
				u.Used += g
			}
			res.Storage[name] = u
		}
	}

	pf := p.Platform
	if platform != nil {
		pf = maxVM(p.Platform, *platform)
	}
	add(&res.CPU, int64(pf.Cores))
	add(&res.Memory, pf.MemoryMiB+p.VMOverheadMiB)
	addDisk(pf.DiskGiB, false)

	for _, vm := range existing {
		add(&res.CPU, int64(vm.Cores))
		add(&res.Memory, vm.MemoryMiB+p.VMOverheadMiB)
		addDisk(vm.DiskGiB, false)
	}
	for _, vm := range request {
		res.CPU.Requested += int64(vm.Cores)
		res.Memory.Requested += vm.MemoryMiB + p.VMOverheadMiB
		addDisk(vm.DiskGiB, true)
	}
	return res
}

func maxVM(a, b VM) VM {
	out := VM{Name: b.Name, Cores: max(a.Cores, b.Cores), MemoryMiB: max(a.MemoryMiB, b.MemoryMiB), DiskGiB: map[string]int64{}}
	for k, v := range a.DiskGiB {
		out.DiskGiB[k] = v
	}
	for k, v := range b.DiskGiB {
		if v > out.DiskGiB[k] {
			out.DiskGiB[k] = v
		}
	}
	return out
}

// PickStorage returns the candidate storage with the largest nominal free
// space (limit − used), ties broken by name. Used by the scheduler (01 §8.2).
func PickStorage(r Result, candidates []string) string {
	best := ""
	var bestFree int64
	sorted := append([]string(nil), candidates...)
	sort.Strings(sorted)
	for _, c := range sorted {
		u, ok := r.Storage[c]
		if !ok {
			continue
		}
		if best == "" || u.Free() > bestFree {
			best, bestFree = c, u.Free()
		}
	}
	return best
}
