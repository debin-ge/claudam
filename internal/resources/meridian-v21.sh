set -eu
# claudam:meridian-key-v1
port=@SERVICE_PORT@
host=10.210.0.2
test -s /etc/meridian/instance.key
if ! command -v nft >/dev/null; then
  apt-get update -qq
  apt-get install -y --no-install-recommends nftables
fi
npm install -g @rynfar/meridian@1.101.0 @anthropic-ai/claude-code \
  --allow-scripts=@rynfar/meridian,@anthropic-ai/claude-code
meridian --version
claude --version
cat >/etc/meridian/guard <<'GUARD'
#!/bin/sh
set -eu
test "$(cat /proc/sys/net/ipv4/ip_unprivileged_port_start)" -gt 999
dev=$(ip -4 route get 10.210.0.1 | awk 'NR==1 {for(i=1;i<NF;i++) if($i=="dev") print $(i+1)}')
case "$dev" in ""|*[!A-Za-z0-9_.-]*) exit 1;; esac
# Replace only our table, in a single nft transaction.
nft -f - <<EOF
add table inet meridian_guard
flush table inet meridian_guard
add chain inet meridian_guard ingress { type filter hook input priority -5; policy accept; }
add rule inet meridian_guard ingress ip daddr 10.210.0.2 tcp dport $ORIGIN_PORT iifname "$dev" ip saddr 10.210.0.1 accept
add rule inet meridian_guard ingress ip daddr 10.210.0.2 tcp dport $ORIGIN_PORT iifname "lo" ip saddr 10.210.0.2 accept
add rule inet meridian_guard ingress ip daddr 10.210.0.2 tcp dport $ORIGIN_PORT drop
add rule inet meridian_guard ingress ip daddr 127.0.0.1 tcp dport 999 iifname != "lo" drop
add chain inet meridian_guard localout { type filter hook output priority -5; policy accept; }
add rule inet meridian_guard localout ip daddr 10.210.0.2 tcp dport $ORIGIN_PORT meta skuid != 0 drop
add rule inet meridian_guard localout ip daddr 127.0.0.1 tcp dport 999 meta skuid != 0 drop
EOF
GUARD
cat >/etc/meridian/start <<'START'
#!/bin/sh
set -eu
file=/etc/meridian/instance.key
test "$(stat -c '%u:%a:%s' "$file")" = 0:600:65
IFS= read -r MERIDIAN_API_KEY <"$file"
test "${#MERIDIAN_API_KEY}" = 64
case "$MERIDIAN_API_KEY" in ""|*[!0-9a-f]*) exit 1;; esac
export MERIDIAN_API_KEY
exec /usr/local/bin/meridian
START
cat >/etc/meridian/tls.cjs <<'BRIDGE'
'use strict';
const fs = require('node:fs'), net = require('node:net'), tls = require('node:tls');
const dir = '/etc/meridian/';
const priv = fs.statSync(dir+'tls.key');
if (priv.uid !== 0 || (priv.mode & 0o777) !== 0o600 || process.env.LISTEN_FDS !== '1')
  throw Error('invalid origin credentials or activation');
tls.createServer({
  key: fs.readFileSync(dir+'tls.key'), cert: fs.readFileSync(dir+'tls.crt'),
  minVersion: 'TLSv1.3', handshakeTimeout: 5000,
}, remote => {
  if (!(Number(fs.readFileSync('/proc/sys/net/ipv4/ip_unprivileged_port_start','utf8')) > 999)) {
    remote.destroy();
    return;
  }
  const local = net.connect(999, '127.0.0.1');
  remote.on('error', () => local.destroy());
  local.on('error', () => remote.destroy());
  remote.on('close', () => local.destroy());
  local.on('close', () => remote.end());
  remote.pipe(local).pipe(remote);
}).listen({fd: 3});
BRIDGE
chmod 700 /etc/meridian/guard /etc/meridian/start
cat >/etc/systemd/system/meridian-tls.socket <<EOF
[Unit]
Description=Meridian private TLS listener
[Socket]
ListenStream=$host:$port
FreeBind=yes
EOF
cat >/etc/systemd/system/meridian-tls.service <<'EOF'
[Unit]
Description=Meridian TLS transport
Requires=meridian.service
After=meridian.service
[Service]
ExecStart=/usr/local/bin/node /etc/meridian/tls.cjs
LimitCORE=0
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
EOF
cat >/etc/systemd/system/meridian.service <<EOF
[Unit]
Description=Meridian
Wants=network-online.target
Requires=meridian-tls.socket
After=network-online.target nftables.service meridian-tls.socket
StartLimitIntervalSec=0

[Service]
Environment=HOME=/root
Environment=PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
Environment=MERIDIAN_HOST=127.0.0.1
Environment=MERIDIAN_PORT=999
Environment=ORIGIN_PORT=$port
WorkingDirectory=/root
ExecStartPre=/etc/meridian/guard
ExecStart=/etc/meridian/start
Restart=always
RestartSec=5
LimitCORE=0

[Install]
WantedBy=multi-user.target
EOF
echo "export MERIDIAN_HOST=127.0.0.1 MERIDIAN_PORT=999" >/etc/profile.d/meridian.sh
systemctl daemon-reload
systemctl enable meridian.service
systemctl restart meridian.service
name=$(cat /etc/meridian/server.name)
url="https://$name:$port/profiles/list"
probe() {
  curl -q --cacert /etc/meridian/ca.crt --resolve "$name:$port:$host" --noproxy '*' --max-time 3 -s -o /dev/null -w '%{http_code}' "$@" "$url"
}
i=0
until [ "$(probe)" = 401 ]; do
  i=$((i + 1))
  if [ "$i" -ge 30 ]; then echo "Meridian authentication check failed"; exit 1; fi
  sleep 1
done
test "$(probe -H 'x-api-key: invalid')" = 401
# Supply the header on stdin, never in the process list or the log.
test "$(sed 's/^/x-api-key: /' /etc/meridian/instance.key | probe -H @-)" = 200
npm cache clean --force
