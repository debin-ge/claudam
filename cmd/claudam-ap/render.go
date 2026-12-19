package main

import (
	"bytes"
	"fmt"
	"net/netip"
	"regexp"
	"strings"

	"claudam/internal/core"
	"claudam/internal/guest/apapi"
)

var ifaceNameRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,15}$`)

// rendered holds the three files apply writes (04 §14.8).
type rendered struct {
	interfaces, nftables, common []byte
}

// render produces the three files from a validated input and net0's name
// found by MAC.
func render(in *apapi.ApplyInput, ifName string) (rendered, error) {
	if !ifaceNameRe.MatchString(ifName) {
		return rendered{}, fmt.Errorf("unexpected interface name")
	}
	return rendered{
		interfaces: renderInterfaces(in, ifName),
		nftables:   renderNftables(in, ifName),
		common:     renderCommon(),
	}, nil
}

func renderInterfaces(in *apapi.ApplyInput, ifName string) []byte {
	var b bytes.Buffer
	b.WriteString("# Written by claudam-ap apply. Do not edit.\n")
	b.WriteString("auto lo\niface lo inet loopback\n\n")
	fmt.Fprintf(&b, "auto %s\niface %s inet static\n\taddress %s\n\tgateway %s\n", ifName, ifName, in.Net.Address, in.Net.Gateway)
	return b.Bytes()
}

// renderNftables is the second layer of 04 §14.2 inside the access point,
// with the per-port limit on new connections (structure checked in the
// sandbox, 07 §6.5 B4) and on concurrent connections (checked in a
// container, end of 07 §6.5). Every value is a validated address, port
// range or interface name.
func renderNftables(in *apapi.ApplyInput, ifName string) []byte {
	ports := strings.Replace(in.Listen.Ports, ":", "-", 1)
	return fmt.Appendf(nil, `#!/usr/sbin/nft -f
# Written by claudam-ap apply. Do not edit.
flush ruleset
define NET_IF = %q
define LISTEN = %s
define RELAY_NET = %s
define RELAY_PORT = %d

table inet claudam-ap {
	set ap_conns {
		type inet_service; flags dynamic; size %d;
	}
	chain input {
		type filter hook input priority 0; policy drop;
		iif "lo" accept
		ct state established,related accept
		iifname $NET_IF tcp dport $LISTEN ct state new meter ap_new { tcp dport limit rate over 10/second burst 20 packets } drop
		iifname $NET_IF tcp dport $LISTEN ct state new add @ap_conns { tcp dport ct count over %d } reject with tcp reset
		iifname $NET_IF tcp dport $LISTEN accept
	}
	chain output {
		type filter hook output priority 0; policy drop;
		oif "lo" accept
		ct state established,related accept
		oifname $NET_IF ip daddr $RELAY_NET tcp dport $RELAY_PORT accept
	}
}
`, ifName, ports, netip.MustParsePrefix(in.Relay.Subnet).Masked(), in.Relay.Port, core.MaxSlot, MaxConnsPerPort)
}

// renderCommon is common.conf (04 §14.8), shared with the template
// recipe's self-test (04 §14.9).
func renderCommon() []byte { return apapi.SSHDCommonConf() }
