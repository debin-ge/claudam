#!/usr/bin/env python3
"""Minimal QEMU guest agent client over a unix socket (same protocol PVE uses)."""
import socket, json, base64, time, sys, random

class QGA:
    def __init__(self, path, timeout=10):
        self.path = path; self.timeout = timeout
    def _call(self, cmd, args=None, timeout=None):
        s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        s.settimeout(timeout or self.timeout)
        s.connect(self.path)
        try:
            sid = random.randint(1, 2**31)
            s.sendall(json.dumps({"execute": "guest-sync", "arguments": {"id": sid}}).encode() + b"\n")
            buf = b""
            # read until we see our sync id
            while True:
                chunk = s.recv(65536)
                if not chunk: raise RuntimeError("closed")
                buf += chunk
                ok = False
                for line in buf.split(b"\n"):
                    try:
                        if json.loads(line).get("return") == sid: ok = True
                    except Exception: pass
                if ok: break
            req = {"execute": cmd}
            if args is not None: req["arguments"] = args
            s.sendall(json.dumps(req).encode() + b"\n")
            buf = b""
            while True:
                chunk = s.recv(1 << 20)
                if not chunk: raise RuntimeError("closed")
                buf += chunk
                if buf.endswith(b"\n"):
                    try:
                        r = json.loads(buf.split(b"\n")[-2])
                        break
                    except Exception: continue
            if "error" in r: raise RuntimeError(r["error"])
            return r.get("return")
        finally:
            s.close()
    def ping(self):
        try:
            self._call("guest-ping", timeout=3); return True
        except Exception: return False
    def wait(self, seconds):
        t0 = time.time()
        while time.time() - t0 < seconds:
            if self.ping(): return time.time() - t0
            time.sleep(2)
        return None
    def sh(self, script, timeout=300, stdin=None):
        args = {"path": "/bin/sh", "arg": ["-c", script], "capture-output": True}
        if stdin is not None:
            args["input-data"] = base64.b64encode(stdin.encode()).decode()
        pid = self._call("guest-exec", args)["pid"]
        t0 = time.time()
        while time.time() - t0 < timeout:
            st = self._call("guest-exec-status", {"pid": pid})
            if st.get("exited"):
                out = base64.b64decode(st.get("out-data", "")).decode(errors="replace")
                err = base64.b64decode(st.get("err-data", "")).decode(errors="replace")
                return st.get("exitcode"), out, err
            time.sleep(1)
        raise TimeoutError(script[:60])

if __name__ == "__main__":
    q = QGA(sys.argv[1])
    rc, out, err = q.sh(sys.argv[2], timeout=int(sys.argv[3]) if len(sys.argv) > 3 else 300)
    sys.stdout.write(out); sys.stderr.write(err); sys.exit(rc or 0)
