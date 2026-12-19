#!/bin/sh
# Switch a control plane started before the rename to claudam, once
# (09 §10.1; docs/proposals/rename-claudam.md §5.1). Run it from the
# repository on the computer the control plane runs on:
#
#   sh deploy/rename-claudam.sh
#
# Before 2026-12-18 the control plane ran as the Compose project
# cc-platform (service cc-control) with the database role and name cc. This
# script:
#
#   1. takes a backup through the old control plane while it still runs;
#   2. stops and removes the old project's containers and networks (the
#      data, keys, backups and recordings are directories on this computer
#      and stay as they are);
#   3. starts only the database, under the new project name;
#   4. renames the role and the database from cc to claudam (through a
#      temporary superuser, dropped at the end);
#   5. checks the password login, and sets the password again from
#      deploy/data/db_password only if the rename cleared it;
#   6. rewrites deploy/data/db_url for the new role and database.
#
# Every step looks at what is there first, so after an interruption the
# script is run again and carries on. It never starts the two projects at
# the same time: two databases would open the same deploy/data/postgres.
# Secrets stay off command lines: the admin token reaches curl on stdin, the
# database password is read from the secret file inside the container.
#
# Afterwards build and start the rest as in 09 §10 step 2, open
# http://claudam.localhost:7088 and log in again (11 §3.2).
#
# Options: --yes skips the confirmation; --no-backup skips step 1 (only
# when the old control plane is not running or a fresh backup exists).
# OLD_PROJECT, NEW_PROJECT and COMPOSE_FILE override the defaults (tests).
set -eu

OLD_PROJECT=${OLD_PROJECT:-cc-platform}
NEW_PROJECT=${NEW_PROJECT:-claudam}
OLD_ROLE=cc
NEW_ROLE=claudam
TMP_ROLE=claudam_rename
API=${CLAUDAM_RENAME_API:-http://127.0.0.1:7080}

cd "$(dirname "$0")/.."
COMPOSE_FILE=${COMPOSE_FILE:-deploy/compose.yaml}
DEPLOY=$(dirname "$COMPOSE_FILE")
DATA=$DEPLOY/data
KEYS=$DEPLOY/keys

say() { printf 'rename-claudam: %s\n' "$*"; }
die() {
	printf 'rename-claudam: %s\n' "$*" >&2
	exit 1
}

yes=0
backup=1
for a in "$@"; do
	case $a in
	--yes) yes=1 ;;
	--no-backup) backup=0 ;;
	*) die "unknown option $a (options: --yes, --no-backup)" ;;
	esac
done

[ -f "$COMPOSE_FILE" ] || die "$COMPOSE_FILE not found"
[ -f "$DATA/db_password" ] || die "$DATA/db_password not found"
[ -f "$DATA/db_url" ] || die "$DATA/db_url not found"
docker info >/dev/null 2>&1 || die "docker is not running"

containers() { docker ps -a --filter "label=com.docker.compose.project=$1" --format '{{.Names}}'; }
running() { docker ps --filter "label=com.docker.compose.project=$1" --format '{{.Names}}'; }
new() { docker compose -p "$NEW_PROJECT" -f "$COMPOSE_FILE" "$@"; }

old=$(containers "$OLD_PROJECT")
if [ -n "$old" ] && [ -n "$(running "$NEW_PROJECT")" ]; then
	die "both $OLD_PROJECT and $NEW_PROJECT have containers; stop $NEW_PROJECT first (docker compose -p $NEW_PROJECT -f $COMPOSE_FILE down) and run this again"
fi

if [ "$yes" = 0 ]; then
	if [ -n "$old" ]; then
		say "this stops the control plane ($old) and switches it to $NEW_PROJECT."
	else
		say "no container of $OLD_PROJECT is left; this finishes the switch to $NEW_PROJECT."
	fi
	printf 'Type %s to go on: ' "$NEW_PROJECT"
	read -r answer
	[ "$answer" = "$NEW_PROJECT" ] || die "not confirmed; nothing changed"
fi

# 1. A backup, while the old control plane still answers.
if [ -n "$old" ] && [ "$backup" = 1 ]; then
	[ -f "$KEYS/admin.token" ] || die "$KEYS/admin.token not found; take a backup another way and pass --no-backup"
	say "taking a backup through $API"
	if ! printf 'header = "Authorization: Bearer %s"\n' "$(cat "$KEYS/admin.token")" |
		curl -fsS --max-time 600 -X POST -K - "$API/api/v1/system/backup" >/dev/null; then
		die "the backup failed; nothing changed (pass --no-backup only if a fresh backup exists)"
	fi
fi

# 2. The old project goes: containers of every service it had, networks.
if [ -n "$old" ]; then
	say "stopping $OLD_PROJECT"
	docker compose -p "$OLD_PROJECT" -f "$COMPOSE_FILE" down --remove-orphans
	[ -z "$(containers "$OLD_PROJECT")" ] || die "containers of $OLD_PROJECT are still there: $(containers "$OLD_PROJECT")"
fi

# 3. Only the database, under the new name.
say "starting the database as $NEW_PROJECT"
new up -d --wait db

