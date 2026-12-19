#!/bin/sh
# Install lab (docs/proposals/work-software.md, M10-01): one Ubuntu 24.04
# VM with the QEMU Guest Agent, built the way the work template is
# (04 section 8.5: cloud image plus a cidata disc that installs
# qemu-guest-agent). Runs on this Mac with hardware acceleration, so the
# guest is arm64, not the amd64 of the real host; what is checked here
# (qemu-ga, the wrapper, npm) does not depend on the architecture.
#
#   lab.sh fetch   download and verify the image, build the seed disc
#   lab.sh start   boot a fresh 40 GiB overlay
#   lab.sh boot    boot the existing overlay again (after a power-off)
#   lab.sh stop    kill the VM this script started
#
# Nothing here touches the real host or the control plane.
set -eu

LAB=${CC_INSTALL_LAB:-$HOME/Library/Caches/cc-install-lab}
BASE=https://cloud-images.ubuntu.com/releases/noble/release
IMG=ubuntu-24.04-server-cloudimg-arm64.img
FW=/opt/homebrew/share/qemu/edk2-aarch64-code.fd

mkdir -p "$LAB"
cd "$LAB"

fetch() {
	curl -fsSL -o SHA256SUMS "$BASE/SHA256SUMS"
	want=$(grep " \*$IMG\$" SHA256SUMS | cut -d' ' -f1)
	[ -n "$want" ] || { echo "no checksum for $IMG" >&2; exit 1; }
	if [ ! -f "$IMG" ] || [ "$(shasum -a 256 "$IMG" | cut -d' ' -f1)" != "$want" ]; then
		curl -fSL -o "$IMG.part" "$BASE/$IMG"
		[ "$(shasum -a 256 "$IMG.part" | cut -d' ' -f1)" = "$want" ] || { echo "checksum mismatch" >&2; exit 1; }
		mv "$IMG.part" "$IMG"
	fi
	echo "image sha256 $want"
	rm -rf seed seed.iso
	mkdir seed
	printf 'instance-id: install-lab\nlocal-hostname: install-lab\n' >seed/meta-data
	# The same user-data as the work template (internal/guest, RoleWork).
	cat >seed/user-data <<'EOF'
#cloud-config
package_update: true
packages: [qemu-guest-agent]
runcmd:
  - [systemctl, enable, --now, qemu-guest-agent]
EOF
	hdiutil makehybrid -quiet -o seed.iso -iso -joliet -default-volume-name cidata seed
}

run_qemu() {
	rm -f qga.sock mon.sock
	qemu-system-aarch64 -machine virt -accel hvf -cpu host -smp 2 -m 4096 -bios "$FW" \
		-drive if=none,id=d0,file=work.qcow2,format=qcow2,discard=unmap \
		-device virtio-scsi-pci,id=scsi0 -device scsi-hd,drive=d0,bus=scsi0.0 \
		-drive if=none,id=cd0,file=seed.iso,format=raw,media=cdrom,readonly=on \
		-device scsi-cd,drive=cd0,bus=scsi0.0 \
		-netdev user,id=n0 -device virtio-net-pci,netdev=n0 \
		-chardev socket,path=qga.sock,server=on,wait=off,id=qga0 \
		-device virtio-serial-pci -device virtserialport,chardev=qga0,name=org.qemu.guest_agent.0 \
		-serial file:console.log -display none \
		-monitor unix:mon.sock,server=on,wait=off \
		-daemonize -pidfile qemu.pid
	echo "qemu pid $(cat qemu.pid)"
}

stop() {
	if [ -f qemu.pid ] && kill -0 "$(cat qemu.pid)" 2>/dev/null; then
		kill "$(cat qemu.pid)"
		echo "stopped"
	fi
	rm -f qemu.pid
}

case ${1:-} in
fetch) fetch ;;
start)
	stop
	rm -f work.qcow2
	qemu-img create -q -f qcow2 -F qcow2 -b "$IMG" work.qcow2 40G
	run_qemu
	;;
boot) stop; run_qemu ;;
stop) stop ;;
*) echo "usage: lab.sh fetch|start|boot|stop" >&2; exit 2 ;;
esac
