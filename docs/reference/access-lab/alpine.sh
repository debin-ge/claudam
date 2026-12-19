#!/bin/sh
# Alpine lab (07 section 6.5): A1-A4, A7-A9, B1-B4, B6.
#
# Runs inside a privileged alpine:3.24 container (run-alpine.sh). The
# container's own network namespace plays the access point (net0 =
# 10.221.1.2); namespace "cli" plays tenants on the internet (10.221.1.50,
# 10.221.1.51 as a second source). The work VM behind the relay is one more
# sshd on 127.0.0.1:2222 (the relay hop itself is covered by 06.3 and A10).
# sshd is started through OpenRC exactly as 04 section 14.8 intends, with a
# stand-in for `ccap connect` that execs the same ssh command line.
set -u
say() { printf '\n== %s\n' "$*"; }
pass() { echo "PASS $*"; }
fail() { echo "FAIL $*"; }
check() { if [ "$1" = 0 ]; then pass "$2"; else fail "$2 (rc=$1)"; fi; }

say "environment"
apk add -q openssh-server openssh-client openrc nftables iproute2 netcat-openbsd >/dev/null 2>&1 || { echo "apk failed"; exit 2; }
cat /etc/alpine-release
apk info -v 2>/dev/null | grep -E '^(openssh-server|openssh-client-default|openrc|nftables|busybox)-[0-9]' | sort
uname -r
sed -i 's/^#\?rc_sys=.*/rc_sys="docker"/' /etc/rc.conf
mkdir -p /run/openrc && touch /run/openrc/softlevel
syslogd -O /var/log/messages

say "network: net0 = 10.221.1.2 (access point), ns cli = 10.221.1.50/.51/.52 (tenants)"
ip netns add cli
ip link add net0 type veth peer name eth0 netns cli
ip addr add 10.221.1.2/24 dev net0
ip link set net0 up
ip -n cli link set lo up
ip -n cli addr add 10.221.1.50/24 dev eth0
ip -n cli addr add 10.221.1.51/24 dev eth0
ip -n cli addr add 10.221.1.52/24 dev eth0
ip -n cli link set eth0 up
C="ip netns exec cli"

# ---------------------------------------------------------------- template --
say "template state: image host keys removed, sshd not enabled"
rm -f /etc/ssh/ssh_host_*
mkdir -p /etc/ccap/sshd /etc/ccap/hostkeys /etc/ccap/keys /etc/ccap/known /etc/ccap/relay /etc/ccap/accounts
addgroup cctenant

# work VM stand-in on 127.0.0.1:2222 (root, platform keys only)
mkdir -p /lab /run/sshd && ssh-keygen -q -t ed25519 -N '' -f /lab/work_hk
cat >/lab/work.conf <<'EOF'
ListenAddress 127.0.0.1:2222
HostKey /lab/work_hk
PidFile /run/work-sshd.pid
PermitRootLogin prohibit-password
AuthorizedKeysFile /lab/work_authorized
EOF
: >/lab/work_authorized
/usr/sbin/sshd -f /lab/work.conf

# stand-in for `ccap connect` (04 section 14.8), same exec line
mkdir -p /usr/local/sbin
cat >/usr/local/sbin/ccap <<'EOF'
#!/bin/sh
[ "${1:-}" = connect ] || exit 2
id=$(id -un)
read -r addr port <"/etc/ccap/relay/$id"
if [ -n "${SSH_ORIGINAL_COMMAND:-}" ]; then
	echo "this access point provides an interactive terminal only" >&2
	exit 1
fi
if [ -t 0 ]; then t=-tt; else t=-T; fi
exec ssh -F /dev/null -e none -i "/home/$id/platform" -o IdentitiesOnly=yes -o BatchMode=yes \
	-o StrictHostKeyChecking=yes -o "UserKnownHostsFile=/etc/ccap/known/$id" -o GlobalKnownHostsFile=/dev/null \
	-o HostKeyAlias=cc-work -o HostKeyAlgorithms=ssh-ed25519 -o ClearAllForwardings=yes -o ForwardAgent=no \
	-o ForwardX11=no -o PermitLocalCommand=no -o ConnectTimeout=10 -o ServerAliveInterval=30 \
	-p "$port" $t "root@$addr"
