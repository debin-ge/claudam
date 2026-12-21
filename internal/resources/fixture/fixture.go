// Package fixture provides the example resources of docs/02-resources.md
// for tests. It contains no secret material: the password hash and public
// key are syntactically valid placeholders.
package fixture

import (
	"encoding/json"

	"claudam/internal/core"
	"claudam/internal/resources"
)

const (
	Node       = "pve01"
	HostNumber = 1
	TenantID   = "aB3xQ9"
)

// LegacyHostConfigSpec is HostConfigSpec in the cc naming family: a host
// set up before the rename to claudam (08 rule 3.5).
func LegacyHostConfigSpec() resources.HostConfigSpec {
	return HostConfigSpec().InFamily(core.CC)
}

func HostConfigSpec() resources.HostConfigSpec {
	return resources.HostConfigSpec{
		Identity: resources.HostIdentity{Node: Node, HostNumber: 1, WANBridge: "vmbr0", PublicAddress: "203.0.113.121"},
		SSH:      resources.SSHSpec{Exposure: "Open", PasswordAuthentication: false, MaxAuthTries: 3},
		Kernel:   resources.KernelSpec{SMT: "Off", IPv6DefaultDisabled: true, KSM: "Off"},
		Services: resources.ServicesSpec{Rpcbind: "Disabled"},
		Storage: resources.StorageSpec{
			Local: resources.LocalStorageSpec{Content: []string{"backup", "images", "import", "iso", "vztmpl"}},
			DataDisks: []resources.DataDiskSpec{{Name: "data2", DeviceByID: "scsi-3600605b00000000000000000000000",
				SizeBytes: 479559942144, Filesystem: "ext4", Content: []string{"images"}}},
		},
		Firewall: resources.FirewallSpec{Enabled: true, LocalNetwork: "203.0.113.121/32", ExtraRules: []resources.FirewallRule{
			{Iface: "vmbr0", Proto: "icmp", ICMPType: "echo-request", Comment: "ping"},
			{Iface: "enp3s0f1", Proto: "udp", Sport: 67, Dport: 68, Comment: "dhcp"},
		}},
		SDN: resources.SDNSpec{Zone: core.SDNZone, VNets: resources.SDNVNets{
			Gwout: resources.VNetSpec{Subnet: "10.200.1.0/24", Gateway: "10.200.1.1", SNAT: true, IsolatePorts: true},
			Plat:  &resources.VNetSpec{Subnet: "10.221.1.0/24", Gateway: "10.221.1.1", SNAT: true, IsolatePorts: false},
		}},
		Pools: core.Claudam.Pools(),
		Capacity: resources.CapacitySpec{CPURatioPercent: 150, MemoryReserveMiB: 4096, MemoryMarginPercent: 10, VMOverheadMiB: 256,
			DiskReserveGiB:  map[string]int64{"local": 50, "data2": 5},
			PlatformReserve: resources.PlatformReserveSpec{Cores: 4, MemoryMiB: 8192, DiskGiB: 50, Storage: "local"}},
		Policies: resources.PoliciesSpec{RetryBudget: 8, BackoffMaxSeconds: 600, DeleteQuotaPerHour: 3, FlapLimitPerHour: 5},
	}
}

func GatewayTemplateSpec() resources.TemplateSpec {
	return resources.TemplateSpec{
		State: "Present", Role: "Gateway", VMID: 19001, Storage: "local", BuildAddress: "10.200.1.9/24",
		Image: resources.ImageSpec{
			URL:      "https://dl-cdn.alpinelinux.org/alpine/v3.24/releases/cloud/generic_alpine-3.24.1-x86_64-bios-tiny-r0.qcow2",
			Checksum: "sha512:" + repeat("c2", 64),
			Filename: "alpine-3.24.1-tiny.qcow2",
		},
		// Recipe 2: claudam-gw (08 rule 3.5), the templates built before recipe 3
		// (08 rule 5.19); kept so the fixed digests below do not move.
		Recipe: resources.RecipeSpec{Version: 2, SingBox: &resources.ArtifactRef{
			URL:      "https://github.com/SagerNet/sing-box/releases/download/v1.14.8/sing-box-1.14.8-linux-amd64-musl.tar.gz",
			Checksum: "sha256:b7d7d02a8a91e0173988acf345454e982feedb9d97a17e92eca787f17207dbee",
		}},
		Sizes: resources.Sizes{Cores: 1, MemoryMiB: 512, DiskGiB: 2},
	}
}

func WorkTemplateSpec() resources.TemplateSpec {
	return resources.TemplateSpec{
		State: "Present", Role: "Work", VMID: 19002, Storage: "local", BuildAddress: "10.200.1.9/24",
		Image: resources.ImageSpec{
			URL:      "https://cloud-images.ubuntu.com/noble/current/noble-server-cloudimg-amd64.img",
			Checksum: "sha256:" + repeat("ab", 32),
			Filename: "noble-server-cloudimg-amd64.qcow2",
		},
		Recipe: resources.RecipeSpec{Version: 1},
		Sizes:  resources.Sizes{Cores: 2, MemoryMiB: 4096, DiskGiB: 40},
	}
}