# psql over the container's local socket, which the image trusts.
sql() {
	user=$1
	shift
	new exec -T db psql -X -v ON_ERROR_STOP=1 -qtA -U "$user" -d postgres "$@"
}
can_connect() { sql "$1" -c 'SELECT 1' >/dev/null 2>&1; }
exists() { [ "$(sql "$1" -c "SELECT count(*) FROM $2 WHERE $3 = '$4'")" = 1 ]; }

# A superuser to work as: whichever of the three roles is there.
admin=
for r in "$NEW_ROLE" "$OLD_ROLE" "$TMP_ROLE"; do
	if can_connect "$r"; then
		admin=$r
		break
	fi
done
[ -n "$admin" ] || die "cannot connect to the database as $NEW_ROLE, $OLD_ROLE or $TMP_ROLE"

# 4. Rename. A session cannot rename its own role, nor the database it is
# in: the temporary superuser does both from the postgres database.
if exists "$admin" pg_roles rolname "$OLD_ROLE" || exists "$admin" pg_database datname "$OLD_ROLE"; then
	if exists "$admin" pg_roles rolname "$OLD_ROLE" && exists "$admin" pg_roles rolname "$NEW_ROLE"; then
		die "both roles $OLD_ROLE and $NEW_ROLE exist; sort it out by hand"
	fi
	if exists "$admin" pg_database datname "$OLD_ROLE" && exists "$admin" pg_database datname "$NEW_ROLE"; then
		die "both databases $OLD_ROLE and $NEW_ROLE exist; sort it out by hand"
	fi
	if ! exists "$admin" pg_roles rolname "$TMP_ROLE"; then
		sql "$admin" -c "CREATE ROLE $TMP_ROLE SUPERUSER LOGIN"
	fi
	if exists "$TMP_ROLE" pg_database datname "$OLD_ROLE"; then
		say "renaming the database $OLD_ROLE to $NEW_ROLE"
		sql "$TMP_ROLE" -c "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = '$OLD_ROLE'" >/dev/null
		sql "$TMP_ROLE" -c "ALTER DATABASE $OLD_ROLE RENAME TO $NEW_ROLE"
	fi
	if exists "$TMP_ROLE" pg_roles rolname "$OLD_ROLE"; then
		say "renaming the role $OLD_ROLE to $NEW_ROLE"
		sql "$TMP_ROLE" -c "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE usename = '$OLD_ROLE'" >/dev/null
		sql "$TMP_ROLE" -c "ALTER ROLE $OLD_ROLE RENAME TO $NEW_ROLE"
	fi
fi
exists "$NEW_ROLE" pg_roles rolname "$NEW_ROLE" || die "the role $NEW_ROLE is missing"
exists "$NEW_ROLE" pg_database datname "$NEW_ROLE" || die "the database $NEW_ROLE is missing"
if exists "$NEW_ROLE" pg_roles rolname "$TMP_ROLE"; then
	sql "$NEW_ROLE" -c "DROP ROLE $TMP_ROLE"
fi

# 5. Password login as claudam-control does it: over the network by the
# service name (the image trusts the socket and 127.0.0.1, so those prove
# nothing). SCRAM verifiers survive a rename; an MD5 one would not.
login() {
	# shellcheck disable=SC2016 # expanded inside the container
	new exec -T db sh -c 'PGPASSWORD=$(cat /run/secrets/db_password) psql -X -h db -U '"$NEW_ROLE"' -d '"$NEW_ROLE"' -qtAc "SELECT 1"' >/dev/null 2>&1
}
if ! login; then
	say "setting the password of $NEW_ROLE again from $DATA/db_password"
	# shellcheck disable=SC2016 # psql's own variable, read inside the container
	printf '%s\n' '\set pw `cat /run/secrets/db_password`' "ALTER ROLE $NEW_ROLE PASSWORD :'pw';" | sql "$NEW_ROLE" >/dev/null
	login || die "cannot log in as $NEW_ROLE with the password in $DATA/db_password"
fi

# 6. The URL claudam-control reads; the password part stays as it is and is
# never printed.
if grep -Eq "^postgres://$OLD_ROLE:" "$DATA/db_url"; then
	say "rewriting $DATA/db_url"
	tmp=$DATA/db_url.claudam-new
	cp -p "$DATA/db_url" "$tmp"
	sed -E -e "s#^postgres://$OLD_ROLE:#postgres://$NEW_ROLE:#" -e "s#@([^/@]*)/$OLD_ROLE([?]|\$)#@\\1/$NEW_ROLE\\2#" "$DATA/db_url" >"$tmp"
	mv -f "$tmp" "$DATA/db_url"
fi
grep -Eq "^postgres://$NEW_ROLE:[^@]*@[^/]*/$NEW_ROLE([?]|\$)" "$DATA/db_url" ||
	die "$DATA/db_url does not have the role and database $NEW_ROLE; fix it by hand (09 §10.1)"

say "done. The database runs as $NEW_PROJECT. Next: build and start the rest (09 §10 step 2), then log in again at http://claudam.localhost:7088"
