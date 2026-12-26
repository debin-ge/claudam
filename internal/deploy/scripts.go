package deploy

// The scripts run on the host (09 §13). Each one looks before it acts and
// prints what it found or changed: "= …" for something already in place,
// "+ …" for a change. They take their parameters from shell variables set
// in front of them (quoted, and validated before that), never secrets:
// those arrive on standard input.

// Paths on the host (09 §13.1).
const (
	releasesDir = "/opt/claudam/releases"
	currentLink = "/opt/claudam/current"
	stateDir    = "/var/lib/claudam"
	hostKeysDir = "/var/lib/claudam/keys"
	backupsDir  = "/var/lib/claudam/backups"
	controlEnv  = "/etc/claudam/control.env"
	hostWebDir  = "/etc/claudam-web"
	controlUnit = "claudam-control.service"
	webUnit     = "claudam-web.service"
	pgUnit      = "postgresql@17-main.service"
	localAPI    = "127.0.0.1:7080"
)

const prelude = `set -eu
export LC_ALL=C PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
cd /
`

// put installs $1 as $2 with owner $3 and mode $4 when the content or the
// owner and mode differ, prints the change and sets changed to 1 (0 when
// nothing changed). A failure ends the script.
const putFunc = `put() {
  changed=0
  if cmp -s "$1" "$2" && [ "$(stat -c '%U:%G %a' "$2")" = "$3:$3 $4" ]; then return 0; fi
  install -o "$3" -g "$3" -m "$4" "$1" "$2.claudam-new" || exit 1
  mv -f "$2.claudam-new" "$2" || exit 1
  echo "+ $2"
  changed=1
}
`

// scriptLock holds a lock on the host while this run lasts: the session
// stays open, and the lock goes with it.
const scriptLock = `exec flock -n /run/claudam-deploy.lock sh -c 'echo locked; exec cat >/dev/null'`

// scriptFacts reads what the precheck and every command need to know. It
// changes nothing.
const scriptFacts = `echo "node=$(hostname)"
. /etc/os-release 2>/dev/null || true
echo "codename=${VERSION_CODENAME:-}"
echo "arch=$(dpkg --print-architecture 2>/dev/null || true)"
if [ -e /opt/claudam ]; then echo opt=present; else echo opt=absent; fi
echo "current=$(readlink /opt/claudam/current 2>/dev/null || true)"
echo "pg=$(dpkg-query -W -f='${binary:Package} ${db:Status-Status}\n' 'postgresql*' 2>/dev/null | awk '$2 == "installed" {printf "%s ", $1}')"
echo "pgdata=$(ls /etc/postgresql 2>/dev/null | tr '\n' ' ')"
echo "listen=$(ss -Hltn 2>/dev/null | awk '{printf "%s ", $4}')"
echo "avail=$(df -B1 --output=avail / 2>/dev/null | tail -n 1 | tr -d ' ')"
echo "ntp=$(timedatectl show -p NTPSynchronized --value 2>/dev/null || true)"
for t in apt-get curl dpkg-query flock gzip openssl perl runuser sha256sum ss systemctl tar; do
  command -v "$t" >/dev/null 2>&1 || echo "missing=$t"
done
`

// scriptResolve resolves the domain on the host with the system's
// resolver, both families in one call and without AI_ADDRCONFIG, so an
// AAAA record shows on a host without IPv6.
const scriptResolve = `perl -MSocket=:addrinfo,SOCK_STREAM,AF_INET6 -e '
my ($err, @res) = getaddrinfo($ARGV[0], "", {socktype => SOCK_STREAM});
if ($err) { print "error=$err\n"; exit 0 }
for my $r (@res) {
  my ($e, $ip) = getnameinfo($r->{addr}, NI_NUMERICHOST, NIx_NOSERV);
  print(($r->{family} == AF_INET6 ? "AAAA" : "A"), "=$ip\n") unless $e;
}' -- "$domain"
`

// scriptAgentCerts does a TLS handshake with the agent on the host itself,
// to 127.0.0.1:9443 and to the public address, and prints the certificate
// chains it was shown (07 §2.29 item 1). No client certificate: the agent
// refuses the connection after the handshake, which is enough.
const scriptAgentCerts = `for a in 127.0.0.1 "$host"; do
  echo "== $a"
  timeout 20 openssl s_client -connect "$a:9443" -showcerts </dev/null 2>/dev/null |
    sed -n '/-BEGIN CERTIFICATE-/,/-END CERTIFICATE-/p' || true
done
`

// scriptPackages installs Debian's postgresql-17 (09 §13.6 step 4.1). An
// interrupted earlier run leaves dpkg half done; that is finished first,
// as apt-get itself would demand. A package cut off at the end of its
// unpacking can only be reinstalled (07 §2.29); one that was configured
// before is the host's own and is left alone.
const scriptPackages = `if dpkg-query -W -f='${db:Status-Status}\n' postgresql-17 2>/dev/null | grep -qx installed &&
   [ -z "$(dpkg --audit 2>/dev/null)" ]; then
  echo "= postgresql-17 is installed"
  exit 0
fi
export DEBIAN_FRONTEND=noninteractive
again=
if [ -n "$(dpkg --audit 2>/dev/null)" ]; then
  echo "+ an earlier installation was interrupted: dpkg --configure -a, then apt-get finishes it"
  dpkg --force-confdef --force-confold --configure -a >/dev/null 2>&1 || true
  again=$(dpkg-query -W -f='${db:Status-Eflag} ${binary:Package} ${Config-Version}\n' 2>/dev/null | awk 'NF == 2 && $1 == "reinstreq" {print $2}')
fi
apt-get update -q >/dev/null 2>&1 || echo "  apt-get update failed; installing from the package lists there are"
apt-get install -y -q -f --no-install-recommends -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold ${again:+--reinstall} postgresql-17 $again >/dev/null
[ -z "$(dpkg --audit 2>/dev/null)" ] || { echo "dpkg --audit still reports half-installed packages" >&2; exit 1; }
echo "+ installed postgresql-17 (Debian's package, --no-install-recommends)"
`

