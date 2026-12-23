#!/bin/bash
# On the development Mac: the lab's network in a small VM of its own with the
# gateway's kernel line (Alpine 3.24 linux-virt) and nf_conntrack_max=16384.
# A container cannot set that value, it belongs to the whole machine.
# conntrack-vm.sh <new connections per second> [seconds]; TW: the table's
# TIME_WAIT timeout (the kernel's own is 120 s); PROBE: connections per second
# the work VM opens meanwhile; MAX, BUCKETS: the size of the
# table (16384 today) and of its hash.
set -eu
C=${CLAUDAM_SVC_LAB:-$HOME/Library/Caches/claudam-svc-lab}; HERE=$(cd "$(dirname "$0")" && pwd); ROOT=$(cd "$HERE/../../.." && pwd); V=$C/vm
mkdir -p "$V"
[ -s "$V/modules.tar" ] || docker run --rm --platform linux/arm64 -v "$V:/out" alpine:3.24 sh -c 'apk add --no-cache linux-virt >/dev/null 2>&1; cp /boot/vmlinuz-virt /out/; tar -C / -cf /out/modules.tar lib/modules'
if [ ! -s "$V/base.cpio" ]; then
	mkdir -p "$V/root"; id=$(docker create claudam-svclab); docker export "$id" | tar -C "$V/root" -xf - --exclude 'dev/*'; docker rm "$id" >/dev/null
	tar -C "$V/root" -xf "$V/modules.tar"; mkdir -p "$V/root/dl/pebble"
	cp "$C/caddy" "$C/claudam-gw" "$C/sing-box" "$V/root/bin/"
	(cd "$V/root" && find . | cpio -o -H newc 2>/dev/null) >"$V/base.cpio"; rm -rf "$V/root"
fi
W=$(mktemp -d); mkdir -p "$W/lab" "$W/bin" "$W/gwtestdata"; cp -R "$HERE"/*.sh "$HERE"/*.py "$HERE/conf" "$W/lab/"; cp "$C/servicelab" "$W/bin/"; cp "$ROOT"/cmd/claudam-gw/testdata/*.nft "$W/gwtestdata/"
cat >"$W/init" <<IN
#!/bin/sh
export PATH=/sbin:/bin:/usr/sbin:/usr/bin
mount -t proc p /proc; mount -t sysfs s /sys; mount -t devtmpfs d /dev; mkdir -p /run /tmp; mount -t tmpfs t /run
for m in veth bridge nf_conntrack nf_tables nft_ct nft_connlimit nft_limit nft_redir nft_reject_inet nft_tproxy nft_masq nft_fib_inet nft_nat nf_conntrack_netlink; do modprobe \$m 2>/dev/null; done
ip link set lo up; ulimit -n 65536
export NEW_RATE=\$(( $1 + 50 ))
sh /lab/up.sh >/run/up.log 2>&1 || tail -5 /run/up.log
sysctl -w net.netfilter.nf_conntrack_buckets=${BUCKETS:-65536}; sysctl -w net.netfilter.nf_conntrack_max=${MAX:-16384}
ip netns exec gw sysctl -w net.netfilter.nf_conntrack_tcp_timeout_time_wait=${TW:-120}
ct() { echo "\$1: \$(ip netns exec gw conntrack -C) entries, early_drop/drop/insert_failed summed: \$(ip netns exec gw conntrack -S | awk '{for(i=1;i<=NF;i++){split(\$i,a,"=");s[a[1]]+=a[2]}} END{print s["early_drop"], s["drop"], s["insert_failed"]}')"; }
echo "=== kernel \$(uname -r), $1 new connections/s for ${2:-55} s, table ${MAX:-16384}, TIME_WAIT ${TW:-120} s, work VM ${PROBE:-20}/s"
ct start
python3 /lab/conntrack.py hold ${2:-55} & h=\$!; sleep 1
ip netns exec work python3 /lab/conntrack.py probe $((${2:-55} - 3)) ${PROBE:-20} & p=\$!
python3 /lab/conntrack.py churn $((${2:-55} - 3)) $1 & c=\$!
for t in 1 2 3 4; do sleep $((${2:-55} / 5)); ct "after \$((t*${2:-55}/5)) s"; done
wait \$h; wait \$p; wait \$c; ct end
ip netns exec gw conntrack -L 2>/dev/null | awk '\$1=="tcp"{n[\$4]++} END{for(k in n) printf "%s %d  ", k, n[k]; print ""}'
dmesg | grep -i 'table full' | tail -2
awk '/^nf_conntrack /{printf "slab: %d objects of %d bytes = %.1f MiB\\n", \$3, \$4, \$3*\$4/1048576}' /proc/slabinfo; echo "buckets \$(cat /proc/sys/net/netfilter/nf_conntrack_buckets)"
echo "=== done"; poweroff -f
IN
chmod +x "$W/init"; (cd "$W" && find . | cpio -o -H newc 2>/dev/null) >"$W.cpio"; cat "$V/base.cpio" "$W.cpio" >"$W.img"
qemu-system-aarch64 -M virt -accel hvf -cpu host -smp 4 -m 3G -nographic -nic none -no-reboot -kernel "$V/vmlinuz-virt" -initrd "$W.img" -append "console=ttyAMA0 quiet panic=1" </dev/null | tr -d '\r' | sed -n '/^===/,/^=== done/p'
rm -rf "$W" "$W.cpio" "$W.img"
