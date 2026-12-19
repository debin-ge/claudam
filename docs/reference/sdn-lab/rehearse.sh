#!/bin/sh
# One rehearsal of the SDN segment of the rename (proposals/rename-claudam.md
# section 5.4) on the lab, from a freshly reverted and started "old-family":
#   sh rehearse.sh hand [--rollback]   the segment by hand (sdn.py migrate)
#   sh rehearse.sh harness [--swap]    the agent's code (test/sdnrehearse, 04 section 15.4.7);
#                                      build it first into $LAB/bin/sdnrehearse
# Before: stand-in VMs up, namespaces on the bridges, two reloads, capture
# "before", probe. Then the migration. After: capture "after", probe.
# hand: the access point's NIC is moved to plat the way ObjectsMigrated does
# it (PUT config net0 with bridge=plat while it runs) and the namespace
# likewise, probe; then one more SDN apply without changes (sdn.py reapply),
# probe.
# harness: the namespace apns (the access point's own traffic) is moved to
# plat, probe; then the program with -ap-vmid 900 moves VM 900's NIC and
# sweeps ccplat (one more SDN apply), probe. With --swap the program runs
# once before apns is moved: it must stop with BridgeNotRemoved, exit 1 and
# apply nothing; then apns is moved and it runs again.
# Both: continuous pings from the namespaces (probe.sh watch-start, every
# 0.2 s) run from just before the migration to the end and their gaps are
# printed before capture "final"; the bridge ports are printed the way the
# agent reads them (ip -j link show, the "master" key) next to the sysfs ones.
set -eu
HERE=$(cd "$(dirname "$0")" && pwd)
LAB=${CLAUDAM_SDN_LAB:-$HOME/Library/Caches/claudam-sdn-lab}
mode=${1:?hand|harness}; shift
lab() { sh "$HERE/lab.sh" "$@"; }
ts() { date -u +%H:%M:%S; }
nics() { lab ssh 'for p in fwpr900p0 fwpr901p0 fwpr901p1; do echo "$p $(ip -o link show $p 2>&1 | grep -o "master [^ ]*\|does not exist" || echo "no master")"; done'; }
kernel() { lab ssh 'echo "kernel bridges: $(ls -d /sys/class/net/*/bridge | cut -d/ -f5 | sort | tr "\n" " ")"; echo "ccplat ports: $(ls /sys/class/net/ccplat/brif 2>/dev/null | tr "\n" " " || true)"; ip route | grep -v "^default\|^203"'; }

echo "== $(ts) push scripts, stand-ins up"
lab push 2>/dev/null
lab ssh 'sh /root/sdnlab-bin/standins.sh up'
echo "== $(ts) namespaces"
lab probe setup ccplat
# The real host carries several copies of each SNAT and conntrack-zone rule
# (every SDN apply re-runs post-up, docs/07 section 2.16); a fresh boot has one.
# Two network reloads, as an SDN apply does them, make it three.
echo "== $(ts) two reloads (ifreload -a) to accumulate post-up copies as on the real host"
lab ssh 'ifreload -a && ifreload -a && iptables -t nat -S POSTROUTING && iptables -t raw -S PREROUTING'
echo "== $(ts) capture before"
lab capture before
echo "== $(ts) probe before"
nics
kernel
lab probe check

lab ssh 'echo "ip -j link show (bridge ports, as the agent reads them):"; ip -j link show | python3 -c "import json,sys; [print(\"  \", l[\"ifname\"], \"master=\"+l.get(\"master\",\"-\")) for l in json.load(sys.stdin) if l.get(\"master\") or l[\"ifname\"] in (\"ccplat\",\"plat\",\"gwout\")]"'
lab probe watch-start

echo "== $(ts) migrate ($mode)"
case $mode in
hand)
	lab migrate "$@"
	;;