// scriptUsers creates the system users, the group and the directories of
// 09 §13.1 (09 §13.6 step 4.2). Nobody can log in as them.
const scriptUsers = `if ! getent group claudam-db >/dev/null; then
  groupadd --system claudam-db
  echo "+ group claudam-db"
fi
for u in claudam-control claudam-web; do
  if ! id -u "$u" >/dev/null 2>&1; then
    home=/var/lib/claudam
    [ "$u" = claudam-web ] && home=/var/lib/claudam-web
    useradd --system --user-group --home-dir "$home" --no-create-home --shell /usr/sbin/nologin "$u"
    echo "+ user $u"
  fi
done
for u in postgres claudam-control; do
  if ! id -nG "$u" | tr ' ' '\n' | grep -qx claudam-db; then
    usermod -a -G claudam-db "$u"
    echo "+ $u joins claudam-db"
  fi
done
dir() {
  if [ "$(stat -c '%U:%G %a' "$1" 2>/dev/null)" != "$2:$2 $3" ]; then
    install -d -o "$2" -g "$2" -m "$3" "$1"
    echo "+ $1 ($2, $3)"
  fi
}
dir /opt/claudam root 755
dir /opt/claudam/releases root 755
dir /etc/claudam root 755
dir /var/lib/claudam claudam-control 700
dir /var/lib/claudam/backups claudam-control 700
dir /var/lib/claudam/recordings claudam-control 700
`

// scriptRelease has the host download the release package of $ver and
// SHA256SUMS from GitHub, check the package against it and unpack it into
// /opt/claudam/releases/$ver (09 §13.6 step 4.3, §13.7). It unpacks into a
// temporary directory next to it and renames, so the version directory is
// either complete or absent; a package that does not match is not
// unpacked.
const scriptRelease = `d=/opt/claudam/releases/$ver
if [ -f "$d/VERSION" ] && [ "$(cat "$d/VERSION")" = "$ver" ]; then
  echo "= release $ver is in $d"
  exit 0
fi
rm -rf /opt/claudam/releases/.download-*
tmp=$(mktemp -d /opt/claudam/releases/.download-XXXXXX)
trap 'rm -rf "$tmp"' EXIT
cd "$tmp"
get() { curl -fsSL --proto '=https' --proto-redir '=https' --retry 2 --connect-timeout 20 --max-time 900 --max-filesize 1073741824 -o "$1" "$base/$1"; }
get SHA256SUMS
get "$pkg"
awk -v p="$pkg" '$2 == p || $2 == "*" p' SHA256SUMS >expected
if [ ! -s expected ]; then
  echo "SHA256SUMS of $ver does not list $pkg: not unpacked" >&2
  exit 3
fi
if ! sha256sum -c --status --strict expected; then
  echo "$pkg does not match SHA256SUMS: not unpacked; current is unchanged" >&2
  exit 3
fi
mkdir x
tar -xzf "$pkg" -C x --no-same-owner
if [ "$(cat x/VERSION 2>/dev/null)" != "$ver" ]; then
  echo "the package is not version $ver: not installed" >&2
  exit 3
fi
for f in bin/claudam-control bin/caddy "agents/$ver/claudam-agent" web/index.html host/Caddyfile host/site.caddy \
    host/services.caddy host/cloudflare-ips.caddy \
    host/claudam-control.service host/claudam-web.service host/control.env host/postgresql-memory.conf \
    host/postgresql/claudam.conf host/postgresql/pg_hba.conf host/postgresql/pg_ident.conf; do
  [ -e "x/$f" ] || { echo "the package lacks $f: not installed" >&2; exit 3; }
done
chown -R root:root x
chmod -R go-w x
rm -rf "$d"
mv x "$d"
touch "$d"
echo "+ release $ver: downloaded from $base, checked against SHA256SUMS, unpacked to $d"
`

