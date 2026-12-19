// Package fakessh is an SSH server for enrollment tests. It runs each
// command with the local sh against a temporary root, as sshd on a PVE host
// would against /. Commands the host would run from its own packages are
// shims that log their arguments: systemctl, which also keeps which units
// are active and enabled and refuses units whose files or programs are
// missing, and pvesh, which keeps PVE's users, roles, ACL and tokens.
package fakessh

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"
)

// Host is one fake host.
type Host struct {
	Root     string // the host's "/"
	Fake     string // CLAUDAM_FAKE_DIR: canned outputs and the call log
	Bin      string // shims
	Password string

	ln     net.Listener
	hostFP string

	mu        sync.Mutex
	cmds      []string
	pwLogins  int
	keyLogins int
	dropOn    func(cmd string) bool
}

// New starts a fake host that accepts root with password.
func New(t testing.TB, password string) *Host {
	t.Helper()
	base := t.TempDir()
	h := &Host{Root: filepath.Join(base, "root"), Fake: filepath.Join(base, "fake"), Bin: filepath.Join(base, "bin"), Password: password}
	for _, d := range []string{h.Root + "/etc/pve/priv", h.Fake, h.Bin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	shims := map[string]string{
		"systemctl": systemctlShim,
		"pvesh":     FakePVESH,
	}
	if _, err := exec.LookPath("sha256sum"); err != nil {
		shims["sha256sum"] = "#!/bin/sh\nexec shasum -a 256 \"$@\"\n"
	}
	for n, s := range shims {
		if err := os.WriteFile(filepath.Join(h.Bin, n), []byte(s), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	h.hostFP = ssh.FingerprintSHA256(signer.PublicKey())
	cfg := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, pw []byte) (*ssh.Permissions, error) {
			if c.User() == "root" && h.Password != "" && string(pw) == h.Password {
				h.mu.Lock()
				h.pwLogins++
				h.mu.Unlock()
				return nil, nil
			}
			return nil, errors.New("denied")
		},
		PublicKeyCallback: func(c ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			b, _ := os.ReadFile(h.Root + "/etc/pve/priv/authorized_keys")
			for len(b) > 0 {
				k, _, _, rest, err := ssh.ParseAuthorizedKey(b)
				if err != nil {
					break
				}
				if bytes.Equal(k.Marshal(), key.Marshal()) {
					h.mu.Lock()
					h.keyLogins++
					h.mu.Unlock()
					return nil, nil
				}
				b = rest
			}
			return nil, errors.New("denied")
		},
	}
	cfg.AddHostKey(signer)
	h.ln, err = net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.ln.Close() })
	go h.serve(cfg)
	return h
}

// Port is the SSH port.
func (h *Host) Port() int { return h.ln.Addr().(*net.TCPAddr).Port }

// Fingerprint is the host key fingerprint.
func (h *Host) Fingerprint() string { return h.hostFP }

// DropOn makes the server close the connection instead of running a
// command for which f returns true (nil: never).
func (h *Host) DropOn(f func(cmd string) bool) {
	h.mu.Lock()
	h.dropOn = f
	h.mu.Unlock()
}

// PasswordLogins counts successful password logins.
func (h *Host) PasswordLogins() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.pwLogins
}

// Commands returns every command received, one per line.
func (h *Host) Commands() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return strings.Join(h.cmds, "\n")
}

// Read reads a file under the host's root.
func (h *Host) Read(path string) string {
	b, _ := os.ReadFile(h.Root + path)
	return string(b)
}

// Calls is the log written by the shims and fake programs.
func (h *Host) Calls() string {
	b, _ := os.ReadFile(filepath.Join(h.Fake, "calls"))
	return string(b)
}

func (h *Host) serve(cfg *ssh.ServerConfig) {
	for {
		c, err := h.ln.Accept()
		if err != nil {
			return
		}
		go h.conn(c, cfg)
	}
}