harness)
	swap=
	[ "${1:-}" != --swap ] || swap=1
	cat "$LAB/bin/sdnrehearse" | lab ssh 'cat >/root/sdnrehearse && chmod 755 /root/sdnrehearse'
	lab ssh '(umask 077; cat >/root/rehearse-token)' <"$LAB/secrets/cc-agent-token"
	fp=$(lab ssh 'openssl x509 -in /etc/pve/local/pve-ssl.pem -noout -fingerprint -sha256 | cut -d= -f2')
	args="-node pve01 -token-file /root/rehearse-token -fingerprint $fp -public-address 203.0.113.121"
	shown="-node pve01 -token-file /root/rehearse-token -fingerprint <8006> -public-address 203.0.113.121"
	sdnrehearse() { # sdnrehearse [flags]: run the program on the node, print its exit code
		echo "\$ ./sdnrehearse $shown $*"
		lab ssh "/root/sdnrehearse $args $* 2>&1; echo \"exit \$?\""
	}
	sdnrehearse -ap-vmid 900 -dry-run
	sdnrehearse
	;;
*) echo "unknown mode $mode"; exit 2 ;;
esac

echo "== $(ts) capture after"
lab capture after
echo "== $(ts) probe after (access point still configured on ccplat)"
nics
kernel
lab probe check || true

case $mode in
hand)
	echo "== $(ts) move the access point to plat (PUT config net0 ...,bridge=plat while it runs)"
	mac=$(lab ssh "sed -n 's/^net0: virtio=\([0-9A-F:]*\),.*/\1/p' /etc/pve/qemu-server/900.conf")
	SDNLAB_TOKEN=cc-agent-token lab api PUT /nodes/pve01/qemu/900/config --data-urlencode "net0=virtio=$mac,bridge=plat,firewall=1"
	echo
	lab ssh 'sleep 5; grep ^net0 /etc/pve/qemu-server/900.conf; qm status 900 --verbose | grep -E "^(status|qmpstatus)"'
	nics
	lab probe move plat
	kernel
	lab probe check || true
	echo "== $(ts) capture moved"
	lab capture moved

	echo "== $(ts) one more SDN apply without changes"
	SDNLAB_TOKEN=cc-agent-token python3 -I "$HERE/sdn.py" reapply
	;;
harness)
	if [ -n "$swap" ]; then
		echo "== $(ts) access point to plat while apns is still on ccplat: expect BridgeNotRemoved, exit 1, no apply"
		sdnrehearse -ap-vmid 900
		lab ssh 'grep ^net0 /etc/pve/qemu-server/900.conf'
		nics
		kernel
	fi
	echo "== $(ts) apns to plat (cut off until ccplat is swept, as the access point between its NIC move and the sweep)"
	lab probe move plat
	kernel
	lab probe check || true
	echo "== $(ts) capture moved"
	lab capture moved
	echo "== $(ts) access point to plat, then sweep ccplat"
	sdnrehearse -ap-vmid 900
	lab ssh 'rm -f /root/rehearse-token; grep ^net0 /etc/pve/qemu-server/900.conf; qm status 900 --verbose | grep -E "^(status|qmpstatus)"'
	;;
esac
nics
kernel
lab probe check || true
lab ssh 'iptables -t nat -S POSTROUTING; echo "conntrack-zone rules: $(iptables -t raw -S PREROUTING | grep -c -- "--zone 1")"'
lab ssh 'echo "ip -j link show (bridge ports, as the agent reads them):"; ip -j link show | python3 -c "import json,sys; [print(\"  \", l[\"ifname\"], \"master=\"+l.get(\"master\",\"-\")) for l in json.load(sys.stdin) if l.get(\"master\") or l[\"ifname\"] in (\"ccplat\",\"plat\",\"gwout\")]"; ip -j link show ccplat; echo "ip -j link show ccplat: exit $?"; echo "interfaces.new: $(test -e /etc/network/interfaces.new && echo present || echo absent)"'
echo "== $(ts) continuous pings during the migration"
lab probe watch-stop
echo "== $(ts) capture final"
lab capture final
lab pull >/dev/null
echo "== $(ts) done"
