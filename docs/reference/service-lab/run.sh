#!/bin/sh
# On the development Mac. run.sh up | caddy <site> | sh <commands> | ext <servicelab args> | down
set -eu
C=${CLAUDAM_SVC_LAB:-$HOME/Library/Caches/claudam-svc-lab}; HERE=$(cd "$(dirname "$0")" && pwd); ROOT=$(cd "$HERE/../../.." && pwd); N=${LAB_NAME:-claudam-svclab}
case $1 in
up)
	docker rm -f "$N" >/dev/null 2>&1 || true
	docker run -d --init --network none --name "$N" --privileged -e SVC_PORTS -e CT_MAX -e NEW_RATE -e MODE -e ROUTE_QUIET \
		-v "$HERE:/lab:ro" -v "$C/dl:/dl:ro" -v "$C/servicelab:/bin/servicelab:ro" -v "$C/caddy:/bin/caddy:ro" -v "$C/claudam-gw:/bin/claudam-gw:ro" -v "$C/sing-box:/bin/sing-box:ro" \
		-v "$ROOT/cmd/claudam-gw/testdata:/gwtestdata:ro" -v "$ROOT/deploy/host:/hostfiles:ro" -v "$ROOT/web/admin/site.caddy:/site.caddy:ro" \
		claudam-svclab sleep infinity >/dev/null
	docker exec "$N" sh /lab/up.sh ;;
caddy) docker exec -e LOG -e AUTO_HTTPS -e MEM -e KEEP -e MAXC -e IDLE "$N" sh /lab/caddy.sh "${2:-}" ;;
gateway) docker exec -e SVC_PORTS -e CT_MAX -e NEW_RATE -e MODE -e OVER "$N" sh /lab/gateway.sh ;;
sh) shift; docker exec "$N" sh -c "$*" ;;
ext) shift; docker exec "$N" ip netns exec ext /bin/servicelab "$@" ;;
down) docker rm -f "$N" ;;
esac
