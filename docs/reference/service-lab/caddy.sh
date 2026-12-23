#!/bin/sh
# (Re)starts Caddy the way claudam-web runs it: deploy/host/Caddyfile with the
# one import line M13 adds. $1: the service site to import, "" for none.
set -eu
[ -f /run/lab/caddy.pid ] && { kill "$(cat /run/lab/caddy.pid)" 2>/dev/null || true; i=0; while kill -0 "$(cat /run/lab/caddy.pid)" 2>/dev/null && [ $i -lt 100 ]; do i=$((i+1)); sleep 0.1; done; }
rm -f /etc/claudam-web/*.caddy
[ -z "${1:-}" ] || echo "import /lab/conf/$1" >/etc/claudam-web/services.caddy
mkdir -p /run/lab/host /run/lab/web; echo "<h1>admin</h1>" >/run/lab/web/index.html
cp /site.caddy /run/lab/host/site.caddy
sed -e 's#^import site.caddy#import site.caddy\nimport /etc/claudam-web/*.caddy#' -e 's#/opt/claudam/current/web#/run/lab/web#' /hostfiles/Caddyfile >/run/lab/host/Caddyfile
# LOG=default leaves Caddy's own log as it is today; anything else adds the
# filter M13 needs: request headers and URIs stay out of it.
[ "${LOG:-filter}" = default ] || awk '{print} /^\tpersist_config off/ {print "\tlog default {\n\t\tformat filter {\n\t\t\twrap json\n\t\t\trequest>headers delete\n\t\t\trequest>uri delete\n\t\t}\n\t}"}' /run/lab/host/Caddyfile >/run/lab/host/C && [ ! -s /run/lab/host/C ] || mv /run/lab/host/C /run/lab/host/Caddyfile
[ -z "${AUTO_HTTPS:-}" ] || sed -i "s/auto_https .*/auto_https $AUTO_HTTPS/" /run/lab/host/Caddyfile
export CLAUDAM_PUBLIC_HOSTS=claudam.example CLAUDAM_ACME_CA=https://localhost:14000/dir SSL_CERT_FILE=/dl/pebble/test/certs/pebble.minica.pem \
	XDG_DATA_HOME=/var/lib/claudam-web XDG_CONFIG_HOME=/var/lib/claudam-web HOME=/var/lib/claudam-web
[ -z "${1:-}" ] || export CLAUDAM_SERVICE_DOMAIN=claudam.example
/bin/caddy validate --config /run/lab/host/Caddyfile --adapter caddyfile >/run/lab/validate.log 2>&1 || { echo "validate failed"; tail -3 /run/lab/validate.log; exit 1; }
# MEM: run it in a memory cgroup of its own, as MemoryMax does on the host.
if [ -n "${MEM:-}" ]; then
	G=/sys/fs/cgroup
	if [ ! -d $G/rest ]; then mkdir $G/rest; for p in $(cat $G/cgroup.procs); do echo $p >$G/rest/cgroup.procs 2>/dev/null || true; done; echo +memory >$G/cgroup.subtree_control; fi
	mkdir -p $G/caddy; echo "$MEM" >$G/caddy/memory.max; echo 0 >$G/caddy/memory.swap.max
fi
sh -c '[ -z "${MEM:-}" ] || echo $$ >/sys/fs/cgroup/caddy/cgroup.procs; exec /bin/caddy run --config /run/lab/host/Caddyfile --adapter caddyfile' >>/run/lab/caddy.log 2>&1 &
echo $! >/run/lab/caddy.pid
i=0; until nc -z 127.0.0.1 443; do i=$((i+1)); [ $i -gt 50 ] && { tail -5 /run/lab/caddy.log; exit 1; }; sleep 0.1; done