// scriptPostgres configures PostgreSQL from the release's files and
// creates the role and the database (09 §13.1, §13.6 step 4.1). It checks
// the running server, not only the files: a run that wrote the files and
// stopped before the restart restarts it the next time.
const scriptPostgres = putFunc + `rel=/opt/claudam/releases/$ver/host
conf=/etc/postgresql/17/main
[ -d "$conf/conf.d" ] || { echo "$conf/conf.d is missing: postgresql-17's main cluster is not there" >&2; exit 1; }
hba=0
put "$rel/postgresql/claudam.conf" "$conf/conf.d/claudam.conf" postgres 644
put "$rel/postgresql/pg_hba.conf" "$conf/pg_hba.conf" postgres 640
[ $changed = 0 ] || hba=1
put "$rel/postgresql/pg_ident.conf" "$conf/pg_ident.conf" postgres 640
[ $changed = 0 ] || hba=1
dropin=/etc/systemd/system/postgresql@17-main.service.d
[ -d "$dropin" ] || install -d -m 755 "$dropin"
put "$rel/postgresql-memory.conf" "$dropin/claudam.conf" root 644
[ $changed = 0 ] || systemctl daemon-reload
if ! systemctl is-enabled -q postgresql.service 2>/dev/null; then
  systemctl enable -q postgresql.service
  echo "+ enabled postgresql (its clusters start at boot)"
fi
pgq() { runuser -u postgres -- psql -X -q -t -A -v ON_ERROR_STOP=1 -d "$1" -c "$2"; }
sock=/var/run/postgresql/.s.PGSQL.5432
applied() {
  [ "$(stat -c '%G %a' "$sock" 2>/dev/null)" = "claudam-db 770" ] &&
    [ "$(pgq postgres 'SHOW listen_addresses' 2>/dev/null)" = "" ] &&
    [ "$(systemctl show -p MemoryMax --value postgresql@17-main.service)" = 1073741824 ]
}
if ! applied; then
  systemctl restart postgresql@17-main.service
  echo "+ restarted postgresql@17-main"
  i=0
  until [ -S "$sock" ] || [ $i -ge 30 ]; do sleep 1; i=$((i + 1)); done
  applied || { echo "postgresql@17-main does not run with conf.d/claudam.conf after a restart" >&2; exit 1; }
fi
if [ "$(pgq postgres "SELECT count(*) FROM pg_roles WHERE rolname = 'claudam'")" = 0 ]; then
  pgq postgres 'CREATE ROLE claudam LOGIN'
  echo "+ role claudam (no password: peer over the socket)"
fi
if [ "$(pgq postgres "SELECT count(*) FROM pg_database WHERE datname = 'claudam'")" = 0 ]; then
  runuser -u postgres -- createdb -O claudam claudam
  echo "+ database claudam"
fi
as_control() { runuser -u claudam-control -- psql -X -q -t -A -h /var/run/postgresql -U claudam -d claudam -c 'SELECT current_user' 2>/dev/null; }
if [ $hba = 1 ] || [ "$(as_control)" != claudam ]; then
  systemctl reload postgresql@17-main.service
  echo "+ reloaded postgresql@17-main (pg_hba.conf, pg_ident.conf)"
  sleep 1
fi
[ "$(as_control)" = claudam ] || { echo "claudam-control cannot log in to the database claudam over the socket" >&2; exit 1; }
echo "= claudam-control logs in to claudam over /var/run/postgresql as the role claudam; nothing listens on TCP"
`

// envFunc: value prints what control.env has for the name $1; keep_portal
// reads what it has of the user portal into $site and $user; build_env
// prints a control.env from the template $1 for the web admin on $admin, the
// main domain $domain, $site and $user, keeping the work VM services. The
// order of the lines is part of it: services-on takes its line out and puts
// it at the end again.
const envFunc = `value() { sed -n "s/^$1=//p" /etc/claudam/control.env 2>/dev/null || true; }
keep_portal() {
  site=$(value CLAUDAM_MAIN_SITE)
  user=$(grep '^CLAUDAM_USER_' /etc/claudam/control.env 2>/dev/null || true)
}
build_env() {
  sed "s/@ADMIN_DOMAIN@/$admin/g; s/@DOMAIN@/$domain/g" "$1"
  if [ "$admin" != "$domain" ]; then
    echo "CLAUDAM_MAIN_DOMAIN=$domain"
    echo "CLAUDAM_MAIN_SITE=${site:-closed}"
  fi
  [ -z "$user" ] || echo "$user"
  grep '^CLAUDAM_SERVICE_DOMAIN=' /etc/claudam/control.env 2>/dev/null || true
}
`

// scriptEnv writes /etc/claudam/control.env from the release's template
// (build_env): an upgrade does not turn the work VM services or the user
// portal off, and does not move the web admin either: $admin counts on a host that has none yet,
// after that only move-admin changes the name (09 §13.7, §16.2). a release
// from before M14 has the web admin on the main domain only.
const scriptEnv = envFunc + `new=/etc/claudam/control.env.claudam-new
t=/opt/claudam/releases/$ver/host/control.env
now=$(value CLAUDAM_PUBLIC_HOSTS)
if ! grep -q '@ADMIN_DOMAIN@' "$t"; then
  if [ -n "$now" ] && [ "$now" != "$domain" ]; then
    echo "release $ver knows the web admin on the main domain only, and it is at $now: move it back first (09 §16.2)" >&2
    exit 3
  fi
  admin=$domain
elif [ -n "$now" ] && [ "$now" != "$admin" ]; then
  if [ "$now" != "$domain" ]; then
    echo "the web admin is at $now, and deploy.env says $admin: put ADMIN_DOMAIN=$now there, or move it first (claudam-deploy move-admin, 09 §16.2)" >&2
    exit 3
  fi
  echo "  the web admin stays at $now; claudam-deploy move-admin moves it to $admin (09 §16.2)"
  admin=$now
fi
keep_portal
if [ "$site" = portal ] && [ ! -f "/opt/claudam/releases/$ver/host/main-portal.caddy" ]; then
  echo "release $ver has no user portal, and it is open: close it first (claudam-deploy portal-off, 09 §16.5)" >&2
  exit 3
fi
build_env "$t" >"$new"
if cmp -s "$new" /etc/claudam/control.env && [ "$(stat -c '%U:%G %a' /etc/claudam/control.env)" = "root:root 644" ]; then
  rm -f "$new"
  echo "= /etc/claudam/control.env"
else
  chmod 644 "$new"
  mv -f "$new" /etc/claudam/control.env
  echo "+ /etc/claudam/control.env"
fi
`

// scriptKeysState lists the key directory on the host (mode, name, and
// the files' sha256) without printing any content; it drops what an
// interrupted run left half written.
const scriptKeysState = `rm -rf /var/lib/claudam/keys.claudam-new
k=/var/lib/claudam/keys
if [ ! -e "$k" ]; then echo absent; exit 0; fi
echo "owner $(stat -c '%U:%G %a' "$k") $(find "$k" ! -user claudam-control | wc -l)"
cd "$k"
find . -type f -printf 'mode %m %P\n' | sort
find . -type f -print0 | xargs -0r sha256sum | sed 's#  \./#  #' | sort
`

