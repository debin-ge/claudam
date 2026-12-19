#!/bin/sh
# Run the A10 lab in a throwaway privileged Debian trixie container.
# Usage: run-a10.sh [main|nozone]   (output on stdout)
set -eu
here=$(cd "$(dirname "$0")" && pwd)
exec docker run --rm --privileged -v "$here:/lab:ro" debian:trixie sh -c '
	set -e
	apt-get -qq update >/dev/null
	DEBIAN_FRONTEND=noninteractive apt-get -qq install -y --no-install-recommends \
		iptables iproute2 conntrack openssh-server openssh-client procps >/dev/null 2>&1
	mkdir -p /root/.ssh && chmod 700 /root/.ssh
	sh /lab/a10.sh "$1"
' sh "${1:-main}"
