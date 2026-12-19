#!/bin/sh
# SDN lab: a nested Proxmox VE 9.3.1 (amd64) under QEMU on the development Mac
# (Apple Silicon, so x86_64 runs under TCG). See NOTES.md.
#
# Everything big or secret lives in the cache directory, never in the repo:
#   $LAB/iso/        official ISO and its checksum file
#   $LAB/keys/       Proxmox archive keyring (checked against the wiki's sha256)
#   $LAB/aia/        container with proxmox-auto-install-assistant, prepared ISO
#   $LAB/secrets/    root password, SSH key, API token (generated here)
#   $LAB/pve01.qcow2 the lab's disk, with qcow2 snapshots
#
# Usage: sh lab.sh <command>
#   fetch                 download ISO and keyring, verify checksums
#   prepare               generate secrets, answer file, prepared ISO
#   install               create the disk and run the automated installer (~15 min)
#   start | stop | status start / stop the VM in the background
#   ssh [cmd...]          root shell in the nested PVE
#   push / pull           copy guest/ to /root/sdnlab-bin, /root/sdnlab to $LAB/captures
#   snapshot NAME         qcow2 snapshot of the stopped VM's disk
#   revert NAME           revert the stopped VM's disk to a snapshot
#   snapshots             list snapshots
#   screen FILE.png       screenshot of the VGA console (installer progress)
#   token                 (re)create API token root@pam!lab, secret in $LAB/secrets/api-token
#   api METHOD PATH [curl args...]   call the nested PVE API (token file: $SDNLAB_TOKEN)
#   old-family [--ipam]   on "base": agent identity, OLD family SDN, stand-in VMs
#   capture LABEL         read-only state snapshot into /root/sdnlab/LABEL
#   probe setup|move|check ...       namespaces on the VNet bridges (guest/probe.sh)
#   migrate [--rollback]  the SDN segment of the rename (sdn.py migrate)
set -eu

LAB=${CLAUDAM_SDN_LAB:-$HOME/Library/Caches/claudam-sdn-lab}
HERE=$(cd "$(dirname "$0")" && pwd)
ISO_NAME=proxmox-ve_9.3-1.iso
ISO_SHA256=cc4fc97b9ac3a5712ad5b665195753571923a18e11f5c2ebb113fdc29a50bd36
KEYRING_SHA256=136673be77aba35dcce385b28737689ad64fd785a797e57897589aed08db6e45
DISK=$LAB/pve01.qcow2
API_PORT=${SDNLAB_API_PORT:-18006}
SSH_PORT=${SDNLAB_SSH_PORT:-18022}
MEM=${SDNLAB_MEM:-4096}
CPUS=${SDNLAB_CPUS:-4}
GUEST=203.0.113.121

die() { echo "lab.sh: $*" >&2; exit 1; }

running() { [ -f "$LAB/qemu.pid" ] && kill -0 "$(cat "$LAB/qemu.pid")" 2>/dev/null; }

qemu_common() {
	# The user network mirrors the placeholder addressing of the real host:
	# 203.0.113.64/26, gateway .126; .125 is QEMU's DNS forwarder.
	echo "-machine q35 -accel tcg,thread=multi,tb-size=512 -cpu max -smp $CPUS -m $MEM" \
		"-netdev user,id=n0,net=203.0.113.64/26,host=203.0.113.126,dns=203.0.113.125,dhcpstart=203.0.113.100,hostfwd=tcp:127.0.0.1:$API_PORT-$GUEST:8006,hostfwd=tcp:127.0.0.1:$SSH_PORT-$GUEST:22" \
		"-device virtio-net-pci,netdev=n0" \
		"-drive file=$DISK,if=none,id=d0,format=qcow2,discard=unmap,detect-zeroes=unmap -device virtio-blk-pci,drive=d0" \
		"-monitor unix:$LAB/mon.sock,server,nowait -vnc 127.0.0.1:47"
}

mon() { printf '%s\n' "$*" | nc -U "$LAB/mon.sock" >/dev/null; }

sshcmd() {
	ssh -i "$LAB/secrets/id_ed25519" -p "$SSH_PORT" -o UserKnownHostsFile="$LAB/secrets/known_hosts" \
		-o StrictHostKeyChecking=accept-new -o ConnectTimeout=10 -o LogLevel=ERROR root@127.0.0.1 "$@"
}

