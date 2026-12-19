#!/bin/bash
# R9: read-only snapshot of the host (paste into the node shell). Reads
# /proc, /sys, /run and `qm config`; changes nothing.
echo "== $(date -u +%FT%TZ)"
grep -E '^(MemTotal|MemFree|MemAvailable|Buffers|Cached|AnonPages|Shmem|SwapTotal|SwapFree):' /proc/meminfo
echo "ksm_pages_sharing $(cat /sys/kernel/mm/ksm/pages_sharing)"
echo "loadavg $(cat /proc/loadavg)"
for r in cpu memory io; do echo "psi_$r $(head -1 /proc/pressure/$r)"; done
a=($(head -1 /proc/stat)); sleep 10; b=($(head -1 /proc/stat))
busy=0; tot=0
for i in 1 2 3 4 5 6 7 8; do d=$(( ${b[$i]} - ${a[$i]} )); tot=$((tot+d)); [ $i -ne 4 ] && [ $i -ne 5 ] && busy=$((busy+d)); done
echo "cpu_busy_10s $((100*busy/tot))%"
# Per VM: RSS of the guest RAM mapping and of everything else in QEMU.
for f in /run/qemu-server/*.pid; do
  id=$(basename "$f" .pid); pid=$(cat "$f")
  mem=$(qm config "$id" | awk '/^memory:/{print $2}')
  awk -v id="$id" -v want=$((mem*1024)) '
    /^Size:/{s=$2} /^Rss:/{ if (s==want) g+=$2; else o+=$2 }
    END{ printf "vm %s mem_MiB=%d guest_rss_MiB=%d qemu_other_rss_MiB=%d\n", id, want/1024, g/1024, o/1024 }' "/proc/$pid/smaps"
done
