#!/bin/bash
# Opening and closing ports while a WebSocket and a download are running.
cd "$(dirname "$0")"; export LAB_NAME=svclab-oc
SVC_PORTS=3456 sh run.sh up >/dev/null; sh run.sh caddy services.caddy
docker exec $LAB_NAME ip netns exec ext /bin/servicelab hold -certs /run/lab/certs -d 14s -every 500ms >/tmp/oc 2>&1 & h=$!
sleep 3; a() { docker exec $LAB_NAME ip netns exec ext curl -s -o /dev/null -w "%{http_code} %header{x-claudam-error}\n" -m 8 --resolve "*:443:203.0.113.121" --interface 198.51.100.10 --cacert /run/lab/certs/origin-ca.crt --cert /run/lab/certs/origin-pull.crt --key /run/lab/certs/origin-pull.key "https://ab3xq9$1.claudam.example/echo"; }
echo "3459 before it is opened on the gateway: $(a 3459)"
SVC_PORTS=3456,3459,40000 sh run.sh gateway; sleep 0.5; echo "3459 after: $(a 3459), 40000: $(a 40000)"
SVC_PORTS=3456 sh run.sh gateway; sleep 0.5; echo "3459 closed again: $(a 3459)"
wait $h; echo "streams of 3456 open all along:"; cat /tmp/oc; docker rm -f $LAB_NAME >/dev/null
