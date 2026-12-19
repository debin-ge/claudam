#!/bin/sh
# Tests for the two rollback scripts (10 M2-02). Runs under dash or busybox
# sh with flock available; `make test-scripts` runs it in a Debian
# container. Commands the scripts call on a real host (systemctl,
# pve-firewall, logger) are stubs that log their arguments.
set -eu
HERE="$(cd "$(dirname "$0")" && pwd)"
FW="$HERE/../fw-rollback.sh"
AR="$HERE/../agent-rollback.sh"
fails=0
n=0

setup() {
	T="$(mktemp -d)"
	export CLAUDAM_ROOT="$T/root" CLAUDAM_TEST_BIN="$T/bin" CALLS="$T/calls"
	mkdir -p "$CLAUDAM_TEST_BIN" "$CLAUDAM_ROOT/var/lib/claudam-agent/fw-tx" "$CLAUDAM_ROOT/etc/pve/firewall" "$CLAUDAM_ROOT/etc/pve/nodes/n1"
	: >"$CALLS"
	for c in systemctl logger; do
		# shellcheck disable=SC2016 # the stub expands these itself
		printf '#!/bin/sh\necho "%s $*" >>"$CALLS"\nexit ${STUB_%s_RC:-0}\n' "$c" "$c" >"$CLAUDAM_TEST_BIN/$c"
		chmod +x "$CLAUDAM_TEST_BIN/$c"
	done
	cat >"$CLAUDAM_TEST_BIN/pve-firewall" <<'S'
#!/bin/sh
echo "pve-firewall $*" >>"$CALLS"
c=$(grep -c '^pve-firewall status' "$CALLS")
if [ "$c" -le "${PENDING_ROUNDS:-0}" ]; then echo "Status: enabled/running (pending changes)"; else echo "Status: enabled/running"; fi
S
	chmod +x "$CLAUDAM_TEST_BIN/pve-firewall"
}

teardown() { rm -rf "$T"; }

check() { # description, condition...
	n=$((n + 1))
	desc="$1"
	shift
	if "$@"; then
		echo "ok $n - $desc"
	else
		echo "not ok $n - $desc"
		fails=$((fails + 1))
	fi
}

has() { grep -q -- "$2" "$1"; }

mktx() { # id, mode(before|absent)
	d="$CLAUDAM_ROOT/var/lib/claudam-agent/fw-tx/$1"
	mkdir -p "$d"
	echo /etc/pve/nodes/n1/host.fw >"$d/host.fw.path"
	if [ "$2" = before ]; then
		echo "[OPTIONS] enable: 0" >"$d/cluster.fw.before"
		echo "old host" >"$d/host.fw.before"
	else
		: >"$d/cluster.fw.absent"
		: >"$d/host.fw.absent"
	fi
	echo "[OPTIONS] enable: 1" >"$CLAUDAM_ROOT/etc/pve/firewall/cluster.fw"
	echo "new host" >"$CLAUDAM_ROOT/etc/pve/nodes/n1/host.fw"
	ln -sfn "$1" "$CLAUDAM_ROOT/var/lib/claudam-agent/fw-tx/pending"
}

# ---------- fw-rollback.sh ----------

setup
mktx tx1 before
rc=0
"$FW" tx1 timer 2>/dev/null || rc=$?
TX="$CLAUDAM_ROOT/var/lib/claudam-agent/fw-tx"
check "fw: exits 0" [ $rc -eq 0 ]
check "fw: cluster.fw restored" has "$CLAUDAM_ROOT/etc/pve/firewall/cluster.fw" "enable: 0"
check "fw: host.fw restored" has "$CLAUDAM_ROOT/etc/pve/nodes/n1/host.fw" "old host"
check "fw: result written" has "$TX/tx1/result" "^Reverted timer "
check "fw: pending removed" [ ! -e "$TX/pending" ]
check "fw: no temp files left" [ -z "$(find "$CLAUDAM_ROOT/etc" -name '*.claudam-rollback.tmp')" ]
check "fw: pve-firewall never restarted" sh -c "! grep -q 'restart\|stop pve-firewall\|pve-firewall stop' '$CALLS'"
check "fw: timer reason does not stop its own timer" sh -c "! grep -q 'stop claudam-fw-rollback' '$CALLS'"
# A second run (e.g. the agent's confirm lost the race) changes nothing.
echo "[OPTIONS] enable: 1" >"$CLAUDAM_ROOT/etc/pve/firewall/cluster.fw"
"$FW" tx1 agent 2>/dev/null
check "fw: finished transaction is not reverted twice" has "$CLAUDAM_ROOT/etc/pve/firewall/cluster.fw" "enable: 1"
check "fw: result unchanged" has "$TX/tx1/result" "^Reverted timer "
teardown

setup
mktx tx2 absent
"$FW" --pending boot 2>/dev/null
check "fw --pending: absent cluster.fw removed" [ ! -e "$CLAUDAM_ROOT/etc/pve/firewall/cluster.fw" ]
check "fw --pending: absent host.fw removed" [ ! -e "$CLAUDAM_ROOT/etc/pve/nodes/n1/host.fw" ]
check "fw --pending: result boot" has "$CLAUDAM_ROOT/var/lib/claudam-agent/fw-tx/tx2/result" "^Reverted boot "
check "fw --pending: other reasons stop the timer" has "$CALLS" "systemctl stop claudam-fw-rollback-tx2.timer"
teardown

