#!/bin/sh
# M13-04: the real claudam-gw in the lab's gateway namespace, instead of
# gateway.sh's prototype. usage (in the container): gateway-real.sh "3456,3459"
# (empty: no service port). OpenRC is stood in for by two small scripts that
# load the rules and run sing-box as the gateway's services do.
set -eu
PORTS=${1:-}
ln -sf /bin/sing-box /usr/local/bin/sing-box
cat >/usr/local/bin/rc-service <<'RC'
#!/bin/sh
pid=/run/lab/sing-box.pid
alive() { [ -f $pid ] && [ -d "/proc/$(cat $pid)/fd" ] && [ "$(cat "/proc/$(cat $pid)/comm" 2>/dev/null)" = sing-box ]; }
case $1-$2 in
sing-box-restart)
	echo "$(date +%T) sing-box restart" >>/run/lab/rc.log
	if alive; then kill "$(cat $pid)"; while alive; do sleep 0.05; done; fi
	/usr/local/bin/sing-box run -c /etc/sing-box/config.json -D /var/lib/sing-box >>/run/lab/sing-box.log 2>&1 &
	echo $! >$pid ;;
sing-box-status) if alive; then echo " * status: started"; else echo " * status: stopped"; exit 3; fi ;;
nftables-restart) echo "$(date +%T) nftables restart" >>/run/lab/rc.log; exec nft -f /etc/nftables.nft ;;
networking-restart) echo "$(date +%T) networking restart" >>/run/lab/rc.log ;;
*-status) echo " * status: started" ;;
esac
RC
printf '#!/bin/sh\nmkdir -p /etc/runlevels/default; : >/etc/runlevels/default/sing-box\n' >/usr/local/bin/rc-update
chmod +x /usr/local/bin/rc-service /usr/local/bin/rc-update
mac() { ip -n gw -br link show "$1" | awk '{print $3}'; }
svc=""; [ -n "$PORTS" ] && svc=",\"services\":{\"allowFrom\":\"10.200.1.1\",\"ports\":[$PORTS]}"
digest=$(echo "$PORTS" | sha256sum | cut -c1-64)
: >/run/lab/rc.log
echo "{\"schema\":1,\"tenant\":\"aB3xQ9\",\"configDigest\":\"sha256:$digest\",
\"egress\":{\"mac\":\"$(mac eth0)\",\"address\":\"10.200.1.17/24\",\"gateway\":\"10.200.1.1\"},
\"inner\":{\"mac\":\"$(mac eth1)\",\"address\":\"10.210.0.1/30\",\"workAddress\":\"10.210.0.2\"},
\"proxy\":{\"address\":\"1.2.3.161\",\"port\":17842,\"udp\":true,\"username\":\"u\",\"password\":\"p\",\"secretVersion\":2},
\"relay\":{\"port\":2222,\"allowFrom\":\"10.221.1.2\",\"target\":\"10.210.0.2:22\"},
\"limits\":{\"maxConnections\":2048,\"newTcpPerSecond\":200,\"newUdpPerSecond\":100},
\"dns\":{\"doh\":\"1.1.1.1\"},\"icmp\":{\"hostAddress\":\"203.0.113.121\"}$svc}" | ip netns exec gw /bin/claudam-gw apply || true
cat /run/lab/rc.log
ip netns exec gw /bin/claudam-gw status | tr ',' '\n' | grep -E '"(listeners|1080|2222|5353|7890|7891|7892|filesIntact)' | tr '\n' ' '; echo
