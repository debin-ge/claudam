#!/bin/sh
# V5, run inside the nested PVE 9.3.1 of ../sdn-lab (a clone of its disk):
# the host's own processes connect to a gateway whose NIC has PVE's firewall.
# The gateway is a network namespace behind a veth named like the VM's tap, so
# PVE's own pve-bridge builds fwbr/fwln/fwpr and pve-firewall writes its
# chains for VM 901 exactly as on the host.
set -u
MAC=$(qm config 901 | sed -n 's/^net0: virtio=\([^,]*\),.*/\1/p')
cat >/etc/pve/firewall/cluster.fw <<'X'
[OPTIONS]
enable: 1
policy_in: DROP
policy_out: ACCEPT
X
cat >"/etc/pve/nodes/$(hostname)/host.fw" <<'X'
[RULES]
IN ACCEPT -i vmbr0 -p tcp -dport 22
IN ACCEPT -i vmbr0 -p tcp -dport 8006
X
cat >/etc/pve/firewall/901.fw <<'X'
[OPTIONS]
enable: 1
policy_in: DROP
policy_out: DROP
macfilter: 1
ipfilter: 1
dhcp: 0
ndp: 0
radv: 0

[IPSET ipfilter-net0]
10.200.1.17

[RULES]
OUT ACCEPT -i net0 -p tcp -dest 1.2.3.161 -dport 17842 # claudam:proxy-tcp
IN ACCEPT -i net0 -p tcp -source 10.221.1.2 -dport 2222 # claudam:relay
IN ACCEPT -i net0 -p tcp -source 10.200.1.1 -dport 3456,3458,40000 # claudam:svc
X
ip netns del gw5 2>/dev/null; ip link del tap901i0 2>/dev/null
ip netns add gw5
ip link add tap901i0 type veth peer name eth0 netns gw5
ip -n gw5 link set eth0 address "$MAC"; ip -n gw5 link set lo up; ip -n gw5 link set eth0 up
ip -n gw5 addr add 10.200.1.17/24 dev eth0; ip -n gw5 route add default via 10.200.1.1
PB=$(ls /usr/libexec/qemu-server/pve-bridge /var/lib/qemu-server/pve-bridge 2>/dev/null | head -1)
"$PB" tap901i0; echo "pve-bridge: $?"
bridge link | grep -E '901' ; cat /sys/class/net/fwpr901p0/brport/isolated
pve-firewall compile >/dev/null 2>&1; echo "compile: $?"
i=0; until iptables -S 2>/dev/null | grep -q 'tap901i0-IN.*3456'; do i=$((i+1)); [ $i -gt 25 ] && break; sleep 2; done
echo "rules after $((i*2)) s; bridge-nf-call-iptables=$(sysctl -n net.bridge.bridge-nf-call-iptables)"
iptables -S tap901i0-IN
iptables -t raw -S PREROUTING
cat >/tmp/srv.py <<'X'
import socketserver,threading,sys
class H(socketserver.BaseRequestHandler):
    def handle(s):
        while True:
            b=s.request.recv(65536)
            if not b: return
            if b.startswith(b'who'): s.request.sendall(('%s:%d\n'%s.client_address).encode())
            elif b.startswith(b'blob'): s.request.sendall(b'x'*50_000_000); return
            else: s.request.sendall(b)
class T(socketserver.ThreadingTCPServer): allow_reuse_address=True; daemon_threads=True
ts=[T(('0.0.0.0',int(p)),H) for p in sys.argv[1:]]
for t in ts[1:]: threading.Thread(target=t.serve_forever,daemon=True).start()
ts[0].serve_forever()
X
cat >/tmp/cli.py <<'X'
import socket,time,sys
def c(p,src=None,t=5):
    s=socket.socket(); s.settimeout(t)
    if src: s.bind((src,0))
    s.connect(('10.200.1.17',p)); return s
def ask(s,m): s.sendall(m); return s.recv(100).decode().strip()
s=c(3456); print('ok   host -> gateway:3456, the gateway sees',ask(s,b'who'))
idle=s
t=time.time(); b=c(3458,t=60); b.sendall(b'blob'); n=0
while True:
    k=len(b.recv(1<<20)); n+=k
    if not k: break
print('ok  ' if n==50_000_000 else 'FAIL','50 MB back in %.1fs'%(time.time()-t),n)
for p in (3457,22,2222):
    try: c(p,t=3); print('FAIL port',p,'reachable')
    except Exception as e: print('ok   port',p,'not opened:',type(e).__name__,e)
for a in ('203.0.113.121','10.221.1.1'):
    try: c(3456,src=a,t=3); print('FAIL from',a,'reachable')
    except Exception as e: print('ok   from the host address',a+':',type(e).__name__,e)
t=time.time(); ok=0
for i in range(200):
    x=c(3456); ok+=ask(x,b'hi%d'%i)=='hi%d'%i; x.close()
print('ok  ' if ok==200 else 'FAIL','%d of 200 connections one after another, %.1fs'%(ok,time.time()-t))
time.sleep(int(sys.argv[1])); print('ok   after %ss of silence:'%sys.argv[1],ask(idle,b'who'))
X
ip netns exec gw5 python3 /tmp/srv.py 3456 3457 3458 2222 22 >/dev/null 2>&1 &
SP=$!; sleep 2
ls -la /proc/net/nf_conntrack 2>/dev/null
python3 /tmp/cli.py 20 &
CP=$!; sleep 6
grep -E 'dport=3456' /proc/net/nf_conntrack 2>/dev/null | head -4 || true
command -v conntrack >/dev/null && conntrack -L -p tcp --dport 3456 2>/dev/null | grep ESTAB | head
wait $CP
echo "--- another gateway on gwout (isolated port) cannot reach it"
ip netns del gwx 2>/dev/null; ip netns add gwx; ip link add veth9009i0 type veth peer name eth0 netns gwx; ip link set veth9009i0 master gwout up; bridge link set dev veth9009i0 isolated on
ip -n gwx link set eth0 up; ip -n gwx addr add 10.200.1.18/24 dev eth0; bridge link set dev fwpr901p0 isolated on
ip netns exec gwx timeout 4 nc -z -w3 10.200.1.17 3456 && echo "FAIL reachable" || echo "ok   not reachable"
echo "--- and one that claims the host's gwout address"
ip -n gwx addr add 10.200.1.1/32 dev lo; ip netns exec gwx timeout 4 nc -z -w3 -s 10.200.1.1 10.200.1.17 3456 && echo "FAIL reachable" || echo "ok   not reachable"
kill $SP; ip netns del gwx
