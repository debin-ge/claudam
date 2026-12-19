#!/bin/sh
# Cheap stand-ins for VM NICs on the VNet bridges: network namespaces joined by
# veth pairs. The host-side ends are named veth<id>i0, inside the
# bridge-ports-condone-regex ^(tap|veth|fwpr) that keeps ifupdown2 from
# detaching them on reload (docs/07 section 2.20), the same as LXC NICs.
#   setup <platform bridge>   create the namespaces (access point on the platform bridge)
#   move <bridge>             move the access point's veth to another bridge
#   check                     report masters and ifindexes, ping the gateways and out via SNAT
#   watch-start | watch-stop  continuous pings (every 0.2 s) from each namespace to its gateway
#                             (tna to tnb), logged in /root/sdnlab/watch-<ns>.log; stop prints
#                             the counts and the runs of missed replies
# Usage: sh lab.sh ssh 'sh -s check' <guest/probe.sh
set -eu
mode=${1:?mode}
OUT=203.0.113.126 # QEMU's user-network gateway, reached only via SNAT on vmbr0

ns() { # ns <name> <veth> <bridge> <addr/len> [gateway]
	ip netns add "$1"
	ip link add "$2" type veth peer name eth0 netns "$1"
	ip link set "$2" master "$3" up
	ip -n "$1" link set lo up
	ip -n "$1" addr add "$4" dev eth0
	ip -n "$1" link set eth0 up
	[ -z "${5:-}" ] || ip -n "$1" route add default via "$5"
}

png() { # png <ns> <addr>
	if ip netns exec "$1" ping -c 3 -i 0.3 -W 2 -q "$2" >/tmp/png.$$ 2>&1; then r=ok; else r=FAIL; fi
	echo "ping $1 -> $2: $r ($(grep -o '[0-9]* received' /tmp/png.$$ || echo '?'))"
	rm -f /tmp/png.$$
}

case $mode in
setup)
	plat=${2:?platform bridge}
	ns apns veth9001i0 "$plat" 10.221.1.2/24 10.221.1.1
	ns gwns veth9002i0 gwout 10.200.1.17/24 10.200.1.1
	ns tna veth9003i0 tnHqxNsP 192.0.2.1/24
	ns tnb veth9004i0 tnHqxNsP 192.0.2.2/24
	echo "namespaces set up (access point on $plat)"
	;;
move)
	ip link set veth9001i0 nomaster
	ip link set veth9001i0 master "${2:?bridge}" up
	echo "veth9001i0 moved to $2"
	;;
check)
	for v in veth9001i0 veth9002i0 veth9003i0 veth9004i0; do
		m=$(ip -o link show "$v" | grep -o 'master [^ ]*' || echo 'master -')
		echo "$v $m"
	done
	for b in vmbr0 ccplat plat gwout tnHqxNsP tnUpt65v tndJjB9n; do
		if ip link show "$b" >/dev/null 2>&1; then
			echo "$b ifindex $(cat /sys/class/net/$b/ifindex) addr $(ip -4 -o addr show dev "$b" | awk '{print $4}' | tr '\n' ' ')"
		else
			echo "$b absent"
		fi
	done
	png apns 10.221.1.1
	png apns "$OUT"
	png gwns 10.200.1.1
	png gwns "$OUT"
	png tna 192.0.2.2
	;;
watch-start)
	mkdir -p /root/sdnlab
	for p in apns:10.221.1.1 gwns:10.200.1.1 tna:192.0.2.2; do
		n=${p%%:*}; a=${p#*:}
		setsid nohup ip netns exec "$n" ping -D -O -i 0.2 "$a" >"/root/sdnlab/watch-$n.log" 2>&1 </dev/null &
	done
	sleep 1
	echo "watching (ping -i 0.2): apns -> 10.221.1.1, gwns -> 10.200.1.1, tna -> 192.0.2.2"
	;;
watch-stop)
	pkill -INT -f 'ping -D -O -i 0.2' || true
	sleep 2
	for n in apns gwns tna; do
		f=/root/sdnlab/watch-$n.log
		echo "-- $n: $(grep -E 'packets transmitted' "$f")"
		# runs of consecutive missed replies: first and last timestamp, length
		awk '/no answer yet/ { gsub(/[\[\]]/, "", $1); if (!on) { start=$1; n=0 } on=1; n++; last=$1; next }
			on { printf "   no answer: %d replies, %s .. %s (%.1f s)\n", n, start, last, last-start+0.2; on=0 }
			END { if (on) printf "   no answer: %d replies, %s .. %s (%.1f s, until the end)\n", n, start, last, last-start+0.2 }' "$f"
	done
	;;
*) echo "unknown mode $mode"; exit 2 ;;
esac