func (h *Host) conn(nc net.Conn, cfg *ssh.ServerConfig) {
	sc, chans, reqs, err := ssh.NewServerConn(nc, cfg)
	if err != nil {
		_ = nc.Close()
		return
	}
	go ssh.DiscardRequests(reqs)
	for nch := range chans {
		if nch.ChannelType() != "session" {
			_ = nch.Reject(ssh.UnknownChannelType, "")
			continue
		}
		ch, creqs, err := nch.Accept()
		if err != nil {
			continue
		}
		go func() {
			for r := range creqs {
				if r.Type != "exec" {
					_ = r.Reply(false, nil)
					continue
				}
				var p struct{ Command string }
				_ = ssh.Unmarshal(r.Payload, &p)
				_ = r.Reply(true, nil)
				h.mu.Lock()
				h.cmds = append(h.cmds, p.Command)
				drop := h.dropOn != nil && h.dropOn(p.Command)
				h.mu.Unlock()
				if drop {
					_ = sc.Close()
					return
				}
				cmd := exec.Command("sh", "-c", p.Command)
				cmd.Env = []string{"PATH=" + h.Bin + ":/usr/bin:/bin:/usr/sbin:/sbin", "CLAUDAM_FAKE_DIR=" + h.Fake,
					"CLAUDAM_FAKE_ROOT=" + h.Root, "LC_ALL=C"}
				cmd.Stdin, cmd.Stdout, cmd.Stderr = ch, ch, ch.Stderr()
				code := 0
				if err := cmd.Run(); err != nil {
					code = 1
					var ee *exec.ExitError
					if errors.As(err, &ee) {
						code = ee.ExitCode()
					}
				}
				_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{uint32(code)}))
				_ = ch.Close()
				return
			}
		}()
	}
}

// FakeAgent is an agent program answering `init` and `probe` from
// init.json and probe.json in CLAUDAM_FAKE_DIR (`probe --trial` from
// trial.json). With `probe --record DIR` it
// copies record.json (if present) into DIR, next to a file that is not JSON.
const FakeAgent = `#!/bin/sh
echo "claudam-agent $1" >> "$CLAUDAM_FAKE_DIR/calls"
case "$1" in
init) cat "$CLAUDAM_FAKE_DIR/init.json" ;;
probe)
	if [ "$2" = "--record" ] && [ -f "$CLAUDAM_FAKE_DIR/record.json" ]; then
		cp "$CLAUDAM_FAKE_DIR/record.json" "$3/_version.json"
		printf 'not json' > "$3/_bad.json"
	fi
	case " $* " in
	*" --trial "*) echo "claudam-agent probe --trial" >> "$CLAUDAM_FAKE_DIR/calls"; cat "$CLAUDAM_FAKE_DIR/trial.json" ;;
	*) cat "$CLAUDAM_FAKE_DIR/probe.json" ;;
	esac ;;
*) exit 2 ;;
esac
`

// Units reports the units the systemctl shim has as active and as
// enabled, sorted.
func (h *Host) Units() (active, enabled []string) {
	list := func(d string) []string {
		ents, _ := os.ReadDir(filepath.Join(h.Fake, "systemd", d))
		var out []string
		for _, e := range ents {
			out = append(out, e.Name())
		}
		return out
	}
	return list("active"), list("enabled")
}

