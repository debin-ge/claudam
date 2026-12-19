#!/bin/sh
# managed by claudam-agent
#
# Agent version rollback (04 §11). Independent of the agent binary.
#
#   agent-rollback.sh                       roll back if current is not the
#                                           last confirmed version
#   agent-rollback.sh --if-trial-interrupted
#                                           ExecStartPre: roll back only when
#                                           the host rebooted during a trial
set -eu
umask 077
PATH="${CLAUDAM_TEST_BIN:+$CLAUDAM_TEST_BIN:}/usr/sbin:/usr/bin:/sbin:/bin"
export PATH
ROOT="${CLAUDAM_ROOT:-}"
REL="$ROOT/opt/claudam-agent"
UPG="$ROOT/var/lib/claudam-agent/upgrade"
BOOT_ID_FILE="$ROOT/proc/sys/kernel/random/boot_id"

log() {
	logger -t claudam-agent-rollback -- "$*" 2>/dev/null || true
	echo "claudam-agent-rollback: $*" >&2
}

mode=always
case "${1:-}" in
'') ;;
--if-trial-interrupted) mode=interrupted ;;
*)
	echo "usage: agent-rollback.sh [--if-trial-interrupted]" >&2
	exit 64
	;;
esac

mkdir -p "$UPG"
exec 9>"$UPG/.lock"
flock -w 60 9 || {
	log "could not take the upgrade lock"
	exit 75
}

# trial.json is written by the agent with one "key": "value" pair per line
# so that this script can read it without a JSON parser (04 §11).
field() {
	sed -n "s/^[[:space:]]*\"$1\":[[:space:]]*\"\\([^\"]*\\)\".*/\\1/p" "$UPG/trial.json" | head -n 1
}

if [ "$mode" = interrupted ]; then
	[ -f "$UPG/trial.json" ] || exit 0
	trial_boot="$(field bootId)"
	now_boot="$(cat "$BOOT_ID_FILE" 2>/dev/null || true)"
	if [ -n "$trial_boot" ] && [ "$trial_boot" = "$now_boot" ]; then
		exit 0
	fi
	log "host rebooted during the upgrade trial; rolling back"
fi

current="$(readlink "$REL/current" 2>/dev/null || true)"
confirmed="$(readlink "$REL/last-confirmed" 2>/dev/null || true)"
if [ -z "$confirmed" ]; then
	log "no last-confirmed version; nothing to roll back to"
	exit 0
fi
if [ "$current" = "$confirmed" ]; then
	rm -f "$UPG/trial.json"
	log "current is the last confirmed version ($(basename "$confirmed")); not an upgrade failure, needs a person"
	exit 0
fi

failed_version="$(basename "$current")"
failed_sha=""
if [ -f "$UPG/trial.json" ]; then
	failed_sha="$(field sha256)"
fi

ln -sfn "$confirmed" "$REL/current.claudam-rollback"
mv -fT "$REL/current.claudam-rollback" "$REL/current" 2>/dev/null || {
	# mv without -T (busybox): replace the link in two steps.
	rm -f "$REL/current"
	mv -f "$REL/current.claudam-rollback" "$REL/current"
}
# failed.json: one JSON object per line, appended.
printf '{"version":"%s","sha256":"%s","at":"%s"}\n' "$failed_version" "$failed_sha" "$(date -u +%Y-%m-%dT%H:%M:%SZ)" >>"$UPG/failed.json"
rm -f "$UPG/trial.json"
sync
log "rolled back from $failed_version to $(basename "$confirmed")"

systemctl stop claudam-agent-trial.timer >/dev/null 2>&1 || true
if [ "$mode" = always ]; then
	systemctl reset-failed claudam-agent >/dev/null 2>&1 || true
	systemctl restart --no-block claudam-agent >/dev/null 2>&1 || true
fi
exit 0
