#!/bin/sh
# A10 lab (07 section 6.5): does the access point port forward work next to
# PVE's VM firewall and the SDN conntrack-zone rule?
#
# Runs inside a privileged Debian trixie container (run-a10.sh). The
# container plays the PVE host; network namespaces play the VMs:
#   inet  - a client on the internet, 203.0.113.50, behind vmbr0
#   ap    - the access point, 10.221.1.2 on ccplat, NIC firewall=1
#   gw    - one gateway's egress, 10.200.1.17 on gwout, NIC firewall=1
# A firewall=1 NIC is wired the way PVE wires it:
#   tap<vmid>i0 (a veth here) -- fwbr<vmid>i0 -- fwln<vmid>i0 == fwpr<vmid>p0 -- vnet bridge
# The filter rules follow pve-firewall's generator (compile_iptables_filter,
# generate_tap_rules_direction, ruleset_create_vm_chain, PVEFW-Drop); the raw
# and nat rules are copied from what the owner read back on pve01
# (07 section 2.16), duplicates included. The DNAT is written exactly as
# 04 section 14.4 says the agent will write it.
#
# Mode (first argument):
#   main     - the design as written
#   nozone   - control: same, without the raw CT --zone 1 rules
set -eu
MODE=${1:-main}
PUB=203.0.113.121
say() { printf '\n== %s\n' "$*"; }

say "environment"
update-alternatives --set iptables /usr/sbin/iptables-legacy >/dev/null
update-alternatives --set ip6tables /usr/sbin/ip6tables-legacy >/dev/null
iptables -V
uname -r
echo "mode=$MODE"

say "sysctls as on the host (07 section 2.16)"
sysctl -qw net.ipv4.ip_forward=0
sysctl -qw net.ipv4.conf.all.rp_filter=2 net.ipv4.conf.default.rp_filter=2
sysctl -qw net.bridge.bridge-nf-call-iptables=1

# --- bridges ---------------------------------------------------------------
ip link add vmbr0 type bridge
ip addr add $PUB/24 dev vmbr0
ip link set vmbr0 up
ip link add ccplat type bridge
ip addr add 10.221.1.1/24 dev ccplat
ip link set ccplat up
ip link add gwout type bridge
ip addr add 10.200.1.1/24 dev gwout
ip link set gwout up

ip netns add inet
ip link add inet0 type veth peer name eth0 netns inet
ip link set inet0 master vmbr0 up
ip -n inet link set lo up
ip -n inet addr add 203.0.113.50/24 dev eth0
ip -n inet link set eth0 up

# vm <vmid> <ns> <vnet> <cidr> <gw>: a firewall=1 NIC, PVE style
vm() {
	vmid=$1 ns=$2 vnet=$3 cidr=$4 gw=$5
	ip netns add "$ns"
	ip link add "tap${vmid}i0" type veth peer name eth0 netns "$ns"
	ip link add "fwbr${vmid}i0" type bridge
	ip link add "fwpr${vmid}p0" type veth peer name "fwln${vmid}i0"
	ip link set "fwpr${vmid}p0" master "$vnet"
	ip link set "fwln${vmid}i0" master "fwbr${vmid}i0"
	ip link set "tap${vmid}i0" master "fwbr${vmid}i0"
	for d in "fwbr${vmid}i0" "fwpr${vmid}p0" "fwln${vmid}i0" "tap${vmid}i0"; do ip link set "$d" up; done
	ip -n "$ns" link set lo up
	ip -n "$ns" addr add "$cidr" dev eth0
	ip -n "$ns" link set eth0 up
	ip -n "$ns" route add default via "$gw"
}
vm 10100 ap ccplat 10.221.1.2/24 10.221.1.1
vm 10001 gw gwout 10.200.1.17/24 10.200.1.1
APMAC=$(ip -n ap -o link show eth0 | sed -n 's/.*link\/ether \([0-9a-f:]*\).*/\1/p')