// SetUnit marks a unit active and enabled (or neither) in the systemctl
// shim, as if systemd had started it at boot.
func (h *Host) SetUnit(unit string, active, enabled bool) error {
	for d, on := range map[string]bool{"active": active, "enabled": enabled} {
		p := filepath.Join(h.Fake, "systemd", d, unit)
		if !on {
			if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// systemctlShim logs every call and keeps the active and enabled units in
// CLAUDAM_FAKE_DIR/systemd. Like systemd it refuses to start, stop, enable
// or disable a unit without a file under CLAUDAM_FAKE_ROOT/etc/systemd/system,
// and to start one whose ExecStartPre=/ExecStart= program, or whose
// --config file, is missing under the root. list-units prints
// CLAUDAM_FAKE_DIR/list-units when it exists.
const systemctlShim = `#!/bin/sh
echo "systemctl $*" >> "$CLAUDAM_FAKE_DIR/calls"
st="$CLAUDAM_FAKE_DIR/systemd"
mkdir -p "$st/active" "$st/enabled"
root="${CLAUDAM_FAKE_ROOT:-}"
dir="$root/etc/systemd/system"
verb=""
units=""
quiet=""
for a in "$@"; do
	case "$a" in
	-q | --quiet) quiet=1 ;;
	-*) ;;
	*)
		if [ -z "$verb" ]; then verb="$a"; else
			case "$a" in *.*) ;; *) a="$a.service" ;; esac
			units="$units $a"
		fi ;;
	esac
done
have() {
	if [ -n "$root" ] && [ ! -f "$dir/$1" ]; then
		echo "Unit $1 not found." >&2
		exit 5
	fi
}
startable() {
	[ -n "$root" ] || return 0
	sed -n 's/^ExecStart\(Pre\)\{0,1\}=//p' "$dir/$1" | while read -r cmd rest; do
		[ -n "$cmd" ] || continue
		if [ ! -x "$root$cmd" ]; then
			echo "Job for $1 failed: $cmd is missing" >&2
			exit 1
		fi
		case " $rest " in
		*" --config "*)
			c=${rest#*--config }
			c=${c%% *}
			if [ ! -f "$root$c" ]; then
				echo "Job for $1 failed: $c is missing" >&2
				exit 1
			fi ;;
		esac
	done
}
case "$verb" in
start | restart)
	for u in $units; do
		have "$u"
		startable "$u" || exit 1
		: >"$st/active/$u"
	done ;;
stop)
	for u in $units; do
		have "$u"
		rm -f "$st/active/$u"
	done ;;
enable)
	for u in $units; do
		have "$u"
		: >"$st/enabled/$u"
	done ;;
disable)
	for u in $units; do
		have "$u"
		rm -f "$st/enabled/$u"
	done ;;
is-active)
	for u in $units; do
		if [ -e "$st/active/$u" ]; then [ -n "$quiet" ] || echo active; else [ -n "$quiet" ] || echo inactive; exit 3; fi
	done ;;
is-enabled)
	for u in $units; do
		if [ -e "$st/enabled/$u" ]; then [ -n "$quiet" ] || echo enabled; else [ -n "$quiet" ] || echo disabled; exit 1; fi
	done ;;
list-units)
	if [ -f "$CLAUDAM_FAKE_DIR/list-units" ]; then cat "$CLAUDAM_FAKE_DIR/list-units"; fi ;;
esac
exit 0
`

// FakePVESH is pvesh for the PVE access objects the enroller touches
// (04 §3.1, §15.5): users, roles, ACL, tokens, kept in
// CLAUDAM_FAKE_DIR/pve.json. Like PVE (07 §2.28) deleting a user drops its
// ACL and tokens but leaves the token secret in "tokencfg"; deleting a
// role leaves the ACL lines, which are not listed any more. A line of
// CLAUDAM_FAKE_DIR/pvesh-fail that occurs in the arguments makes that call
// fail. Every call is logged to CLAUDAM_FAKE_DIR/calls.
const FakePVESH = `#!/usr/bin/perl
use strict;
use warnings;
use JSON::PP;
my $dir = $ENV{CLAUDAM_FAKE_DIR} or die "no CLAUDAM_FAKE_DIR\n";
open(my $log, '>>', "$dir/calls") or die "calls: $!\n";
print $log "pvesh @ARGV\n";
close $log;
if (open(my $f, '<', "$dir/pvesh-fail")) {
	while (my $l = <$f>) {
		chomp $l;
		next if $l eq '';
		if (index("@ARGV", $l) >= 0) { print STDERR "fake pvesh failure: $l\n"; exit 255; }
	}
}
my $json = JSON::PP->new->canonical;
my $file = "$dir/pve.json";
my $s = { roles => {}, users => {}, acl => [], tokencfg => {} };
if (open(my $f, '<', $file)) { local $/; $s = $json->decode(<$f>); close $f; }
sub save {
	open(my $f, '>', "$file.tmp") or die "$!\n";
	print $f $json->encode($s);
	close $f;
	rename("$file.tmp", $file) or die "$!\n";
}
sub out { print $json->encode($_[0]), "\n"; exit 0; }
sub fail { print STDERR "$_[0]\n"; exit 255; }
sub sorted { return join(',', sort grep { $_ ne '' } split(/,/, $_[0] // '')); }
my ($verb, $path, @rest) = @ARGV;
my %o;
while (@rest) { my $k = shift @rest; $k =~ s/^--//; $o{$k} = shift @rest; }
$verb //= '';
$path //= '';
if ($verb eq 'get' && $path eq '/access/roles') {
	out([ map { { roleid => $_, privs => $s->{roles}{$_}, special => 0 } } sort keys %{ $s->{roles} } ]);
}
if ($verb eq 'create' && $path eq '/access/roles') {
	fail("role '$o{roleid}' already exists") if exists $s->{roles}{ $o{roleid} };
	$s->{roles}{ $o{roleid} } = sorted($o{privs}); save(); exit 0;
}
if ($path =~ m{^/access/roles/([^/]+)$}) {
	my $id = $1;
	fail("role '$id' does not exist") unless exists $s->{roles}{$id};
	if ($verb eq 'set') { $s->{roles}{$id} = sorted($o{privs}); save(); exit 0; }
	if ($verb eq 'delete') { delete $s->{roles}{$id}; save(); exit 0; }
}
if ($verb eq 'get' && $path eq '/access/users') {
	out([ map { { userid => $_, comment => $s->{users}{$_}{comment}, enable => 1 } } sort keys %{ $s->{users} } ]);
}
if ($verb eq 'create' && $path eq '/access/users') {
	fail("create user failed: user '$o{userid}' already exists") if exists $s->{users}{ $o{userid} };
	$s->{users}{ $o{userid} } = { comment => $o{comment} // '', tokens => {} }; save(); exit 0;
}
if ($verb eq 'delete' && $path =~ m{^/access/users/([^/]+)$}) {
	my $u = $1;
	delete $s->{users}{$u};
	$s->{acl} = [ grep { $_->{ugid} ne $u } @{ $s->{acl} } ];
	save(); exit 0;
}
if ($verb eq 'get' && $path eq '/access/acl') {
	out([ grep { exists $s->{roles}{ $_->{roleid} } && exists $s->{users}{ $_->{ugid} } } @{ $s->{acl} } ]);
}
if ($verb eq 'set' && $path eq '/access/acl') {
	my ($u, $r) = ($o{users}, $o{roles});
	fail("user '$u' does not exist") unless exists $s->{users}{$u};
	fail("role '$r' does not exist") unless exists $s->{roles}{$r};
	my $p = $o{propagate} // 1;
	$s->{acl} = [ grep { !($_->{path} eq $o{path} && $_->{ugid} eq $u && $_->{roleid} eq $r) } @{ $s->{acl} } ];
	push @{ $s->{acl} }, { path => $o{path}, type => 'user', ugid => $u, roleid => $r, propagate => $p + 0 };
	save(); exit 0;
}
if ($path =~ m{^/access/users/([^/]+)/token(?:/([^/]+))?$}) {
	my ($u, $t) = ($1, $2);
	fail("no such user ('$u')") unless exists $s->{users}{$u};
	my $tok = $s->{users}{$u}{tokens};
	if ($verb eq 'get' && !defined $t) {
		out([ map { { tokenid => $_, privsep => $tok->{$_}{privsep} } } sort keys %$tok ]);
	}
	if ($verb eq 'create' && defined $t) {
		fail("Token already exists.") if exists $tok->{$t};
		my $v = sprintf('%08x-%04x-%04x-%04x-%04x%08x', map { int(rand(2**32)) % (2**($_)) } 32, 16, 16, 16, 16, 32);
		$tok->{$t} = { privsep => ($o{privsep} // 1) + 0 };
		$s->{tokencfg}{"$u!$t"} = $v;
		save();
		out({ 'full-tokenid' => "$u!$t", info => { privsep => ($o{privsep} // 1) + 0 }, value => $v });
	}
	if ($verb eq 'delete' && defined $t) {
		fail("no such token '$t' for user '$u'") unless exists $tok->{$t};
		delete $tok->{$t};
		delete $s->{tokencfg}{"$u!$t"};
		save(); exit 0;
	}
}
fail("fake pvesh: unsupported call: @ARGV");
`
