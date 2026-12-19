#!/bin/sh
# claudam-ap lab (10 M8-03): the real claudam-ap in a throwaway privileged alpine:3.24
# container, driven by caplab_test.go. The container's own network
# namespace plays the access point (ap0 = net0, MAC bc:24:11:aa:bb:03);
# namespace "cli" plays the host side of plat (10.221.1.1), a tenant on
# the internet (10.221.1.50) and the relay (10.200.1.17:2222, an sshd
# standing in for gateway relay + work VM). Inputs, keys made for this run
# and the claudam-ap binary are under /in.
set -u
say() { printf '\n== %s\n' "$*"; }
pass() { echo "PASS $*"; }
fail() { echo "FAIL $*"; }
# expect <rc> <label> <command...>: run, print, compare the exit code.
expect() {
	want=$1 label=$2
	shift 2
	OUT=$("$@" 2>&1)
	rc=$?
	echo "$OUT"
	if [ "$rc" = "$want" ]; then pass "$label"; else fail "$label (rc=$rc, want $want)"; fi
}
# has <label> <needle> <text>
has() { case "$3" in *"$2"*) pass "$1" ;; *) fail "$1: no '$2'" ;; esac; }
hasnt() { case "$3" in *"$2"*) fail "$1: has '$2'" ;; *) pass "$1" ;; esac; }

