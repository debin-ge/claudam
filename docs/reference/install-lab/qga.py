#!/usr/bin/env python3
"""Talk to the lab VM's QEMU Guest Agent the way PVE does.

PVE's agent/exec always sets capture-output and passes input-data base64
encoded (qemu-server Agent.pm, 07 section 2.21); this does the same over
the VM's virtio-serial socket.

  qga.py ping
  qga.py wait [seconds]              wait until the agent answers
  qga.py sh [timeout] < script       /bin/sh -s with the script on stdin,
                                     poll to the end, print exit and output
  qga.py start < script              guest-exec only; prints the pid
  qga.py status PID                  one raw guest-exec-status
"""
import base64
import json
import os
import random
import socket
import sys
import time

PATH = os.path.join(os.environ.get("CC_INSTALL_LAB", os.path.expanduser("~/Library/Caches/cc-install-lab")), "qga.sock")


class QGAError(Exception):
    pass


def call(cmd, args=None, timeout=10.0):
    s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    s.settimeout(timeout)
    s.connect(PATH)
    f = s.makefile("rwb")
    try:
        ident = random.getrandbits(40)
        f.write(json.dumps({"execute": "guest-sync", "arguments": {"id": ident}}).encode() + b"\n")
        f.flush()
        while True:
            line = f.readline()
            if not line:
                raise QGAError("guest-sync: connection closed")
            try:
                if json.loads(line).get("return") == ident:
                    break
            except ValueError:
                continue
        m = {"execute": cmd}
        if args is not None:
            m["arguments"] = args
        f.write(json.dumps(m).encode() + b"\n")
        f.flush()
        line = f.readline()
        if not line:
            raise QGAError(cmd + ": connection closed")
        r = json.loads(line)
        if "error" in r:
            raise QGAError("%s: %s: %s" % (cmd, r["error"].get("class"), r["error"].get("desc")))
        return r.get("return")
    finally:
        s.close()


def start(script):
    return call("guest-exec", {"path": "/bin/sh", "arg": ["-s"], "capture-output": True,
                               "input-data": base64.b64encode(script).decode()})["pid"]


def status(pid):
    st = call("guest-exec-status", {"pid": pid})
    for k in ("out-data", "err-data"):
        if k in st:
            st[k] = base64.b64decode(st[k]).decode("utf-8", "replace")
    return st


def sh(script, timeout=120.0):
    pid = start(script)
    t0 = time.monotonic()
    polls = 0
    while True:
        st = status(pid)
        polls += 1
        if st.get("exited"):
            st["_seconds"] = round(time.monotonic() - t0, 2)
            st["_polls"] = polls
            return st
        if time.monotonic() - t0 > timeout:
            return {"_timeout": True, "_seconds": round(time.monotonic() - t0, 2), "_pid": pid}
        time.sleep(0.5)


def main():
    a = sys.argv[1:]
    if not a:
        sys.exit(__doc__)
    if a[0] == "ping":
        call("guest-ping")
        print("ok")
    elif a[0] == "wait":
        end = time.monotonic() + float(a[1] if len(a) > 1 else 300)
        while True:
            try:
                call("guest-ping", timeout=5)
                print("up")
                return
            except (OSError, QGAError) as e:
                if time.monotonic() > end:
                    sys.exit("guest agent not up: %s" % e)
                time.sleep(3)
    elif a[0] == "sh":
        st = sh(sys.stdin.buffer.read(), float(a[1]) if len(a) > 1 else 120.0)
        out, err = st.pop("out-data", ""), st.pop("err-data", "")
        print(json.dumps(st, sort_keys=True))
        if out:
            print("--- stdout\n" + out, end="" if out.endswith("\n") else "\n")
        if err:
            print("--- stderr\n" + err, end="" if err.endswith("\n") else "\n")
    elif a[0] == "start":
        print(start(sys.stdin.buffer.read()))
    elif a[0] == "status":
        try:
            print(json.dumps(status(int(a[1])), sort_keys=True))
        except QGAError as e:
            print("ERROR " + str(e))
    else:
        sys.exit(__doc__)


if __name__ == "__main__":
    main()
