#!/bin/sh
# Read-only snapshot of the network and SDN state, into /root/sdnlab/<label>/.
# Run inside the nested PVE (lab.sh capture <label>, which also reads the SDN
# API from the Mac: pvesh is slow under TCG).
set -eu
label=${1:?label}
d=/root/sdnlab/$label
rm -rf "$d"; mkdir -p "$d"
cd "$d"
cp /etc/network/interfaces interfaces
cp /etc/network/interfaces.d/sdn interfaces.d-sdn 2>/dev/null || echo '(absent)' >interfaces.d-sdn
if [ -e /etc/network/interfaces.new ]; then echo present; else echo absent; fi >interfaces.new
ip addr >ip-addr
ip route >ip-route
ip -o link | sed 's/ link\/ether.*//' >ip-link
bridge link >bridge-link 2>&1 || true
iptables -V >iptables-version
iptables -t nat -S >nat
iptables -t raw -S >raw
iptables -S >filter
iptables -t nat -L POSTROUTING -n -v -x >nat-counters
for f in /proc/sys/net/ipv4/conf/*/forwarding; do echo "$(basename "$(dirname "$f")") $(cat "$f")"; done >forwarding
sysctl net.ipv4.ip_forward net.bridge.bridge-nf-call-iptables >sysctl 2>&1 || true
ifquery -a -c >ifquery-check 2>&1 && echo "exit 0" >>ifquery-check || echo "exit $?" >>ifquery-check
for f in /etc/pve/sdn/*.cfg; do echo "== $f"; cat "$f"; done >sdn-cfg 2>&1 || true
python3 -c 'import json,sys; print(json.dumps(json.load(open("/etc/pve/sdn/.running-config")), indent=1, sort_keys=True))' >running-config 2>&1 || true
[ -e /etc/pve/sdn/pve-ipam-state.json ] && python3 -m json.tool --sort-keys /etc/pve/sdn/pve-ipam-state.json >ipam-state.json || echo "(absent)" >ipam-state.json
cat /etc/pve/user.cfg >user.cfg
ls -la /etc/pve/sdn/ >sdn-dir
echo "captured $d"
