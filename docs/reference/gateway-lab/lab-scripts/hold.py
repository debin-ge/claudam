import asyncio
N = 0
async def h(r, w):
    global N
    N += 1
    try:
        req = await asyncio.wait_for(r.readuntil(b"\r\n\r\n"), 30)
        w.write(b"HTTP/1.1 200 OK\r\nContent-Type: application/octet-stream\r\nTransfer-Encoding: chunked\r\n\r\n")
        blast = b"/blast" in req.split(b"\r\n")[0]
        while True:
            if blast:
                w.write(b"10000\r\n" + b"x" * 65536 + b"\r\n"); await w.drain()
            else:
                w.write(b"400\r\n" + b"x" * 1024 + b"\r\n"); await w.drain(); await asyncio.sleep(2)
    except Exception:
        pass
    finally:
        N -= 1
        try: w.close()
        except Exception: pass
async def stat():
    while True:
        await asyncio.sleep(5); print("open", N, flush=True)
async def main():
    s = await asyncio.start_server(h, "127.0.0.1", 39000, backlog=4096)
    asyncio.create_task(stat())
    async with s: await s.serve_forever()
asyncio.run(main())
