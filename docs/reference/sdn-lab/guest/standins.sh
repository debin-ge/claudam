#!/bin/sh
# Diskless stand-ins for the VMs whose NICs sit on the VNets (kvm 0: there is
# no KVM in the nested PVE). They are never booted into an OS; started and
# paused they only provide PVE's real NIC plumbing (tap, fwbr, fwpr, fwln).
#   create   900 cc-ap on ccplat (the access point), 901 cc-gw-HqxNsP on gwout and tnHqxNsP
#   up       start and pause both
set -eu
case ${1:?create|up} in
create)
	qm create 900 --name cc-ap --memory 64 --kvm 0 --cores 1 --vga none --net0 virtio,bridge=ccplat,firewall=1
	qm create 901 --name cc-gw-HqxNsP --memory 64 --kvm 0 --cores 1 --vga none \
		--net0 virtio,bridge=gwout,firewall=1 --net1 virtio,bridge=tnHqxNsP,firewall=1
	;;
up)
	# qm start waits 30 s for QEMU by default; under nested TCG that is not enough.
	for id in 900 901; do qm start $id --timeout 600; qm suspend $id; done
	qm list
	;;
esac
