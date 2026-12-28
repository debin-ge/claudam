set -eu
port=@SERVICE_PORT@
npm install -g @rynfar/meridian @anthropic-ai/claude-code \
  --allow-scripts=@rynfar/meridian,@anthropic-ai/claude-code
meridian --version
claude --version
# A service of the work VM: it starts at boot and again when it exits. It
# runs as root, so it uses the account logged in to in root's terminal. It
# has no key of its own: the platform checks the keys in front of it.
cat >/etc/systemd/system/meridian.service <<EOF
[Unit]
Description=Meridian
Wants=network-online.target
After=network-online.target
StartLimitIntervalSec=0

[Service]
Environment=HOME=/root
Environment=PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
Environment=MERIDIAN_HOST=0.0.0.0
Environment=MERIDIAN_PORT=$port
WorkingDirectory=/root
ExecStart=/usr/local/bin/meridian
Restart=always
RestartSec=5

[Install]
WantedBy=multi-user.target
EOF
# The meridian command asks the same port in a login shell.
echo "export MERIDIAN_PORT=$port" >/etc/profile.d/meridian.sh
systemctl daemon-reload
systemctl enable meridian.service
systemctl restart meridian.service
i=0
until [ "$(curl -s -o /dev/null -w '%{http_code}' "http://127.0.0.1:$port/livez")" = 200 ]; do
	i=$((i + 1))
	if [ "$i" -ge 30 ]; then
		journalctl -u meridian.service -n 20 --no-pager
		echo "meridian did not come up"
		exit 1
	fi
	sleep 1
done
echo "meridian came up on port $port after ${i}s"
# The download cache is not needed once both packages are in place.
npm cache clean --force
