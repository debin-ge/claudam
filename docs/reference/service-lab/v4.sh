#!/bin/bash
# V4, inside a lab container: what listens in the gateway, how claudam-gw
# status reads it, whether the rules stay ahead of the private-address reject,
# and a service port inside the range the kernel takes local ports from.
gw() { ip netns exec gw "$@"; }
echo "--- listeners"; gw ss -Hltnp | awk '{print $4, $6}' | sort
echo "--- claudam-gw status (today's program; it reads the port of the inbound tagged mgmt-in)"
gw /bin/claudam-gw status 2>&1 | python3 -c 'import json,sys; print("   ", json.load(sys.stdin)["listeners"])' || true
cp /etc/sing-box/config.json /tmp/keep.json
for p in 3456 40000 3462; do
	python3 - $p <<'PY'
import json,sys
c=json.load(open('/tmp/keep.json'))
for i in c['inbounds']:
    if i['tag']=='mgmt-in': i['listen_port']=int(sys.argv[1])
json.dump(c,open('/etc/sing-box/config.json','w'))
PY
	echo "    asked about $p: $(gw /bin/claudam-gw status 2>/dev/null | python3 -c 'import json,sys; print(json.load(sys.stdin)["listeners"].get(sys.argv[1]))' $p)"
done
cp /tmp/keep.json /etc/sing-box/config.json
echo "--- who reaches 3456"
t() { ip netns exec "$1" timeout 3 nc -z -w2 ${3:+-s $3} 10.200.1.17 "$2" && echo "    $4: reachable" || echo "    $4: refused or dropped"; }
timeout 3 nc -z -w2 10.200.1.17 3456 && echo "    the host's gwout address: reachable"
timeout 3 nc -z -w2 -s 203.0.113.121 10.200.1.17 3456 && echo "    the host's public address: reachable" || echo "    the host's public address: dropped"
t ext 3456 192.0.2.50 "somebody routed through the host"
t work 3456 "" "the work VM, on the gateway's egress address"
ip netns exec work timeout 3 nc -z -w2 10.210.0.1 3456; echo "    the work VM, on the gateway's inner address: nc exit $? (its TCP is redirected to 7890 either way)"
echo "--- opening a port whose number one of sing-box's own connections has just used"
ip netns exec ext python3 -c '
import socket,threading,time
s=socket.create_server(("1.2.3.161",17842))
def h(c):
    c.recv(100); c.sendall(b"\x05\x02"); c.recv(600); c.sendall(b"\x01\x00"); c.recv(100); c.sendall(b"\x05\x00\x00\x01"+b"\0"*6)
    c.recv(10); c.close()
while True:
    c,_=s.accept(); threading.Thread(target=h,args=(c,),daemon=True).start()' & P=$!
sleep 0.5
start() { ip netns exec gw /bin/sing-box run -c "$1" -D /var/lib/sing-box >/run/lab/sing-box.log 2>&1 & echo $! >/run/lab/sing-box.pid; sleep 1; }
python3 - <<'PY'
import json
c=json.load(open('/etc/sing-box/config.json')); c['inbounds']=[i for i in c['inbounds'] if i['tag'] not in ('svc-40000','svc-in')]
c['route']['rules']=[r for r in c['route']['rules'] if r.get('inbound') not in ('svc-40000','svc-in')]; json.dump(c,open('/tmp/without.json','w'))
PY
try() { # $1: ip_local_reserved_ports in force before the port is opened
	kill $(cat /run/lab/sing-box.pid); sleep 0.5; gw ss -K state all '( sport = :40000 )' >/dev/null 2>&1
	gw sysctl -qw net.ipv4.ip_local_port_range="40000 40002" net.ipv4.ip_local_reserved_ports="$1"
	start /tmp/without.json
	gw python3 -c '
import socket,time
k=[]
for _ in range(2):
    s=socket.create_connection(("127.0.0.1",1080)); s.sendall(b"\x05\x01\x00"); s.recv(2); s.sendall(b"\x05\x01\x00\x01\x08\x08\x08\x08\x01\xbb"); s.settimeout(3); s.recv(10); k.append(s)
time.sleep(1.2)' &
	sleep 0.8; gw ss -Htan | awk '/1.2.3.161/ {print "    connection to the proxy:", $1, $4}'
	kill $(cat /run/lab/sing-box.pid); sleep 0.8
	gw ss -Htan | awk '/1.2.3.161/ {print "    after sing-box stopped:", $1, $4}'
	n=0; t0=$(date +%s); while :; do start /etc/sing-box/config.json; kill -0 $(cat /run/lab/sing-box.pid) 2>/dev/null && break; n=$((n+1)); [ $n = 1 ] && echo "    did not start: $(grep -o 'listen tcp.*' /run/lab/sing-box.log | tail -1)"; [ $n -ge 25 ] && break; sleep 1; done
	echo "    sing-box with the service ports is up after $n failed starts, $(( $(date +%s)-t0 )) s"
}
try ""
kill $P
