exec 9>"$D/lock"
if flock -n 9; then held=0; else held=1; fi
exec 9>&-
python3 - "$S" "$LOG" "$held" <<'@DELIM@'
import json, sys
s, log, held = sys.argv[1], sys.argv[2], sys.argv[3] == "1"
def tail():
    try:
        with open(log, "rb") as f:
            f.seek(0, 2)
            f.seek(max(0, f.tell() - @TAIL@))
            b = f.read()
    except OSError:
        return ""
    return "".join(chr(c) if 32 <= c < 127 or c == 10 else "?" for c in b)
try:
    with open(s + ".state") as f:
        st = json.loads(f.read(4096))
except (OSError, ValueError):
    st = None
if st is None:
    if held:
        try:
            t0 = int(open(s + ".started").read())
            up = int(float(open("/proc/uptime").read().split()[0]))
        except (OSError, ValueError):
            t0 = up = -1
        st = {"schema": 1, "state": "running"}
        # .started counts from boot: one left from before a reboot is
        # not this run's.
        if 0 <= t0 <= up:
            st["seconds"] = up - t0
    else:
        st = {"schema": 1, "state": "absent"}
elif not isinstance(st, dict):
    st = {"schema": 1, "state": "invalid"}
elif st.get("state") in ("failed", "timeout"):
    st["tail"] = tail()
print(json.dumps(st, sort_keys=True))
@DELIM@