func TenantSpec() resources.TenantSpec {
	return resources.TenantSpec{
		State: "Present", Slot: 7, Storage: "data2",
		Templates: resources.TenantTemplates{Gateway: "gw-2026.12.1", Work: "work-2026.12.1"},
		Network:   resources.TenantNetwork{VNet: "tnaB3xQ9"},
		Gateway: resources.GatewaySpec{
			VMID: 12007, Incarnation: 1, Sizes: resources.Sizes{Cores: 1, MemoryMiB: 512, DiskGiB: 2},
			EgressAddress: "10.200.1.17/24", InnerAddress: "10.210.0.1/30",
			Proxy:  resources.ProxySpec{Address: "1.2.3.161", Port: 17842, UDP: true, Credentials: resources.SecretRef{Name: "proxy-aB3xQ9", Version: 2}},
			Limits: resources.LimitsSpec{MaxConnections: 2048, NewTCPPerSecond: 200, NewUDPPerSecond: 100},
			Relay:  resources.RelaySpec{Port: 2222, AllowFrom: "10.221.1.2"},
			DNS:    resources.DNSSpec{DoH: "1.1.1.1"},
		},
		Work: resources.WorkSpec{
			VMID: 11007, Incarnation: 1, Sizes: resources.Sizes{Cores: 2, MemoryMiB: 4096, DiskGiB: 40},
			Address: "10.210.0.2/30", Power: "Unmanaged",
			RootPasswordHash: resources.SecretRef{Name: "workpw-aB3xQ9", Version: 1},
			// The key comment predates the rename to claudam; it is input to the
			// golden digests (02 §1.2), so it stays as it was.
			PlatformPublicKey: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFixtureFixtureFixtureFixtureFixtureFixture00 claudam-platform:aB3xQ9",
			DiskLimits: resources.DiskLimitsSpec{IOPSRead: 30000, IOPSWrite: 6000, MBpsRead: 160, MBpsWrite: 160,
				BurstIOPSRead: 60000, BurstIOPSWrite: 12000, BurstMBpsRead: 320, BurstMBpsWrite: 320, BurstSeconds: 60},
		},
	}
}

// AccessPoint fixtures (02 §10.1). The public keys are structurally valid
// placeholders, not real keys.
const (
	AccessPointName    = "ap-1"
	AccessTemplateName = "ap-2026.12.1"
	FixtureWorkHostKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGNjLWZpeHR1cmUtd29yay1ob3N0LWtleS1hQjN4UTku"
	FixtureTenantLogin = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGNjLWZpeHR1cmUtdGVuYW50LWxvZ2luLWtleS1hQjN4"
)

func AccessTemplateSpec() resources.TemplateSpec {
	return resources.TemplateSpec{
		State: "Present", Role: "Access", VMID: 19003, Storage: "local", BuildAddress: "10.200.1.9/24",
		Image: resources.ImageSpec{
			URL:      "https://dl-cdn.alpinelinux.org/alpine/v3.24/releases/cloud/generic_alpine-3.24.1-x86_64-bios-tiny-r0.qcow2",
			Checksum: "sha512:" + repeat("c2", 64),
			Filename: "alpine-3.24.1-tiny.qcow2",
		},
		Recipe: resources.RecipeSpec{Version: 2}, // claudam-ap (08 rule 3.5)
		// 03 §4.4: the build VM's sizes; the access point's own come from
		// AccessPoint.spec.sizes.
		Sizes: resources.Sizes{Cores: 1, MemoryMiB: 512, DiskGiB: 4},
	}
}

// AccessAccount is the account of the fixture tenant (TenantSpec, slot 7).
// SoftwareItems is a two-item install list as in 02 §4.1. The scripts are
// short stand-ins, not the shipped ones.
func SoftwareItems() []resources.SoftwareItem {
	return []resources.SoftwareItem{
		{Name: "nodejs", Revision: 1, Script: "set -eu\necho install node\n",
			Verify: "node --version && npm --version", TimeoutSeconds: 600},
		{Name: "meridian", Revision: 1, Script: "#!/bin/bash\nset -eu\necho install meridian\n",
			Verify: "command -v meridian && command -v claude", TimeoutSeconds: 900},
	}
}

func AccessAccount() resources.AccessAccount {
	return resources.AccessAccount{
		Tenant: TenantID, WorkIncarnation: 1, WorkHostKey: FixtureWorkHostKey,
		AuthorizedKeys: []string{FixtureTenantLogin},
		PlatformKey:    resources.SecretRef{Name: "platkey-" + TenantID, Version: 1},
		HostKey:        resources.SecretRef{Name: "aphost-" + TenantID, Version: 1},
	}
}

func AccessPointSpec() resources.AccessPointSpec {
	return resources.AccessPointSpec{
		State: "Present", VMID: 10100, Incarnation: 1, Template: AccessTemplateName, Storage: "local",
		Sizes:    resources.Sizes{Cores: 2, MemoryMiB: 2048, DiskGiB: 4},
		Address:  "10.221.1.2/24",
		Exposure: resources.ExposureSpec{BasePort: 20000},
		Accounts: []resources.AccessAccount{AccessAccount()},
	}
}

// Envelope builds a canonical envelope around spec.
func Envelope(kind, name string, gen int64, spec any) resources.Envelope {
	b, err := resources.EncodeSpec(spec)
	if err != nil {
		panic(err)
	}
	return resources.Envelope{APIVersion: resources.APIVersion, Kind: kind,
		Metadata: resources.Metadata{Name: name, Host: Node, Generation: gen}, Spec: b}
}

// EnvelopeBytes returns the JSON encoding of an envelope.
func EnvelopeBytes(e resources.Envelope) []byte {
	b, err := json.Marshal(e)
	if err != nil {
		panic(err)
	}
	return b
}

func repeat(s string, n int) string {
	out := ""
	for i := 0; i < n; i++ {
		out += s
	}
	return out
}
