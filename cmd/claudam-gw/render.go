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
	icmp := renderICMP(in)
	svc := renderServices(in)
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
%s%s
table inet claudam-gw {
  chain pre_filter {
    type filter hook prerouting priority mangle; policy accept;
    iifname != $LAN_IF return
    meta nfproto ipv6 drop
    ip saddr != $WORK_IP drop
%s    meta l4proto udp udp dport != 53 ct state new limit rate over %d/second burst %d packets counter drop
    meta l4proto udp udp dport != 53 tproxy ip to 127.0.0.1:%d meta mark set 1 accept
  }
  chain pre_nat {
    type nat hook prerouting priority dstnat; policy accept;
%s    iifname != $LAN_IF return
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
%s  }
  chain forward {
    type filter hook forward priority filter; policy drop;
%s  }
  chain output {
    type filter hook output priority filter; policy drop;
    oif "lo" accept
    ct state established,related accept
    oifname $LAN_IF accept
    ip daddr $PROXY_IP tcp dport $PROXY_PORT accept
%s  }
%s}
`, egIf, lanIf, innerIP, in.Inner.WorkAddress, in.Proxy.Address, in.Proxy.Port, in.Relay.AllowFrom, in.Relay.Port,
		icmp.define, svc.define, icmp.pre,
		l.NewUDPPerSecond, 2*l.NewUDPPerSecond, gwapi.PortUDPTproxy,
		svc.nat, gwapi.PortDNS, gwapi.PortTCPRedirect,
		l.MaxConnections, l.NewTCPPerSecond, 2*l.NewTCPPerSecond, gwapi.PortTCPRedirect, gwapi.PortDNS, gwapi.PortDNS,
		svc.input, icmp.forward, udpOut, icmp.post))
}

// icmpRules are the parts of the rules that differ with ping egress
// (04 §6.1, 08 rule 5.19).
type icmpRules struct{ define, pre, forward, post string }

// pingRefused are the destinations the work VM may not ping even with ping
// egress: private, shared, loopback, link-local, multicast and reserved
// ranges (the gwout and plat networks among them) and the host's public
// address.
const pingRefused = "0.0.0.0/8, 10.0.0.0/8, 100.64.0.0/10, 127.0.0.0/8, 169.254.0.0/16, 172.16.0.0/12, 192.168.0.0/16, 224.0.0.0/4, 240.0.0.0/4"

// renderICMP: without ping egress every ping past the gateway is refused
// (the rules of recipe 2, byte for byte). With it, echo requests to public
// addresses are forwarded and masqueraded to the egress address; replies
// and related errors come back through conntrack; any other ICMP from the
// work VM is refused as before. No rate or size limit (08 rule 5.19).
func renderICMP(in *gwapi.ApplyInput) icmpRules {
	if in.ICMP == nil {
		return icmpRules{pre: "    meta l4proto icmp ip daddr != $INNER_IP reject with icmp type admin-prohibited\n"}
	}
	return icmpRules{
		define: fmt.Sprintf("define HOST_IP = %s\ndefine PING_REFUSED = { %s, $HOST_IP }\n", in.ICMP.HostAddress, pingRefused),
		pre: "    meta l4proto icmp ip daddr != $INNER_IP icmp type != echo-request reject with icmp type admin-prohibited\n" +
			"    meta l4proto icmp ip daddr != $INNER_IP ip daddr $PING_REFUSED reject with icmp type admin-prohibited\n",
		forward: "    iifname $LAN_IF oifname $EG_IF ip saddr $WORK_IP icmp type echo-request accept\n" +
			"    iifname $EG_IF oifname $LAN_IF ip daddr $WORK_IP meta l4proto icmp ct state established,related accept\n",
		post: "  chain post_nat {\n    type nat hook postrouting priority srcnat; policy accept;\n" +
			"    oifname $EG_IF ip saddr $WORK_IP meta l4proto icmp masquerade\n  }\n",
	}
}

// serviceRules are the parts of the rules that exist only with open service
// ports (04 §6.1, 08 rule 5.20).
type serviceRules struct{ define, nat, input string }

// renderServices: connections from the host to an open port are redirected
// to sing-box's one service inbound, which hands them to the work VM on the
// same port. sing-box does not listen on the service ports themselves: a
// high one may be the local port of a connection it just made, and then it
// could not bind it (07 §2.35). Connections past the limits are refused with
// a reset, so the caller learns at once; the count is apart from the work
// VM's own connections.
func renderServices(in *gwapi.ApplyInput) serviceRules {
	if in.Services == nil {
		return serviceRules{}
	}
	ports := make([]string, len(in.Services.Ports))
	for i, p := range in.Services.Ports {
		ports[i] = strconv.Itoa(p)
	}
	from := fmt.Sprintf("    iifname $EG_IF ip saddr $SERVICE_FROM tcp dport %d ", gwapi.PortService)
	return serviceRules{
		define: fmt.Sprintf("define SERVICE_FROM = %s\ndefine SERVICE_PORTS = { %s }\n", in.Services.AllowFrom, strings.Join(ports, ", ")),
		nat:    fmt.Sprintf("    iifname $EG_IF ip saddr $SERVICE_FROM tcp dport $SERVICE_PORTS redirect to :%d\n", gwapi.PortService),
		input: from + fmt.Sprintf("ct state new ct count over %d counter reject with tcp reset\n", gwapi.ServiceMaxConnections) +
			from + fmt.Sprintf("ct state new limit rate over %d/second burst %d packets counter reject with tcp reset\n",
			gwapi.ServiceNewPerSecond, 2*gwapi.ServiceNewPerSecond) +
			from + "accept\n",
	}
}

type obj = map[string]any

// Tags of the inbounds status looks up again in the file.
const (
	tagRelay   = "mgmt-in"
	tagService = "svc-in"
)

// renderSingBox is the configuration structure of 04 §6.1 (validated in
// the gateway lab, guest-files/sing-box-config-relay.json). It is built
// as data and marshalled, so the password is escaped by the encoder.
func renderSingBox(in *gwapi.ApplyInput) ([]byte, error) {
	host, portS, _ := strings.Cut(in.Relay.Target, ":")
	port, _ := strconv.Atoi(portS)
	inbounds := []obj{
		{"type": "redirect", "tag": "tcp-in", "listen": "0.0.0.0", "listen_port": gwapi.PortTCPRedirect},
		{"type": "tproxy", "tag": "udp-in", "listen": "0.0.0.0", "listen_port": gwapi.PortUDPTproxy, "network": "udp"},
		{"type": "direct", "tag": "dns-in", "listen": "0.0.0.0", "listen_port": gwapi.PortDNS},
		{"type": "mixed", "tag": "self", "listen": "127.0.0.1", "listen_port": gwapi.PortSelf},
		{"type": "direct", "tag": tagRelay, "listen": "0.0.0.0", "listen_port": in.Relay.Port, "network": "tcp"},
	}
	// The relay and service rules come before sniffing and before the
	// private-address reject: these connections are passed on unread.
	rules := []obj{
		{"inbound": tagRelay, "action": "route-options", "override_address": host, "override_port": port},
		{"inbound": tagRelay, "action": "route", "outbound": "to-work"},
	}
	if in.Services != nil {
		// Nothing here depends on which ports are open, so opening another
		// one leaves this file, and every open connection, alone.
		inbounds = append(inbounds, obj{"type": "redirect", "tag": tagService,
			"listen": netip.MustParsePrefix(in.Egress.Address).Addr().String(), "listen_port": gwapi.PortService})
		rules = append(rules,
			obj{"inbound": tagService, "action": "route-options", "override_address": in.Inner.WorkAddress},
			obj{"inbound": tagService, "action": "route", "outbound": "to-work"})
	}
	rules = append(rules,
		obj{"inbound": "dns-in", "action": "hijack-dns"},
		obj{"action": "sniff"},
		obj{"protocol": "bittorrent", "action": "reject"},
		obj{"ip_is_private": true, "action": "reject"})
	cfg := obj{
		"log": obj{"level": "info", "timestamp": true},
		"dns": obj{
			"servers":  []obj{{"type": "https", "tag": "doh", "server": in.DNS.DoH, "detour": "exit"}},
			"rules":    []obj{{"query_type": []string{"AAAA"}, "action": "predefined", "rcode": "NOERROR"}},
			"final":    "doh",
			"strategy": "ipv4_only",
		},
		"inbounds": inbounds,
		"outbounds": []obj{
			{"type": "socks", "tag": "exit", "server": in.Proxy.Address, "server_port": in.Proxy.Port, "version": "5",
				"username": in.Proxy.Username, "password": in.Proxy.Password},
			{"type": "direct", "tag": "to-work"},
		},
		"route": obj{
			"rules": rules,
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
