package core

import (
	"fmt"
	"net/netip"
)

// Ranges (07 §3.3).
const (
	MinHostNumber = 1
	MaxHostNumber = 99
	MinSlot       = 1
	MaxSlot       = 240

	TemplateVMIDFirst = 9000
	TemplateVMIDLast  = 9099
	BuildAddrFirst    = 2
	BuildAddrLast     = 9

	VNetGwout = "gwout"

	InnerGatewayAddress = "10.210.0.1/30"
	InnerWorkAddress    = "10.210.0.2/30"
	RelayPort           = 2222
)

func checkHost(h int) {
	if h < MinHostNumber || h > MaxHostNumber {
		panic(fmt.Sprintf("host number %d out of range", h))
	}
}

// WorkVMID = host × 10000 + 1000 + slot.
func WorkVMID(host, slot int) int { checkHost(host); return host*10000 + 1000 + slot }

// GatewayVMID = host × 10000 + 2000 + slot.
func GatewayVMID(host, slot int) int { checkHost(host); return host*10000 + 2000 + slot }

// PlatformVMID = host × 10000 + 100.
func PlatformVMID(host int) int { checkHost(host); return host*10000 + 100 }

// TemplateVMIDRange returns the inclusive template VMID range.
func TemplateVMIDRange(host int) (int, int) {
	checkHost(host)
	return host*10000 + TemplateVMIDFirst, host*10000 + TemplateVMIDLast
}

// GwoutSubnet = 10.200.<host>.0/24.
func GwoutSubnet(host int) string { checkHost(host); return fmt.Sprintf("10.200.%d.0/24", host) }

// GwoutGateway = 10.200.<host>.1.
func GwoutGateway(host int) string { checkHost(host); return fmt.Sprintf("10.200.%d.1", host) }

// PlatSubnet = 10.221.<host>.0/24.
func PlatSubnet(host int) string { checkHost(host); return fmt.Sprintf("10.221.%d.0/24", host) }

// PlatGateway = 10.221.<host>.1.
func PlatGateway(host int) string { checkHost(host); return fmt.Sprintf("10.221.%d.1", host) }

// PlatformAddress = 10.221.<host>.2 (the platform access point).
func PlatformAddress(host int) string { checkHost(host); return fmt.Sprintf("10.221.%d.2", host) }

// EgressAddress = 10.200.<host>.(10+slot)/24.
func EgressAddress(host, slot int) string {
	checkHost(host)
	return fmt.Sprintf("10.200.%d.%d/24", host, 10+slot)
}

// BuildAddress = 10.200.<host>.<n>/24 for n in 2..9.
func BuildAddress(host, n int) string {
	checkHost(host)
	return fmt.Sprintf("10.200.%d.%d/24", host, n)
}

// VMIDRole classifies a VMID within a host's ranges.
type VMIDRole int

const (
	VMIDOutside VMIDRole = iota
	VMIDWork
	VMIDGateway
	VMIDTemplate
	VMIDPlatform
)

// ClassifyVMID tells which platform range vmid falls in, and the slot for
// work/gateway VMIDs.
func ClassifyVMID(host, vmid int) (VMIDRole, int) {
	base := host * 10000
	switch {
	case vmid == base+100:
		return VMIDPlatform, 0
	case vmid >= base+1000+MinSlot && vmid <= base+1000+MaxSlot:
		return VMIDWork, vmid - base - 1000
	case vmid >= base+2000+MinSlot && vmid <= base+2000+MaxSlot:
		return VMIDGateway, vmid - base - 2000
	case vmid >= base+TemplateVMIDFirst && vmid <= base+TemplateVMIDLast:
		return VMIDTemplate, 0
	}
	return VMIDOutside, 0
}

// PlatformNetworks are the prefixes no proxy may live in (invariant 6).
func PlatformNetworks(host int) []netip.Prefix {
	return []netip.Prefix{
		netip.MustParsePrefix(GwoutSubnet(host)),
		netip.MustParsePrefix(PlatSubnet(host)),
		netip.MustParsePrefix("10.210.0.0/30"),
	}
}
