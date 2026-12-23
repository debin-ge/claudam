#!/bin/sh
# Tests deploy/rename-claudam.sh against throwaway Compose projects with a
# data directory of their own (make test-rename). Needs docker; touches no
# other project. The old side is started the way the control plane ran
# before the rename: role and database cc, a cc-control service. Two runs:
# a clean switch, and one picking up after an interruption half way.
set -eu

if [ $# -eq 0 ]; then
	sh "$0" clean
	sh "$0" half
	exit
fi
mode=$1

here=$(cd "$(dirname "$0")/../.." && pwd)
script=$here/deploy/rename-claudam.sh
id=$$
OLD_PROJECT=claudamtest-old-$id
NEW_PROJECT=claudamtest-new-$id
T=$(mktemp -d "${TMPDIR:-/tmp}/claudam-rename-test.XXXXXX")
export OLD_PROJECT NEW_PROJECT

fail() {
	printf 'FAIL: %s\n' "$*" >&2
	exit 1
}

cleanup() {
	docker compose -p "$OLD_PROJECT" -f "$T/old/compose.yaml" down --remove-orphans >/dev/null 2>&1 || true
	docker compose -p "$NEW_PROJECT" -f "$T/deploy/compose.yaml" down --remove-orphans >/dev/null 2>&1 || true
	# The database files belong to the container's user.
	docker run --rm -v "$T:/t" postgres:17-alpine rm -rf /t/deploy/data/postgres >/dev/null 2>&1 || true
	rm -rf "$T"
}
trap cleanup EXIT

mkdir -p "$T/deploy/data" "$T/old"
cp "$here/deploy/compose.yaml" "$T/deploy/compose.yaml"
openssl rand -hex 24 >"$T/deploy/data/db_password"
printf 'postgres://cc:%s@db:5432/cc?sslmode=disable\n' "$(cat "$T/deploy/data/db_password")" >"$T/deploy/data/db_url"
chmod 0640 "$T/deploy/data/db_url"
cat >"$T/old/compose.yaml" <<'EOF'
services:
  db:
    image: postgres:17-alpine
    environment:
      POSTGRES_USER: cc
      POSTGRES_DB: cc
      POSTGRES_PASSWORD_FILE: /run/secrets/db_password
    secrets: [db_password]
    networks: [backend]
    volumes:
      - ../deploy/data/postgres:/var/lib/postgresql/data
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -h 127.0.0.1 -U cc -d cc"]
      interval: 2s
      timeout: 3s
      retries: 30
  cc-control:
    image: postgres:17-alpine
    command: ["sleep", "3600"]
    networks: [default, backend]
networks:
  backend:
    internal: true
secrets:
  db_password:
    file: ../deploy/data/db_password
EOF

old() { docker compose -p "$OLD_PROJECT" -f "$T/old/compose.yaml" "$@"; }
new() { docker compose -p "$NEW_PROJECT" -f "$T/deploy/compose.yaml" "$@"; }
run() { COMPOSE_FILE=$T/deploy/compose.yaml sh "$script" --yes --no-backup; }
q() { new exec -T db psql -X -qtA -U claudam -d claudam -c "$1"; }

echo "== old control plane"
old up -d --wait
old exec -T db psql -X -v ON_ERROR_STOP=1 -q -U cc -d cc -c "CREATE TABLE t (x int); INSERT INTO t VALUES (1), (2), (39);"

echo "== refused while both projects run"
# A stand-in for the new project: never a second database on the same data.
docker run -d --rm --name "$NEW_PROJECT-standin" --label "com.docker.compose.project=$NEW_PROJECT" postgres:17-alpine sleep 600 >/dev/null
if run >/dev/null 2>&1; then fail "ran with both projects up"; fi
docker rm -f "$NEW_PROJECT-standin" >/dev/null
[ "$(old ps -q | wc -l | tr -d ' ')" = 2 ] || fail "the refusal touched the old project"

if [ "$mode" = half ]; then
	echo "== interrupted half way: temporary role made, database renamed"
	old exec -T db psql -X -v ON_ERROR_STOP=1 -q -U cc -d postgres -c "CREATE ROLE claudam_rename SUPERUSER LOGIN"
	old exec -T db psql -X -v ON_ERROR_STOP=1 -q -U claudam_rename -d postgres -c "ALTER DATABASE cc RENAME TO claudam"
fi

echo "== switch ($mode)"
out=$(run)
printf '%s\n' "$out"
case $mode:$out in clean:*"renaming the database"*"renaming the role"* | half:*"renaming the role"*) ;; *) fail "steps: $out" ;; esac
case $mode:$out in half:*"renaming the database"*) fail "renamed the database twice" ;; esac
[ -z "$(docker ps -a --filter "label=com.docker.compose.project=$OLD_PROJECT" -q)" ] || fail "old containers left"
[ -z "$(docker network ls --filter "label=com.docker.compose.project=$OLD_PROJECT" -q)" ] || fail "old networks left"
[ "$(q 'SELECT sum(x) FROM t')" = 42 ] || fail "data"
[ "$(q "SELECT tableowner FROM pg_tables WHERE tablename = 't'")" = claudam ] || fail "owner"
[ "$(q "SELECT count(*) FROM pg_roles WHERE rolname IN ('cc', 'claudam_rename')")" = 0 ] || fail "old or temporary role left"
[ "$(q "SELECT count(*) FROM pg_database WHERE datname = 'cc'")" = 0 ] || fail "old database left"
# shellcheck disable=SC2016 # expanded inside the container
new exec -T db sh -c 'PGPASSWORD=$(cat /run/secrets/db_password) psql -X -h db -U claudam -d claudam -qtAc "SELECT 1"' >/dev/null || fail "password login"
want=$(printf 'postgres://claudam:%s@db:5432/claudam?sslmode=disable' "$(cat "$T/deploy/data/db_password")")
[ "$(cat "$T/deploy/data/db_url")" = "$want" ] || fail "db_url not rewritten as expected"
case $(ls -l "$T/deploy/data/db_url") in -rw-r-----*) ;; *) fail "db_url lost its mode" ;; esac
[ ! -e "$T/deploy/data/db_url.claudam-new" ] || fail "temporary file left"

echo "== run again: nothing to do"
before=$(cat "$T/deploy/data/db_url")
out=$(run)
case $out in *renaming* | *rewriting* | *"setting the password"*) fail "second run changed something: $out" ;; esac
[ "$(cat "$T/deploy/data/db_url")" = "$before" ] || fail "second run changed db_url"
[ "$(q 'SELECT sum(x) FROM t')" = 42 ] || fail "data after the second run"

echo "== a cleared password is set again"
q "ALTER ROLE claudam PASSWORD NULL" >/dev/null
out=$(run)
case $out in *"setting the password"*) ;; *) fail "password not set again: $out" ;; esac

echo "PASS ($mode)"