// scriptKeysPut unpacks the key directory from standard input next to its
// final place and lists what arrived; scriptKeysCommit renames it into
// place once the list matched.
const scriptKeysPut = `n=/var/lib/claudam/keys.claudam-new
rm -rf "$n"
install -d -o claudam-control -g claudam-control -m 700 "$n"
tar -x -C "$n" --no-same-owner -f -
chown -R claudam-control:claudam-control "$n"
cd "$n"
find . -type f -printf 'mode %m %P\n' | sort
find . -type f -print0 | xargs -0r sha256sum | sed 's#  \./#  #' | sort
`

const scriptKeysCommit = `[ ! -e /var/lib/claudam/keys ] || { echo "/var/lib/claudam/keys appeared meanwhile; not replacing it" >&2; exit 1; }
mv /var/lib/claudam/keys.claudam-new /var/lib/claudam/keys
echo "+ /var/lib/claudam/keys (claudam-control, 700), from standard input"
`

// scriptDBState says whether the database claudam is empty, or which
// controller it holds.
const scriptDBState = `q() { runuser -u postgres -- psql -X -q -t -A -v ON_ERROR_STOP=1 -d claudam -c "$1"; }
if [ "$(q "SELECT count(*) FROM pg_tables WHERE schemaname = 'public'")" = 0 ]; then echo empty; exit 0; fi
if [ "$(q "SELECT to_regclass('public.instance') IS NOT NULL")" = t ]; then
  echo "instance $(q 'SELECT controller_id FROM public.instance')"
else
  echo other
fi
`

// scriptImport takes db.sql on standard input into a file only
// claudam-control can read, checks it against the backup's manifest, and
// imports it as claudam-control over the socket in one transaction
// (09 §8, §13.6 step 4.5): a failure leaves the database empty. The file
// goes away at the end, on a signal, and, for a run killed outright, at the
// start of the next one.
const scriptImport = `r=/var/lib/claudam/restore
install -d -o claudam-control -g claudam-control -m 700 "$r"
rm -f "$r/db.sql"
trap 'rm -f "$r/db.sql"' EXIT
trap 'exit 1' HUP INT TERM PIPE
runuser -u claudam-control -- sh -c 'umask 077; cat >/var/lib/claudam/restore/db.sql'
if ! echo "$sum  $r/db.sql" | sha256sum -c --status; then
  echo "db.sql arrived damaged (its sha256 differs from the backup's manifest): not imported" >&2
  exit 3
fi
runuser -u claudam-control -- psql -X -q -v ON_ERROR_STOP=1 --single-transaction -h /var/run/postgresql -U claudam -d claudam -f "$r/db.sql" >/dev/null
echo "+ imported db.sql as claudam-control over the socket, in one transaction"
`

// scriptActivate installs the units of release $ver, points current at it
// and makes both services run it (09 §13.6 step 4.6, §13.7). A service is
// restarted when its unit changed or the running process is not the
// binary of $ver; a marker in /run carries a changed unit over to a rerun.
const scriptActivate = putFunc + `rel=/opt/claudam/releases/$ver
[ -f "$rel/VERSION" ] || { echo "release $ver is not on the host" >&2; exit 1; }
m=/run/claudam-deploy
mkdir -p "$m"
reload=0
for u in claudam-control claudam-web; do
  put "$rel/host/$u.service" "/etc/systemd/system/$u.service" root 644
  if [ $changed = 1 ]; then : >"$m/restart-$u"; reload=1; fi
done
[ $reload = 0 ] || systemctl daemon-reload
if [ "$(readlink /opt/claudam/current 2>/dev/null)" != "releases/$ver" ]; then
  ln -sfn "releases/$ver" /opt/claudam/current.claudam-new
  mv -T /opt/claudam/current.claudam-new /opt/claudam/current
  touch "$rel"
  echo "+ /opt/claudam/current -> releases/$ver"
fi
for u in claudam-control claudam-web; do
  if ! systemctl is-enabled -q "$u" 2>/dev/null; then
    systemctl enable -q "$u"
    echo "+ enabled $u"
  fi
  bin=claudam-control
  [ "$u" = claudam-web ] && bin=caddy
  if ! systemctl is-active -q "$u"; then
    # restart, not start: a unit waiting to restart after a failure
    # (auto-restart) fails a start job instead of running it again.
    systemctl reset-failed "$u" 2>/dev/null || true
    systemctl restart "$u"
    echo "+ started $u"
  else
    pid=$(systemctl show -p MainPID --value "$u")
    exe=$(readlink "/proc/$pid/exe" 2>/dev/null || true)
    if [ -e "$m/restart-$u" ] || [ "$exe" != "/opt/claudam/releases/$ver/bin/$bin" ]; then
      systemctl restart "$u"
      echo "+ restarted $u"
    else
      echo "= $u runs release $ver"
    fi
  fi
  rm -f "$m/restart-$u"
done
`

// scriptUnitState reports how a unit is doing, for the wait after a start,
// with claudam-control's last error line in the journal since $since (it
// prints "claudam-control: <error>" before it exits).
const scriptUnitState = `systemctl show -p ActiveState -p SubState -p NRestarts -p Result "$unit"
echo "error=$(journalctl -u "$unit" --since "@$since" -o cat --no-pager 2>/dev/null | grep '^claudam-control: ' | tail -n 1)"
`

// scriptPrune keeps the release current points at and the two others
// downloaded or switched to last (09 §13.7): scriptRelease and
// scriptActivate touch a release's directory, whose time tar would
// otherwise set to the build's.
const scriptPrune = `cd /opt/claudam/releases
cur=$(basename "$(readlink /opt/claudam/current)")
ls -1t | grep -vx "$cur" | grep -v '^\.' | tail -n +3 | while read -r v; do
  rm -rf -- "$v"
  echo "+ removed release $v"
done
`

