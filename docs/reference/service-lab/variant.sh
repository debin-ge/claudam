#!/bin/bash
# variant.sh <name> <cases>: its own lab, Caddy in 256 MiB, knobs from the
# environment (MEM, IDLE, KEEP, MAXC, CT_MAX, NEW_RATE, OVER).
export LAB_NAME=svclab-$1 ROUTE_QUIET=1 MEM=${MEM:-256M}; shift
sh run.sh up >/dev/null; sh run.sh gateway; sh run.sh caddy services.caddy
echo "MEM=$MEM IDLE=${IDLE:-4s} KEEP=${KEEP:-128} MAXC=${MAXC:-0} CT_MAX=${CT_MAX:-256} NEW_RATE=${NEW_RATE:-500} OVER=${OVER:-reject with tcp reset}"
docker exec -e GAP "$LAB_NAME" bash /lab/load.sh "$@"; docker rm -f "$LAB_NAME" >/dev/null
