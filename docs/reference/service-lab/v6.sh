#!/bin/bash
# V6: Meridian and Claude Code (from v6-install.sh) in the lab's namespaces.
# No network, no account: Meridian is not logged in.
cd "$(dirname "$0")"; export LAB_NAME=svclab-v6lab; C=${CLAUDAM_SVC_LAB:-$HOME/Library/Caches/claudam-svc-lab}
SVC_PORTS=3456,3459,3470,7892 sh run.sh up >/dev/null; sh run.sh caddy services.caddy
docker exec $LAB_NAME sh -c 'cp -r /run/lab/certs /tmp/; ip netns exec ext sleep 1000 >/dev/null 2>&1 & echo $! >/tmp/ext.pid; ip netns exec work sleep 1000 >/dev/null 2>&1 & echo $! >/tmp/work.pid; ip netns exec ext /bin/caddy run --config /lab/conf/edge.caddy --adapter caddyfile >/run/lab/edge.log 2>&1 &'
sleep 1; docker cp $LAB_NAME:/run/lab/certs/origin-ca.crt $C/v6/origin-ca.crt >/dev/null 2>&1
E=$(docker exec $LAB_NAME cat /tmp/ext.pid) W=$(docker exec $LAB_NAME cat /tmp/work.pid)
node() { ns=$1; shift; docker run --rm --name $LAB_NAME-$ns$RANDOM --privileged --network container:$LAB_NAME --pid container:$LAB_NAME -v svclab-v6:/opt/v6:ro -v "$C/v6/origin-ca.crt:/ca.crt:ro" -v "$C/v6/machine-id:/etc/machine-id:ro" \
	-e PATH=/opt/v6/bin:/usr/local/bin:/usr/bin:/bin -e NODE_EXTRA_CA_CERTS=/ca.crt -e HOME=/tmp "${ENVS[@]}" node:22-bookworm-slim nsenter -t $ns -n "$@"; }
ENVS=(-e MERIDIAN_HOST=0.0.0.0 -e MERIDIAN_PORT=3470 -e MERIDIAN_API_KEY=labkey); node $W meridian >/tmp/meridian.log 2>&1 &
for i in $(seq 40); do docker exec $LAB_NAME ip netns exec work nc -z 10.210.0.2 3470 && break; sleep 0.5; done
c() { docker exec $LAB_NAME ip netns exec ext curl -s -m 8 --resolve "*:443:198.51.100.10" --cacert /run/lab/certs/origin-ca.crt "$@"; }
echo "--- 7892, the gateway's own port, as a service: $(c -o /dev/null -w '%{http_code}' https://ab3xq97892.claudam.example/echo)"
echo "--- Meridian on 0.0.0.0 with MERIDIAN_API_KEY, through the URL: no key / wrong key / x-api-key / Bearer"
U=https://ab3xq93470.claudam.example
# Every route Meridian's own code registers (v6-routes.txt), and one it does not have.
{ sed '/^----/,$d' "$C/v6/routes.txt" | grep -v '^use '; echo "get /nosuchpath"; } | sort -u >/tmp/routes
docker cp /tmp/routes $LAB_NAME:/tmp/routes >/dev/null 2>&1
docker exec -i $LAB_NAME bash -s <<'IN'
c() { ip netns exec ext curl -s -m 6 --resolve "*:443:198.51.100.10" --cacert /run/lab/certs/origin-ca.crt -o /dev/null -w '%{http_code}' -H 'content-type: application/json' "$@"; }
while read -r m p; do
	M=${m^^}; [ $M = ALL ] && M=GET; q=$(echo "$p" | sed -E 's/:[a-zA-Z]+/x/g; s/\*/x/g'); d=(); [ $M = GET ] || d=(-d '{}')
	r=""; for h in "X-None: 1" "x-api-key: wrong" "x-api-key: labkey" "Authorization: Bearer labkey"; do r="$r $(c -X $M -H "$h" "${d[@]}" "https://ab3xq93470.claudam.example$q")"; done
	printf '%-52s%s\n' "$M $p" "$r"
done </tmp/routes
IN
echo "--- without a key: what /health and / say"; c $U/health | cut -c1-400; echo; c $U/ | tr -d '\n' | cut -c1-160; echo
docker exec $LAB_NAME sh -c 'grep -q ab3xq93456 /etc/hosts || echo "198.51.100.10 ab3xq93456.claudam.example ab3xq93470.claudam.example" >>/etc/hosts'
cc() { ENVS=(-e ANTHROPIC_BASE_URL=$1 -e ANTHROPIC_AUTH_TOKEN=$2 -e CLAUDE_CODE_MAX_RETRIES=0 -e DISABLE_TELEMETRY=1 -e CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1); timeout 40 docker run --rm --privileged --network container:$LAB_NAME --pid container:$LAB_NAME -v svclab-v6:/opt/v6:ro -v "$C/v6/origin-ca.crt:/ca.crt:ro" -v "$C/v6/hosts:/etc/hosts:ro" -e PATH=/opt/v6/bin:/usr/local/bin:/usr/bin:/bin -e NODE_EXTRA_CA_CERTS=/ca.crt -e HOME=/tmp "${ENVS[@]}" node:22-bookworm-slim nsenter -t $E -n claude -p "ping" </dev/null 2>&1 | tail -3 | cut -c1-300; }
printf '127.0.0.1 localhost\n198.51.100.10 ab3xq93456.claudam.example ab3xq93470.claudam.example\n' >"$C/v6/hosts"
cc https://ab3xq93456.claudam.example labkey >/tmp/cc1 & a=$!; cc https://ab3xq93456.claudam.example wrong >/tmp/cc2 & b=$!; cc $U labkey >/tmp/cc3 & d=$!; wait $a; wait $b; wait $d
echo "--- Claude Code -> the Messages stand-in, right token: $(cat /tmp/cc1)"
echo "--- wrong token: $(cat /tmp/cc2)"
echo "--- Claude Code -> Meridian (not logged in): $(cat /tmp/cc3)"
docker exec $LAB_NAME grep messages: /run/lab/services.log | cut -d' ' -f3- | sort | uniq -c
echo "--- Meridian's log"; head -20 /tmp/meridian.log | cut -c1-200
docker rm -f $LAB_NAME >/dev/null
