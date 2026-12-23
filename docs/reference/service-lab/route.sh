#!/bin/sh
# (Re)starts the route stand-in. $1: quiet = no log of the questions.
[ -f /run/lab/route.pid ] && kill "$(cat /run/lab/route.pid)" 2>/dev/null; sleep 0.3
/bin/servicelab route /run/lab/route.log "$@" >>/run/lab/route.err 2>&1 &
echo $! >/run/lab/route.pid