const scriptStop = `for u in claudam-web claudam-control; do
  if systemctl is-active -q "$u"; then systemctl stop "$u"; echo "+ stopped $u"; fi
  if systemctl is-enabled -q "$u" 2>/dev/null; then systemctl disable -q "$u"; echo "+ disabled $u"; fi
done
echo "= claudam-control and claudam-web are stopped and do not start again at boot"
`

const scriptRestart = `for u in claudam-control claudam-web; do
  systemctl is-enabled -q "$u" 2>/dev/null || { echo "$u is not enabled (stopped by claudam-deploy stop?): not restarting" >&2; exit 1; }
done
systemctl restart claudam-control.service claudam-web.service
echo "+ restarted claudam-control and claudam-web"
`

// scriptToken replaces admin.token with standard input, mode 400, and
// restarts claudam-control, which reads it only at start (09 §11).
const scriptToken = `k=/var/lib/claudam/keys/admin.token
[ -f "$k" ] || { echo "$k is missing" >&2; exit 1; }
runuser -u claudam-control -- sh -c 'umask 377; rm -f /var/lib/claudam/keys/admin.token.claudam-new; cat >/var/lib/claudam/keys/admin.token.claudam-new'
mv -f /var/lib/claudam/keys/admin.token.claudam-new "$k"
echo "+ $k, from standard input"
systemctl restart claudam-control.service
echo "+ restarted claudam-control"
`

// scriptBackups lists the backups on the host: size, sha256, name.
const scriptBackups = `cd /var/lib/claudam/backups
for f in claudam-backup-*.tar.age cc-backup-*.tar.age; do
  [ -f "$f" ] || continue
  echo "$(stat -c %s "$f") $(sha256sum <"$f" | cut -d ' ' -f 1) $f"
done
`

const scriptCat = `cat -- "/var/lib/claudam/backups/$name"
`

// webValidate checks the Caddyfile of the current release as claudam-web,
// with the names in the control.env $1; with $2, that directory is mounted
// over /etc/claudam-web in a mount namespace of its own. It prints Caddy's
// output.
const webValidate = `web_validate() {
  c=/opt/claudam/current
  names=$(grep -E '^CLAUDAM_(PUBLIC_HOSTS|MAIN_DOMAIN|MAIN_SITE|USER_ORIGIN|SERVICE_DOMAIN)=' "$1")
  set -f
  set -- "${2:-}" env -i HOME=/var/lib/claudam-web XDG_DATA_HOME=/var/lib/claudam-web XDG_CONFIG_HOME=/var/lib/claudam-web \
    $names "$c/bin/caddy" validate --config "$c/host/Caddyfile" --adapter caddyfile
  set +f
  if [ -n "$1" ]; then
    unshare -m --propagation private sh -c 'mount --bind "$1" /etc/claudam-web && shift && exec runuser -u claudam-web -- "$@"' sh "$@" 2>&1 </dev/null
  else
    shift
    runuser -u claudam-web -- "$@" 2>&1 </dev/null
  fi
}
`

// webListens waits until claudam-web's process listens on every port
// given: a Caddy that cannot start exits only after systemctl returned.
const webListens = `web_listens() {
  i=0
  while [ $i -lt 60 ]; do
    pid=$(systemctl show -p MainPID --value claudam-web)
    up=1
    for p in "$@"; do ss -Hltnp "sport = :$p" | grep -q "pid=$pid," || up=0; done
    [ $up = 0 ] || return 0
    sleep 0.25
    i=$((i + 1))
  done
  return 1
}
restart_marked() {
  for u in claudam-control claudam-web; do
    if [ -e "$m/restart-$u" ]; then
      systemctl restart "$u"
      echo "+ restarted $u"
      rm -f "$m/restart-$u"
    fi
  done
}
`

