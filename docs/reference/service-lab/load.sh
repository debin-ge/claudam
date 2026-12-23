#!/bin/bash
# V8, inside a lab container. Prints for each load what came back, the CPU time
# and the resident memory of Caddy, sing-box and the route stand-in, and the
# gateway's refusals. load.sh <case>...
pid() { case $1 in caddy) cat /run/lab/caddy.pid ;; singbox) cat /run/lab/sing-box.pid ;; route) cat /run/lab/route.pid ;; esac; }
cpu() { awk '{print $14+$15}' /proc/$(pid $1)/stat; }
rss() { awk '/VmRSS/{printf "%.0f", $2/1024}' /proc/$(pid $1)/status; }
drops() { ip netns exec gw nft list chain inet claudam-gw input | awk '/tcp dport (\{|7892)/ && /counter/ {for(i=1;i<=NF;i++) if($i=="packets" && $(i-1)=="counter") printf "%s ", $(i+1)}'; }
load() { ip netns exec ext /bin/servicelab load -certs /run/lab/certs "$@"; }
one() {
	name=$1; shift; c0=$(cpu caddy) s0=$(cpu singbox) r0=$(cpu route) d0=$(drops)
	echo "--- $name"; "$@"
	[ -d /proc/$(pid caddy) ] || { echo "    CADDY IS GONE: $(grep -E 'oom_kill ' /sys/fs/cgroup/caddy/memory.events)"; return; }
	echo "    CPU s (1/100): caddy $(( $(cpu caddy)-c0 )) sing-box $(( $(cpu singbox)-s0 )) route $(( $(cpu route)-r0 )); RSS MiB: caddy $(rss caddy) sing-box $(rss singbox); refused by count/rate: before $d0 after $(drops)"
}
held() { # n streams of each kind for 14 s, memory read while they are open
	ip netns exec ext /bin/servicelab hold -certs /run/lab/certs -d 14s -n "$1" -every 100ms $2 >/tmp/h 2>&1 & h=$!
	sleep 11; echo "    while open: RSS MiB caddy $(rss caddy) sing-box $(rss singbox); peak caddy $(awk '/VmHWM/{printf "%.0f",$2/1024}' /proc/$(pid caddy)/status)"
	wait $h; tail -1 /tmp/h; grep ' false ' /tmp/h | cut -d' ' -f3- | sort | uniq -c | head -4
}
for c in "$@"; do case $c in
idle) echo "idle: caddy $(rss caddy) MiB, sing-box $(rss singbox) MiB" ;;
r300) one "300/s, 50 in flight, HTTP/1.1" load -c 50 -rate 300 -d 10s ;;
r300h2) one "300/s, 50 in flight, HTTP/2" load -c 50 -rate 300 -d 10s -h2 ;;
slow) one "300/s of requests that take 300 ms, 100 in flight" load -c 100 -rate 300 -d 10s -path '/slow?d=300ms' ;;
max) one "as fast as possible, 32 in flight" load -c 32 -rate 0 -d 8s ;;
max200) one "as fast as possible, 200 in flight" load -c 200 -rate 0 -d 8s ;;
max1000) one "as fast as possible, 1000 in flight" load -c 1000 -rate 0 -d 8s ;;
mid) one "as fast as possible, 200 in flight, 5 ms each" load -c 200 -rate 0 -d 6s -path '/slow?d=5ms' ;;
mid50) one "as fast as possible, 200 in flight, 50 ms each" load -c 200 -rate 0 -d 6s -path '/slow?d=50ms' ;;
two) one "port 3456 with 200 in flight" load -c 200 -rate 0 -d 4s
	sleep "${GAP:-1}"; echo "    connections counted: $(ip netns exec gw conntrack -L -p tcp -d 10.200.1.17 2>/dev/null | grep -c ESTAB)"
	one "then port 3459 with 150 in flight, 300 ms each" load -c 150 -rate 400 -d 5s -port 3459 -path '/slow?d=300ms' ;;
burst) one "600/s of requests that take 300 ms, 240 in flight" load -c 240 -rate 600 -d 6s -path '/slow?d=300ms' ;;
h330) one "330 of each kind = 990 streams" held 330 ;;
h330h2) one "330 of each kind, SSE over HTTP/2" held 330 -h2 ;;
h1600) one "1600 of each kind = 4800 streams" held 1600 ;;
h800h2) one "800 of each kind, SSE over HTTP/2" held 800 -h2 ;;
h800) one "800 of each kind = 2400 streams" held 800 ;;
h20) one "20 of each kind = 60 streams" held 20 ;;
h80) one "80 of each kind = 240 streams" held 80 ;;
h80h2) one "80 of each kind, SSE over HTTP/2" held 80 -h2 ;;
limit) one "300 WebSockets to one port" ip netns exec ext /bin/servicelab check /run/lab/certs limits ;;
esac; done
