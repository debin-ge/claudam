#!/bin/sh
# Run the Alpine lab in a throwaway privileged alpine:3.24 container.
# Needs the keyscan binary for linux/<docker arch> in $1 (a directory):
#   CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -tags aplab -o DIR/keyscan ./docs/reference/access-lab/keyscan
set -eu
here=$(cd "$(dirname "$0")" && pwd)
bin=$(cd "$1" && pwd)
exec docker run --rm --init --privileged -v "$here:/lab-src:ro" -v "$bin:/lab-bin:ro" alpine:3.24 sh /lab-src/alpine.sh