// scriptServicesOn turns the work VM services on (09 §15.3 step 5) from a
// tar stream of the origin certificate, its key and the CA of the pull
// certificate. Everything is prepared next to its place, and Caddy checks
// it as claudam-web with the prepared directory mounted over the real one
// in a mount namespace of its own: until that passed nothing is changed.
// The markers in /run carry a restart that did not happen over to a rerun
// (as in scriptActivate).
const scriptServicesOn = webValidate + webListens + `cur=/opt/claudam/current
for f in services.caddy cloudflare-ips.caddy; do
  [ -f "$cur/host/$f" ] || { echo "release $(basename "$(readlink "$cur")") has no host/$f: upgrade first (09 §13.7)" >&2; exit 3; }
done
for u in claudam-control claudam-web; do
  systemctl is-enabled -q "$u" 2>/dev/null || { echo "$u is not enabled (stopped by claudam-deploy stop?)" >&2; exit 3; }
done
pid=$(systemctl show -p MainPID --value claudam-web)
other=$(ss -Hltnp 'sport = :80' | grep -v "pid=$pid," || true)
if [ -n "$other" ]; then
  echo "port 80 is taken; with the services on claudam-web listens there and would not start: $other" >&2
  exit 3
fi
w=/etc/claudam-web
n=$w.claudam-new
e=/etc/claudam/control.env
rm -rf "$n" "$e.claudam-new"
trap 'rm -rf "$n" "$e.claudam-new"; rmdir "$w" 2>/dev/null || true' EXIT
trap 'exit 1' HUP INT TERM PIPE
install -d -o root -g claudam-web -m 750 "$n"
tar -x -C "$n" --no-same-owner -f -
echo 'import /opt/claudam/current/host/services.caddy' >"$n/services.caddy"
for f in service-origin-pull-ca.crt service-origin.crt service-origin.key services.caddy; do
  chown root:claudam-web "$n/$f"
  chmod 644 "$n/$f"
done
chmod 640 "$n/service-origin.key"
{ grep -v '^CLAUDAM_SERVICE_DOMAIN=' "$e"; echo "CLAUDAM_SERVICE_DOMAIN=$domain"; } >"$e.claudam-new"
chmod 644 "$e.claudam-new"
[ -d "$w" ] || install -d -o root -g claudam-web -m 750 "$w"
if ! said=$(web_validate "$e.claudam-new" "$n"); then
  echo "caddy validate refused the configuration; nothing changed, nothing restarted: $(echo "$said" | tail -n 1)" >&2
  exit 3
fi
echo "= caddy validate accepts the configuration with the services on"
m=/run/claudam-deploy
mkdir -p "$m"
if [ "$(stat -c '%U:%G %a' "$w")" != "root:claudam-web 750" ]; then
  chown root:claudam-web "$w"
  chmod 750 "$w"
  echo "+ $w (root:claudam-web, 750)"
fi
for f in service-origin-pull-ca.crt service-origin.crt service-origin.key services.caddy; do
  if cmp -s "$n/$f" "$w/$f" && [ "$(stat -c '%U:%G %a' "$n/$f")" = "$(stat -c '%U:%G %a' "$w/$f")" ]; then continue; fi
  : >"$m/restart-claudam-web"
  mv -f "$n/$f" "$w/$f"
  echo "+ $w/$f"
done
if ! cmp -s "$e.claudam-new" "$e"; then
  : >"$m/restart-claudam-control"
  : >"$m/restart-claudam-web"
  mv -f "$e.claudam-new" "$e"
  echo "+ $e: CLAUDAM_SERVICE_DOMAIN=$domain"
fi
restart_marked
web_listens 443 80 || { echo "claudam-web does not listen on 443 and 80 (journalctl -u claudam-web on the host); claudam-deploy services-off undoes this" >&2; exit 1; }
echo "= claudam-web listens on 443 and 80"
`

// scriptServicesOff turns them off again (09 §15.6): the host is as it was
// before scriptServicesOn.
const scriptServicesOff = webListens + `w=/etc/claudam-web
e=/etc/claudam/control.env
m=/run/claudam-deploy
mkdir -p "$m"
rm -rf "$w.claudam-new" "$e.claudam-new"
for f in services.caddy service-origin.key service-origin.crt service-origin-pull-ca.crt; do
  [ -e "$w/$f" ] || continue
  : >"$m/restart-claudam-web"
  rm -f "$w/$f"
  echo "+ removed $w/$f"
done
rmdir "$w" 2>/dev/null || true
if grep -q '^CLAUDAM_SERVICE_DOMAIN=' "$e"; then
  : >"$m/restart-claudam-control"
  : >"$m/restart-claudam-web"
  grep -v '^CLAUDAM_SERVICE_DOMAIN=' "$e" >"$e.claudam-new"
  chmod 644 "$e.claudam-new"
  mv -f "$e.claudam-new" "$e"
  echo "+ $e: CLAUDAM_SERVICE_DOMAIN removed"
fi
for u in claudam-control claudam-web; do
  systemctl is-enabled -q "$u" 2>/dev/null || { rm -f "$m/restart-$u"; echo "= $u is stopped: not restarted"; }
done
restart_marked
systemctl is-enabled -q claudam-web 2>/dev/null || exit 0
web_listens 443 || { echo "claudam-web does not listen on 443 (journalctl -u claudam-web on the host)" >&2; exit 1; }
echo "= the work VM services are off; claudam-web listens on 443"
`

// scriptAdminState says where the web admin is now, and, while a move is
// under way, where it was before.
const scriptAdminState = envFunc + `echo "admin=$(value CLAUDAM_PUBLIC_HOSTS)"
echo "from=$(cat /run/claudam-deploy/admin-from 2>/dev/null || true)"
`

// scriptMoveAdmin gives the web admin the name $admin (09 §16.2). Caddy
// checks the new configuration before anything is changed; the name it had
// is written down first, so that a run that was cut off still knows where to
// go back to. The restart of claudam-control ends the sessions that began
// on another name (11 §2.4).
const scriptMoveAdmin = envFunc + webValidate + webListens + `e=/etc/claudam/control.env
t=/opt/claudam/current/host/control.env
if ! grep -q '@ADMIN_DOMAIN@' "$t"; then
  echo "release $(basename "$(readlink /opt/claudam/current)") knows the web admin on the main domain only: upgrade first (09 §13.7)" >&2
  exit 3
fi
for u in claudam-control claudam-web; do
  systemctl is-enabled -q "$u" 2>/dev/null || { echo "$u is not enabled (stopped by claudam-deploy stop?)" >&2; exit 3; }
done
now=$(value CLAUDAM_PUBLIC_HOSTS)
if [ "$(value CLAUDAM_USER_ORIGIN)" = "https://$admin" ]; then
  echo "the user portal is open on $admin: turn it off first (09 §16.5)" >&2
  exit 3
fi
rm -f "$e.claudam-new"
trap 'rm -f "$e.claudam-new"' EXIT
trap 'exit 1' HUP INT TERM PIPE
keep_portal
build_env "$t" >"$e.claudam-new"
chmod 644 "$e.claudam-new"
if ! said=$(web_validate "$e.claudam-new"); then
  echo "caddy validate refused the configuration; nothing changed, nothing restarted: $(echo "$said" | tail -n 1)" >&2
  exit 3
fi
m=/run/claudam-deploy
mkdir -p "$m"
if cmp -s "$e.claudam-new" "$e"; then
  echo "= $e: the web admin is at $admin"
else
  [ -e "$m/admin-from" ] || echo "$now" >"$m/admin-from"
  : >"$m/restart-claudam-control"
  : >"$m/restart-claudam-web"
  mv -f "$e.claudam-new" "$e"
  echo "+ $e: the web admin is at $admin (it was at $now)"
fi
restart_marked
web_listens 443 || { echo "claudam-web does not listen on 443 (journalctl -u claudam-web on the host)" >&2; exit 1; }
echo "= claudam-web listens on 443"
`

