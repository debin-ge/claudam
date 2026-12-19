#!/bin/sh
# managed by claudam-agent
#
# Firewall transaction rollback (04 §9.4). Independent of the agent binary:
# it must work when the agent itself is broken.
#
#   fw-rollback.sh <transaction-id> <reason>
#   fw-rollback.sh --pending <reason>
#
# reason: timer | boot | agent
set -eu
umask 077
# CLAUDAM_TEST_BIN and CLAUDAM_ROOT exist for the script tests only; systemd never
# sets them.
PATH="${CLAUDAM_TEST_BIN:+$CLAUDAM_TEST_BIN:}/usr/sbin:/usr/bin:/sbin:/bin"
export PATH
ROOT="${CLAUDAM_ROOT:-}"
TXROOT="$ROOT/var/lib/claudam-agent/fw-tx"

log() {
	logger -t claudam-fw-rollback -- "$*" 2>/dev/null || true
	echo "claudam-fw-rollback: $*" >&2
}

usage() {
	echo "usage: fw-rollback.sh <transaction-id>|--pending timer|boot|agent" >&2
	exit 64
}

[ $# -eq 2 ] || usage
case "$2" in
timer | boot | agent) reason="$2" ;;
*) usage ;;
esac

[ -d "$TXROOT" ] || {
	log "no transaction directory; nothing to do"
	exit 0
}

exec 9>"$TXROOT/.lock"
flock -w 120 9 || {
	log "could not take the transaction lock"
	exit 75
}

pending_tx() {
	if [ -L "$TXROOT/pending" ]; then
		basename "$(readlink "$TXROOT/pending")"
	fi
}

if [ "$1" = "--pending" ]; then
	tx="$(pending_tx)"
	if [ -z "$tx" ]; then
		log "no pending transaction"
		exit 0
	fi
else
	tx="$1"
fi
case "$tx" in
'' | *[!A-Za-z0-9-]*)
	log "invalid transaction id"
	exit 64
	;;
esac
dir="$TXROOT/$tx"
[ -d "$dir" ] || {
	log "transaction $tx not found"
	exit 66
}

drop_pending() {
	if [ "$(pending_tx)" = "$tx" ]; then
		rm -f "$TXROOT/pending"
	fi
}

if [ -e "$dir/result" ]; then
	# Already confirmed or reverted: whoever took the lock first counts.
	drop_pending
	log "transaction $tx already finished: $(head -n 1 "$dir/result")"
	exit 0
fi

restore() { # <snapshot name> <target path>
	if [ -f "$dir/$1.before" ]; then
		cp "$dir/$1.before" "$2.claudam-rollback.tmp"
		mv -f "$2.claudam-rollback.tmp" "$2"
	elif [ -f "$dir/$1.absent" ]; then
		rm -f "$2"
	else
		log "transaction $tx has no snapshot of $1; refusing to guess"
		exit 70
	fi
}

[ -s "$dir/host.fw.path" ] || {
	log "transaction $tx has no host.fw.path"
	exit 70
}
hostfw="$(head -n 1 "$dir/host.fw.path")"
case "$hostfw" in
/etc/pve/nodes/*/host.fw) ;;
*)
	log "transaction $tx: unexpected host.fw path"
	exit 70
	;;
esac

restore cluster.fw "$ROOT/etc/pve/firewall/cluster.fw"
restore host.fw "$ROOT$hostfw"

printf 'Reverted %s %s\n' "$reason" "$(date -u +%Y-%m-%dT%H:%M:%SZ)" >"$dir/result.tmp"
sync "$dir/result.tmp" 2>/dev/null || sync
mv -f "$dir/result.tmp" "$dir/result"
drop_pending
sync
log "transaction $tx reverted ($reason)"

if [ "$reason" != "timer" ]; then
	systemctl stop "claudam-fw-rollback-$tx.timer" >/dev/null 2>&1 || true
fi

# pve-firewall has no reload command; its daemon re-reads the files every
# 10 seconds, and a restart would first flush every rule (07 §2.1).
if systemctl is-active --quiet pve-firewall; then
	i=0
	while [ $i -lt 20 ]; do
		if ! pve-firewall status 2>/dev/null | grep -q 'pending changes'; then
			break
		fi
		sleep 1
		i=$((i + 1))
	done
fi
exit 0