A=aB3xQ9 B=Zk7mP2
say "environment"
apk add -q openssh-server openssh-client nftables chrony iproute2 openrc >/dev/null 2>&1 || {
	echo "FAIL apk"
	exit 2
}
cat /etc/alpine-release
[ "$(cat /proc/1/comm)" = init ] && pass "PID 1 is busybox init, as on the access point" || fail "PID 1 is $(cat /proc/1/comm)"
apk info -v 2>/dev/null | grep -E '^(openssh-server|openssh-client-default|openrc|nftables|busybox)-[0-9]' | sort
mkdir -p /run/openrc && touch /run/openrc/softlevel
syslogd -O /var/log/messages
mkdir -p /k && cp /in/keys/* /k/ && chmod 0600 /k/*

say "template state (04 §14.9): claudam-ap, group claudamtenant, no image host keys, initial rules"
mkdir -p /usr/local/sbin && install -m 0755 /in/claudam-ap /usr/local/sbin/claudam-ap
addgroup claudamtenant
rm -f /etc/ssh/ssh_host_* /etc/ssh/sshd_config
cat >/etc/nftables.nft <<'EOF'
flush ruleset
table inet claudam-ap {
	chain input { type filter hook input priority 0; policy drop; iif "lo" accept; ct state established,related accept; }
	chain output { type filter hook output priority 0; policy drop; oif "lo" accept; ct state established,related accept; }
}
EOF
rc-update add nftables default >/dev/null
rc-service nftables start
rc-service chronyd start >/dev/null 2>&1 || echo "chronyd does not start in this container"
expect 0 "claudam-ap version" claudam-ap version

say "network"
ip netns add cli
ip link add ap0 type veth peer name eth0 netns cli
ip link set ap0 address bc:24:11:aa:bb:03
ip -n cli link set lo up
ip -n cli addr add 10.221.1.1/24 dev eth0
ip -n cli addr add 10.221.1.50/24 dev eth0
ip -n cli addr add 10.200.1.17/32 dev lo
ip -n cli link set eth0 up
ip route del default 2>/dev/null
mkdir -p /work
cat /k/platform_A.pub /k/platform_B.pub >/work/authorized_keys
cat >/work/sshd_config <<'EOF'
ListenAddress 10.200.1.17:2222
HostKey /k/work_host
PidFile /run/work-sshd.pid
AuthorizedKeysFile /work/authorized_keys
PermitRootLogin prohibit-password
StrictModes no
EOF
ip netns exec cli /usr/sbin/sshd -f /work/sshd_config || fail "work sshd"

say "status before apply"
OUT=$(claudam-ap status)
echo "$OUT"
has "never applied: configDigest null" '"configDigest":null' "$OUT"

say "apply"
expect 0 "apply" sh -c 'claudam-ap apply </in/apply.json'
has "apply changed all three" '"changed":["network","nftables","sshd"]' "$OUT"
ip -4 addr show ap0 | grep -q 'inet 10.221.1.2/24' && pass "address from /etc/network/interfaces" || fail "address"
ip route | grep -q 'default via 10.221.1.1 dev ap0' && pass "default route" || fail "default route"
nft list chain inet claudam-ap input | grep 'ap_new'
nft list chain inet claudam-ap input | grep -q '@ap_new' && pass "rules loaded" || fail "rules loaded"
ls /etc/claudam-ap/check/ 2>/dev/null | grep -q . && fail "throwaway key left" || pass "no throwaway key left"
OUT=$(claudam-ap status)
echo "$OUT"
has "status configDigest" "$(cat /in/apply.digest)" "$OUT"
has "filesIntact" '"filesIntact":true' "$OUT"
expect 0 "apply again" sh -c 'claudam-ap apply </in/apply.json'
hasnt "apply again changes nothing" '"changed":[' "$OUT"

say "account put A"
expect 0 "put A" sh -c 'claudam-ap account put </in/putA.json'
has "put A changed everything" '"changed":["account","keys","known","relay","platformKey","hostKey","sshd"]' "$OUT"
[ "$(grep "^$A:" /etc/shadow | cut -d: -f2)" = '*' ] && pass "password field *" || fail "password field $(grep "^$A:" /etc/shadow | cut -d: -f2)"
stat -c '%a %U' /home/$A /home/$A/platform /etc/claudam-ap/hostkeys/$A /etc/claudam-ap/accounts/$A.json
[ "$(stat -c '%a %U' /home/$A/platform)" = "400 $A" ] && pass "platform key 0400, the account's" || fail "platform key mode"
[ -L /etc/runlevels/default/sshd.$A ] && pass "sshd.A at boot" || fail "sshd.A at boot"
ls /etc/ssh/ | grep -q host && fail "image host keys came back" || pass "no image host keys (sshd_disable_keygen)"
OUT=$(claudam-ap status)
echo "$OUT"
has "status digest A" "\"$A\":{\"digest\":\"$(cat /in/putA.digest)\"" "$OUT"
has "status fingerprint A" "$(cat /in/aphost_A.fp)" "$OUT"
has "listener A" '"10.221.1.2:20007":true' "$OUT"
has "service A" "\"sshd.$A\":\"started\"" "$OUT"
expect 0 "put A again" sh -c 'claudam-ap account put </in/putA.json'
hasnt "put A again changes nothing" '"changed":[' "$OUT"

C="timeout 20 ip netns exec cli ssh -o BatchMode=yes -o ConnectTimeout=6 -o LogLevel=ERROR"
say "login A (known host key of group A, -T and -tt)"
OUT=$(printf 'echo M$((6*7))\n' | $C -o StrictHostKeyChecking=yes -o UserKnownHostsFile=/in/known_A -i /k/tenant_A -p 20007 -T $A@10.221.1.2 2>&1)
echo "$OUT"
has "login A without tty reaches the work sshd" "M42" "$OUT"
OUT=$(printf 'echo M$((6*7)); exit\n' | $C -o StrictHostKeyChecking=yes -o UserKnownHostsFile=/in/known_A -i /k/tenant_A -p 20007 -tt $A@10.221.1.2 2>&1)
has "login A with tty reaches the work sshd" "M42" "$OUT"
hasnt "the relay address is not shown on exit (ssh -q)" "10.200.1.17" "$OUT"
grep 'claudam-ap\[' /var/log/messages | tail -2
grep -q "claudam-ap\[[0-9]*\]: login tenant=$A from=10.221.1.[0-9]* port [0-9]* relay=10.200.1.17:2222 tty=true" /var/log/messages && pass "login line in syslog" || fail "login line in syslog"
grep -q "Disconnected from user $A" /var/log/messages && pass "sshd logs the end of a session" || fail "sshd logs the end of a session"
CO="-o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null"
expect 1 "a command is refused" $C $CO -i /k/tenant_A -p 20007 $A@10.221.1.2 true
has "refusal message" "interactive terminal only" "$OUT"
# OpenSSH sends no exec request for an empty command: an interactive login.
OUT=$(printf 'echo M$((6*7))\n' | $C $CO -i /k/tenant_A -p 20007 $A@10.221.1.2 '' 2>&1)
has "ssh host '' is an interactive login" "M42" "$OUT"
echo x >/tmp/f
S="timeout 20 ip netns exec cli"
OUT=$($S scp -O -o BatchMode=yes $CO -i /k/tenant_A -P 20007 /tmp/f $A@10.221.1.2:/tmp/ 2>&1)
rc=$?
echo "$OUT"
[ "$rc" != 0 ] && pass "scp (legacy) is refused" || fail "scp (legacy) got through"
OUT=$(echo 'put /tmp/f /tmp/g' | $S sftp -b - -o BatchMode=yes $CO -i /k/tenant_A -P 20007 $A@10.221.1.2 2>&1)
rc=$?
echo "$OUT"
[ "$rc" != 0 ] && pass "sftp is refused" || fail "sftp got through"
[ -e /tmp/g ] && fail "a file arrived" || pass "no file arrived"
expect 255 "no forwarding (stdio)" $C $CO -i /k/tenant_A -p 20007 -W 10.200.1.17:2222 $A@10.221.1.2
expect 255 "no forwarding (remote)" $C $CO -i /k/tenant_A -p 20007 -o ExitOnForwardFailure=yes -N -R 9999:10.200.1.17:2222 $A@10.221.1.2

say "account put B, port held, foreign port"
pidA=$(cat /run/sshd.$A.pid)
expect 0 "put B" sh -c 'claudam-ap account put </in/putB.json'
[ "$(cat /run/sshd.$A.pid)" = "$pidA" ] && pass "adding B does not restart sshd.A" || fail "adding B restarted sshd.A"
pidB=$(cat /run/sshd.$B.pid)
expect 20 "slot 7 again for another group is refused" sh -c 'claudam-ap account put </in/putC.json'
has "port held message" "held by account $A" "$OUT"
expect 255 "A's key on B's port is refused" $C $CO -i /k/tenant_A -p 20008 -T $B@10.221.1.2 true
expect 255 "A's account on B's port is refused (B's sshd allows only B)" $C $CO -i /k/tenant_A -p 20008 -T $A@10.221.1.2 true
OUT=$(printf 'echo M$((6*7))\n' | $C $CO -i /k/tenant_B -p 20008 -T $B@10.221.1.2 2>&1)
has "login B" "M42" "$OUT"

say "account isolation: keys of another group are not readable (06 M8 账号隔离)"
su -s /bin/sh $A -c "test -r /home/$A/platform" && pass "A reads its own platform key" || fail "A cannot read its own platform key"
for f in /home/$A/platform /etc/claudam-ap/hostkeys/$A; do
	su -s /bin/sh $B -c "cat $f >/dev/null 2>&1" && fail "B reads $f" || pass "B cannot read $f"
done
for f in /home/$B/platform /etc/claudam-ap/hostkeys/$B; do
	su -s /bin/sh $A -c "cat $f >/dev/null 2>&1" && fail "A reads $f" || pass "A cannot read $f"
done

say "check"
expect 0 "check A" sh -c 'claudam-ap check </in/checkA.json'
has "check A passes" '"result":"Pass"' "$OUT"
has "check A reads the work host key" "$(cat /in/work_host.fp)" "$OUT"
expect 10 "check of a missing account" sh -c 'claudam-ap check </in/checkC.json'

say "new tenant key for A: no sshd restart"
pid=$(cat /run/sshd.$A.pid)
expect 0 "put A2" sh -c 'claudam-ap account put </in/putA2.json'
has "only keys changed" '"changed":["keys"]' "$OUT"
[ "$(cat /run/sshd.$A.pid)" = "$pid" ] && pass "sshd.A not restarted" || fail "sshd.A restarted"
expect 255 "the old key is refused" $C $CO -i /k/tenant_A -p 20007 -T $A@10.221.1.2 true
OUT=$(printf 'echo M$((6*7))\n' | $C $CO -i /k/tenant_A2 -p 20007 -T $A@10.221.1.2 2>&1)
has "the new key logs in" "M42" "$OUT"

say "session limit"
for i in 1 2 3 4; do
	(sleep 20 | $C $CO -i /k/tenant_A2 -p 20007 -T $A@10.221.1.2 >/dev/null 2>&1 &)
done
sleep 3
OUT=$(claudam-ap status)
has "status counts 4 sessions" '"sessions":4' "$OUT"
expect 1 "a fifth session is refused" sh -c "printf 'echo M\$((6*7))\n' | $C $CO -i /k/tenant_A2 -p 20007 -T $A@10.221.1.2"
has "fifth session message" "already has 4 sessions" "$OUT"

say "unused connections (UnusedConnectionTimeout 60) and the per-port connection limit (16)"
pkill -f "ssh .*-p 20007" 2>/dev/null
sleep 2
s=$(date +%s)
timeout 90 ip netns exec cli ssh -o BatchMode=yes $CO -i /k/tenant_A2 -p 20007 -N $A@10.221.1.2 >/dev/null 2>&1
rc=$? el=$(( $(date +%s) - s ))
echo "ssh -N ended after ${el}s rc=$rc"
[ "$rc" = 255 ] && [ "$el" -ge 55 ] && [ "$el" -le 75 ] && pass "an authenticated connection with no channel is closed after about 60s" || fail "ssh -N: ${el}s rc=$rc"
# Authenticated connections without a channel: MaxStartups does not
# count them, so only the nftables limit stops the 17th. One at a time so
# each authenticates before the next (MaxStartups 4:50:10).
for i in $(seq 1 16); do
	(timeout 50 ip netns exec cli ssh -o BatchMode=yes $CO -i /k/tenant_B -p 20008 -N $B@10.221.1.2 >/dev/null 2>&1 &)
	sleep 0.6
done
sleep 2
n=$(ss -Htn state established '( sport = :20008 )' | wc -l)
echo "established on 20008: $n"
[ "$n" = 16 ] && pass "16 connections held on one port" || fail "16 connections held on one port: $n"
expect 255 "the 17th connection on that port is refused" $C $CO -i /k/tenant_B -p 20008 -T $B@10.221.1.2 true
has "refused by the reset" "Connection refused" "$OUT"
OUT=$(printf 'echo M$((6*7))\n' | $C $CO -i /k/tenant_A2 -p 20007 -T $A@10.221.1.2 2>&1)
has "another port logs in meanwhile" "M42" "$OUT"
pkill -f -- "-p 20008 -N" 2>/dev/null
sleep 2
OUT=$(printf 'echo M$((6*7))\n' | $C $CO -i /k/tenant_B -p 20008 -T $B@10.221.1.2 2>&1)
has "the port takes connections again once they close" "M42" "$OUT"

say "restart-services"
for i in 1 2 3 4; do
	(sleep 20 | $C $CO -i /k/tenant_A2 -p 20007 -T $A@10.221.1.2 >/dev/null 2>&1 &)
done
sleep 3
kill "$(cat /run/sshd.$A.pid)"
sleep 1
OUT=$(claudam-ap status)
has "a dead sshd is not started" "\"sshd.$A\":\"crashed\"" "$OUT"
has "and not listening" '"10.221.1.2:20007":false' "$OUT"
expect 0 "restart-services" claudam-ap restart-services
OUT=$(claudam-ap status)
has "listening again" '"10.221.1.2:20007":true' "$OUT"
OUT=$(claudam-ap status)
has "sessions survived the sshd restart" '"sessions":4' "$OUT"
kill "$(cat /run/sshd.$A.pid)"
sleep 1
expect 0 "restart-services for B only" sh -c "printf '{\"schema\":1,\"tenants\":[\"%s\"]}' $B | claudam-ap restart-services"
OUT=$(claudam-ap status)
has "a group not listed is not started" '"10.221.1.2:20007":false' "$OUT"
expect 10 "a bad list is refused" sh -c "printf '{\"schema\":1,\"tenants\":[\"..\"]}' | claudam-ap restart-services"
expect 0 "restart-services for A and B" sh -c "printf '{\"schema\":1,\"tenants\":[\"%s\",\"%s\"]}' $A $B | claudam-ap restart-services"
OUT=$(claudam-ap status)
has "A listening again" '"10.221.1.2:20007":true' "$OUT"

say "account delete A with sessions open"
[ "$(cat /run/sshd.$B.pid)" = "$pidB" ] && pass "changing A did not restart sshd.B" || fail "changing A restarted sshd.B"
expect 0 "delete A" sh -c 'claudam-ap account delete </in/delA.json'
has "existed" '"existed":true' "$OUT"
[ "$(cat /run/sshd.$B.pid)" = "$pidB" ] && pass "deleting A does not restart sshd.B" || fail "deleting A restarted sshd.B"
sleep 1
OUT=$(claudam-ap status)
echo "$OUT"
hasnt "A is gone from status" "\"$A\"" "$OUT"
has "sessions ended" '"sessions":0' "$OUT"
grep -q "^$A:" /etc/passwd && fail "system account left" || pass "system account removed"
grep -q "^$A:" /etc/shadow && fail "shadow entry left" || pass "shadow entry removed"
grep -q "^claudamtenant:" /etc/group && pass "group claudamtenant kept" || fail "group claudamtenant removed by deluser"
[ -e /home/$A ] && fail "home left" || pass "home removed"
ls /etc/claudam-ap/*/$A* /etc/init.d/sshd.$A /etc/conf.d/sshd.$A /etc/runlevels/default/sshd.$A 2>/dev/null && fail "files left" || pass "files removed"
expect 255 "A's port is closed" $C $CO -i /k/tenant_A2 -p 20007 -T $A@10.221.1.2 true
OUT=$(printf 'echo M$((6*7))\n' | $C $CO -i /k/tenant_B -p 20008 -T $B@10.221.1.2 2>&1)
has "B unaffected" "M42" "$OUT"
expect 0 "delete A again" sh -c 'claudam-ap account delete </in/delA.json'
has "existed false" '"existed":false' "$OUT"