EOF
chmod 0755 /usr/local/sbin/ccap

# common part, 04 section 14.8
cat >/etc/ccap/sshd/common.conf <<'EOF'
AuthenticationMethods publickey
PasswordAuthentication no
KbdInteractiveAuthentication no
PermitRootLogin no
AuthorizedKeysFile /etc/ccap/keys/%u
AllowGroups cctenant
ForceCommand /usr/local/sbin/ccap connect
DisableForwarding yes
PermitTunnel no
PermitUserRC no
PermitUserEnvironment no
X11Forwarding no
MaxAuthTries 3
LoginGraceTime 20
ClientAliveInterval 30
ClientAliveCountMax 4
EOF

# group <id> <port>: what `ccap account put` would do
group() {
	id=$1 port=$2
	ssh-keygen -q -t ed25519 -N '' -f "/etc/ccap/hostkeys/$id" -C '' && rm -f "/etc/ccap/hostkeys/$id.pub"
	chmod 0600 "/etc/ccap/hostkeys/$id"
	cat >"/etc/ccap/sshd/$id.conf" <<EOF
Include /etc/ccap/sshd/common.conf
ListenAddress 10.221.1.2:$port
HostKey /etc/ccap/hostkeys/$id
AllowUsers $id
PidFile /run/sshd.$id.pid
MaxStartups 4:50:10
EOF
	cat >"/etc/conf.d/sshd.$id" <<EOF
cfgfile="/etc/ccap/sshd/$id.conf"
sshd_disable_keygen="yes"
rc_need=""
EOF
	ln -sf sshd "/etc/init.d/sshd.$id"
}

# account <id>: the system account and its files
account() {
	id=$1
	adduser -D -G cctenant -s /bin/sh -h "/home/$id" "$id" 2>&1 || return 1
	ssh-keygen -q -t ed25519 -N '' -f "/lab/tenant_$id" -C "tenant-$id"
	cp "/lab/tenant_$id.pub" "/etc/ccap/keys/$id" && chmod 0644 "/etc/ccap/keys/$id"
	ssh-keygen -q -t ed25519 -N '' -f "/lab/plat_$id" -C ''
	cp "/lab/plat_$id" "/home/$id/platform" && chown "$id" "/home/$id/platform" && chmod 0400 "/home/$id/platform"
	chmod 0700 "/home/$id"
	cat "/lab/plat_$id.pub" >>/lab/work_authorized
	echo "cc-work $(cut -d' ' -f1,2 /lab/work_hk.pub)" >"/etc/ccap/known/$id"
	echo "127.0.0.1 2222" >"/etc/ccap/relay/$id"
}

A=aB3xQ9 B=Zk7mP2
CO="-o BatchMode=yes -o ConnectTimeout=6 -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR"
tssh() { # tssh <id> <port> [ssh args...]: log in as tenant <id>
	id=$1 port=$2; shift 2
	$C ssh $CO -i "/lab/tenant_$id" -p "$port" "$@"
}
# The pty echoes what we send, so success markers are computed remotely:
# we send 'echo M$((6*7))' and look for M42, which only the shell prints.
CMD='echo M$((6*7)); exit'
killbg() { pkill -f "ssh $1" 2>/dev/null; sleep 1; }

# ---------------------------------------------------------------- A1, A2 --
say "A1 adduser with upper-case letters"
out=$(account $A 2>&1); rc=$?; echo "$out"; check $rc "A1 adduser $A"
account $B >/dev/null 2>&1
grep -E "^($A|$B):" /etc/passwd
echo "shadow field after adduser -D: $(grep "^$A:" /etc/shadow | cut -d: -f2)"

group $A 20007
group $B 20008

say "B1 OpenRC: sshd.<id> as a multiplexed sshd, conf.d per group"
for id in $A $B; do rc-service "sshd.$id" start 2>&1 | sed 's/^/  /'; done
for id in $A $B; do echo "sshd.$id: $(rc-service "sshd.$id" status 2>&1 | tr -s ' ' | tail -1) pid=$(cat /run/sshd.$id.pid 2>/dev/null)"; done
ps -o pid,args | grep '[s]shd:'
ls /etc/ssh/ | grep host || echo "no host keys under /etc/ssh (keygen disabled)"
rc-service "sshd.$A" status >/dev/null 2>&1 && rc-service "sshd.$B" status >/dev/null 2>&1
check $? "B1 two sshd instances started by OpenRC"
rc-update add "sshd.$A" default >/dev/null 2>&1 && ls -l /etc/runlevels/default/ | grep -c "sshd.$A" >/dev/null
check $? "B1 rc-update add sshd.<id> default"
rc-update del "sshd.$A" default >/dev/null 2>&1; check $? "B1 rc-update del"