// scriptAdminCert waits until the web admin's page comes on $admin with a
// certificate this host trusts, as browsers do. It asks the host itself:
// whether the certificate authority reaches it from outside is what the
// certificate shows. Caddy asks for one at its start and again after a
// minute or two.
const scriptAdminCert = `i=0
until said=$(curl -sS --noproxy '*' --max-time 20 --resolve "$admin:443:127.0.0.1" -o /dev/null -w 'status %{http_code}' "https://$admin/" 2>&1) &&
    [ "$said" = "status 200" ]; do
  i=$((i + 1))
  if [ $i -ge 36 ]; then
    echo "https://$admin/ does not come with a certificate this host trusts: $said" >&2
    journalctl -u claudam-web --since "@$since" -o cat --no-pager 2>/dev/null | grep '"level":"error"' | grep -F "$admin" | tail -n 2 | cut -c1-600 >&2 || true
    exit 1
  fi
  sleep 5
done
echo "= https://$admin/ answers with a certificate this host trusts"
[ "$admin" = "$domain" ] ||
  echo "= https://$domain/: $(curl -sS --noproxy '*' --max-time 20 --resolve "$domain:443:127.0.0.1" -o /dev/null -w 'status %{http_code}' "https://$domain/" 2>&1 || true)"
`

// scriptAdminMoved ends the move: there is nothing to go back to any more.
const scriptAdminMoved = `rm -f /run/claudam-deploy/admin-from
`

// portalFunc is what the user portal's scripts share (09 §16.3, §16.5):
// swap writes control.env anew from $site and $user, once Caddy accepts it,
// and marks the services given for a restart; the markers carry one that
// did not happen over to the next run (as in scriptActivate).
const portalFunc = envFunc + webValidate + webListens + `e=/etc/claudam/control.env
cur=/opt/claudam/current
list=/etc/claudam/pilot-emails
m=/run/claudam-deploy
mkdir -p "$m"
rm -f "$e.claudam-new" "$list.claudam-new"
trap 'rm -f "$e.claudam-new" "$list.claudam-new"' EXIT
trap 'exit 1' HUP INT TERM PIPE
admin=$(value CLAUDAM_PUBLIC_HOSTS)
running() {
  for u in claudam-control claudam-web; do
    systemctl is-enabled -q "$u" 2>/dev/null || { echo "$u is not enabled (stopped by claudam-deploy stop?)" >&2; exit 3; }
  done
}
without_pilot() { echo "$user" | grep -v '^CLAUDAM_USER_PILOT_EMAILS_FILE=' || true; }
swap() {
  build_env "$cur/host/control.env" >"$e.claudam-new"
  chmod 644 "$e.claudam-new"
  if cmp -s "$e.claudam-new" "$e"; then
    echo "= $e"
    return 0
  fi
  if ! said=$(web_validate "$e.claudam-new"); then
    echo "caddy validate refused the configuration; nothing changed, nothing restarted: $(echo "$said" | tail -n 1)" >&2
    exit 3
  fi
  for u in "$@"; do : >"$m/restart-$u"; done
  mv -f "$e.claudam-new" "$e"
  echo "+ $e"
}
`

// scriptPortalState says what the host has of the user portal. The list of
// the restricted trial is not read, only whether it is there.
const scriptPortalState = envFunc + `echo "admin=$(value CLAUDAM_PUBLIC_HOSTS)"
echo "site=$(value CLAUDAM_MAIN_SITE)"
echo "origin=$(value CLAUDAM_USER_ORIGIN)"
echo "contact=$(value CLAUDAM_USER_CONTACT)"
echo "pilot=$(value CLAUDAM_USER_PILOT_EMAILS_FILE)"
if [ -f /opt/claudam/current/host/main-portal.caddy ] && [ -f /opt/claudam/current/portal/index.html ]; then echo pages=yes; else echo pages=no; fi
`

// scriptPortalOn opens the user portal on the main domain (09 §16.3 step 2).
const scriptPortalOn = portalFunc + `running
if [ ! -f "$cur/host/main-portal.caddy" ] || [ ! -f "$cur/portal/index.html" ]; then
  echo "release $(basename "$(readlink "$cur")") has no user portal: upgrade first (09 §13.7)" >&2
  exit 3
fi
if [ "$admin" = "$domain" ]; then
  echo "the web admin is still on $domain: move it first (claudam-deploy move-admin, 09 §16.2)" >&2
  exit 3
fi
keep_portal
pilot=$(echo "$user" | grep '^CLAUDAM_USER_PILOT_EMAILS_FILE=' || true)
site=portal
user="CLAUDAM_USER_ORIGIN=https://$domain
CLAUDAM_USER_CONTACT=$contact"
[ -z "$pilot" ] || user="$user
$pilot"
swap claudam-control claudam-web
restart_marked
web_listens 443 || { echo "claudam-web does not listen on 443 (journalctl -u claudam-web on the host)" >&2; exit 1; }
echo "= claudam-web listens on 443"
`

