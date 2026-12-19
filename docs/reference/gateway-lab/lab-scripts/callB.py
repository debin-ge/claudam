import sys, time, os
from lab import *
pw = open(f'{LAB}/socks.pw').read().strip()
if not os.path.exists(f'{LAB}/work.qcow2'):
    print(sh(f'{QIMG} create -q -f qcow2 -b tinyB.qcow2 -F qcow2 work.qcow2 1G').stderr)
upstream(pw); time.sleep(1)
t0 = time.time()
gw = qemu('gw', 'gw.qcow2', 256, GW_NETS)
time.sleep(2)
wk = qemu('work', 'work.qcow2', 384, WORK_NETS)
try:
    print('gw QGA up', gw.wait(240)); print('work QGA up', wk.wait(240), 'total', int(time.time()-t0))
    run(gw, '''cat /proc/uptime; rc-service sing-box status; rc-service nftables status; ip rule | grep fwmark; nft list ruleset | grep -c .; sysctl -n net.ipv4.ip_forward
free -m | head -2; grep -E "VmRSS|VmHWM" /proc/$(pidof sing-box)/status; ps -o pid,rss,comm | sort -k2 -n -r | head -6''', tag='gw after cold boot (services must be up by themselves)')
    run(wk, '''killall dhcpcd 2>/dev/null; ip addr flush dev eth0; ip addr add 10.210.0.2/30 dev eth0; ip link set eth0 up
ip route replace default via 10.210.0.1; echo "nameserver 10.210.0.1" > /etc/resolv.conf; ip -br addr show eth0; ip route''', tag='work net')
    run(wk, '''
echo "T1 tcp by ip   : $(curl -s -m 25 http://1.1.1.1/cdn-cgi/trace | grep -E "^ip=" ) rc=$?"
echo "T2 https domain: $(curl -s -m 30 https://api.ipify.org) rc=$?"
echo "T3 dns default : $(nslookup -type=a example.com 2>&1 | grep -A1 "Name:" | grep Address | head -2 | tr "\\n" " ")"
echo "T3b dns @8.8.8.8: $(nslookup -type=a cloudflare.com 8.8.8.8 2>&1 | grep -A1 "Name:" | grep Address | head -2 | tr "\\n" " ")"
echo "T3c AAAA       : $(nslookup -type=aaaa example.com 2>&1 | grep -ci "address.*:.*:" ) v6 answers"
echo "T4 udp ntp     : $(chronyd -Q "server 162.159.200.1 iburst" 2>&1 | tail -1)"
echo "T5 ping        : $(ping -c 2 -W 2 1.1.1.1 2>&1 | grep -iE "filtered|prohibited|100% packet loss|bytes from" | head -2 | tr "\\n" " ")"
echo "T6 private     : $(curl -s -m 6 -o /dev/null http://10.0.2.2:31080/ ; echo rc=$?)"
echo "T6b host mgmt  : $(curl -s -k -m 6 -o /dev/null https://10.200.1.1:8006/ ; echo rc=$?)"
''', tag='work functional tests', timeout=200)
    run(gw, 'tail -12 /var/log/sing-box.log | sed "s/\\x1b\\[[0-9;]*m//g" | cut -c1-170', tag='gw sing-box log')
    run(gw, 'rc-service sing-box stop 2>&1 | tail -1; sleep 1', tag='stop sing-box')
    run(wk, '''
echo "T7 tcp ip, proxy down : $(curl -s -m 6 -o /dev/null http://1.1.1.1/ ; echo rc=$?)"
echo "T7b udp, proxy down   : $(chronyd -Q "server 162.159.200.1 iburst maxsamples 1" 2>&1 | tail -1 | cut -c1-80)"
''', tag='work with sing-box stopped', timeout=60)
    run(gw, 'nft flush ruleset; echo flushed; sysctl -n net.ipv4.ip_forward', tag='gw rules flushed (sing-box still stopped)')
    run(wk, 'echo "T8 tcp ip, rules gone : $(curl -s -m 6 -o /dev/null http://1.1.1.1/ ; echo rc=$?)"', tag='work', timeout=30)
    run(gw, 'rc-service nftables restart 2>&1 | tail -1; rc-service sing-box start 2>&1 | tail -1; sleep 5; rc-service sing-box status', tag='gw restore')
    run(wk, 'echo "T9 recovered: $(curl -s -m 25 http://1.1.1.1/cdn-cgi/trace | grep -E "^ip=")"', tag='work', timeout=40)
    run(gw, 'free -m | head -2; grep -E "VmRSS|VmHWM" /proc/$(pidof sing-box)/status; df -h / | tail -1', tag='gw memory after tests')
finally:
    stop('work'); stop('gw'); cleanup()
