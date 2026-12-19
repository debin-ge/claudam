package resources

import (
	"fmt"

	"claudam/internal/core"
)

// InitialHostConfig is the first HostConfig the control plane declares
// after enrollment (02 §2.3): the 02 §2.1 example values, with identity,
// local network and SDN subnets taken from the host, only the ping rule,
// and no data disks (formatting is never chosen automatically).
// TODO(owner): confirm the initial values (no data disk, ping-only rule; TODO-owner.md M3).
func InitialHostConfig(node string, hostNumber int, wanBridge, publicAddress string) HostConfigSpec {
	return HostConfigSpec{
		Identity: HostIdentity{Node: node, HostNumber: hostNumber, WANBridge: wanBridge, PublicAddress: publicAddress},
		SSH:      SSHSpec{Exposure: "Open", PasswordAuthentication: false, MaxAuthTries: 3},
		Kernel:   KernelSpec{SMT: "Off", IPv6DefaultDisabled: true, KSM: "Off"},
		Services: ServicesSpec{Rpcbind: "Disabled"},
		Storage: StorageSpec{
			Local:     LocalStorageSpec{Content: []string{"backup", "images", "import", "iso", "vztmpl"}},
			DataDisks: []DataDiskSpec{},
		},
		Firewall: FirewallSpec{Enabled: true, LocalNetwork: publicAddress + "/32", ExtraRules: []FirewallRule{
			{Iface: wanBridge, Proto: "icmp", ICMPType: "echo-request", Comment: "ping"},
		}},
		SDN: SDNSpec{Zone: core.SDNZone, VNets: SDNVNets{
			Gwout: VNetSpec{Subnet: fmt.Sprintf("10.200.%d.0/24", hostNumber), Gateway: fmt.Sprintf("10.200.%d.1", hostNumber),
				SNAT: true, IsolatePorts: true},
			Plat: &VNetSpec{Subnet: fmt.Sprintf("10.221.%d.0/24", hostNumber), Gateway: fmt.Sprintf("10.221.%d.1", hostNumber),
				SNAT: true, IsolatePorts: false},
		}},
		Pools: core.Claudam.Pools(),
		Capacity: CapacitySpec{CPURatioPercent: 150, MemoryReserveMiB: 4096, MemoryMarginPercent: 10, VMOverheadMiB: 256,
			DiskReserveGiB:  map[string]int64{"local": 50},
			PlatformReserve: PlatformReserveSpec{Cores: 4, MemoryMiB: 8192, DiskGiB: 50, Storage: "local"}},
		Policies: PoliciesSpec{RetryBudget: RetryBudgetDefault, BackoffMaxSeconds: int(StepBackoffMaxDefault.Seconds()),
			DeleteQuotaPerHour: DeleteQuotaDefault, FlapLimitPerHour: FlapLimitDefault},
	}
}
