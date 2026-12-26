#!/usr/bin/env bash
# make release-package (08 §2.17, 09 §13): the release package of one
# version, the same way on this computer and in .github/workflows/
# release.yml. Needs git and Docker; every build step runs in a pinned
# image:
#
#   web pages   web/Dockerfile's stage with the pages: the web admin and the
#               user portal (by the lockfiles, built without network, 11 §4.2)
#   Go, Caddy   golang image by digest: claudam-control for ARCH, the agent
#               (always linux/amd64, with claudam-gw and claudam-ap
#               embedded), Caddy downloaded and checked against a pinned
#               sha256 (deploy/release/assemble.sh)
#
# Output: dist/<version>/claudam-<version>-linux-<arch>.tar.gz and
# SHA256SUMS. The build works on a copy of the files git would commit, so
# it does not touch bin/ or internal/guest/assets/ of this checkout.
#
#   VERSION     required; the first 7 characters of the commit in CI
#   ARCH        amd64 (the host) or arm64 (test/hostlab on an arm64
#               computer); default amd64
#   GOTAGS      build tags for claudam-control (test/hostlab only)
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
version=${VERSION:?VERSION is required}
arch=${ARCH:-amd64}
tags=${GOTAGS:-}
case $arch in amd64 | arm64) ;; *) echo "package.sh: ARCH must be amd64 or arm64" >&2; exit 2 ;; esac
if ! [[ $version =~ ^[0-9A-Za-z][0-9A-Za-z.+-]{0,63}$ ]]; then
	echo "package.sh: VERSION $version is not a valid version name (03 §5)" >&2
	exit 2
fi
epoch=${SOURCE_DATE_EPOCH:-$(git -C "$root" log -1 --format=%ct)}

GO_IMAGE=golang:1.27.5-trixie@sha256:0927a69e8e51ee2a7c8a9eebd81faf0dc9b363f3192a7e84f8c9b41635565f3c

out=$root/dist/$version
work=$root/dist/.work-$version-$arch
rm -rf "$work"
mkdir -p "$work" "$out"
trap 'rm -rf "$work"' EXIT

# The source: what git would commit (tracked, or untracked and not ignored).
cd "$root"
git ls-files -z --cached --others --exclude-standard |
	while IFS= read -r -d '' f; do [ -f "$f" ] && [ ! -L "$f" ] && printf '%s\0' "$f"; done >"$work/files"
tar --no-xattrs --null -T "$work/files" -cf "$work/src.tar"
cp deploy/release/assemble.sh "$work/assemble.sh"

# The pages, from the web image's stage that holds nothing else. An image
# from scratch has no command; docker create wants one, and never runs it.
tag=claudam-release-web:$version-$arch-$$
docker build -q --build-arg VERSION="$version" --target pages -t "$tag" web >/dev/null
cid=$(docker create "$tag" none)
docker cp -q "$cid:/web" "$work/web"
docker cp -q "$cid:/portal" "$work/portal"
docker rm "$cid" >/dev/null
docker rmi "$tag" >/dev/null

docker run --rm -v "$work:/work" -v "$out:/out" \
	-v claudam-release-gomod:/go/pkg/mod -v claudam-release-cache:/cache \
	-e VERSION="$version" -e ARCH="$arch" -e GOTAGS="$tags" -e SOURCE_DATE_EPOCH="$epoch" \
	-e HOST_UID="$(id -u)" -e HOST_GID="$(id -g)" \
	"$GO_IMAGE" sh /work/assemble.sh

echo "dist/$version/claudam-$version-linux-$arch.tar.gz"
