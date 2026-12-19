#!/usr/bin/env python3
# R11: run in a work VM while the agent is upgraded or a certificate is
# renewed. Holds N connections to HOST:PORT (test/r9/holder.py sends each
# one 1 KB every 2 s) and opens one new connection every second. Prints a
# line every 10 s, and at once when a held connection drops or a new one
# fails; a dropped connection is replaced after 1 s. Pipe it through tee
# so the history survives the console's short scrollback:
#   python3 probe.py HOST PORT 20 1800 | tee probe.log
#   grep -vE '^[0-9:]+ [{]' probe.log
import asyncio, sys, time
host, port, n, secs = sys.argv[1], int(sys.argv[2]), int(sys.argv[3]), int(sys.argv[4])
st = {"held": 0, "dropped": 0, "new_ok": 0, "new_failed": 0}
def now():
    return time.strftime("%H:%M:%S", time.gmtime())
async def hold1(stop):
    try:
        r, w = await asyncio.wait_for(asyncio.open_connection(host, port), 10)
    except Exception as e:
        print(now(), "HOLD-CONNECT-FAILED", type(e).__name__, flush=True)
        st["dropped"] += 1
        return
    st["held"] += 1
    try:
        while not stop.is_set():
            # holder.py writes every 2 s; 10 s of silence is a stall.
            b = await asyncio.wait_for(r.read(4096), 10)
            if not b:
                raise ConnectionError("closed by peer")
    except Exception as e:
        if not stop.is_set():
            st["dropped"] += 1
            print(now(), "HELD-DROPPED", type(e).__name__, flush=True)
    st["held"] -= 1
    w.close()
async def hold(stop):
    while not stop.is_set():
        await hold1(stop)
        await asyncio.sleep(1)
async def fresh():
    try:
        r, w = await asyncio.wait_for(asyncio.open_connection(host, port), 5)
        w.close()
        st["new_ok"] += 1
    except Exception as e:
        st["new_failed"] += 1
        print(now(), "NEW-FAILED", type(e).__name__, flush=True)
async def main():
    print(now(), "start", host, port, n, secs, flush=True)
    stop = asyncio.Event()
    held = [asyncio.create_task(hold(stop)) for _ in range(n)]
    end = time.monotonic() + secs
    tick = 0
    while time.monotonic() < end:
        asyncio.create_task(fresh())
        await asyncio.sleep(1)
        tick += 1
        if tick % 10 == 0:
            print(now(), st, flush=True)
    print(now(), "done", st, flush=True)
    stop.set()
asyncio.run(main())