say "A2 password field: '!' (busybox adduser -D default) vs '*'"
tssh $A 20007 "$A@10.221.1.2" </dev/null >/lab/a2a.out 2>&1; rc=$?
echo "with '!': rc=$rc $(head -c 200 /lab/a2a.out)"
grep -h "$A" /var/log/messages | grep -iE 'locked|not allowed' | tail -2
for id in $A $B; do sed -i "s/^$id:[^:]*:/$id:*:/" /etc/shadow; done
echo "shadow now: $(grep "^$A:" /etc/shadow | cut -d: -f1-2)"
out=$(printf '%s\n' "$CMD" | tssh $A 20007 -tt "$A@10.221.1.2" 2>&1 | tr -d '\r'); rc=$?
echo "$out" | grep -E 'M42|not found|denied' | head -3
echo "$out" | grep -qx 'M42'; check $? "A2 '*' allows public-key login, through ccap connect to the work sshd"
[ "$(head -c 100 /lab/a2a.out | grep -c 'Permission denied')" -ge 0 ] && grep -q 'Permission denied' /lab/a2a.out
check $? "A2 '!' refused"

say "A1 case: the lower-case name does not log in"
tssh $A 20007 "$(echo $A | tr 'A-Z' 'a-z')@10.221.1.2" </dev/null >/dev/null 2>&1
[ $? != 0 ]; check $? "A1 user names are matched case-sensitively"

# ---------------------------------------------------------------- A3 ------
say "A3 only an interactive terminal"
o=$(tssh $A 20007 "$A@10.221.1.2" ls / 2>&1); rc=$?; echo "command: rc=$rc $o"
[ $rc = 1 ] && echo "$o" | grep -q 'interactive terminal only'; check $? "A3 command refused"
echo data >/lab/f
o=$($C scp $CO -i /lab/tenant_$A -P 20007 /lab/f "$A@10.221.1.2:/tmp/f" 2>&1); rc=$?; echo "scp (sftp protocol): rc=$rc $o"
[ $rc != 0 ]; check $? "A3 scp default protocol refused"
o=$($C scp -O $CO -i /lab/tenant_$A -P 20007 /lab/f "$A@10.221.1.2:/tmp/f" 2>&1); rc=$?; echo "scp -O: rc=$rc $o"
[ $rc != 0 ]; check $? "A3 scp -O refused"
o=$(echo 'ls' | $C sftp $CO -i /lab/tenant_$A -P 20007 "$A@10.221.1.2" 2>&1); rc=$?; echo "sftp: rc=$rc $o"
[ $rc != 0 ]; check $? "A3 sftp refused"
grep -E 'subsystem|ORIGINAL|Subsystem' /var/log/messages | tail -3
o=$(tssh $A 20007 -N -o ExitOnForwardFailure=yes -R 10.221.1.2:7000:127.0.0.1:2222 "$A@10.221.1.2" 2>&1); rc=$?
echo "-R: rc=$rc $o"; [ $rc != 0 ]; check $? "A3 -R refused"
tssh $A 20007 -N -L 127.0.0.1:7001:127.0.0.1:2222 "$A@10.221.1.2" >/dev/null 2>&1 &
sleep 2
o=$($C sh -c 'echo | nc -w 3 127.0.0.1 7001' 2>&1); echo "-L: got '$(echo "$o" | head -c 40)'"
killbg '.*-L 127.0.0.1:7001'
echo "$o" | grep -q SSH-; [ $? != 0 ]; check $? "A3 -L gives nothing"
tssh $A 20007 -N -D 127.0.0.1:7002 "$A@10.221.1.2" >/dev/null 2>&1 &
sleep 2
o=$($C sh -c 'echo | nc -w 3 -X 5 -x 127.0.0.1:7002 127.0.0.1 2222' 2>&1); echo "-D: got '$(echo "$o" | head -c 60)'"
killbg '.*-D 127.0.0.1:7002'
wait 2>/dev/null
echo "$o" | grep -q SSH-; [ $? != 0 ]; check $? "A3 -D gives nothing"
o=$(tssh $A 20007 -W 127.0.0.1:2222 "$A@10.221.1.2" </dev/null 2>&1 | head -c 80); echo "-W: '$o'"
echo "$o" | grep -q SSH-; [ $? != 0 ]; check $? "A3 -W gives nothing"

