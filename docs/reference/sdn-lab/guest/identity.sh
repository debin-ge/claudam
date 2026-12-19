#!/bin/sh
# The agent's PVE identity in the OLD naming, as on the real host before the
# rename (docs/04 section 3; proposals/rename-claudam.md section 2): role
# CCAgent with the privileges of internal/agent/setup, user cc-agent@pve, ACL
# on / with propagation, token "agent" without privilege separation. Prints
# "<full token id>=<secret>" once; lab.sh keeps it in the cache directory.
set -eu
privs=Datastore.Allocate,Datastore.AllocateSpace,Datastore.AllocateTemplate,Datastore.Audit,Pool.Allocate,Pool.Audit,SDN.Allocate,SDN.Audit,SDN.Use,Sys.AccessNetwork,Sys.Audit,Sys.Modify,Sys.PowerMgmt,VM.Allocate,VM.Audit,VM.Clone,VM.Config.CDROM,VM.Config.CPU,VM.Config.Cloudinit,VM.Config.Disk,VM.Config.HWType,VM.Config.Memory,VM.Config.Network,VM.Config.Options,VM.GuestAgent.Audit,VM.GuestAgent.Unrestricted,VM.PowerMgmt
pvesh create /access/roles --roleid CCAgent --privs "$privs" >&2
pvesh get /access/roles/CCAgent --output-format json | python3 -c 'import json,sys; d=json.load(sys.stdin); print("CCAgent privs:", ",".join(sorted(k for k,v in d.items() if v)))' >&2
pvesh create /access/users --userid cc-agent@pve --comment "cc-platform agent" >&2
pvesh set /access/acl --path / --users cc-agent@pve --roles CCAgent --propagate 1 >&2
pvesh create /access/users/cc-agent@pve/token/agent --privsep 0 --output-format json |
	python3 -c 'import json,sys; d=json.load(sys.stdin); print(d["full-tokenid"]+"="+d["value"])'
