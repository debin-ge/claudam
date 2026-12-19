#!/bin/sh
# R9: one 4K random write run of 240 s; prints mean IOPS per 30 s so the
# end of the burst (about 120 s, 07 §2.14) shows.
set -e
command -v fio >/dev/null || { apt-get update -qq && apt-get install -y -qq fio >/dev/null; }
cd /root
fio --name=layout --filename=/root/fio.dat --size=4G --rw=write --bs=1M --direct=1 --create_only=1 >/dev/null
sleep 150
rm -f long_*.log
fio --name=long --filename=/root/fio.dat --size=4G --rw=randwrite --bs=4k --iodepth=32 --ioengine=libaio \
    --direct=1 --runtime=240 --time_based --log_avg_msec=1000 --write_iops_log=long >/dev/null
python3 - <<'PY'
rows = [(int(l.split(",")[0]), int(l.split(",")[1])) for l in open("long_iops.1.log")]
for lo in range(0, 240, 30):
    v = [x for t, x in rows if lo * 1000 < t <= (lo + 30) * 1000]
    print(f"{lo:3d}-{lo+30:3d} s: {sum(v)/max(len(v),1):.0f} IOPS", flush=True)
PY
rm -f /root/fio.dat
