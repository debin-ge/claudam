#!/usr/bin/env bash
# make web-dev (11 §8.1): the web admin's dev server against the control
# plane on this computer, read-only unless WRITES=1.
#
# Outside any container: get a session, put the session token in a file
# only you can read, and mount that file read-only into the dev container.
#   - Read-only (the default): read the admin token and exchange it for a
#     read session (POST /api/v1/session/read, label web-dev) on the local
#     name. The admin token goes to curl in a header file, never in a
#     command line, and never enters the container.
#   - WRITES=1: ask for the password and the one-time code (not echoed) and
#     log in an operate session (POST /api/v1/session, label web-dev-writes)
#     on the web admin's address, WEB_URL; the admin token is not needed.
#     Both go to curl on stdin and are dropped right after. The session is
#     then used on the local name like any other.
# Ctrl-C stops the dev server, revokes the session and deletes the files.
#
# The defaults are the running Compose; test/weblab points them at its lab.
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
api=${CLAUDAM_DEV_API_URL:-http://127.0.0.1:7080}
web=${WEB_URL:-http://claudam.localhost:7088}
keys=${CLAUDAM_DEV_KEYS:-$root/deploy/keys}
network=${CLAUDAM_DEV_NETWORK:-claudam_default}
upstream=${CLAUDAM_DEV_UPSTREAM:-claudam-control:7080}
port=${CLAUDAM_DEV_PORT:-5173}
name=${CLAUDAM_DEV_CONTAINER:-claudam-web-dev}
image=${CLAUDAM_DEV_IMAGE:-claudam-web-tools}

if [[ ${WRITES:-} == 1 ]]; then
  label=web-dev-writes writes=1
else
  label=web-dev writes=0
fi

if docker container inspect "$name" >/dev/null 2>&1; then
  echo "dev.sh: container $name already exists; stop that dev server first" >&2
  exit 1
fi
if ! docker network inspect "$network" >/dev/null 2>&1; then
  echo "dev.sh: no Docker network $network; is the control plane's Compose up?" >&2
  exit 1
fi

dir=$(mktemp -d)
chmod 700 "$dir"
token_of() { sed -n 's/.*"sessionToken":"\(cls_[A-Za-z0-9_-]\{43\}\)".*/\1/p' "$1" 2>/dev/null || true; }
cleanup() {
  docker rm -f "$name" >/dev/null 2>&1 || true
  # Interrupted right after the login: the header file is not written yet,
  # but the answer is there.
  if [[ ! -s $dir/auth && -s $dir/login.json ]]; then
    t=$(token_of "$dir/login.json")
    [[ -n $t ]] && (umask 077 && printf 'Authorization: Bearer %s\n' "$t" >"$dir/auth")
  fi
  if [[ -s $dir/auth ]]; then
    code=$(curl -sS -o /dev/null -w '%{http_code}' -X DELETE -H @"$dir/auth" "$api/api/v1/session" || true)
    if [[ $code == 204 ]]; then
      echo "dev.sh: session $label revoked"
    else
      echo "dev.sh: revoking the session answered ${code:-nothing}; it expires when idle, or revoke it on the system page" >&2
    fi
  fi
  rm -rf "$dir"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

# What an error answer says, for the message: the code only (no secrets in
# it either way, 03 §4.9).
error_of() { sed -n 's/.*"code":"\([A-Za-z]*\)".*/\1/p' "$1" 2>/dev/null || true; }

if [[ $writes == 1 ]]; then
  # Asked on the terminal, not echoed; on stdin when it is not a terminal.
  password='' otp=''
  IFS= read -rsp "Password for $web: " password || [[ -n $password ]] || true
  [[ -t 0 ]] && echo >&2
  IFS= read -rsp "One-time code: " otp || [[ -n $otp ]] || true
  [[ -t 0 ]] && echo >&2
  otp=${otp//[$' \t\r']/}
  if [[ -z $password || $password =~ [[:cntrl:]] ]]; then
    unset password otp
    echo "dev.sh: no password, or one with control characters" >&2
    exit 1
  fi
  if [[ ! $otp =~ ^[0-9]{6}$ ]]; then
    unset password otp
    echo "dev.sh: the one-time code is six digits" >&2
    exit 1
  fi
  # JSON string: backslash and double quote escaped; control characters
  # were refused above. printf is a builtin: the password is in no
  # process's arguments.
  password=${password//\\/\\\\}
  password=${password//\"/\\\"}
  printf '{"password":"%s","code":"%s","label":"%s"}' "$password" "$otp" "$label" |
    curl -sS -o "$dir/login.json" -w '%{http_code}' -H 'Content-Type: application/json' \
      --data-binary @- "$web/api/v1/session" >"$dir/code" || true
  unset password otp
  where="$web/api/v1/session"
else
  admin=$(<"$keys/admin.token")
  admin=${admin//[$'\n\r\t ']/}
  if [[ ! $admin =~ ^[A-Za-z0-9_-]+$ ]]; then
    unset admin
    echo "dev.sh: $keys/admin.token does not look like a token" >&2
    exit 1
  fi
  # The admin token goes to curl in a header file (printf is a builtin), so
  # it is in no process's arguments; the body goes on stdin.
  (umask 077 && printf 'Authorization: Bearer %s\n' "$admin" >"$dir/admin")
  unset admin
  printf '{"label":"%s"}' "$label" |
    curl -sS -o "$dir/login.json" -w '%{http_code}' -H @"$dir/admin" -H 'Content-Type: application/json' \
      --data-binary @- "$api/api/v1/session/read" >"$dir/code" || true
  rm -f "$dir/admin"
  where="$api/api/v1/session/read"
fi
session=$(token_of "$dir/login.json")
if [[ -z $session ]]; then
  why=$(error_of "$dir/login.json")
  echo "dev.sh: $where answered $(<"$dir/code")${why:+ ($why)}" >&2
  if [[ $writes == 1 ]]; then
    case $why in
      Unauthorized) echo "dev.sh: the password or the one-time code is wrong" >&2 ;;
      RateLimited) echo "dev.sh: too many failed logins; wait and try again" >&2 ;;
      Forbidden) echo "dev.sh: $web does not take logins; set WEB_URL to the web admin's address" >&2 ;;
    esac
  fi
  exit 1
fi
(umask 077 && printf 'Authorization: Bearer %s\n' "$session" >"$dir/auth" && printf '%s\n' "$session" >"$dir/session")
rm -f "$dir/login.json"
unset session

if [[ $writes == 1 ]]; then
  echo "dev.sh: WRITES=1 — the dev server forwards changes to the real control plane"
fi
echo "dev.sh: open http://dev.localhost:$port (Ctrl-C to stop and revoke the session)"
docker run --rm --init --name "$name" --network "$network" -p "127.0.0.1:$port:5173" \
  -v "$root/web/admin:/w" -v claudam-web-pnpm-store:/pnpm-store \
  -v "$dir/session:/run/claudam-dev/session:ro" \
  -e CLAUDAM_DEV_API="$upstream" -e CLAUDAM_DEV_WRITES="$writes" -e CLAUDAM_DEV_PORT="$port" \
  -w /w "$image" pnpm exec vite --host 0.0.0.0 --port 5173 --strictPort
