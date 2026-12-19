#!/bin/sh
# What PVE's IPAM does to the migration (proposals/rename-claudam.md section 6,
# open row; 04 section 15.4.1 refuses a zone with ipam). From a freshly
# reverted and started "base": the OLD family with ipam=pve on cczone, one
# address registered in gwout's subnet, then the hand migration.
#   sh ipam.sh >run-logs/06-ipam.log 2>&1
set -u
HERE=$(cd "$(dirname "$0")" && pwd)
LAB=${CLAUDAM_SDN_LAB:-$HOME/Library/Caches/claudam-sdn-lab}
lab() { sh "$HERE/lab.sh" "$@"; }
ipamdb() { lab ssh 'python3 -c "import json; print(json.dumps(json.load(open(\"/etc/pve/sdn/pve-ipam-state.json\")), sort_keys=True))" 2>&1 | tail -1'; }
# old-family makes a new token; keep the one that matches the old-family snapshot.
cp "$LAB/secrets/cc-agent-token" "$LAB/secrets/cc-agent-token.keep"
trap 'mv "$LAB/secrets/cc-agent-token.keep" "$LAB/secrets/cc-agent-token"' EXIT

echo "== old family with ipam=pve on cczone"
lab old-family --ipam || exit 1
lab ssh 'cat /etc/pve/sdn/zones.cfg'
echo "ipam state: $(ipamdb)"
echo "== register 10.200.1.50 in gwout's subnet (what a VM NIC on gwout does with IPAM)"
SDNLAB_TOKEN=cc-agent-token python3 -I "$HERE/sdn.py" ip-add gwout 10.200.1.50 BC:24:11:00:00:50
echo "ipam state: $(ipamdb)"
echo "== the hand migration (sdn.py migrate)"
lab migrate
echo "migrate exit $?"
echo "== after the rollback"
lab ssh 'echo "-- zones.cfg"; cat /etc/pve/sdn/zones.cfg; echo "-- subnets.cfg"; cat /etc/pve/sdn/subnets.cfg; echo "-- lock: $(ls /etc/pve/sdn/.lock 2>&1)"'
echo "ipam state: $(ipamdb)"
echo "== an address in ccplat's subnet now (what the access point's NIC would ask for)"
SDNLAB_TOKEN=cc-agent-token python3 -I "$HERE/sdn.py" ip-add ccplat 10.221.1.3 BC:24:11:00:00:03
echo "ipam state: $(ipamdb)"
