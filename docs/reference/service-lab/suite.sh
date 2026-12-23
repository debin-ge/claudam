#!/bin/sh
# The functional checks for one service site, on a lab that is up.
cd "$(dirname "$0")"
sh run.sh caddy "$1"
sh run.sh sh 'i=0; until curl -sk --max-time 2 --resolve claudam.example:443:203.0.113.121 https://claudam.example/ | grep -q admin; do i=$((i+1)); [ $i -gt 40 ] && break; sleep 0.25; done; echo | openssl s_client -connect 203.0.113.121:443 -servername claudam.example 2>/dev/null | openssl x509 -noout -issuer -ext subjectAltName; curl -sk --resolve claudam.example:443:203.0.113.121 https://claudam.example/api/x; echo'
shift
for g in "$@"; do echo "### $g"; timeout 80 sh run.sh ext check /run/lab/certs "$g" || true; done