cmd=${1:-}; [ $# -gt 0 ] && shift
case $cmd in
fetch)
	mkdir -p "$LAB/iso" "$LAB/keys"
	cd "$LAB/iso"
	[ -f "$ISO_NAME" ] || curl -fsS -o "$ISO_NAME" "https://download.proxmox.com/iso/$ISO_NAME"
	echo "$ISO_SHA256  $ISO_NAME" | shasum -a 256 -c -
	cd "$LAB/keys"
	[ -f proxmox-archive-keyring.gpg ] || curl -fsS -o proxmox-archive-keyring.gpg https://enterprise.proxmox.com/debian/proxmox-archive-keyring-trixie.gpg
	echo "$KEYRING_SHA256  proxmox-archive-keyring.gpg" | shasum -a 256 -c -
	;;
prepare)
	mkdir -p "$LAB/secrets" "$LAB/aia"
	chmod 700 "$LAB/secrets"
	[ -f "$LAB/secrets/root-password" ] || (umask 077; openssl rand -base64 18 >"$LAB/secrets/root-password")
	[ -f "$LAB/secrets/id_ed25519" ] || ssh-keygen -q -t ed25519 -N '' -C sdn-lab -f "$LAB/secrets/id_ed25519"
	hash=$(openssl passwd -6 -stdin <"$LAB/secrets/root-password")
	key=$(cat "$LAB/secrets/id_ed25519.pub")
	(umask 077; sed -e "s|@ROOT_PASSWORD_HASH@|$hash|" -e "s|@ROOT_SSH_KEY@|$key|" "$HERE/answer.toml.in" >"$LAB/aia/answer.toml")
	cp "$LAB/keys/proxmox-archive-keyring.gpg" "$LAB/aia/"
	cp "$HERE/aia.Dockerfile" "$LAB/aia/Dockerfile"
	docker build --platform linux/amd64 -q -t claudam-sdnlab-aia "$LAB/aia"
	docker run --rm --platform linux/amd64 -v "$LAB/aia:/aia" -v "$LAB/iso:/iso:ro" claudam-sdnlab-aia sh -c \
		"proxmox-auto-install-assistant validate-answer /aia/answer.toml &&
		 rm -f /aia/auto.iso &&
		 proxmox-auto-install-assistant prepare-iso /iso/$ISO_NAME --fetch-from iso --answer-file /aia/answer.toml --tmp /aia --output /aia/auto.iso"
	;;
install)
	running && die "VM is running"
	[ -f "$LAB/aia/auto.iso" ] || die "run prepare first"
	[ -f "$DISK" ] && die "$DISK exists; remove it to reinstall"
	qemu-img create -q -f qcow2 "$DISK" 32G
	# shellcheck disable=SC2046
	qemu-system-x86_64 $(qemu_common) -cdrom "$LAB/aia/auto.iso" -boot order=d,once=d \
		-serial "file:$LAB/install-serial.log" -pidfile "$LAB/qemu.pid" -daemonize
	echo "installer started; it powers the VM off when done (watch: sh lab.sh status, sh lab.sh screen x.png)"
	;;
start)
	running && die "VM is already running"
	# shellcheck disable=SC2046
	# Serial console: a getty on ttyS0 (console=ttyS0 is set in the guest's
	# grub) reachable on $LAB/serial.sock even when the guest's network is
	# broken; everything it prints is also appended to $LAB/serial.log.
	qemu-system-x86_64 $(qemu_common) \
		-chardev "socket,id=ser0,path=$LAB/serial.sock,server=on,wait=off,logfile=$LAB/serial.log,logappend=on" \
		-serial chardev:ser0 -pidfile "$LAB/qemu.pid" -daemonize
	echo "started; waiting for ssh on 127.0.0.1:$SSH_PORT"
	i=0
	until sshcmd true 2>/dev/null; do
		i=$((i + 1)); [ $i -gt 120 ] && die "no ssh after 20 minutes"
		running || die "QEMU exited"
		sleep 10
	done
	echo "ssh up after about $((i * 10)) s; waiting for the boot to finish"
	sshcmd systemctl is-system-running --wait || true
	echo "API on https://127.0.0.1:$API_PORT/api2/json"
	;;
