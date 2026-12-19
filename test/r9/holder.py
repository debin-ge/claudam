#!/usr/bin/env python3
# R9: run on your own server. Accepts TCP connections and sends each one
# 1 KB every 2 s (the sandbox method, 07 §4.2). Usage: python3 holder.py 9000
import asyncio, resource, sys, time
soft, hard = resource.getrlimit(resource.RLIMIT_NOFILE)
resource.setrlimit(resource.RLIMIT_NOFILE, (hard, hard))
conns = set()
async def handle(r, w):
    conns.add(w)
    try:
        while await r.read(4096):
            pass
    except Exception:
        pass
    conns.discard(w)
    w.close()
async def feed():
    chunk = b"x" * 1024
    while True:
        await asyncio.sleep(2)
        for w in list(conns):
            try:
                w.write(chunk)
            except Exception:
                conns.discard(w)
async def report():
    while True:
        await asyncio.sleep(10)
        print(time.strftime("%H:%M:%S", time.gmtime()), "open", len(conns), flush=True)
async def main():
    srv = await asyncio.start_server(handle, "0.0.0.0", int(sys.argv[1]), backlog=4096)
    print(f"listening on {sys.argv[1]}, nofile {hard}", flush=True)
    await asyncio.gather(srv.serve_forever(), feed(), report())
asyncio.run(main())
