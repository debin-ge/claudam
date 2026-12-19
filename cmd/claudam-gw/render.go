package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/netip"
	"regexp"
	"strconv"
	"strings"

	"claudam/internal/guest/gwapi"
)

// rendered holds the three files apply writes (04 §6.1).
type rendered struct {
	interfaces []byte
	nftables   []byte
	singBox    []byte
}

var ifaceNameRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,15}$`)

// render produces the three files from a validated input and the
// interface names found by MAC.
func render(in *gwapi.ApplyInput, egIf, lanIf string) (rendered, error) {
	if !ifaceNameRe.MatchString(egIf) || !ifaceNameRe.MatchString(lanIf) {
		return rendered{}, fmt.Errorf("unexpected interface name")
	}
	var r rendered
	r.interfaces = renderInterfaces(in, egIf, lanIf)
	r.nftables = renderNftables(in, egIf, lanIf)
	sb, err := renderSingBox(in)
	if err != nil {
		return rendered{}, err
	}
	r.singBox = sb
	return r, nil
}

func renderInterfaces(in *gwapi.ApplyInput, egIf, lanIf string) []byte {
	var b bytes.Buffer
	b.WriteString("# Written by claudam-gw apply. Do not edit.\n")
	b.WriteString("auto lo\niface lo inet loopback\n\n")
	fmt.Fprintf(&b, "auto %s\niface %s inet static\n\taddress %s\n\tgateway %s\n\n", egIf, egIf, in.Egress.Address, in.Egress.Gateway)
	fmt.Fprintf(&b, "auto %s\niface %s inet static\n\taddress %s\n", lanIf, lanIf, in.Inner.Address)
	return b.Bytes()
}

// renderNftables is the rule structure of 04 §6.1 (validated in the
// gateway lab, guest-files/nftables.nft) with the parameters filled in.
// Every value is a validated address, port, count or interface name.
func renderNftables(in *gwapi.ApplyInput, egIf, lanIf string) []byte {
	innerIP := netip.MustParsePrefix(in.Inner.Address).Addr().String()
	l := in.Limits
	udpOut := ""
	if in.Proxy.UDP != nil && *in.Proxy.UDP {
		udpOut = "    ip daddr $PROXY_IP meta l4proto udp accept\n"
	}
	return []byte(fmt.Sprintf(`#!/usr/sbin/nft -f
# Written by claudam-gw apply. Do not edit.
flush ruleset
define EG_IF = %q
define LAN_IF = %q
define INNER_IP = %s
define WORK_IP = %s
define PROXY_IP = %s
define PROXY_PORT = %d
define RELAY_FROM = %s
define RELAY_PORT = %d

