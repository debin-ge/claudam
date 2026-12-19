// Package host is the agent's local (non-PVE) executor: files, commands and
// systemd on the host itself. All paths go through config.Paths so tests can
// run against a temporary root.
package host

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"claudam/internal/agent"
	"claudam/internal/agent/config"
)

// Host implements agent.Host.
type Host struct {
	Paths config.Paths
	Run   Runner
}

// New builds a host executor running real commands.
func New(p config.Paths) *Host { return &Host{Paths: p, Run: ExecRunner{Timeout: time.Minute}} }

// BootID reads the kernel boot id.
func (h *Host) BootID() (string, error) {
	b, err := os.ReadFile(h.Paths.Abs("/proc/sys/kernel/random/boot_id"))
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(string(b))
	if id == "" {
		return "", errors.New("empty boot id")
	}
	return id, nil
}

// Facts reports host-only facts (03 §2.1). A fact that cannot be read is
// left at its zero value rather than failing the whole collection.
func (h *Host) Facts(ctx context.Context) (agent.HostFacts, error) {
	f := agent.HostFacts{Packages: map[string]string{}, Disks: []agent.DiskFact{}, PhysicalDisks: []agent.PhysicalDiskFact{}}
	if _, err := os.Stat(h.Paths.Abs("/etc/network/interfaces.new")); err == nil {
		f.PendingNetworkChanges = true
	}
	if h.Run == nil {
		return f, nil
	}
	if out, err := h.Run.Run(ctx, nil, "pveversion", "-v"); err == nil {
		f.Packages = ParsePackages(string(out))
	}
	if disks, err := ListDisks(ctx, h.Run, h.Paths); err == nil {
		direct, physical, _ := ReadHealth(ctx, h.Run, disks)
		for _, d := range disks {
			state, wear := HealthSummary(direct[d.Name].Raw)
			id := PreferredByID(d.ByID)
			if id == "" {
				id = d.Name
			}
			f.Disks = append(f.Disks, agent.DiskFact{ByID: id, SizeBytes: d.SizeBytes, Model: d.Model, WearPercent: wear, Health: state})
		}
		for _, pd := range physical {
			state, wear := HealthSummary(pd.Raw)
			f.PhysicalDisks = append(f.PhysicalDisks, agent.PhysicalDiskFact{Device: pd.Device, Model: pd.Model, Serial: pd.Serial,
				WearPercent: wear, Health: state})
		}
	}
	if out, err := h.Run.Run(ctx, nil, "timedatectl", "show", "-p", "NTPSynchronized", "--value"); err == nil {
		f.TimeSynchronized = strings.TrimSpace(string(out)) == "yes"
	}
	if b, err := os.ReadFile(h.Paths.Abs("/sys/devices/system/cpu/smt/control")); err == nil {
		f.SMT = strings.TrimSpace(string(b)) == "on"
	}
	// Same reading as RootLoginProtected (04 §4.7); a file that does not
	// parse counts as no second factor here, the observer reports why.
	f.RootSecondFactor, _ = ReadRootSecondFactor(h.Paths.Abs(TFAConfigPath))
	return f, nil
}

// interestingPackages are the pveversion lines the facts report.
var interestingPackages = []string{"proxmox-ve", "pve-manager", "qemu-server", "pve-firewall", "libpve-network-perl",
	"ifupdown2", "pve-qemu-kvm", "pve-kernel", "proxmox-kernel"}

// ParsePackages reads `pveversion -v`.
func ParsePackages(out string) map[string]string {
	pk := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		k, val, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		for _, want := range interestingPackages {
			if k == want || strings.HasPrefix(k, want+"-") {
				pk[k] = strings.TrimSpace(val)
			}
		}
	}
	return pk
}

// CPUOnline is the kernel's list of online logical CPUs.
const CPUOnline = "/sys/devices/system/cpu/online"

// OnlineThreads counts the logical CPUs the kernel has online (SMT off
// takes the siblings offline). PVE's cpuinfo.cpus is read once per PVE
// process and stays stale (07 §2.7).
func (h *Host) OnlineThreads() (int, error) {
	b, err := os.ReadFile(h.Paths.Abs(CPUOnline))
	if err != nil {
		return 0, err
	}
	return ParseCPUList(string(b))
}

// ParseCPUList counts the CPUs in a kernel cpulist such as "0-19" or
// "0-3,8,10-11".
func ParseCPUList(s string) (int, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, errors.New("empty cpu list")
	}
	n := 0
	for _, part := range strings.Split(s, ",") {
		lo, hi, isRange := strings.Cut(part, "-")
		a, err := strconv.Atoi(lo)
		if err != nil {
			return 0, fmt.Errorf("cpu list %q: %w", s, err)
		}
		b := a
		if isRange {
			if b, err = strconv.Atoi(hi); err != nil {
				return 0, fmt.Errorf("cpu list %q: %w", s, err)
			}
		}
		if a < 0 || b < a {
			return 0, fmt.Errorf("cpu list %q: bad range", s)
		}
		n += b - a + 1
	}
	return n, nil
}
