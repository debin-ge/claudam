package capacity

import (
	"testing"

	"claudam/internal/core"
)

func TestDiskGiB(t *testing.T) {
	for v, want := range map[string]int64{
		"data2:vm-11007-disk-0,discard=on,size=40G": 40,
		"local:vm-1-disk-0,size=3584M":              4,
		"local:vm-1-disk-0,size=1T":                 1024,
		"local:vm-1-disk-0":                         0,
		"local:vm-1-disk-0,size=2147483648":         2,
	} {
		if got := DiskGiB(v); got != want {
			t.Errorf("DiskGiB(%q) = %d, want %d", v, got, want)
		}
	}
}

func TestFootprint(t *testing.T) {
	vm := Footprint("x", map[string]string{"cores": "2", "sockets": "2", "memory": "4096",
		"scsi0": "data2:vm-1-disk-0,size=40G", "scsi1": "local:vm-1-disk-1,size=2G",
		"ide2": "local:cloudinit,media=cdrom", "net0": "virtio=AA:BB,bridge=x"})
	if vm.Cores != 4 || vm.MemoryMiB != 4096 || vm.DiskGiB["data2"] != 40 || vm.DiskGiB["local"] != 2 || len(vm.DiskGiB) != 2 {
		t.Fatalf("footprint = %+v", vm)
	}
}

func TestAdmitKeepsGatheredStorages(t *testing.T) {
	in := Inputs{Host: core.HostResources{Threads: 20, MemoryMiB: 64000, StorageGiB: map[string]int64{"data2": 100}},
		Policy: core.Policy{CPURatioPercent: 150, VMOverheadMiB: 256, DiskReserveGiB: map[string]int64{"data2": 5}}}
	r := in.Admit([]core.VM{{Cores: 2, MemoryMiB: 4096, DiskGiB: map[string]int64{"data2": 40, "local": 2}}})
	if _, ok := r.Storage["local"]; ok {
		t.Fatal("a storage not gathered took part")
	}
	rep := ReportOf(r)
	if rep.CPU.LimitCores != 30 || rep.Storage["data2"].LimitGiB != 95 {
		t.Fatalf("report = %+v", rep)
	}
}