push)
	# Copy the guest-side scripts to /root/sdnlab-bin in the nested PVE.
	COPYFILE_DISABLE=1 tar --no-xattrs --no-mac-metadata -C "$HERE/guest" -cf - . | sshcmd 'mkdir -p /root/sdnlab-bin /root/sdnlab && tar -C /root/sdnlab-bin -xf -'
	;;
pull)
	# Copy /root/sdnlab (captures, dry-run output) to $LAB/captures.
	mkdir -p "$LAB/captures"
	sshcmd 'tar -C /root/sdnlab -cf - .' | tar -C "$LAB/captures" -xf -
	echo "in $LAB/captures"
	;;
stop)
	running || { echo "not running"; exit 0; }
	sshcmd poweroff 2>/dev/null || mon system_powerdown || true
	i=0
	while running; do
		i=$((i + 1)); [ $i -gt 60 ] && { mon quit || true; break; }
		sleep 5
	done
	rm -f "$LAB/qemu.pid"
	echo stopped
	;;
status)
	if running; then echo "running (pid $(cat "$LAB/qemu.pid"))"; else echo "stopped"; fi
	;;
ssh)
	sshcmd "$@"
	;;
snapshot)
	running && die "stop the VM first"
	qemu-img snapshot -c "${1:?name}" "$DISK"
	qemu-img snapshot -l "$DISK"
	;;
revert)
	running && die "stop the VM first"
	qemu-img snapshot -a "${1:?name}" "$DISK"
	echo "reverted to $1"
	;;
snapshots)
	qemu-img snapshot -l "$DISK"
	;;
screen)
	out=${1:?file.png}
	case $out in /*) ;; *) out=$PWD/$out ;; esac
	mon "screendump $out -f png"
	;;
token)
	# A fresh token each time; the secret is printed once by PVE and kept only here.
	sshcmd 'pvesh delete /access/users/root@pam/token/lab >/dev/null 2>&1; pvesh create /access/users/root@pam/token/lab --privsep 0 --output-format json' |
		python3 -I -c 'import json,sys; d=json.load(sys.stdin); print(d["full-tokenid"]+"="+d["value"])' |
		(umask 077; cat >"$LAB/secrets/api-token")
	echo "token stored in $LAB/secrets/api-token (header: Authorization: PVEAPIToken=<contents>)"
	;;
api)
	m=${1:?method}; p=${2:?path}; shift 2
	curl -fsSk -X "$m" -H "Authorization: PVEAPIToken=$(cat "$LAB/secrets/${SDNLAB_TOKEN:-cc-agent-token}")" \
		"https://127.0.0.1:$API_PORT/api2/json$p" "$@"
	;;
old-family)
	sh "$0" push
	sshcmd 'sh /root/sdnlab-bin/identity.sh' | (umask 077; cat >"$LAB/secrets/cc-agent-token")
	grep -q '^cc-agent@pve!agent=' "$LAB/secrets/cc-agent-token" || die "no token"
	SDNLAB_TOKEN=cc-agent-token python3 -I "$HERE/sdn.py" old-family "$@"
	sshcmd 'sh /root/sdnlab-bin/standins.sh create'
	;;
capture)
	sshcmd "sh /root/sdnlab-bin/capture.sh ${1:?label}"
	SDNLAB_TOKEN=${SDNLAB_TOKEN:-cc-agent-token} python3 -I "$HERE/sdn.py" dump | sshcmd "cat >/root/sdnlab/$1/api.json"
	;;
probe)
	sshcmd "sh /root/sdnlab-bin/probe.sh $*"
	;;
migrate)
	# docs/04 section 4.2 step 1 is local on the node.
	sshcmd 'test ! -e /etc/network/interfaces.new' || die "/etc/network/interfaces.new exists (PendingNetworkChanges)"
	echo "/etc/network/interfaces.new: absent"
	SDNLAB_TOKEN=cc-agent-token python3 -I "$HERE/sdn.py" migrate "$@"
	sshcmd 'if test -e /etc/network/interfaces.new; then echo "interfaces.new after apply: present"; else echo "interfaces.new after apply: absent"; fi'
	;;
*)
	sed -n '2,32p' "$0"
	exit 2
	;;
esac
