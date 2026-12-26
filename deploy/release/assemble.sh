#!/bin/sh
# Runs inside the pinned golang image for deploy/release/package.sh: builds
# the binaries from /work/src.tar (extracted inside the container), adds Caddy and the pages, and writes the
# package and SHA256SUMS to /out. The layout is the one /opt/claudam/
# releases/<version>/ has on the host (09 §13.1):
#
#   VERSION
#   bin/claudam-control  bin/caddy
#   agents/<version>/claudam-agent
#   web/                 the web admin's pages
#   portal/              the user portal's
#   host/                Caddyfile, site.caddy, main-closed.caddy,
#                        main-portal.caddy, services.caddy, cloudflare-ips.caddy, the two units, the
#                        PostgreSQL files, control.env (deploy/host/)
set -eu

CADDY_VERSION=2.11.9
# The release assets' sha256, as GitHub lists them for
# caddyserver/caddy v2.11.9; the same version as the web image.
caddy_sha256() {
	case $1 in
	amd64) echo 5b8cb7faf8726a2028ad96a66e54e6e81e8f361bc6175e5d22bbd997cc5177fb ;;
	arm64) echo 5e377cff994fc9362a6fcf695c53f226cfca3a3ef85bd3a3687cf252d6310165 ;;
	*) return 1 ;;
	esac
}

: "${VERSION:?}" "${ARCH:?}" "${SOURCE_DATE_EPOCH:?}"
export CGO_ENABLED=0 GOFLAGS=-buildvcs=false GOCACHE=/cache/go-build
ldflags="-s -w -X claudam/internal/version.Version=$VERSION"

mkdir -p /build
tar -xf /work/src.tar -C /build
cd /build

stage=/stage
rm -rf "$stage"
mkdir -p "$stage/bin" "$stage/agents/$VERSION" "$stage/host/postgresql"

# The agent embeds claudam-gw and claudam-ap (10 M4, M8-03).
make --no-print-directory agent VERSION="$VERSION" GO=go >/dev/null
cp bin/linux-amd64/claudam-agent "$stage/agents/$VERSION/claudam-agent"
GOOS=linux GOARCH="$ARCH" go build -trimpath -tags "${GOTAGS:-}" -ldflags "$ldflags" \
	-o "$stage/bin/claudam-control" ./cmd/claudam-control

# Caddy: the official release, checked against the pinned digest.
want=$(caddy_sha256 "$ARCH")
tgz=/cache/caddy_${CADDY_VERSION}_linux_$ARCH.tar.gz
if [ ! -f "$tgz" ] || ! echo "$want  $tgz" | sha256sum -c --status; then
	curl -fsSL --proto '=https' -o "$tgz.part" \
		"https://github.com/caddyserver/caddy/releases/download/v$CADDY_VERSION/caddy_${CADDY_VERSION}_linux_$ARCH.tar.gz"
	mv "$tgz.part" "$tgz"
fi
if ! echo "$want  $tgz" | sha256sum -c --status; then
	echo "assemble.sh: Caddy $CADDY_VERSION ($ARCH) does not match the pinned sha256" >&2
	rm -f "$tgz"
	exit 1
fi
tar -xzf "$tgz" -C "$stage/bin" caddy

cp -R /work/web "$stage/web"
cp -R /work/portal "$stage/portal"
cp deploy/host/Caddyfile deploy/host/main-closed.caddy deploy/host/main-portal.caddy deploy/host/services.caddy deploy/host/cloudflare-ips.caddy \
	web/site.caddy deploy/host/claudam-control.service \
	deploy/host/claudam-web.service deploy/host/postgresql-memory.conf deploy/host/control.env "$stage/host/"
cp deploy/host/postgresql/claudam.conf deploy/host/postgresql/pg_hba.conf \
	deploy/host/postgresql/pg_ident.conf "$stage/host/postgresql/"
echo "$VERSION" >"$stage/VERSION"

# Same bytes for the same inputs: fixed modes, owners, times and order.
find "$stage" -type d -exec chmod 0755 {} +
find "$stage" -type f -exec chmod 0644 {} +
chmod 0755 "$stage/bin/claudam-control" "$stage/bin/caddy" "$stage/agents/$VERSION/claudam-agent"
pkg=claudam-$VERSION-linux-$ARCH.tar.gz
tar --sort=name --owner=0 --group=0 --numeric-owner --mtime="@$SOURCE_DATE_EPOCH" \
	-C "$stage" -cf - . | gzip -9n >"/out/$pkg.part"
mv "/out/$pkg.part" "/out/$pkg"
cd /out
# SHA256SUMS covers every package of this version in the directory.
sha256sum claudam-"$VERSION"-linux-*.tar.gz >SHA256SUMS.part
mv SHA256SUMS.part SHA256SUMS
chown "${HOST_UID:-0}:${HOST_GID:-0}" "$pkg" SHA256SUMS