// scriptPortalUp asks the host itself for the user portal, as a browser
// would: the certificate, claudam-control's answer, the page, and that the
// web admin's API is not there. The certificate is the one of the closed
// page; a new one takes Caddy a minute or two.
const scriptPortalUp = `ask() { curl -sS --noproxy '*' --max-time 20 --resolve "$domain:443:127.0.0.1" "$@"; }
status() { ask -o /dev/null -w 'status %{http_code}' "https://$domain$1" 2>&1 || true; }
i=0
until said=$(status /api/user/v1/options) && [ "$said" = "status 200" ]; do
  i=$((i + 1))
  if [ $i -ge 36 ]; then
    echo "https://$domain/api/user/v1/options: $said" >&2
    exit 1
  fi
  sleep 5
done
echo "= https://$domain/api/user/v1/options: $said, with a certificate this host trusts"
if ! ask "https://$domain/" | grep -qF "$mark"; then
  echo "https://$domain/ is not the user portal's page" >&2
  exit 1
fi
echo "= https://$domain/ is the user portal's page"
said=$(status /api/v1/status/brief)
if [ "$said" != "status 404" ]; then
  echo "the web admin's API answers on $domain: $said" >&2
  exit 1
fi
echo "= the web admin's API is not on $domain ($said)"
`

// scriptPortalOff closes it again (09 §16.5): the main domain says "not
// open", and the list of the restricted trial is gone. Accounts stay.
const scriptPortalOff = portalFunc + `site=closed
user=
swap claudam-control claudam-web
if [ -e "$list" ]; then
  rm -f "$list"
  echo "+ removed $list"
fi
for u in claudam-control claudam-web; do
  systemctl is-enabled -q "$u" 2>/dev/null || { rm -f "$m/restart-$u"; echo "= $u is stopped: not restarted"; }
done
restart_marked
systemctl is-enabled -q claudam-web 2>/dev/null || exit 0
web_listens 443 || { echo "claudam-web does not listen on 443 (journalctl -u claudam-web on the host)" >&2; exit 1; }
echo "= the user portal is closed; claudam-web listens on 443"
`

// scriptPilotOn installs the list of the restricted trial from standard
// input and makes claudam-control read it, which it does at its start only
// (09 §16.3 step 4). The output has the number of addresses, never one.
const scriptPilotOn = portalFunc + `running
keep_portal
if [ "$site" != portal ]; then
  echo "the user portal is not open: claudam-deploy portal-on first (09 §16.3)" >&2
  exit 3
fi
(umask 077; cat >"$list.claudam-new")
if [ "$(wc -l <"$list.claudam-new" | tr -d ' ')" != "$count" ]; then
  echo "the list arrived incomplete; nothing changed" >&2
  exit 3
fi
chown root:claudam-control "$list.claudam-new"
chmod 640 "$list.claudam-new"
if cmp -s "$list.claudam-new" "$list" && [ "$(stat -c '%U:%G %a' "$list")" = "root:claudam-control 640" ]; then
  echo "= $list ($count addresses)"
else
  : >"$m/restart-claudam-control"
  mv -f "$list.claudam-new" "$list"
  echo "+ $list ($count addresses), from standard input"
fi
user="$(without_pilot)
CLAUDAM_USER_PILOT_EMAILS_FILE=$list"
swap claudam-control
restart_marked
`

// scriptPilotOff ends the trial (09 §16.3 step 7). The restart drops the
// registrations that were under way: they are in memory only.
const scriptPilotOff = portalFunc + `running
keep_portal
user=$(without_pilot)
swap claudam-control
if [ -e "$list" ]; then
  rm -f "$list"
  echo "+ removed $list"
fi
restart_marked
`

// scriptPortalReach tries, on the host, what the portal needs of others: the
// place where Google's codes are redeemed, and the SMTP server $smtp with
// the TLS the mailer wants (12 §4). Nothing is sent and nobody logs in.
const scriptPortalReach = `if said=$(curl -sS --noproxy '*' --max-time 20 -o /dev/null -w 'HTTP %{http_code}' https://oauth2.googleapis.com/token 2>&1); then
  echo "google=ok $said"
else
  echo "google=failed $said"
fi
[ -n "$smtp" ] || exit 0
set -- -connect "$smtp" -servername "${smtp%:*}" -verify_hostname "${smtp%:*}" -verify_return_error -brief
[ "${smtp##*:}" = 465 ] || set -- "$@" -starttls smtp
code=0
said=$(timeout 20 openssl s_client "$@" 2>&1 </dev/null) || code=$?
said=$(echo "$said" | tr '\n' ' ' | cut -c1-400)
case $code in
  0) echo "smtp=ok $said" ;;
  124) echo "smtp=failed no answer within 20 seconds" ;;
  *) echo "smtp=failed $said" ;;
esac
`

// scriptServicesState is what services-check reads on the host: the files,
// the variable, and the address ranges Caddy takes for Cloudflare's.
const scriptServicesState = `w=/etc/claudam-web
echo "dir=$(stat -c '%U:%G %a' "$w" 2>/dev/null || true)"
for f in services.caddy service-origin.crt service-origin.key service-origin-pull-ca.crt; do
  echo "file=$f $(stat -c '%U:%G %a' "$w/$f" 2>/dev/null || echo missing)"
done
echo "domain=$(sed -n 's/^CLAUDAM_SERVICE_DOMAIN=//p' /etc/claudam/control.env)"
echo "admin=$(sed -n 's/^CLAUDAM_PUBLIC_HOSTS=//p' /etc/claudam/control.env)"
for u in claudam-control claudam-web; do echo "unit=$u $(systemctl is-active "$u" || true)"; done
grep -v '^#' /opt/claudam/current/host/cloudflare-ips.caddy 2>/dev/null | grep -oE '[0-9a-f.:]+/[0-9]+' | sed 's/^/range=/' || true
`