# ---------------------------------------------------------------- A4 ------
say "A4 escape characters reach the work VM as data (-e none on the hop)"
o=$(printf '\n~C\n%s\n' "$CMD" | tssh $A 20007 -e none -tt "$A@10.221.1.2" 2>&1 | tr -d '\r')
echo "$o" | grep -E '~C|M42|ssh>' | head -4
echo "$o" | grep -q '~C: not found' && echo "$o" | grep -qx 'M42' && ! echo "$o" | grep -q 'ssh>'
check $? "A4 ~C reached the work VM's shell as text; no ssh> prompt on the access point"

# ---------------------------------------------------------------- A9, B6 --
say "A9/B6 Go x/crypto/ssh, key exchange only, per-port host keys"
for id in $A $B; do echo "$id expected $(ssh-keygen -lf /etc/ccap/hostkeys/$id | awk '{print $2}')"; done
$C /lab-bin/keyscan 10.221.1.2:20007 10.221.1.2:20008 | tee /lab/scan.out
ea=$(ssh-keygen -lf /etc/ccap/hostkeys/$A | awk '{print $2}'); eb=$(ssh-keygen -lf /etc/ccap/hostkeys/$B | awk '{print $2}')
grep -q "10.221.1.2:20007 $ea " /lab/scan.out && grep -q "10.221.1.2:20008 $eb " /lab/scan.out && [ "$ea" != "$eb" ]
check $? "A9/B6 each port presents its own group's key, read without authenticating"
grep -h 'keyscan' /var/log/messages | tail -2

# ---------------------------------------------------------------- A7 ------
say "A7 restart keeps sessions; killing the account's processes drops them"
( sleep 14; printf '%s\n' "$CMD" ) | tssh $A 20007 -tt "$A@10.221.1.2" >/lab/a7.out 2>&1 &
sleep 5
before=$(pgrep -u $A -f 'ssh -F /dev/null'); echo "relay client of $A before restart: pid $before"
rc-service "sshd.$A" restart >/dev/null 2>&1; sleep 2
after=$(pgrep -u $A -f 'ssh -F /dev/null'); echo "after restart: pid $after; listener now $(cat /run/sshd.$A.pid)"
wait 2>/dev/null
tr -d '\r' </lab/a7.out | grep -x M42
[ -n "$before" ] && [ "$before" = "$after" ] && tr -d '\r' </lab/a7.out | grep -qx M42
check $? "A7 session kept working after rc-service sshd.$A restart"
( sleep 30; echo exit ) | tssh $A 20007 -tt "$A@10.221.1.2" >/dev/null 2>&1 &
spid=$!; sleep 5
pgrep -u $A -f 'ssh -F /dev/null' >/dev/null; check $? "A7 second session up"
t0=$(date +%s); pkill -KILL -u $A
i=0; while [ $i -lt 10 ] && kill -0 $spid 2>/dev/null; do sleep 1; i=$((i + 1)); done
t1=$(date +%s)
kill -0 $spid 2>/dev/null; [ $? != 0 ]; check $? "A7 tenant's client ended $((t1 - t0)) s after pkill -KILL -u $A"
wait 2>/dev/null