say "put A after delete (a reused group comes back)"
expect 0 "put A once more" sh -c 'claudam-ap account put </in/putA2.json'
[ "$(cat /run/sshd.$B.pid)" = "$pidB" ] && pass "adding A again does not restart sshd.B" || fail "adding A again restarted sshd.B"
OUT=$(printf 'echo M$((6*7))\n' | $C $CO -i /k/tenant_A2 -p 20007 -T $A@10.221.1.2 2>&1)
has "login A after re-creation" "M42" "$OUT"

say "the work VM's host key changed (06 M8 主机公钥校验)"
kill "$(cat /run/work-sshd.pid)"
sleep 1
sed -i 's#^HostKey /k/work_host$#HostKey /k/work_host2#' /work/sshd_config
ip netns exec cli /usr/sbin/sshd -f /work/sshd_config || fail "work sshd with the new host key"
OUT=$(printf 'echo M$((6*7))\n' | $C $CO -i /k/tenant_A2 -p 20007 -T $A@10.221.1.2 2>&1)
echo "$OUT"
hasnt "connect does not reach the work VM" "M42" "$OUT"
hasnt "the tenant sees no relay address (ssh -q)" "10.200.1.17" "$OUT"
hasnt "nor the host key warning" "Host key verification failed" "$OUT"
expect 0 "check A" sh -c 'claudam-ap check </in/checkA.json'
has "check reports HostKeyMismatch" '"result":"HostKeyMismatch"' "$OUT"
has "check reads the new host key" "$(cat /in/work_host2.fp)" "$OUT"

say "done"
