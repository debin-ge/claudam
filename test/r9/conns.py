#!/usr/bin/env python3
# R9: run in a work VM. Opens N connections to HOST:PORT at RATE per
# second (under the gateway's newTcpPerSecond), reads what comes and holds
# them for HOLD seconds. Usage: python3 conns.py HOST PORT 2000 100 300
import asyncio, resource, sys, time
host, port, n, rate, hold = sys.argv[1], int(sys.argv[2]), int(sys.argv[3]), int(sys.argv[4]), int(sys.argv[5])
soft, hard = resource.getrlimit(resource.RLIMIT_NOFILE)
resource.setrlimit(resource.RLIMIT_NOFILE, (hard, hard))
state = {"open": 0, "failed": 0, "bytes": 0}
async def one(stop):
    try:
        r, w = await asyncio.wait_for(asyncio.open_connection(host, port), 30)
    except Exception:
        state["failed"] += 1
        return
    state["open"] += 1
    try:
        while not stop.is_set():
            b = await asyncio.wait_for(r.read(4096), 30)
            if not b:
                break
            state["bytes"] += len(b)
    except Exception:
        pass
    state["open"] -= 1
    w.close()
async def report(stop):
    while not stop.is_set():
        print(time.strftime("%H:%M:%S", time.gmtime()), state, flush=True)
        await asyncio.sleep(10)
async def main():
    stop = asyncio.Event()
    rep = asyncio.create_task(report(stop))
    tasks = []
    for i in range(n):
        tasks.append(asyncio.create_task(one(stop)))
        await asyncio.sleep(1 / rate)
    print("all started; holding", hold, "s", flush=True)
    await asyncio.sleep(hold)
    stop.set()
    await asyncio.gather(*tasks, return_exceptions=True)
    rep.cancel()
    print("done", state, flush=True)
asyncio.run(main())
