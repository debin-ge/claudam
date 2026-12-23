"""Fills the gateway's connection table from the service side and watches what
that does to the work VM. Runs in conntrack-vm.sh's VM, whose kernel has the
gateway's nf_conntrack_max. conntrack.py churn|probe|hold <seconds> [rate]"""
import socket, sys, threading, time

mode, secs = sys.argv[1], float(sys.argv[2])
rate = float(sys.argv[3]) if len(sys.argv) > 3 else 20
res, lock = {}, threading.Lock()


def count(k):
    with lock:
        res[k] = res.get(k, 0) + 1


def churn():  # a new connection per request, closed by the client, as Caddy does
    try:
        s = socket.create_connection(("10.200.1.17", 3456), 5)
        s.sendall(b"GET /echo HTTP/1.1\r\nHost: x\r\n\r\n")
        count("ok" if s.recv(4096).startswith(b"HTTP/1.1 200") else "odd")
        s.close()
    except OSError as e:
        count(type(e).__name__)


def probe():  # the work VM opens a connection to the outside; sing-box answers
    t = time.monotonic()
    try:
        socket.create_connection(("1.1.1.1", 443), 5).close()
        count("ok" if time.monotonic() - t < 0.5 else "slow")
    except OSError as e:
        count(type(e).__name__)


if mode == "hold":  # connections opened first, idle while the table fills
    ss = [socket.create_connection(("10.200.1.17", 3456), 5) for _ in range(20)]
    time.sleep(secs)
    for s in ss:
        s.settimeout(5)
        try:
            s.sendall(b"GET /echo HTTP/1.1\r\nHost: x\r\n\r\n")
            count("ok" if s.recv(4096).startswith(b"HTTP/1.1 200") else "odd")
        except OSError as e:
            count(type(e).__name__)
else:
    f, n, t0, ts = {"churn": churn, "probe": probe}[mode], 0, time.monotonic(), []
    while (now := time.monotonic()) - t0 < secs:
        if n < (now - t0) * rate:
            th = threading.Thread(target=f); th.start(); ts.append(th); n += 1
        else:
            time.sleep(0.001)
    for th in ts:
        th.join()
print(mode, res, flush=True)
