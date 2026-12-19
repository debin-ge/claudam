#!/bin/sh
# The reboot case of 04 section 15.4.3: the node reboots after the SDN apply
# and before the access point's NIC moves. From a freshly reverted and started
# "old-family", with $LAB/bin/sdnrehearse built:
#   sh reboot.sh >run-logs/NN-reboot.log 2>&1
# VM 900 (the access point) gets onboot=1 as on the real host (04 section
# 14.1). Stand-ins up; the program does the SDN segment only; the node
# reboots (pve-guests tries to start VM 900 while its bridge ccplat is gone);
# then the program with -ap-vmid 900 (a stopped VM: a cold config change, no
# ccplat to sweep); then VM 900 is started on plat and apns is set up on plat.
set -eu
HERE=$(cd "$(dirname "$0")" && pwd)
LAB=${CLAUDAM_SDN_LAB:-$HOME/Library/Caches/claudam-sdn-lab}
lab() { sh "$HERE/lab.sh" "$@"; }
ts() { date -u +%H:%M:%S; }
kernel() { lab ssh 'echo "kernel bridges: $(ls -d /sys/class/net/*/bridge | cut -d/ -f5 | sort | tr "\n" " ")"; echo "ccplat ports: $(ls /sys/class/net/ccplat/brif 2>/dev/null | tr "\n" " " || true)"; ip route | grep -v "^default\|^203"'; }

echo "== $(ts) push scripts, VM 900 onboot=1, stand-ins up"
lab push 2>/dev/null
lab ssh 'qm set 900 --onboot 1 && sh /root/sdnlab-bin/standins.sh up'
lab ssh 'grep -E "^(net0|onboot)" /etc/pve/qemu-server/900.conf'

cat "$LAB/bin/sdnrehearse" | lab ssh 'cat >/root/sdnrehearse && chmod 755 /root/sdnrehearse'
lab ssh '(umask 077; cat >/root/rehearse-token)' <"$LAB/secrets/cc-agent-token"
fp=$(lab ssh 'openssl x509 -in /etc/pve/local/pve-ssl.pem -noout -fingerprint -sha256 | cut -d= -f2')
args="-node pve01 -token-file /root/rehearse-token -fingerprint $fp -public-address 203.0.113.121"
shown="-node pve01 -token-file /root/rehearse-token -fingerprint <8006> -public-address 203.0.113.121"
sdnrehearse() {
	echo "\$ ./sdnrehearse $shown $*"
	lab ssh "/root/sdnrehearse $args $* 2>&1; echo \"exit \$?\""
}

echo "== $(ts) SDN segment only"
sdnrehearse
kernel

echo "== $(ts) reboot the node (VM 900 still on ccplat)"
lab ssh 'systemctl reboot' || true
sleep 30
i=0
until lab ssh 'systemctl is-system-running --wait' 2>/dev/null; do
	i=$((i + 1)); [ $i -gt 60 ] && { echo "node not back"; exit 1; }
	sleep 10
done
echo "== $(ts) after the reboot"
lab ssh 'uptime; qm status 900; grep -E "^net0" /etc/pve/qemu-server/900.conf; test -e /etc/network/interfaces.new && echo "interfaces.new: present" || echo "interfaces.new: absent"'
kernel
lab ssh 'ip -j link show ccplat; echo "ip -j link show ccplat: exit $?"'
echo "-- the start-all task (pve-guests) and its log"
lab ssh 'u=$(pvesh get /nodes/pve01/tasks --typefilter startall --limit 1 --output-format json | python3 -c "import json,sys; print(json.load(sys.stdin)[0][\"upid\"])"); echo "$u"; pvesh get /nodes/pve01/tasks/$u/log --output-format json | python3 -c "import json,sys; [print(\"  \"+x[\"t\"]) for x in json.load(sys.stdin)]"'
echo "-- tasks for VM 900 since boot"
lab ssh 'pvesh get /nodes/pve01/tasks --vmid 900 --limit 3 --output-format json | python3 -c "import json,sys; [print(\" \", t[\"type\"], t.get(\"status\"), t[\"upid\"]) for t in json.load(sys.stdin)]"'

echo "== $(ts) access point to plat (VM 900 stopped), then sweep"
sdnrehearse -ap-vmid 900
lab ssh 'rm -f /root/rehearse-token; grep -E "^net0" /etc/pve/qemu-server/900.conf; qm config 900 --current | grep ^net0; qm pending 900 | grep -i net0 || true'

echo "== $(ts) start VM 900 on plat"
lab ssh 'qm start 900 --timeout 600; qm suspend 900; qm status 900 --verbose | grep -E "^(status|qmpstatus)"; ip -o link show fwpr900p0 | grep -o "master [^ ]*"'
echo "== $(ts) namespaces (apns on plat)"
lab probe setup plat
kernel
lab probe check || true
lab ssh 'ip -j link show ccplat; echo "ip -j link show ccplat: exit $?"; iptables -t nat -S POSTROUTING; echo "conntrack-zone rules: $(iptables -t raw -S PREROUTING | grep -c -- "--zone 1")"'
echo "== $(ts) capture reboot-final"
lab capture reboot-final
lab pull >/dev/null
echo "== $(ts) done"
