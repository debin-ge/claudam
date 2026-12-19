#!/bin/sh
# One install item, detached from the Guest Agent (04 section 7.3a). fd 9 is the
# lock: neither the script nor verify inherits it, or a daemon an installer
# leaves behind would hold it forever.
NAME=$1 REV=$2 T=$3
D=/var/lib/claudam-install
if [ -d /var/lib/cc-install ]; then D=/var/lib/cc-install; fi
S="$D/$NAME.$REV"
export HOME=/root USER=root LOGNAME=root LANG=C.UTF-8 DEBIAN_FRONTEND=noninteractive
export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
export CLAUDAM_ITEM_NAME="$NAME" CLAUDAM_ITEM_REVISION="$REV"
# The names from before the rename, for items written against them.
export CC_ITEM_NAME="$NAME" CC_ITEM_REVISION="$REV"
umask 022
cd /root || exit 1
up() { cut -d. -f1 /proc/uptime; }
t0=$(up)
echo "$t0" >"$S.started"
stage=script ts=$t0 lim=$T
if [ "$(head -c 2 "$S.sh")" = "#!" ]; then
	timeout -k 10 "$T" "$S.sh" 9>&-
else
	timeout -k 10 "$T" /bin/sh "$S.sh" 9>&-
fi
rc=$?
if [ "$rc" -eq 0 ]; then
	stage=verify ts=$(up) lim=60
	timeout -k 5 60 /bin/sh "$S.verify" 9>&-
	rc=$?
fi
# 124 and 137 are a timeout only when the stage ran its full time: a
# script the kernel kills for memory exits 137 too.
case $rc in
0) st="done" ;;
124 | 137) if [ $(($(up) - ts)) -ge $((lim - 1)) ]; then st="timeout"; else st="failed"; fi ;;
*) st="failed" ;;
esac
echo "=== claudam-install $NAME revision $REV: $st ($stage, exit $rc)"
printf '{"schema":1,"state":"%s","stage":"%s","exit":%d,"seconds":%d}\n' "$st" "$stage" "$rc" "$(($(up) - t0))" >"$S.state.tmp"
mv "$S.state.tmp" "$S.state"
