#!/bin/bash
# M13-04: opening and closing ports with the real claudam-gw while streams of
# 3456 are open; what a closed port does to its own streams; 7892 taken.
cd "$(dirname "$0")"; export LAB_NAME=${LAB_NAME:-svclab-real}
sh run.sh up >/dev/null; sh run.sh sh "kill \$(cat /run/lab/sing-box.pid); rm -f /run/lab/sing-box.pid"
g() { echo "== apply [$1]"; docker exec $LAB_NAME sh /lab/gateway-real.sh "$1"; }
a() { docker exec $LAB_NAME ip netns exec ext curl -s -o /dev/null -w "%{http_code} %header{x-claudam-error}" -m 8 --resolve "*:443:203.0.113.121" --interface 198.51.100.10 --cacert /run/lab/certs/origin-ca.crt --cert /run/lab/certs/origin-pull.crt --key /run/lab/certs/origin-pull.key "https://ab3xq9$1.claudam.example/echo"; }
g ""; g 3456
sh run.sh caddy services.caddy; sleep 1
docker exec $LAB_NAME ip netns exec ext /bin/servicelab hold -certs /run/lab/certs -d 24s -every 500ms >/tmp/ocr 2>&1 & h=$!
sleep 2; echo "3456: $(a 3456)  3459 not open: $(a 3459)"
g 3456,3459,40000; echo "3459: $(a 3459)  40000: $(a 40000)"
g 3456,3459,40000
wait $h; echo "== streams of 3456, open while ports were added:"; cat /tmp/ocr
docker exec $LAB_NAME ip netns exec ext /bin/servicelab hold -certs /run/lab/certs -d 30s -every 500ms >/tmp/ocr2 2>&1 & h=$!
sleep 2; g 3459,40000; echo "3456 closed: $(a 3456)  3459: $(a 3459)"
wait $h; echo "== streams of 3456 after it was closed (they must break):"; cat /tmp/ocr2
echo "== only the host reaches a port:"
docker exec $LAB_NAME sh -c 'ip addr add 10.200.1.18/24 dev gwout; for s in 10.200.1.1 10.200.1.18; do for p in 3459 7892 9000; do printf "%s -> %s: " $s $p; curl -s -o /dev/null -m 2 -w "%{http_code} %{errormsg}\n" --interface $s http://10.200.1.17:$p/echo; done; done; ip addr del 10.200.1.18/24 dev gwout
printf "work VM -> 10.200.1.17:3459: "; ip netns exec work curl -s -o /dev/null -m 2 -w "%{http_code} %{errormsg}\n" http://10.200.1.17:3459/echo'
g ""
echo "== 7892 taken by another program:"
docker exec -d $LAB_NAME ip netns exec gw python3 -I -c 'import socket,time; s=socket.create_server(("10.200.1.17",7892)); time.sleep(120)'
sleep 1; g 3456
docker rm -f $LAB_NAME >/dev/null