# forwarding as read back: all/default 0, the three bridges 1
sysctl -qw net.ipv4.conf.vmbr0.forwarding=1 net.ipv4.conf.ccplat.forwarding=1 net.ipv4.conf.gwout.forwarding=1
for i in all default vmbr0 ccplat gwout fwbr10100i0 tap10100i0; do
	printf '%s forwarding=%s rp_filter=%s\n' "$i" \
		"$(cat /proc/sys/net/ipv4/conf/$i/forwarding)" "$(cat /proc/sys/net/ipv4/conf/$i/rp_filter)"
done

# --- PVE firewall (filter) ----------------------------------------------------
say "filter table, pve-firewall layout"
iptables-restore <<EOF
*filter
:INPUT ACCEPT [0:0]
:FORWARD ACCEPT [0:0]
:OUTPUT ACCEPT [0:0]
:PVEFW-FORWARD - [0:0]
:PVEFW-FWBR-IN - [0:0]
:PVEFW-FWBR-OUT - [0:0]
:PVEFW-Drop - [0:0]
:PVEFW-DropBroadcast - [0:0]
:PVEFW-SET-ACCEPT-MARK - [0:0]
:tap10100i0-IN - [0:0]
:tap10100i0-OUT - [0:0]
:tap10001i0-IN - [0:0]
:tap10001i0-OUT - [0:0]
-A FORWARD -j PVEFW-FORWARD
-A PVEFW-FORWARD -m conntrack --ctstate INVALID -j DROP
-A PVEFW-FORWARD -m conntrack --ctstate RELATED,ESTABLISHED -j ACCEPT
-A PVEFW-FORWARD -m physdev --physdev-in fwln+ --physdev-is-bridged -j PVEFW-FWBR-IN
-A PVEFW-FORWARD -m physdev --physdev-out fwln+ --physdev-is-bridged -j PVEFW-FWBR-OUT
-A PVEFW-FWBR-IN -m physdev --physdev-out tap10100i0 --physdev-is-bridged -j tap10100i0-IN
-A PVEFW-FWBR-IN -m physdev --physdev-out tap10001i0 --physdev-is-bridged -j tap10001i0-IN
-A PVEFW-FWBR-OUT -m physdev --physdev-in tap10100i0 --physdev-is-bridged -j tap10100i0-OUT
-A PVEFW-FWBR-OUT -m physdev --physdev-in tap10001i0 --physdev-is-bridged -j tap10001i0-OUT
-A PVEFW-SET-ACCEPT-MARK -j MARK --set-xmark 0x80000000/0x80000000
-A PVEFW-DropBroadcast -m addrtype --dst-type BROADCAST -j DROP
-A PVEFW-DropBroadcast -m addrtype --dst-type MULTICAST -j DROP
-A PVEFW-DropBroadcast -m addrtype --dst-type ANYCAST -j DROP
-A PVEFW-DropBroadcast -d 224.0.0.0/4 -j DROP
-A PVEFW-Drop -j PVEFW-DropBroadcast
-A PVEFW-Drop -p icmp -m icmp --icmp-type 3/4 -j ACCEPT
-A PVEFW-Drop -p icmp -m icmp --icmp-type 11 -j ACCEPT
-A PVEFW-Drop -m conntrack --ctstate INVALID -j DROP
-A PVEFW-Drop -p tcp -m tcp ! --tcp-flags FIN,SYN,RST,ACK SYN -j DROP
-A tap10100i0-IN -j CONNMARK --set-xmark 0x2774/0xffffffff
-A tap10100i0-IN -p tcp -m tcp --dport 20001:20240 -m comment --comment cc:ap-ssh -j ACCEPT
-A tap10100i0-IN -j PVEFW-Drop
-A tap10100i0-IN -j DROP
-A tap10100i0-OUT -j CONNMARK --set-xmark 0x2774/0xffffffff
-A tap10100i0-OUT -m mac ! --mac-source $APMAC -j DROP
-A tap10100i0-OUT ! -s 10.221.1.2/32 -j DROP
-A tap10100i0-OUT -j MARK --set-xmark 0x0/0x80000000
-A tap10100i0-OUT -d 10.200.1.0/24 -p tcp -m tcp --dport 2222 -m comment --comment cc:ap-relay -g PVEFW-SET-ACCEPT-MARK
-A tap10100i0-OUT -j PVEFW-Drop
-A tap10100i0-OUT -j DROP
-A tap10001i0-IN -j CONNMARK --set-xmark 0x2711/0xffffffff
-A tap10001i0-IN -s 10.221.1.2/32 -p tcp -m tcp --dport 2222 -j ACCEPT
-A tap10001i0-IN -j PVEFW-Drop
-A tap10001i0-IN -j DROP
-A tap10001i0-OUT -j CONNMARK --set-xmark 0x2711/0xffffffff
-A tap10001i0-OUT -j MARK --set-xmark 0x0/0x80000000
-A tap10001i0-OUT -g PVEFW-SET-ACCEPT-MARK
COMMIT
EOF
# PVE expresses iface=net0 by generating the rule only in that NIC's tap
# chain, as above.
# The real ipfilter uses an ipset (PVEFW-10100-ipfilter-net0-v4); a plain
# source match is the same test for one address.

