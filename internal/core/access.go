package core

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
)

// Platform access point (02 §10, 04 §14, 08 rules 5.11–5.15). The control
// plane and the agent share these rules: the port a group is reachable on
// is derived here and nowhere else.

const (
	// AccessBasePortDefault is the control plane's default exposure.basePort
	// (08 rule 5.14).
	AccessBasePortDefault = 20000
	// AccessPortMin and AccessPortMax bound the whole external range
	// basePort+1 .. basePort+240 (invariant 14).
	AccessPortMin = 1024
	AccessPortMax = 32767
)

// AccessReservedPorts may never fall inside the external range
// (invariant 14): ssh, rpcbind, the gateway relay, 3128 (found listening
// on the host at takeover, 07 §1), the PVE web interface and the agent.
var AccessReservedPorts = []int{22, 111, RelayPort, 3128, 8006, 9443}

// AccessPortRange returns the first and last external port of a basePort.
func AccessPortRange(basePort int) (lo, hi int) { return basePort + MinSlot, basePort + MaxSlot }

// AccessPortSpan renders the range the way PVE firewall rules and iptables
// take it: "lo:hi" (07 §2.17, colon form only).
func AccessPortSpan(basePort int) string {
	lo, hi := AccessPortRange(basePort)
	return strconv.Itoa(lo) + ":" + strconv.Itoa(hi)
}

// CheckAccessBasePort reports why a basePort is not allowed: the whole
// range must lie within 1024–32767 and contain none of
// AccessReservedPorts (invariant 14). The control plane additionally keeps
// the range clear of the host's extra firewall rules; that needs the
// HostConfig and is not checked here.
func CheckAccessBasePort(basePort int) error {
	lo, hi := AccessPortRange(basePort)
	if lo < AccessPortMin || hi > AccessPortMax {
		return fmt.Errorf("port range %d:%d is not within %d–%d", lo, hi, AccessPortMin, AccessPortMax)
	}
	for _, p := range AccessReservedPorts {
		if p >= lo && p <= hi {
			return fmt.Errorf("port range %d:%d contains reserved port %d", lo, hi, p)
		}
	}
	return nil
}

// AccessPort is the external port of the group in slot: basePort + slot.
// It panics on a slot out of range, like the other derivations here.
func AccessPort(basePort, slot int) int {
	if slot < MinSlot || slot > MaxSlot {
		panic(fmt.Sprintf("slot %d out of range", slot))
	}
	return basePort + slot
}

// AccessSlotOf maps an external port back to its slot; false outside the
// range.
func AccessSlotOf(basePort, port int) (int, bool) {
	s := port - basePort
	if s < MinSlot || s > MaxSlot {
		return 0, false
	}
	return s, true
}

// IsAccessReservedPort reports whether p is one of AccessReservedPorts.
func IsAccessReservedPort(p int) bool { return slices.Contains(AccessReservedPorts, p) }

// Secret names of a group's two SSH private keys (02 §6.1).
func PlatformKeySecretName(id string) string   { return "platkey-" + id }
func AccessHostKeySecretName(id string) string { return "aphost-" + id }

var accessPointNameRe = regexp.MustCompile(`^ap-[1-9][0-9]{0,8}$`)

// AccessPointName is the resource name of the n-th access point on a host
// (02 §1.1): ap-<n>, n from 1, never reused.
func AccessPointName(n int) string {
	if n < 1 {
		panic(fmt.Sprintf("access point sequence %d out of range", n))
	}
	return "ap-" + strconv.Itoa(n)
}

// ValidAccessPointName reports whether name is ap-<n> with n ≥ 1 and no
// leading zero.
func ValidAccessPointName(name string) bool { return accessPointNameRe.MatchString(name) }

// AccessPointPrefixLen is the prefix length of the access point address on
// plat.
const AccessPointPrefixLen = 24

// AccessPointAddress is the declared address of the access point,
// 10.221.<host>.2/24 (02 §10.1).
func AccessPointAddress(host int) string {
	return PlatformAddress(host) + "/" + strconv.Itoa(AccessPointPrefixLen)
}
