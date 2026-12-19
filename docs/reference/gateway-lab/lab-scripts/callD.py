import sys, time, os, json, socket
from lab import *
import lab
pw = open(f'{LAB}/socks.pw').read().strip()
SOCKS_IP = '172.16.10.3'
GWN = ['-netdev', 'user,id=n0,net=10.0.2.0/24,hostfwd=tcp:127.0.0.1:32222-:2222', '-device', 'virtio-net-pci,netdev=n0,mac=52:54:00:12:34:56,romfile=',
       '-netdev', f'socket,id=n1,listen=127.0.0.1:{LINK}', '-device', 'virtio-net-pci,netdev=n1,mac=52:54:00:12:34:57,romfile=']
cfg = json.loads(open(f'{LAB}/files/sing-box.json').read().replace('@SOCKS_IP@', SOCKS_IP).replace('@SOCKS_PORT@', '31080').replace('@SOCKS_USER@', 'labuser').replace('@SOCKS_PASS@', pw))
cfg['inbounds'].append({"type": "direct", "tag": "mgmt-in", "listen": "0.0.0.0", "listen_port": 2222, "network": "tcp"})
cfg['outbounds'].append({"type": "direct", "tag": "to-work"})
cfg['route']['rules'] = [
    {"inbound": "mgmt-in", "action": "route-options", "override_address": "10.210.0.2", "override_port": 22},
    {"inbound": "mgmt-in", "action": "route", "outbound": "to-work"},
] + cfg['route']['rules']
open(f'{LAB}/files/sing-box-relay.json', 'w').write(json.dumps(cfg, indent=2).replace(pw, '<hidden>'))

def banner(timeout=8):
    s = socket.socket(); s.settimeout(timeout)
    try:
        s.connect(('127.0.0.1', 32222)); d = s.recv(200); return d.decode(errors='replace').strip() or '(connected, no data)'
    except Exception as e: return f'FAIL {type(e).__name__}: {e}'
    finally: s.close()

upstream(pw); time.sleep(1)
gw = qemu('gw', 'gw.qcow2', 512, GWN); time.sleep(2)
wk = qemu('work', 'work.qcow2', 384, WORK_NETS)
try:
    print('gw up', gw.wait(240)); print('work up', wk.wait(240), flush=True)
    put(gw, '/etc/sing-box/config.json', json.dumps(cfg, indent=2), '600')
    run(gw, '''/usr/local/bin/sing-box check -c /etc/sing-box/config.json && echo config-ok
rc-service sing-box restart >/dev/null 2>&1; sleep 5; rc-service sing-box status
nft insert rule inet ccgw input iifname "eth0" ip saddr 10.0.2.2 tcp dport 2222 accept
nft list chain inet ccgw input | grep 2222; netstat -ltn | grep 2222; grep MemTotal /proc/meminfo''', tag='gw: relay configured')
    run(wk, '''killall dhcpcd 2>/dev/null; ip addr flush dev eth0; ip addr add 10.210.0.2/30 dev eth0; ip link set eth0 up
ip route replace default via 10.210.0.1; rc-service sshd status; netstat -ltn | grep ":22 "''', tag='work: net + sshd')
    print('R1 platform -> gw:2222 (expect work sshd banner):', banner(), flush=True)
    run(wk, 'grep -a "sshd" /var/log/messages | tail -2 | cut -c1-160', tag='R2 work sshd log (expect source 10.210.0.1)')
    run(wk, 'echo "R3 tenant -> 10.210.0.1:2222: [$(echo | nc -w 4 10.210.0.1 2222 2>&1 | head -c 60)] rc=$?"', tag='tenant cannot use relay', timeout=30)
    run(gw, 'sed "s/\\x1b\\[[0-9;]*m//g" /var/log/sing-box.log | grep -E "mgmt-in|to-work|10.210.0.1:2222|2222" | tail -6 | cut -c1-170', tag='gw sing-box log')
    run(gw, 'h=$(nft -a list chain inet ccgw input | grep "dport 2222" | sed "s/.*handle //"); nft delete rule inet ccgw input handle $h; nft list chain inet ccgw input | grep -c 2222', tag='gw: remove accept rule')
    print('R4 platform -> gw:2222 without accept rule (expect timeout):', banner(6), flush=True)
    print('upstream log lines mentioning :22 ->', sum(1 for l in open(f'{LAB}/upstream.log') if '10.210.0.2' in l))
finally:
    stop('work'); stop('gw'); cleanup()
