import sys, time
from lab import *
pw = open(f'{LAB}/socks.pw').read().strip()
upstream(pw); time.sleep(1)
for mem in [int(x) for x in sys.argv[1].split(',')]:
    gw = qemu('gw', 'gw.qcow2', mem, GW_NETS)
    try:
        print(f'=== {mem} MiB: QGA up', gw.wait(240), flush=True)
        time.sleep(20)
        run(gw, '''grep MemTotal /proc/meminfo; cat /proc/uptime
P=$(pidof sing-box); echo "pid=$P $(grep -E "VmRSS|VmHWM|State" /proc/$P/status | tr "\\n\\t" "  ")"
echo "listening: $(netstat -ltn 2>/dev/null | grep -cE ":(7890|5353|1080) ")/3   udp7891: $(netstat -lun 2>/dev/null | grep -c ":7891 ")"
echo "last log: $(tail -1 /var/log/sing-box.log | sed "s/\\x1b\\[[0-9;]*m//g" | cut -c1-120)"
echo "self-check http code: $(curl -s -m 30 -o /dev/null -w "%{http_code} in %{time_total}s" -x socks5h://127.0.0.1:1080 http://1.1.1.1/)"
free -m | sed -n 2p; dmesg | grep -iE "oom|out of memory" | tail -2; grep -E "pgmajfault|workingset_refault_file" /proc/vmstat | tr "\\n" " "; echo''', tag=f'gw @ {mem}', timeout=120)
    finally:
        stop('gw')
cleanup()