say "raw and nat as read back on pve01 (SDN post-up, run 6x / 3x)"
if [ "$MODE" != nozone ]; then
	for _ in 1 2 3 4 5 6; do iptables -t raw -I PREROUTING -i fwbr+ -j CT --zone 1; done
fi
for _ in 1 2 3; do
	iptables -t nat -A POSTROUTING -s 10.221.1.0/24 -o vmbr0 -j SNAT --to-source $PUB
	iptables -t nat -A POSTROUTING -s 10.200.1.0/24 -o vmbr0 -j SNAT --to-source $PUB
done

say "the agent's port forward, written as 04 section 14.4 says"
iptables-restore -w -T nat -n <<EOF
*nat
:CC-AP - [0:0]
-F CC-AP
-A CC-AP -i vmbr0 -d $PUB/32 -p tcp -m tcp --dport 20001:20240 -m comment --comment "cc:ap-dnat" -j DNAT --to-destination 10.221.1.2
COMMIT
EOF
iptables -w -t nat -C PREROUTING -m comment --comment "cc:ap" -j CC-AP 2>/dev/null ||
	iptables -w -t nat -I PREROUTING 1 -m comment --comment "cc:ap" -j CC-AP
echo "-- readback (what the agent will compare):"
iptables -w -t nat -S CC-AP
iptables -w -t nat -S PREROUTING
echo "-- iptables-save -t raw / nat:"
iptables-save -t raw | grep -v '^#'
iptables-save -t nat | grep -v '^#'

# --- services ---------------------------------------------------------------
say "services: sshd in ap on 20007 and 20008 (own host keys), sshd in gw on 2222"
mkdir -p /run/sshd /lab-run && chmod 0755 /run/sshd
ssh-keygen -q -t ed25519 -N '' -f /root/.ssh/id_ed25519 </dev/null
cat /root/.ssh/id_ed25519.pub >/root/.ssh/authorized_keys
for p in 20007 20008 2222; do
	ssh-keygen -q -t ed25519 -N '' -f /lab-run/hk$p </dev/null
	cat >/lab-run/sshd$p.conf <<EOF
Port $p
HostKey /lab-run/hk$p
PidFile /run/sshd$p.pid
PermitRootLogin prohibit-password
AuthenticationMethods publickey
UsePAM no
EOF
done
ip netns exec ap /usr/sbin/sshd -f /lab-run/sshd20007.conf -o ListenAddress=10.221.1.2
ip netns exec ap /usr/sbin/sshd -f /lab-run/sshd20008.conf -o ListenAddress=10.221.1.2
ip netns exec gw /usr/sbin/sshd -f /lab-run/sshd2222.conf -o ListenAddress=10.200.1.17
sleep 1
SSHO="-o BatchMode=yes -o ConnectTimeout=8 -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR"
fp() { ssh-keygen -lf "$1" | awk '{print $2}'; }
echo "hk20007 $(fp /lab-run/hk20007.pub)"
echo "hk20008 $(fp /lab-run/hk20008.pub)"