# ---------------------------------------------------------------- A8 ------
pss_total() { # sum of Pss over all processes, KiB
	for f in /proc/[0-9]*/smaps_rollup; do awk '/^Pss:/{print $2}' "$f" 2>/dev/null; done | awk '{s+=$1} END{print s}'
}
say "A8 memory per session on the access point (sshd-session [priv] + user + ssh client)"
pss_of() { # pss_of <ps args regex>: Pss of matching processes, KiB
	for p in $(ps -o pid,args | awk -v r="$1" '$0 ~ r && !/awk/ {print $1}'); do
		awk '/^Pss:/{print $2}' "/proc/$p/smaps_rollup" 2>/dev/null
	done | awk '{s+=$1; n++} END{printf "%d %d\n", s, n}'
}
i=0; while [ $i -lt 10 ]; do ( sleep 30; echo exit ) | tssh $B 20008 -tt "$B@10.221.1.2" >/dev/null 2>&1 & i=$((i + 1)); sleep 1; done
sleep 5
n=$(pgrep -u $B -f 'ssh -F /dev/null' | wc -l); echo "sessions up: $n"
set -- $(pss_of "sshd-session: $B"); ps1=$1 np1=$2
set -- $(pss_of "ssh -F /dev/null"); ps2=$1 np2=$2
set -- $(pss_of "sshd-session: root"); ps3=$1 np3=$2
echo "sshd-session for $B: $np1 processes, Pss $ps1 KiB; relay ssh clients: $np2, Pss $ps2 KiB; (work side, not on the AP: $np3, $ps3 KiB)"
[ "$n" -gt 0 ] && echo "per session on the access point: $(((ps1 + ps2) / n)) KiB Pss"
ps -o pid,user,rss,args | grep -E "sshd-session: $B|ssh -F" | grep -v grep | head -4
[ "$n" = 10 ]; check $? "A8 10 sessions measured"
wait 2>/dev/null

# ---------------------------------------------------------------- B3 ------
say "B3 MaxStartups is per sshd: hold unauthenticated connections on 20007 (30 tries: early drops are random between 4 and 10)"
i=0; while [ $i -lt 30 ]; do ($C sh -c 'sleep 15 | nc 10.221.1.2 20007 >/dev/null 2>&1') & i=$((i + 1)); done
sleep 3
echo "unauthenticated on 20007 now: $(ps -o args | grep -c '[s]shd-session: unknown\|\[net\]\|preauth')"; ps -o args | grep "[l]istener" | grep 20007 | grep -o "\[listener\].*"
o=$(printf '%s\n' "$CMD" | tssh $A 20007 -tt "$A@10.221.1.2" 2>&1 | tr -d '\r'); echo "new login on 20007 while flooded: '$(echo "$o" | tail -1)'"
echo "$o" | grep -qx M42; [ $? != 0 ]; check $? "B3 20007 itself refuses new logins at MaxStartups"
o=$(printf '%s\n' "$CMD" | tssh $B 20008 -tt "$B@10.221.1.2" 2>&1 | tr -d '\r')
echo "$o" | grep -qx M42; check $? "B3 20008 logs in while 20007 is at MaxStartups"
grep -h 'beginning MaxStartups\|drop connection\|exceeded MaxStartups' /var/log/messages | tail -3
wait 2>/dev/null; sleep 2

say "B3 PerSourcePenalties is per sshd: fail auth from 10.221.1.51 on 20007"
ssh-keygen -q -t ed25519 -N '' -f /lab/wrong
i=0; while [ $i -lt 6 ]; do $C ssh $CO -b 10.221.1.51 -i /lab/wrong -p 20007 "$A@10.221.1.2" true >/dev/null 2>&1; i=$((i + 1)); done
o=$($C ssh $CO -b 10.221.1.51 -i /lab/tenant_$A -p 20007 "$A@10.221.1.2" 2>&1 </dev/null | head -1); echo "right key on 20007 from .51 now: '$o'"
grep -h 'penalt' /var/log/messages | tail -3
o=$(printf '%s\n' "$CMD" | $C ssh $CO -b 10.221.1.51 -i /lab/tenant_$B -p 20008 -tt "$B@10.221.1.2" 2>&1 | tr -d '\r')
echo "$o" | grep -qx M42; check $? "B3 same source logs in on 20008 while penalised on 20007"
grep -h 'penalt' /var/log/messages | grep -q "sshd\[$(cat /run/sshd.$A.pid)\]"; check $? "B3 penalty logged by the 20007 sshd"

