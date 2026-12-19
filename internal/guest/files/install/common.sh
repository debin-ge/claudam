set -eu
umask 022
D=/var/lib/claudam-install
L=/var/log/claudam-install
# A VM that started installing before the rename to claudam keeps its
# state where it was (08 rule 3.5).
if [ -d /var/lib/cc-install ]; then D=/var/lib/cc-install L=/var/log/cc-install; fi
mkdir -p "$D" "$L"
chmod 700 "$D" "$L"
S="$D/$NAME.$REV"
LOG="$L/$NAME.$REV.log"
