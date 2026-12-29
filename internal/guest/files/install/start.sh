# Already installed: answer with the recorded state, run nothing.
if [ -f "$S.state" ] && grep -q '"state":"done"' "$S.state"; then
	head -c 4096 "$S.state"
	exit 0
fi
# The lock is held for as long as a runner lives: someone is installing.
exec 9>"$D/lock"
if ! flock -n 9; then
	echo '{"schema":1,"state":"running"}'
	exit 0
fi
@CREDENTIAL@
cat >"$S.sh.tmp" <<'@DELIM@'
@SCRIPT@
@DELIM@
chmod 700 "$S.sh.tmp"
mv "$S.sh.tmp" "$S.sh"
cat >"$S.verify" <<'@DELIM@'
@VERIFY@
@DELIM@
cat >"$D/runner.sh" <<'@DELIM@'
@RUNNER@
@DELIM@
rm -f "$S.state" "$S.started"
: >>"$LOG"
chmod 600 "$LOG"
echo "=== claudam-install $NAME revision $REV started $(date -u +%Y-%m-%dT%H:%M:%SZ)" >>"$LOG"
# Detached, with all three descriptors redirected, so the Guest Agent sees
# this command end at once (07 section 2.21). The runner inherits fd 9 and with it
# the lock.
setsid /bin/sh "$D/runner.sh" "$NAME" "$REV" "$TIMEOUT" </dev/null >>"$LOG" 2>&1 &
echo '{"schema":1,"state":"started"}'
