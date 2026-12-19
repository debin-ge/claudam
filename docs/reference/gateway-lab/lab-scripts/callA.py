import sys, time, secrets, os
from lab import *
pw = secrets.token_hex(8); open(f'{LAB}/socks.pw','w').write(pw)
os.chmod(f'{LAB}/socks.pw', 0o600)
if not os.path.exists(f'{LAB}/gw.qcow2'):
    print(sh(f'{QIMG} create -q -f qcow2 -b tinyB.qcow2 -F qcow2 gw.qcow2 1G').stderr)
upstream(pw); time.sleep(1)
print('sandbox exit ip:', sh('curl -s -m 10 https://api.ipify.org').stdout)
gw = qemu('gw', 'gw.qcow2', 256, GW_NETS)
try:
    w = gw.wait(170); print('gw QGA up', w)
    if w is None: raise SystemExit('gw not up')
    run(gw, 'cat /etc/conf.d/nftables | grep -v "^#" | grep -v "^$"; echo ---; grep -v "^#" /etc/nftables.nft | grep -v "^$" | head -20; echo ---; apk info 2>/dev/null | tr "\\n" " "', tag='inspect')
    put(gw, '/etc/network/interfaces', '''auto lo
iface lo inet loopback

auto eth0
iface eth0 inet static
	address 10.0.2.15/24
	gateway 10.0.2.2

auto eth1
iface eth1 inet static
	address 10.210.0.1/30
''')
    put(gw, '/etc/sysctl.d/90-ccgw.conf', '''net.ipv4.ip_forward = 0
net.ipv6.conf.all.disable_ipv6 = 1
net.ipv6.conf.default.disable_ipv6 = 1
net.ipv4.conf.all.rp_filter = 0
net.ipv4.conf.default.rp_filter = 0
''')
    nft = open(f'{LAB}/files/nftables.nft').read().replace('@SOCKS_IP@', '10.0.2.2').replace('@SOCKS_PORT@', '31080')
    sb = open(f'{LAB}/files/sing-box.json').read().replace('@SOCKS_IP@', '10.0.2.2').replace('@SOCKS_PORT@', '31080').replace('@SOCKS_USER@', 'labuser').replace('@SOCKS_PASS@', pw)
    put(gw, '/etc/nftables.nft', nft, '600')
    put(gw, '/etc/sing-box/config.json', sb, '600')
    put(gw, '/etc/init.d/sing-box', open(f'{LAB}/files/sing-box.initd').read(), '755')
    run(gw, '''
/usr/local/bin/sing-box check -c /etc/sing-box/config.json && echo "sing-box config OK"
nft -c -f /etc/nftables.nft && echo "nft syntax OK"
rc-update del sshd default 2>&1; rc-update del tiny-cloud-boot boot 2>&1; rc-update del tiny-cloud-early default 2>&1; rc-update del tiny-cloud-main default 2>&1; rc-update del tiny-cloud-final default 2>&1
rc-service sshd stop 2>&1 | tail -1
killall dhcpcd 2>/dev/null
rc-service networking restart 2>&1 | tail -2
sysctl -p /etc/sysctl.d/90-ccgw.conf >/dev/null
ip -br addr; ip route
rc-update add nftables default; rc-update add sing-box default
rc-service nftables start 2>&1 | tail -2
rc-service sing-box start 2>&1 | tail -2
sleep 6
rc-service sing-box status; ip rule; ip route show table 100
nft list ruleset | grep -c . 
tail -5 /var/log/sing-box.log
''', tag='configure', timeout=240)
    run(gw, '''
echo "self-check exit ip: $(curl -s -m 25 -x socks5h://127.0.0.1:1080 https://api.ipify.org)"
echo "direct attempt (must fail): $(curl -s -m 6 http://1.1.1.1/cdn-cgi/trace >/dev/null 2>&1; echo rc=$?)"
free -m | head -2; grep VmRSS /proc/$(pidof sing-box)/status; lsmod | grep -E "nft_|tproxy" | awk '{print $1}' | tr "\\n" " "
''', tag='selfcheck', timeout=90)
finally:
    stop('gw'); cleanup()
print('--- upstream log tail'); print(open(f'{LAB}/upstream.log').read()[-600:])
