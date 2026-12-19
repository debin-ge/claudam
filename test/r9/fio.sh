#!/bin/sh
# R9: disk load in a work VM. Three 120 s jobs (4k random write, 4k random
# read, 1M sequential write), 90 s apart so each starts with a full burst
# allowance; prints mean IOPS and MB/s for seconds 5-55 (burst) and
# 70-115 (sustained) and the p99 latency.
set -e
command -v fio >/dev/null || { apt-get update -qq && apt-get install -y -qq fio >/dev/null; }
cd /root
fio --name=layout --filename=/root/fio.dat --size=4G --rw=write --bs=1M --direct=1 --create_only=1 >/dev/null
sleep 90
for rw in randwrite randread write; do
  bs=4k; [ "$rw" = write ] && bs=1M
  rm -f "$rw"_*.log
  fio --name="$rw" --filename=/root/fio.dat --size=4G --rw="$rw" --bs="$bs" --iodepth=32 --ioengine=libaio \
      --direct=1 --runtime=120 --time_based --log_avg_msec=1000 --write_iops_log="$rw" --write_bw_log="$rw" \
      --output-format=json --output="$rw.json" >/dev/null
  python3 - "$rw" <<'PY'
import json, sys
rw = sys.argv[1]
def mean(path, lo, hi):
    v = [int(l.split(",")[1]) for l in open(path) if lo*1000 <= int(l.split(",")[0]) <= hi*1000]
    return sum(v) / max(len(v), 1)
d = "read" if rw == "randread" else "write"
j = json.load(open(rw + ".json"))["jobs"][0][d]
p99 = j["clat_ns"]["percentile"]["99.000000"] / 1e6
iops, bw = rw + "_iops.1.log", rw + "_bw.1.log"
print(f"{rw}: burst {mean(iops,5,55):.0f} IOPS {mean(bw,5,55)/1024:.0f} MiB/s; "
      f"sustained {mean(iops,70,115):.0f} IOPS {mean(bw,70,115)/1024:.0f} MiB/s; p99 {p99:.2f} ms", flush=True)
PY
  sleep 90
done
rm -f /root/fio.dat
