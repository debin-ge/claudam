#!/bin/sh
# One-time setup after the automated install: no-subscription repository
# (the ISO enables the enterprise one), then the packages that matter for SDN
# at the versions the real host runs (docs/07 sections 1 and 2.5, 2.20).
# Usage: sh lab.sh ssh 'sh -s' <guest/post-install.sh
set -eu
export DEBIAN_FRONTEND=noninteractive
for f in /etc/apt/sources.list.d/pve-enterprise.sources /etc/apt/sources.list.d/ceph.sources; do
	[ -f "$f" ] && mv "$f" "$f.disabled"
done
cat >/etc/apt/sources.list.d/pve-no-subscription.sources <<'EOS'
Types: deb
URIs: http://download.proxmox.com/debian/pve
Suites: trixie
Components: pve-no-subscription
Signed-By: /usr/share/keyrings/proxmox-archive-keyring.gpg
EOS
apt-get update -qq
# The 9.3-1 ISO already brings pve-manager 9.3.1, proxmox-ve 9.3.0, ifupdown2
# 3.3.0-1+pmx14, pve-firewall 6.0.9, qemu-server 9.2.24 and pve-qemu-kvm
# 11.1.3-4, as on the host; it has libpve-network-perl 1.6.15 and kernel
# 7.0.14-30, the host has 1.6.16 and 7.0.14-32.
apt-get install -y -qq --no-install-recommends \
	libpve-network-perl=1.6.16 libpve-network-api-perl=1.6.16 proxmox-kernel-7.0.14-32-pve-signed >/dev/null
dpkg-query -W pve-manager proxmox-ve libpve-network-perl libpve-network-api-perl ifupdown2 pve-firewall qemu-server pve-qemu-kvm pve-cluster libpve-common-perl 'proxmox-kernel-*-signed' iptables frr 2>/dev/null || true
grep -n '^ifreload_down_changed' /etc/network/ifupdown2/ifupdown2.conf
mkdir -p /root/sdnlab-bin /root/sdnlab
echo 'reboot to run kernel 7.0.14-32'
