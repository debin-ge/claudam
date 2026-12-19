package core

import (
	"fmt"
	"net/netip"
)

// CheckProxyAddress enforces invariant 6: the proxy must be a public unicast
// IPv4 address, not private, loopback, the host's own network or any
// platform network.
func CheckProxyAddress(addr string, hostNumber int, hostNetwork netip.Prefix) error {
	ip, err := netip.ParseAddr(addr)
	if err != nil {
		return fmt.Errorf("not an IP address")
	}
	if !ip.Is4() {
		return fmt.Errorf("not an IPv4 address")
	}
	if !IsPublicUnicast(ip) {
		return fmt.Errorf("not a public unicast address")
	}
	if hostNetwork.IsValid() && hostNetwork.Contains(ip) {
		return fmt.Errorf("inside the host's own network")
	}
	for _, p := range PlatformNetworks(hostNumber) {
		if p.Contains(ip) {
			return fmt.Errorf("inside a platform network")
		}
	}
	return nil
}

var nonPublic = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("224.0.0.0/4"),
	netip.MustParsePrefix("240.0.0.0/4"),
}

// IsPublicUnicast reports whether ip is a globally routable unicast IPv4.
func IsPublicUnicast(ip netip.Addr) bool {
	if !ip.Is4() {
		return false
	}
	for _, p := range nonPublic {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}