setup
rc=0
"$FW" --pending boot 2>/dev/null || rc=$?
check "fw: nothing pending is a no-op" [ $rc -eq 0 ]
rc=0
"$FW" tx1 reboot 2>/dev/null || rc=$?
check "fw: unknown reason refused" [ $rc -eq 64 ]
rc=0
"$FW" '../x' timer 2>/dev/null || rc=$?
check "fw: path-like transaction id refused" [ $rc -eq 64 ]
teardown

setup
mktx tx3 before
rm "$CLAUDAM_ROOT/var/lib/claudam-agent/fw-tx/tx3/host.fw.before"
rc=0
"$FW" tx3 timer 2>/dev/null || rc=$?
check "fw: missing snapshot refused" [ $rc -eq 70 ]
check "fw: missing snapshot writes no result" [ ! -e "$CLAUDAM_ROOT/var/lib/claudam-agent/fw-tx/tx3/result" ]
check "fw: missing snapshot keeps pending" [ -L "$CLAUDAM_ROOT/var/lib/claudam-agent/fw-tx/pending" ]
teardown

setup
mktx tx4 before
echo /etc/passwd >"$CLAUDAM_ROOT/var/lib/claudam-agent/fw-tx/tx4/host.fw.path"
rc=0
"$FW" tx4 timer 2>/dev/null || rc=$?
check "fw: host.fw.path outside /etc/pve/nodes refused" [ $rc -eq 70 ]
check "fw: nothing restored on bad path" has "$CLAUDAM_ROOT/etc/pve/firewall/cluster.fw" "enable: 1"
teardown

# Confirm and timer racing: the confirm holds the lock, writes Confirmed;
# the script then sees the result and leaves everything alone.
setup
mktx tx5 before
TX="$CLAUDAM_ROOT/var/lib/claudam-agent/fw-tx"
(
	exec 9>"$TX/.lock"
	flock 9
	touch "$T/locked"
	sleep 1
	echo "Confirmed" >"$TX/tx5/result"
	rm -f "$TX/pending"
) &
while [ ! -e "$T/locked" ]; do sleep 0.05; done
"$FW" tx5 timer 2>/dev/null
wait
check "fw: confirm that took the lock first wins" has "$TX/tx5/result" "^Confirmed"
check "fw: rules left as confirmed" has "$CLAUDAM_ROOT/etc/pve/firewall/cluster.fw" "enable: 1"
teardown

# pve-firewall running: wait until it no longer reports pending changes.
setup
mktx tx6 before
PENDING_ROUNDS=2 "$FW" tx6 agent 2>/dev/null
check "fw: waits for pve-firewall to apply" [ "$(grep -c '^pve-firewall status' "$CALLS")" -eq 3 ]
teardown
setup
mktx tx7 before
STUB_systemctl_RC=3 "$FW" tx7 boot 2>/dev/null
check "fw: pve-firewall not running: no waiting" [ "$(grep -c '^pve-firewall status' "$CALLS")" -eq 0 ]
teardown

# ---------- agent-rollback.sh ----------

asetup() {
	setup
	R="$CLAUDAM_ROOT/opt/claudam-agent"
	U="$CLAUDAM_ROOT/var/lib/claudam-agent/upgrade"
	mkdir -p "$R/releases/1.0.0" "$R/releases/1.1.0" "$U" "$CLAUDAM_ROOT/proc/sys/kernel/random"
	ln -s "$R/releases/1.1.0" "$R/current"
	ln -s "$R/releases/1.0.0" "$R/last-confirmed"
	echo boot-b >"$CLAUDAM_ROOT/proc/sys/kernel/random/boot_id"
	cat >"$U/trial.json" <<J
{
  "version": "1.1.0",
  "sha256": "abc123",
  "previous": "1.0.0",
  "bootId": "boot-a",
  "timeoutSeconds": "600"
}
J
}

asetup
"$AR" 2>/dev/null
check "agent: current back to last-confirmed" [ "$(readlink "$R/current")" = "$R/releases/1.0.0" ]
check "agent: failed version recorded" has "$U/failed.json" '"version":"1.1.0","sha256":"abc123"'
check "agent: trial.json removed" [ ! -e "$U/trial.json" ]
check "agent: trial timer stopped" has "$CALLS" "systemctl stop claudam-agent-trial.timer"
check "agent: service restarted" has "$CALLS" "systemctl restart --no-block claudam-agent"
teardown

asetup
ln -sfn "$R/releases/1.0.0" "$R/current"
"$AR" 2>/dev/null
check "agent: current == confirmed does nothing" [ ! -e "$U/failed.json" ]
check "agent: current == confirmed no restart" sh -c "! grep -q restart '$CALLS'"
teardown

asetup
echo boot-a >"$CLAUDAM_ROOT/proc/sys/kernel/random/boot_id"
"$AR" --if-trial-interrupted 2>/dev/null
check "agent pre-start: same boot keeps the trial" [ "$(readlink "$R/current")" = "$R/releases/1.1.0" ]
check "agent pre-start: trial.json kept" [ -e "$U/trial.json" ]
teardown

asetup
"$AR" --if-trial-interrupted 2>/dev/null
check "agent pre-start: reboot during trial rolls back" [ "$(readlink "$R/current")" = "$R/releases/1.0.0" ]
check "agent pre-start: no restart from ExecStartPre" sh -c "! grep -q restart '$CALLS'"
teardown

asetup
rm "$U/trial.json"
"$AR" --if-trial-interrupted 2>/dev/null
check "agent pre-start: no trial, no change" [ "$(readlink "$R/current")" = "$R/releases/1.1.0" ]
teardown

echo "1..$n"
if [ $fails -ne 0 ]; then
	echo "$fails failed"
	exit 1
fi
