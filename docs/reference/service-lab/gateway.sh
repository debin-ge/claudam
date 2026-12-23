#!/bin/sh
# The gateway's rules and sing-box configuration: what claudam-gw renders today
# (testdata/nftables-icmp.nft, conf/sing-box.json) plus the M13 parts.
set -eu
: "${SVC_PORTS:=3456,3457,3458,3459,3460,3461,3463,3470,40000}" "${CT_MAX:=256}" "${NEW_RATE:=500}" "${OVER:=reject with tcp reset}" # OVER: what happens to new connections past NEW_RATE
# MODE=direct: one direct inbound per service port, as the documents had it.
# MODE=redirect: nftables sends every service port to one redirect inbound,
# which keeps the port and replaces the address.
: "${MODE:=redirect}"
awk -v p="$SVC_PORTS" -v m="$CT_MAX" -v r="$NEW_RATE" -v o="$OVER" -v mode="$MODE" '
/^  chain pre_nat/ { nat = 1 }
nat && /iifname != \$LAN_IF return/ && mode == "redirect" {
	print "    iifname $EG_IF ip saddr 10.200.1.1 tcp dport { " p " } redirect to :7892"; nat = 0
}
{ print }
/iifname \$EG_IF ip saddr \$RELAY_FROM/ {
	if (mode == "redirect") p = "7892"
	s = "    iifname $EG_IF ip saddr 10.200.1.1 tcp dport { " p " } "
	print s "ct state new ct count over " m " counter reject with tcp reset"
	print s "ct state new limit rate over " r "/second burst " 2*r " packets counter " o
	print s "accept"
}' /gwtestdata/nftables-icmp.nft >/run/lab/gateway.nft
ip netns exec gw nft -c -f /run/lab/gateway.nft
ip netns exec gw nft -f /run/lab/gateway.nft
python3 -I - "$SVC_PORTS" "$MODE" <<'PY' >/etc/sing-box/config.new
import json,sys
c=json.load(open('/lab/conf/sing-box.json')); rules=[]
if sys.argv[2]=='redirect':
    c['inbounds'].append({"type":"redirect","tag":"svc-in","listen":"10.200.1.17","listen_port":7892})
    rules=[{"inbound":"svc-in","action":"route-options","override_address":"10.210.0.2"},{"inbound":"svc-in","action":"route","outbound":"to-work"}]
else:
    for p in map(int,sys.argv[1].split(',')):
        t=f'svc-{p}'
        c['inbounds'].append({"type":"direct","tag":t,"listen":"10.200.1.17","listen_port":p,"network":"tcp"})
        rules+=[{"inbound":t,"action":"route-options","override_address":"10.210.0.2","override_port":p},{"inbound":t,"action":"route","outbound":"to-work"}]
c['route']['rules'][2:2]=rules
print(json.dumps(c,indent=2))
PY
/bin/sing-box check -c /etc/sing-box/config.new
if cmp -s /etc/sing-box/config.new /etc/sing-box/config.json && [ -d "/proc/$(cat /run/lab/sing-box.pid)" ]; then echo "sing-box: unchanged, not restarted"; exit 0; fi
mv /etc/sing-box/config.new /etc/sing-box/config.json
[ -f /run/lab/sing-box.pid ] && { kill "$(cat /run/lab/sing-box.pid)" 2>/dev/null; sleep 0.5; }
ip netns exec gw /bin/sing-box run -c /etc/sing-box/config.json -D /var/lib/sing-box >>/run/lab/sing-box.log 2>&1 &
echo $! >/run/lab/sing-box.pid
