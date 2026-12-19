import sys, time, os
from lab import *
MEM = int(sys.argv[1]); STAGES = [int(x) for x in sys.argv[2].split(',')] if len(sys.argv) > 2 else [1, 3, 7]
RECHECK = len(sys.argv) > 3
pw = open(f'{LAB}/socks.pw').read().strip()
upstream(pw); bg('python3 hold.py', 'hold.log'); time.sleep(1)
t0 = time.time()
gw = qemu('gw', 'gw.qcow2', MEM, GW_NETS); time.sleep(2)
wk = qemu('work', 'work.qcow2', 768, WORK_NETS)
MEAS = '''free -m | sed -n 2p | awk '{print "mem total="$2" used="$3" free="$4" cache="$6" avail="$7}'
P=$(pidof sing-box); echo "sing-box pid=$P $(grep -E "VmRSS|VmHWM" /proc/$P/status | tr "\\n\\t" "  ")"
echo "conntrack=$(cat /proc/sys/net/netfilter/nf_conntrack_count) $(grep -E "^TCP:" /proc/net/sockstat)"
grep -E "^(Slab|SUnreclaim|KernelStack|PageTables|AnonPages|Mapped):" /proc/meminfo | tr "\\n" " " | sed "s/ kB//g"; echo
echo "oom=$(dmesg | grep -ciE "out of memory|oom-kill")"'''
try:
    print('gw QGA up', gw.wait(300)); print('work QGA up', wk.wait(300), 'total', int(time.time()-t0), flush=True)
    run(gw, 'grep MemTotal /proc/meminfo; cat /proc/uptime; rc-service sing-box status;' + MEAS, tag=f'gw idle @ {MEM} MiB')
    run(gw, '''grep -q 172.16.10.3 /etc/nftables.nft || { sed -i "s/10\\.0\\.2\\.2/172.16.10.3/g" /etc/nftables.nft /etc/sing-box/config.json; rc-service nftables restart >/dev/null 2>&1; rc-service sing-box restart >/dev/null 2>&1; sleep 5; echo reconfigured; }
grep -c 172.16.10.3 /etc/nftables.nft /etc/sing-box/config.json; rc-service sing-box status''', tag='gw socks address fixup')
    run(gw, '''grep -q "counter" /etc/nftables.nft || { sed -i "s/ packets drop/ packets counter drop/; s/over 2048 reject/over 2048 counter reject/" /etc/nftables.nft; rc-service nftables restart >/dev/null 2>&1; echo counters-added; }; grep -c counter /etc/nftables.nft''', tag='gw add counters')
    run(gw, '''[ -f /etc/conf.d/sing-box ] || {
echo 'rc_ulimit="-n 65536"' > /etc/conf.d/sing-box
grep -q nf_conntrack /etc/modules || echo nf_conntrack >> /etc/modules
printf "net.netfilter.nf_conntrack_max = 16384\\nnet.ipv4.tcp_max_syn_backlog = 1024\\n" > /etc/sysctl.d/91-ccgw-conntrack.conf
sed -i "s|^\\tip route replace local|\\tsysctl -qw net.netfilter.nf_conntrack_max=16384 net.ipv4.tcp_max_syn_backlog=1024\\n\\tip route replace local|" /etc/init.d/sing-box
: > /var/log/sing-box.log
rc-service sing-box restart >/dev/null 2>&1; sleep 5; echo limits-fixed; }
sysctl -n net.netfilter.nf_conntrack_max; grep -i "open files" /proc/$(pidof sing-box)/limits | awk "{print \\$4, \\$5}"; rc-service sing-box status''', tag='gw limits fixup')
    run(wk, '''killall dhcpcd 2>/dev/null; ip addr flush dev eth0; ip addr add 10.210.0.2/30 dev eth0; ip link set eth0 up
ip route replace default via 10.210.0.1; echo "nameserver 10.210.0.1" > /etc/resolv.conf; ulimit -n 4096; echo ok''', tag='work net')
    if RECHECK:
        run(wk, '''
echo "R1 tcp by ip http code : $(curl -s -m 25 -o /dev/null -w "%{http_code} %{remote_ip}" http://1.1.1.1/)"
echo "R2 https by domain     : $(curl -s -m 25 --resolve www.cloudflare.com:443:104.16.124.96 https://www.cloudflare.com/cdn-cgi/trace | grep -E "^ip=")"
echo "R3 AAAA answers        : $(nslookup -type=aaaa example.com 2>&1 | grep -E "^Address: .*[0-9a-f]+:[0-9a-f:]+$" | wc -l)"
echo "R3b A answers          : $(nslookup -type=a example.com 2>&1 | grep -E "^Address: [0-9.]+$" | wc -l)"
echo "R4 udp ntp:"; chronyd -Q "server 162.159.200.1 iburst maxsamples 2" 2>&1 | cut -c1-110
''', tag='work rechecks', timeout=120)
    for k in STAGES:
        cmd = 'ulimit -n 8192; ' + ' '.join(
            f'(sleep {i*4}; exec curl -s -Z --parallel-max 300 --parallel-immediate -m {110 - i*4} -o /dev/null "http://203.0.113.10/hold?p{i}n[1-300]") >/dev/null 2>&1 &' for i in range(k)) + ' echo started'
        run(wk, cmd, tag=f'work: start {k}x300 held connections')
        time.sleep(k*4 + 40)
        print('hold server:', open(f'{LAB}/hold.log').read().strip().split('\n')[-1], flush=True)
        run(gw, MEAS, tag=f'gw @ {MEM} MiB with ~{k*300} conns')
        run(wk, 'free -m | sed -n 2p; pidof curl | wc -w', tag='work side')
        time.sleep(70 - k*4 if k > 1 else 66)
    # active transfer: 8 parallel blast downloads for 20 s
    run(wk, 'curl -s -Z --parallel-max 8 -m 22 -o /dev/null "http://203.0.113.10/blast?b[1-8]" -w "%{size_download} " ; echo', tag='work: 8 bulk downloads 22s', timeout=60, show=False)
    run(gw, 'nft list ruleset | grep counter | sed "s/^[ \t]*//" | cut -c1-150', tag='gw nft counters')
    run(gw, MEAS + '\nrc-service sing-box status; echo errors=$(grep -ac ERROR /var/log/sing-box.log) lines=$(grep -ac . /var/log/sing-box.log) size=$(stat -c %s /var/log/sing-box.log)', tag=f'gw @ {MEM} MiB after bulk')
    if RECHECK:
        run(wk, 'echo "final check http code: $(curl -s -m 25 -o /dev/null -w "%{http_code}" http://1.1.1.1/)"', tag='work', timeout=40)
finally:
    stop('work'); stop('gw'); cleanup()
