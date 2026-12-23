#!/bin/sh
# Inside the lab container: the network of one host with one group, and the
# gateway's rules and sing-box. Addresses are the documents' placeholders.
#
#   ext (Cloudflare's edge 198.51.100.10, anybody else 192.0.2.50)
#    |  vmbr0 203.0.113.121
#   host = the container's own namespace: Caddy, the route stand-in
#    |  gwout 10.200.1.1
#   gw (10.200.1.17, 10.210.0.1): nftables, sing-box
#    |
#   work (10.210.0.2): the services
#
# SVC_PORTS: the ports opened on the gateway. CT_MAX, NEW_RATE: its limits
# (gateway.sh).
set -eu
: "${SVC_PORTS:=3456,3457,3458,3459,3460,3461,3463,3470,40000}" "${CT_MAX:=256}" "${NEW_RATE:=500}"
veth() { ip link add "$1" type veth peer name "$2" netns "$3"; ip link set "$1" up; ip -n "$3" link set "$2" up; ip -n "$3" link set lo up; }
for n in ext gw work; do ip netns add $n; done
veth vmbr0 eth0 ext
ip addr add 203.0.113.121/26 dev vmbr0
ip -n ext addr add 203.0.113.126/26 dev eth0
ip -n ext addr add 198.51.100.10/32 dev lo; ip -n ext addr add 192.0.2.50/32 dev lo; ip -n ext addr add 1.2.3.161/32 dev lo
ip route add 198.51.100.0/24 via 203.0.113.126; ip route add 192.0.2.0/24 via 203.0.113.126; ip route add 1.2.3.0/24 via 203.0.113.126
ip link add gwout type bridge; ip addr add 10.200.1.1/24 dev gwout; ip link set gwout up
veth gw0 eth0 gw; ip link set gw0 master gwout
ip -n gw addr add 10.200.1.17/24 dev eth0; ip -n gw route add default via 10.200.1.1
ip -n ext route add 10.200.1.0/24 via 203.0.113.121
ip -n gw link add eth1 type veth peer name eth0 netns work; ip -n gw link set eth1 up; ip -n work link set eth0 up; ip -n work link set lo up
ip -n gw addr add 10.210.0.1/30 dev eth1; ip -n work addr add 10.210.0.2/30 dev eth0; ip -n work route add default via 10.210.0.1
sysctl -qw net.ipv4.ip_forward=1
ip netns exec gw sysctl -qw net.ipv4.ip_forward=1 net.netfilter.nf_conntrack_max=16384 net.ipv4.tcp_max_syn_backlog=1024 2>/dev/null || true
mkdir -p /run/lab /var/lib/sing-box /etc/sing-box /etc/claudam-web /var/lib/claudam-web
sh /lab/gateway.sh
/bin/servicelab certs /run/lab/certs
cp /run/lab/certs/service-origin.crt /run/lab/certs/service-origin.key /run/lab/certs/service-origin-pull-ca.crt /etc/claudam-web/
echo "203.0.113.121 claudam.example" >>/etc/hosts
ip netns exec work /bin/servicelab services /run/lab/certs 10.210.0.2 >/run/lab/services.log 2>&1 &
sh /lab/route.sh ${ROUTE_QUIET:+quiet}
cd /dl/pebble && PEBBLE_VA_NOSLEEP=1 PEBBLE_WFE_NONCEREJECT=0 ./app -config /lab/conf/pebble.json >/run/lab/pebble.log 2>&1 &
sleep 1; echo up