table inet claudam-gw {
  chain pre_filter {
    type filter hook prerouting priority mangle; policy accept;
    iifname != $LAN_IF return
    meta nfproto ipv6 drop
    ip saddr != $WORK_IP drop
    meta l4proto icmp ip daddr != $INNER_IP reject with icmp type admin-prohibited
    meta l4proto udp udp dport != 53 ct state new limit rate over %d/second burst %d packets counter drop
    meta l4proto udp udp dport != 53 tproxy ip to 127.0.0.1:%d meta mark set 1 accept
  }
  chain pre_nat {
    type nat hook prerouting priority dstnat; policy accept;
    iifname != $LAN_IF return
    meta l4proto { tcp, udp } th dport 53 redirect to :%d
    meta l4proto tcp redirect to :%d
  }
  chain input {
    type filter hook input priority filter; policy drop;
    iif "lo" accept
    ct state established,related accept
    iifname $LAN_IF meta l4proto tcp ct state new ct count over %d counter reject with tcp reset
    iifname $LAN_IF meta l4proto tcp ct state new limit rate over %d/second burst %d packets counter drop
    iifname $LAN_IF tcp dport { %d, %d } accept
    iifname $LAN_IF udp dport %d accept
    iifname $LAN_IF meta l4proto udp meta mark 1 accept
    iifname $LAN_IF meta l4proto icmp accept
    iifname $EG_IF ip saddr $RELAY_FROM tcp dport $RELAY_PORT accept
  }
  chain forward {
    type filter hook forward priority filter; policy drop;
  }
  chain output {
    type filter hook output priority filter; policy drop;
    oif "lo" accept
    ct state established,related accept
    oifname $LAN_IF accept
    ip daddr $PROXY_IP tcp dport $PROXY_PORT accept
%s  }
}
`, egIf, lanIf, innerIP, in.Inner.WorkAddress, in.Proxy.Address, in.Proxy.Port, in.Relay.AllowFrom, in.Relay.Port,
		l.NewUDPPerSecond, 2*l.NewUDPPerSecond, gwapi.PortUDPTproxy,
		gwapi.PortDNS, gwapi.PortTCPRedirect,
		l.MaxConnections, l.NewTCPPerSecond, 2*l.NewTCPPerSecond, gwapi.PortTCPRedirect, gwapi.PortDNS, gwapi.PortDNS,
		udpOut))
}

type obj = map[string]any

// renderSingBox is the configuration structure of 04 §6.1 (validated in
// the gateway lab, guest-files/sing-box-config-relay.json). It is built
// as data and marshalled, so the password is escaped by the encoder.
func renderSingBox(in *gwapi.ApplyInput) ([]byte, error) {
	host, portS, _ := strings.Cut(in.Relay.Target, ":")
	port, _ := strconv.Atoi(portS)
	cfg := obj{
		"log": obj{"level": "info", "timestamp": true},
		"dns": obj{
			"servers":  []obj{{"type": "https", "tag": "doh", "server": in.DNS.DoH, "detour": "exit"}},
			"rules":    []obj{{"query_type": []string{"AAAA"}, "action": "predefined", "rcode": "NOERROR"}},
			"final":    "doh",
			"strategy": "ipv4_only",
		},
		"inbounds": []obj{
			{"type": "redirect", "tag": "tcp-in", "listen": "0.0.0.0", "listen_port": gwapi.PortTCPRedirect},
			{"type": "tproxy", "tag": "udp-in", "listen": "0.0.0.0", "listen_port": gwapi.PortUDPTproxy, "network": "udp"},
			{"type": "direct", "tag": "dns-in", "listen": "0.0.0.0", "listen_port": gwapi.PortDNS},
			{"type": "mixed", "tag": "self", "listen": "127.0.0.1", "listen_port": gwapi.PortSelf},
			{"type": "direct", "tag": "mgmt-in", "listen": "0.0.0.0", "listen_port": in.Relay.Port, "network": "tcp"},
		},
		"outbounds": []obj{
			{"type": "socks", "tag": "exit", "server": in.Proxy.Address, "server_port": in.Proxy.Port, "version": "5",
				"username": in.Proxy.Username, "password": in.Proxy.Password},
			{"type": "direct", "tag": "to-work"},
		},
		"route": obj{
			"rules": []obj{
				// The relay rules come before the private-address reject.
				{"inbound": "mgmt-in", "action": "route-options", "override_address": host, "override_port": port},
				{"inbound": "mgmt-in", "action": "route", "outbound": "to-work"},
				{"inbound": "dns-in", "action": "hijack-dns"},
				{"action": "sniff"},
				{"protocol": "bittorrent", "action": "reject"},
				{"ip_is_private": true, "action": "reject"},
			},
			"final": "exit",
		},
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// singBoxConfig is the part of the rendered sing-box configuration the
// self-check and status read back.
type singBoxConfig struct {
	Inbounds []struct {
		Tag        string `json:"tag"`
		ListenPort int    `json:"listen_port"`
	} `json:"inbounds"`
	Outbounds []struct {
		Tag        string `json:"tag"`
		Server     string `json:"server"`
		ServerPort int    `json:"server_port"`
		Username   string `json:"username"`
		Password   string `json:"password"`
	} `json:"outbounds"`
}

// interfacesInfo reads back the egress interface and its gateway from the
// rendered interfaces file.
func interfacesInfo(b []byte) (egIf, gateway string) {
	cur := ""
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		switch {
		case len(f) >= 2 && f[0] == "iface":
			cur = f[1]
		case len(f) == 2 && f[0] == "gateway" && egIf == "":
			egIf, gateway = cur, f[1]
		}
	}
	return egIf, gateway
}