# ---------------------------------------------------------------- B4 ------
say "B4 nftables: per-port new-connection limit"
cat >/lab/ap.nft <<'EOF'
flush ruleset
table inet ccap {
	chain input {
		type filter hook input priority 0; policy drop;
		iif "lo" accept
		ct state established,related accept
		iifname "net0" tcp dport 20001-20240 ct state new meter ap_new { tcp dport limit rate over 10/second burst 20 packets } drop
		iifname "net0" tcp dport 20001-20240 accept
	}
	chain output {
		type filter hook output priority 0; policy drop;
		oif "lo" accept
		ct state established,related accept
		ip daddr 10.200.1.0/24 tcp dport 2222 accept
	}
}
EOF
nft -c -f /lab/ap.nft; check $? "B4 nft -c accepts the meter rule"
# from .52: .50 is penalised on 20007 by now (B3's held connections hit
# LoginGraceTime, which PerSourcePenalties counts as grace-exceeded)
( sleep 30; printf '%s\n' "$CMD" ) | tssh $A 20007 -b 10.221.1.52 -tt "$A@10.221.1.2" >/lab/b4.out 2>&1 &
held=$!; sleep 4
nft -f /lab/ap.nft; check $? "B4 ruleset loaded"
nft list chain inet ccap input | sed -n '/meter\|update\|ap_new/p'
nft list sets 2>/dev/null | head -8
t0=$(date +%s)
i=0; while [ $i -lt 60 ]; do ($C nc -z -w 2 10.221.1.2 20007 >/dev/null 2>&1 && echo ok >>/lab/b4.flood) & i=$((i + 1)); done
j=0; while [ $j -lt 5 ]; do ($C nc -z -w 2 10.221.1.2 20008 >/dev/null 2>&1 && echo ok >>/lab/b4.other) & j=$((j + 1)); done
wait_children() { for p in $(jobs -p); do [ "$p" = "$held" ] || wait "$p" 2>/dev/null; done; }
wait_children
t1=$(date +%s)
nflood=$(wc -l </lab/b4.flood 2>/dev/null || echo 0); nother=$(wc -l </lab/b4.other 2>/dev/null || echo 0)
echo "60 connects to 20007 within $((t1 - t0)) s: $nflood accepted; 5 to 20008: $nother accepted"
[ "$nflood" -lt 60 ] && [ "$nflood" -ge 20 ] && [ "$nother" = 5 ]; check $? "B4 20007 limited, 20008 untouched"
nft list set inet ccap ap_new 2>/dev/null | head -12
wait $held 2>/dev/null
tr -d '\r' </lab/b4.out | grep -E 'M42|denied|reset|closed' | head -3
tr -d '\r' </lab/b4.out | grep -qx M42; check $? "B4 session established before the flood survived"

# ---------------------------------------------------------------- B2 ------
say "B2 240 idle sshd instances (ports 20001-20240)"
nft flush ruleset
for id in $A $B; do rc-service "sshd.$id" stop >/dev/null 2>&1; done
m0=$(pss_total); ma0=$(awk '/MemAvailable/{print $2}' /proc/meminfo)
t0=$(date +%s)
n=1; while [ $n -le 240 ]; do
	g=$(printf 'g%05d' $n); group "$g" $((20000 + n))
	rc-service "sshd.$g" start >/dev/null 2>&1 || echo "start failed: $g"
	n=$((n + 1))
done
t1=$(date +%s)
sleep 3
m1=$(pss_total); ma1=$(awk '/MemAvailable/{print $2}' /proc/meminfo)
up=$(ls /run/sshd.g*.pid 2>/dev/null | wc -l)
lis=$(ss -ltn | grep -c '10.221.1.2:20[0-2][0-9][0-9]')
echo "started $up sshd in $((t1 - t0)) s, $lis listening"
echo "Pss total $m0 -> $m1 KiB: $(((m1 - m0) / 240)) KiB per idle sshd; MemAvailable drop $(((ma0 - ma1) / 1024)) MiB (noisy: host-wide)"
for p in $(cat /run/sshd.g00001.pid /run/sshd.g00120.pid); do awk -v p=$p '/^Rss|^Pss/{printf "pid %s %s %s kB\n", p, $1, $2}' /proc/$p/smaps_rollup; done
[ "$up" = 240 ] && [ "$lis" = 240 ]; check $? "B2 240 sshd running and listening"
echo
echo done