result() { if [ "$2" = 0 ]; then echo "PASS $1"; else echo "FAIL $1 (rc=$2)"; fi; }

say "T1 internet -> $PUB:20007: handshake, login, command"
rc=0; out=$(ip netns exec inet ssh $SSHO -p 20007 root@$PUB 'echo hello from $(hostname -I) on port $(echo $SSH_CONNECTION | cut -d" " -f4)' 2>&1) || rc=$?
echo "$out"; result T1 $rc

say "T2 internet -> :20008 reaches the other sshd (port kept), host keys differ"
for p in 20007 20008; do
	# ssh takes the first value of a repeated -o, so no $SSHO here
	ip netns exec inet ssh -o BatchMode=yes -o ConnectTimeout=8 -o HostKeyAlgorithms=ssh-ed25519 \
		-o UserKnownHostsFile=/lab-run/kh$p -o StrictHostKeyChecking=accept-new -p $p root@$PUB true >/dev/null 2>&1 || true
	awk '{print $2" "$3}' /lab-run/kh$p >/lab-run/scan$p.pub
	echo "port $p presented $(fp /lab-run/scan$p.pub)"
done
[ "$(fp /lab-run/scan20007.pub)" = "$(fp /lab-run/hk20007.pub)" ] && [ "$(fp /lab-run/scan20008.pub)" = "$(fp /lab-run/hk20008.pub)" ]
result T2 $?

say "T3 bulk data both ways over the forwarded port (32 MiB each)"
head -c 33554432 /dev/urandom >/lab-run/blob
want=$(sha256sum </lab-run/blob | cut -d' ' -f1)
rc=0; got=$(ip netns exec inet ssh $SSHO -p 20007 root@$PUB 'sha256sum' </lab-run/blob | cut -d' ' -f1) || rc=$?
[ "$rc" = 0 ] && [ "$got" = "$want" ] || rc=${rc:-1}; [ "$got" = "$want" ] || rc=1
result "T3 upload" $rc
rc=0; got=$(ip netns exec inet ssh $SSHO -p 20007 root@$PUB 'cat /lab-run/blob' | sha256sum | cut -d' ' -f1) || rc=$?
[ "$got" = "$want" ] || rc=1
result "T3 download" $rc

say "T4 access point -> gateway 10.200.1.17:2222 (relay path) while the DNAT is in place"
rc=0; ip netns exec ap ssh $SSHO -p 2222 root@10.200.1.17 'echo relay ok' || rc=$?
result T4 $rc

say "T5 long-lived session survives (20 s idle, then data)"
rc=0; ip netns exec inet ssh $SSHO -p 20007 root@$PUB 'sleep 20; echo still here' || rc=$?
result T5 $rc

say "T6 outside the range: 20241 is not forwarded (no DNAT hit)"
before=$(iptables -t nat -L CC-AP -v -n -x | awk '/DNAT/{print $1}')
ip netns exec inet ssh $SSHO -p 20241 root@$PUB true 2>&1 | head -1 || true
after=$(iptables -t nat -L CC-AP -v -n -x | awk '/DNAT/{print $1}')
echo "DNAT packets before=$before after=$after"
[ "$before" = "$after" ]; result T6 $?

say "T7 the VM firewall still drops what it should: ap -> gw:22 (not 2222)"
rc=0; ip netns exec ap ssh $SSHO -o ConnectTimeout=4 -p 22 root@10.200.1.17 true 2>/dev/null || rc=$?
if [ "$rc" != 0 ]; then echo "PASS T7 (blocked, rc=$rc)"; else echo "FAIL T7 (connected)"; fi

say "conntrack: one inbound session seen in both zones"
ip netns exec inet ssh $SSHO -p 20007 root@$PUB 'sleep 4' &
sleep 2
conntrack -L 2>/dev/null | grep -E 'dport=20007|sport=20007' | sed 's/ \[ASSURED\]//' || true
wait || true

say "counters"
iptables -t nat -L CC-AP -v -n -x
iptables -L tap10100i0-IN -v -n -x
iptables -t raw -L PREROUTING -v -n -x | head -4
echo
echo "done mode=$MODE"
