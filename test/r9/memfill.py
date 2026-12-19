#!/usr/bin/env python3
# R9: fill N MiB of the work VM's memory with random bytes (KSM cannot
# merge them) and hold it. Usage: python3 memfill.py 3200 900
import os, sys, time
mib, hold = int(sys.argv[1]), int(sys.argv[2])
b = bytearray()
for _ in range(mib // 64):
    b += os.urandom(64 << 20)
print(f"holding {len(b) >> 20} MiB for {hold} s", flush=True)
time.sleep(hold)
