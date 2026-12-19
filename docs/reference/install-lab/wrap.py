#!/usr/bin/env python3
"""Prototype of the install wrapper (docs/proposals/work-software.md, section 3).

Prints what the agent would put on stdin of /bin/sh -s for one call:

  wrap.py start NAME REV TIMEOUT 'VERIFY COMMAND' < item-script
  wrap.py status NAME REV

start returns at once with one JSON line (done | running | started); the
item runs detached, under timeout, with a lock held for as long as the
runner lives. status reads the state file (running | done | failed |
timeout | absent). All state lives in the VM, so the caller can die and
come back at any point.
"""
import sys

DELIM = "CC_INSTALL_EOF_7f3a9c"

COMMON = r'''set -eu
umask 022
D=/var/lib/cc-install
L=/var/log/cc-install
mkdir -p "$D" "$L"
chmod 700 "$D" "$L"
S="$D/$NAME.$REV"
LOG="$L/$NAME.$REV.log"
'''

# The runner: one item, detached. fd 9 is the lock; the item itself must not
# inherit it, or a daemon the installer leaves behind would hold it forever.
RUNNER = r'''#!/bin/sh
NAME=$1 REV=$2 T=$3
D=/var/lib/cc-install
S="$D/$NAME.$REV"
export HOME=/root USER=root LOGNAME=root LANG=C.UTF-8 DEBIAN_FRONTEND=noninteractive
export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
export CC_ITEM_NAME="$NAME" CC_ITEM_REVISION="$REV"
umask 022
cd /root
up() { cut -d. -f1 /proc/uptime; }
t0=$(up)
echo "$t0" >"$S.started"
stage=script
if [ "$(head -c 2 "$S.sh")" = "#!" ]; then
	timeout -k 10 "$T" "$S.sh" 9>&-
else
	timeout -k 10 "$T" /bin/sh "$S.sh" 9>&-
fi
rc=$?
if [ "$rc" -eq 0 ]; then
	stage=verify
	timeout -k 5 60 /bin/sh "$S.verify" 9>&-
	rc=$?
fi
case $rc in
0) st=done ;;
124 | 137) st=timeout ;;
*) st=failed ;;
esac
printf '{"schema":1,"state":"%s","stage":"%s","exit":%d,"seconds":%d}\n' "$st" "$stage" "$rc" "$(( $(up) - t0 ))" >"$S.state.tmp"
mv "$S.state.tmp" "$S.state"
'''

START = COMMON + r'''if [ -f "$S.state" ] && grep -q '"state":"done"' "$S.state"; then
	cat "$S.state"
	exit 0
fi
exec 9>"$D/lock"
if ! flock -n 9; then
	echo '{"schema":1,"state":"running"}'
	exit 0
fi
cat >"$S.sh.tmp" <<'%(d)s'
%(script)s
%(d)s
chmod 700 "$S.sh.tmp"
mv "$S.sh.tmp" "$S.sh"
cat >"$S.verify" <<'%(d)s'
%(verify)s
%(d)s
cat >"$D/runner.sh" <<'%(d)s'
%(runner)s%(d)s
rm -f "$S.state" "$S.started"
: >>"$LOG"
chmod 600 "$LOG"
setsid /bin/sh "$D/runner.sh" "$NAME" "$REV" "$TIMEOUT" </dev/null >>"$LOG" 2>&1 &
echo '{"schema":1,"state":"started"}'
'''

STATUS = COMMON + r'''exec 9>"$D/lock"
if flock -n 9; then held=0; else held=1; fi
exec 9>&-
python3 - "$S" "$LOG" "$held" <<'%(d)s'
import json, sys
s, log, held = sys.argv[1], sys.argv[2], sys.argv[3] == "1"
def tail():
    try:
        with open(log, "rb") as f:
            f.seek(0, 2)
            f.seek(max(0, f.tell() - 1024))
            b = f.read()
    except OSError:
        return ""
    return "".join(chr(c) if 32 <= c < 127 or c == 10 else "?" for c in b)
try:
    with open(s + ".state") as f:
        st = json.load(f)
except (OSError, ValueError):
    st = None
if st is None:
    if held:
        try:
            t0 = int(open(s + ".started").read())
            up = int(float(open("/proc/uptime").read().split()[0]))
            st = {"schema": 1, "state": "running", "seconds": up - t0}
        except (OSError, ValueError):
            st = {"schema": 1, "state": "running"}
    else:
        st = {"schema": 1, "state": "absent"}
elif st.get("state") in ("failed", "timeout"):
    st["tail"] = tail()
print(json.dumps(st, sort_keys=True))
%(d)s
'''


def header(name, rev, timeout=None):
    h = "NAME=%s\nREV=%s\n" % (name, rev)
    if timeout is not None:
        h += "TIMEOUT=%s\n" % timeout
    return h


def main():
    a = sys.argv[1:]
    if len(a) == 5 and a[0] == "start":
        script = sys.stdin.read().rstrip("\n")
        for part in (script, a[4]):
            if DELIM in part:
                sys.exit("the delimiter appears in the input")
            if any(ord(c) > 126 or (ord(c) < 32 and c not in "\n\t") for c in part):
                sys.exit("input is not printable ASCII")
        sys.stdout.write(header(a[1], a[2], a[3]) + START % {"d": DELIM, "script": script, "verify": a[4], "runner": RUNNER})
    elif len(a) == 3 and a[0] == "status":
        sys.stdout.write(header(a[1], a[2]) + STATUS % {"d": DELIM})
    else:
        sys.exit(__doc__)


if __name__ == "__main__":
    main()
