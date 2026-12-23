#!/bin/sh
# The rest of V1, on a lab that is up with services.caddy: claudam-control not
# answering, what Caddy logs, an origin certificate that names the apex, a
# missing variable.
cd "$(dirname "$0")"
s() { sh run.sh sh "$*"; }
ask() { sh run.sh ext check /run/lab/certs unavailable "$1" || true; }
sh run.sh caddy "${1:-services.caddy}"
s 'curl -s -XPOST "http://127.0.0.1:7080/lab/mode?m=503"'; ask "claudam-control answers 503"
s 'curl -s -XPOST "http://127.0.0.1:7080/lab/mode?m=500"'; ask "claudam-control answers 500"
s 'kill $(cat /run/lab/route.pid); sleep 0.3'; ask "claudam-control is down"
s 'sh /lab/route.sh; sleep 0.5'
logged() {
	s ': >/run/lab/caddy.log; for p in 3461/v1/x?key=QUERYSECRET 3456/die?key=QUERYSECRET; do port=${p%%/*}; ip netns exec ext curl -s -o /dev/null -w "$p %{http_code}\n" -m 8 --resolve "*:443:203.0.113.121" --interface 198.51.100.10 --cacert /run/lab/certs/origin-ca.crt --cert /run/lab/certs/origin-pull.crt --key /run/lab/certs/origin-pull.key -H "Authorization: Bearer AUTHSECRET" -H "X-Api-Key: APIKEYSECRET" -H "Cookie: s=COOKIESECRET" -H "X-Goog-Api-Key: OTHERSECRET" "https://ab3xq9$port.claudam.example/${p#*/}"; done; echo "$(grep -c . /run/lab/caddy.log) lines"; for w in AUTHSECRET APIKEYSECRET COOKIESECRET OTHERSECRET QUERYSECRET; do echo "$w in the log: $(grep -c $w /run/lab/caddy.log)"; done; head -2 /run/lab/caddy.log | cut -c1-900'
}
echo "--- Caddy's own log as configured today, failed requests that carry credentials"
LOG=default sh run.sh caddy "${1:-services.caddy}"; logged
echo "--- with the filter"
sh run.sh caddy "${1:-services.caddy}"; logged
echo "--- an origin certificate that also names the apex"
s 'cp /run/lab/certs/with-apex.crt /etc/claudam-web/service-origin.crt; cp /run/lab/certs/with-apex.key /etc/claudam-web/service-origin.key; rm -rf /var/lib/claudam-web/*'
sh run.sh caddy "${1:-services.caddy}"; sleep 4
s 'echo | openssl s_client -connect 203.0.113.121:443 -servername claudam.example 2>/dev/null | openssl x509 -noout -issuer -ext subjectAltName; ls /var/lib/claudam-web/caddy/certificates 2>/dev/null || echo "no certificate was requested"'
echo "--- the same certificate, auto_https with ignore_loaded_certs"
s 'rm -rf /var/lib/claudam-web/*'
AUTO_HTTPS="disable_redirects ignore_loaded_certs" sh run.sh caddy "${1:-services.caddy}"; sleep 5
s 'echo | openssl s_client -connect 203.0.113.121:443 -servername claudam.example 2>/dev/null | openssl x509 -noout -issuer; ls /var/lib/claudam-web/caddy/certificates/*; grep -c "\"level\":\"error\"" /run/lab/caddy.log; grep "\"level\":\"error\"" /run/lab/caddy.log | head -2 | cut -c1-300'
echo "--- the site file without CLAUDAM_SERVICE_DOMAIN"
s 'export CLAUDAM_PUBLIC_HOSTS=claudam.example; /bin/caddy validate --config /run/lab/host/Caddyfile --adapter caddyfile 2>&1 | tail -1 | cut -c1-300'
