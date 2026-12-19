#!/bin/sh
# Refuses a tree that would publish the real host's identity
# (docs/proposals/control-plane-on-host.md section 12): the strings listed
# in the git-ignored .local/public-denylist.txt, globally routable IPv4
# addresses outside a short allowlist, and e-mail addresses other than
# placeholders. Scans every file git would commit (tracked or not ignored).
set -eu
cd "$(dirname "$0")/../.."

files=$(mktemp)
trap 'rm -f "$files"' EXIT
git ls-files -z --cached --others --exclude-standard |
	while IFS= read -r -d '' f; do [ -f "$f" ] && printf '%s\n' "$f"; done >"$files" 2>/dev/null ||
	git ls-files --cached --others --exclude-standard >"$files"

fail=0
deny=.local/public-denylist.txt
if [ -f "$deny" ]; then
	pat=$(mktemp)
	grep -v '^#' "$deny" | grep -v '^$' >"$pat" || true
	if [ -s "$pat" ] && tr '\n' '\0' <"$files" | xargs -0 grep -I -i -n -F -f "$pat" -- 2>/dev/null; then
		echo "check-public: denylisted strings above" >&2
		fail=1
	fi
	rm -f "$pat"
else
	echo "check-public: $deny not found; skipping the denylist (only the generic checks run)" >&2
fi

if ! tr '\n' '\0' <"$files" | xargs -0 python3 -I deploy/public/scan.py; then
	fail=1
fi
exit "$fail"
