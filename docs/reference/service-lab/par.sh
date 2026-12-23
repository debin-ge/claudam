#!/bin/bash
# par.sh <log>=<command> ...: runs them at the same time, waits for every one.
declare -a p; for a in "$@"; do ( eval "${a#*=}" ) >"${a%%=*}" 2>&1 & p+=($!); done
for x in "${p[@]}"; do wait "$x"; done
