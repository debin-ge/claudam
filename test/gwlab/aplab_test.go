//go:build gwlab

package gwlab

// The access point template lab (10 M8-04, 04 §14.9): the Access recipe
// exactly as the Template controller runs it, on the real Alpine cloud
// image in QEMU on this Mac, then an access point cloned from the sealed
// disk with the embedded claudam-ap. Run with `make aplab`; slow, not in ci.
//
// The access point sits on QEMU's user network 10.0.0.0/8 with this Mac at
// 10.221.1.1 (plat's .1). One group's port is forwarded from
// 127.0.0.1 here; the relay 10.200.1.17:2222 is a guestfwd to an SSH
// server in this test that plays the work VM. So a tenant's login runs
// the whole chain: tenant → the group's sshd → claudam-ap connect → ssh → "work".

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"claudam/internal/core"
	"claudam/internal/guest"
	"claudam/internal/guest/apapi"
	"claudam/internal/resources"
	"claudam/internal/resources/fixture"
)

const (
	apVMID    = 19003
	apMAC     = "BC:24:11:AA:BB:04"
	apTenant  = "aB3xQ9"
	apSlot    = 7
	relayAddr = "10.200.1.17"
)

type sshKey struct {
	pem    string
	signer ssh.Signer
}

func newSSHKey(t *testing.T) sshKey {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	blk, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return sshKey{string(pem.EncodeToMemory(blk)), s}
}

func (k sshKey) pub() string {
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k.signer.PublicKey())))
}

// body is a stretch of the key's base64, for the log search.
func (k sshKey) body() string {
	lines := strings.Split(strings.TrimSpace(k.pem), "\n")
	return lines[2]
}

type apLab struct {
	t        *testing.T
	root     *testing.T
	dir      string
	cache    string
	alpine   string
	tpl      string
	ap       *VM
	apDisk   string
	nets     []string
	fwdPort  int // 127.0.0.1:fwdPort → the group's port on the access point
	work     *workServer
	tenant   sshKey
	platform sshKey
	host     sshKey
	workHost sshKey
	apply    apapi.ApplyInput
	put      apapi.AccountPutInput
	notes    []string
}

func (l *apLab) note(f string, a ...any) {
	s := fmt.Sprintf(f, a...)
	l.notes = append(l.notes, s)
	l.t.Log(s)
}

func oneLine(s string) string { return strings.ReplaceAll(strings.TrimSpace(s), "\n", " | ") }

func TestAccessLab(t *testing.T) {
	dir, _ := filepath.Abs(".work-ap")
	_ = os.RemoveAll(dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	cache := os.Getenv("CLAUDAM_GWLAB_CACHE")
	if cache == "" {
		home, _ := os.UserHomeDir()
		cache = filepath.Join(home, "Library", "Caches", "claudam-gwlab")
	}
	if err := os.MkdirAll(cache, 0o755); err != nil {
		t.Fatal(err)
	}
	l := &apLab{t: t, root: t, dir: dir, cache: cache}
	defer func() {
		_ = os.WriteFile(filepath.Join(dir, "notes.txt"), []byte(strings.Join(l.notes, "\n")+"\n"), 0o644)
	}()
	steps := []struct {
		name string
		fn   func(t *testing.T)
	}{
		{"template", l.buildTemplate},
		{"boot", l.boot},
		{"apply", l.applyStep},
		{"account", l.account},
		{"login", l.login},
		{"logrotate", l.logrotate},
		{"reboot", l.reboot},
		{"secrets", l.secrets},
	}
	for _, s := range steps {
		start := time.Now()
		ok := t.Run(s.name, func(t *testing.T) { l.t = t; s.fn(t) })
		l.t = t
		l.note("step %s: ok=%v in %v", s.name, ok, time.Since(start).Round(time.Second))
		if !ok {
			return
		}
	}
}

// ---------- template: the Access recipe as the Template controller runs it ----------

func (l *apLab) buildTemplate(t *testing.T) {
	spec := fixture.AccessTemplateSpec()
	l.alpine = fetchAlpine(t, l.cache, spec.Image.URL)
	recipe, err := guest.RecipeFor(&spec)
	if err != nil {
		t.Fatal(err)
	}
	apTool, err := guest.AP()
	if err != nil {
		t.Fatal(err)
	}
	files, err := guest.BuildISOFiles(resources.RoleAccess, apVMID, buildAddr, buildGW, apTool)
	if err != nil {
		t.Fatal(err)
	}
	iso, err := guest.BuildISO(l.dir, files)
	if err != nil {
		t.Fatal(err)
	}
	isoPath := filepath.Join(l.dir, guest.ISOName(core.Claudam, apVMID))
	if err := os.WriteFile(isoPath, iso, 0o644); err != nil {
		t.Fatal(err)
	}
	l.tpl = filepath.Join(l.dir, "tpl.qcow2")
	overlay(t, l.alpine, l.tpl, fmt.Sprintf("%dG", recipe.ResizeGiB))
	b := &VM{Name: "build", Dir: l.dir, Disk: l.tpl, ISO: isoPath, MiB: int(spec.Sizes.MemoryMiB), Nets: []string{
		"-netdev", "user,id=n0,net=10.200.1.0/24,host=" + buildGW,
		"-device", "virtio-net-pci,netdev=n0,mac=" + strings.ToLower(guest.BuildMAC(apVMID)) + ",romfile="}}
	b.Start(t)
	waitUp(t, b, 15*time.Minute)
	// What the image brings, before the recipe touches it.
	out := sh(t, b, time.Minute, `apk info -v 2>/dev/null | grep -E '^(openssh|dropbear|busybox-openrc|tiny-cloud)' | sort | tr '\n' ' '; echo
for l in sysinit boot default; do printf '%s: ' "$l"; ls /etc/runlevels/$l | tr '\n' ' '; echo; done
grep -E '^(alpine|root):' /etc/passwd | cut -d: -f1,7 | tr '\n' ' '; echo
cat /etc/conf.d/syslog 2>/dev/null | grep -v '^#' | grep . ; echo
ls /etc/logrotate.d 2>/dev/null | tr '\n' ' '; echo`)
	l.note("template: the image before the recipe: %s", oneLine(out))
	for _, c := range recipe.Install {
		start := time.Now()
		r := shR(t, b, c.Timeout*slow, c.Script)
		l.note("template: install %s exit %d in %v", c.Name, r.Exit, time.Since(start).Round(time.Second))
		if r.Exit != 0 {
			t.Fatalf("install %s: exit %d\nstdout: %s\nstderr: %s", c.Name, r.Exit, r.Stdout, r.Stderr)
		}
	}
	// 04 §14.9: the packages step upgrades the image's openssh, so nothing
	// of it is left behind the repository.
	if out := sh(t, b, 5*time.Minute, `apk upgrade --no-cache --simulate $(apk info 2>/dev/null | grep '^openssh') 2>&1; apk info -v 2>/dev/null | grep '^openssh' | sort | tr '\n' ' '`); strings.Contains(out, "Upgrading") {
		t.Fatalf("openssh not at the repository's version after the recipe:\n%s", out)
	} else {
		l.note("template: openssh after the packages step: %s", oneLine(out))
	}
	// The self-test catches what 04 §14.9 says it checks. With openssh at
	// the repository's revision, openssh-server-pam can be added too.
	self := recipe.Install[len(recipe.Install)-1]
	for _, inj := range []struct{ name, breakIt, undo, want string }{
		{"openssh-server-pam", "apk add --no-cache openssh-server-pam", "apk del --no-cache openssh-server-pam", "openssh-server-pam is installed"},
		{"sshd in default", "rc-update add sshd default", "rc-update del sshd default", "sshd is in a runlevel"},
		{"common.conf rejected", "mv /usr/sbin/sshd /usr/sbin/sshd.real && printf '#!/bin/sh\\nexit 255\\n' > /usr/sbin/sshd && chmod 755 /usr/sbin/sshd",
			"mv /usr/sbin/sshd.real /usr/sbin/sshd", "sshd -t rejected"},
	} {
		sh(t, b, 5*time.Minute, "set -e\n"+inj.breakIt+"\n")
		r := shR(t, b, self.Timeout*slow, self.Script)
		sh(t, b, 5*time.Minute, "set -e\n"+inj.undo+"\n")
		l.note("template: self-test with %s: exit %d %s", inj.name, r.Exit, oneLine(r.Stdout))
		if r.Exit != guest.ExitSelfTest || !strings.Contains(r.Stdout, inj.want) {
			t.Fatalf("self-test with %s: exit %d %q", inj.name, r.Exit, r.Stdout)
		}
	}
	if r := shR(t, b, self.Timeout*slow, self.Script); r.Exit != 0 {
		t.Fatalf("self-test after the injections: %d %s", r.Exit, r.Stdout)
	}
	// The image's own sshd made host keys on this first boot, before the
	// files step took it out of the runlevels; cleanup removes them and
	// the boot step checks they are gone. The self-test's key lives in its
	// own directory.
	if out := sh(t, b, time.Minute, `ls /run/claudam-ap-selftest 2>&1 || true`); !strings.Contains(out, "No such file") {
		t.Fatalf("self-test left files behind: %s", out)
	}
	r := shR(t, b, recipe.Packages.Timeout*slow, recipe.Packages.Script)
	inv := guest.ParseInventory(r.Stdout, recipe.PackageNames)
	l.note("template: inventory %+v", inv)
	if inv.AP == "" || len(inv.Packages) != len(recipe.PackageNames) {
		t.Fatalf("inventory %+v from %q", inv, r.Stdout)
	}
	out = sh(t, b, time.Minute, `df -h / | tail -1; cat /etc/alpine-release; apk info -v 2>/dev/null | grep -E '^openssh' | sort | tr '\n' ' '`)
	l.note("template: root fs, release, ssh packages: %s", oneLine(out))
	for _, c := range recipe.Seal {
		rr := shR(t, b, c.Timeout*slow, c.Script)
		l.note("template: seal %s exit %d", c.Name, rr.Exit)
		if rr.Exit != 0 {
			t.Fatalf("seal %s: %d %s %s", c.Name, rr.Exit, rr.Stdout, rr.Stderr)
		}
	}
	b.Stop(t, 3*time.Minute)
}

// ---------- the access point, cloned from the sealed disk ----------

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func (l *apLab) boot(t *testing.T) {
	l.tenant, l.platform, l.host, l.workHost = newSSHKey(t), newSSHKey(t), newSSHKey(t), newSSHKey(t)
	l.work = startWorkServer(t, l.workHost.signer, l.platform.signer.PublicKey())
	l.root.Cleanup(l.work.close)
	l.fwdPort = freePort(t)
	port := core.AccessPort(core.AccessBasePortDefault, apSlot)
	l.nets = []string{
		"-netdev", fmt.Sprintf("user,id=n0,net=10.0.0.0/8,host=%s,hostfwd=tcp:127.0.0.1:%d-%s:%d,guestfwd=tcp:%s:%d-cmd:/usr/bin/nc 127.0.0.1 %d",
			core.PlatGateway(1), l.fwdPort, core.PlatformAddress(1), port, relayAddr, core.RelayPort, l.work.port),
		"-device", "virtio-net-pci,netdev=n0,mac=" + strings.ToLower(apMAC) + ",romfile="}
	l.apDisk = filepath.Join(l.dir, "ap.qcow2")
	overlay(t, l.tpl, l.apDisk, "")
	l.ap = &VM{Name: "ap", Dir: l.dir, Disk: l.apDisk, MiB: 2048, Nets: l.nets}
	l.ap.Start(l.root)
	waitUp(t, l.ap, 15*time.Minute)
	// 04 §14.9: an access point nobody configured listens on nothing.
	out := sh(t, l.ap, 2*time.Minute, `set -u
echo "sshd procs: $(pidof sshd || echo none)"
echo "listeners: $(netstat -ltn 2>/dev/null | awk 'NR>2 {print $4}' | tr '\n' ' ')"
echo "host keys: $(ls /etc/ssh/ssh_host_* 2>/dev/null | wc -l) sshd_config: $(ls /etc/ssh/sshd_config 2>/dev/null || echo none)"
echo "runlevel sshd: $(ls /etc/runlevels/*/sshd 2>/dev/null || echo none)"
for s in qemu-guest-agent nftables chronyd crond syslog; do printf '%s=%s ' "$s" "$(rc-service "$s" status 2>/dev/null | awk '{print $NF}')"; done; echo
echo "boot: $(ls /etc/runlevels/boot | tr '\n' ' ')"
echo "default: $(ls /etc/runlevels/default | tr '\n' ' ')"
echo "rules: $(nft list ruleset | grep -cE 'accept|policy drop') $(nft list tables | tr '\n' ' ')"
echo "group: $(grep '^claudamtenant:' /etc/group) etc/claudam-ap: $(stat -c '%a %U' /etc/claudam-ap)"
echo "pam: $(apk info -e openssh-server-pam || echo absent)"
echo "syslogd: $(ps -o args | grep '[s]yslogd')"
echo "messages: $(stat -c '%a %s' /var/log/messages 2>/dev/null)"
echo "guest-exec umask: $(umask)"
echo "tiny-cloud: $(apk info -e tiny-cloud tiny-cloud-openrc tiny-cloud-alpine | tr '\n' ' ')links: $(for f in /etc/runlevels/*/tiny-cloud*; do [ -e "$f" ] && echo "$f" || echo "dangling:$f"; done | tr '\n' ' ')"
echo "status: $(/usr/local/sbin/claudam-ap status)"
echo "version: $(/usr/local/sbin/claudam-ap version)"`)
	l.note("boot: first boot from the template: %s", oneLine(out))
	for _, want := range []string{"sshd procs: none", "host keys: 0 sshd_config: none", "runlevel sshd: none", "qemu-guest-agent=started",
		"nftables=started", "crond=started", "syslog=started", "table inet claudam-ap", "etc/claudam-ap: 755 root", "pam: absent",
		"syslogd -t -s 0", `"configDigest":null`} {
		if !strings.Contains(out, want) {
			t.Errorf("first boot: no %q", want)
		}
	}
}

func (l *apLab) apTool(t *testing.T, timeout time.Duration, in any, args ...string) Result {
	t.Helper()
	var stdin []byte
	if in != nil {
		var err error
		if stdin, err = apapi.MarshalInput(in); err != nil {
			t.Fatal(err)
		}
	}
	return shRExec(t, l.ap, timeout, append([]string{apapi.Bin}, args...), stdin)
}

func (l *apLab) applyStep(t *testing.T) {
	in, err := apapi.NewApplyInput(1, apMAC, core.AccessBasePortDefault)
	if err != nil {
		t.Fatal(err)
	}
	l.apply = in
	start := time.Now()
	r := l.apTool(t, 3*time.Minute, in, "apply")
	l.note("apply: exit %d in %v: %s", r.Exit, time.Since(start).Round(time.Second), strings.TrimSpace(r.Stdout))
	var out apapi.ApplyOutput
	if r.Exit != 0 || json.Unmarshal([]byte(r.Stdout), &out) != nil || !out.OK || out.ConfigDigest != in.ConfigDigest {
		t.Fatalf("apply: %d %s %s", r.Exit, r.Stdout, r.Stderr)
	}
	r = l.apTool(t, 3*time.Minute, in, "apply")
	if r.Exit != 0 || strings.Contains(r.Stdout, `"changed"`) {
		t.Fatalf("second apply changed something: %s", r.Stdout)
	}
	out2 := sh(t, l.ap, time.Minute, `ip -4 -o addr show eth0 | awk '{print $4}'; ip route | head -2; nft list ruleset | grep -E 'define|dport' | head -6`)
	l.note("apply: network and rules: %s", oneLine(out2))
	if !strings.Contains(out2, core.AccessPointAddress(1)) {
		t.Fatalf("address not set: %s", out2)
	}
}

func (l *apLab) account(t *testing.T) {
	p := apapi.AccountPutInput{Schema: apapi.Schema, Tenant: apTenant,
		AuthorizedKeys: []string{l.tenant.pub()},
		Relay:          apapi.RelayAddr{Address: relayAddr, Port: core.RelayPort},
		WorkHostKey:    l.workHost.pub(),
		Port:           core.AccessPort(core.AccessBasePortDefault, apSlot),
		PlatformKey:    apapi.PrivateKey{PrivateKey: l.platform.pem, SecretVersion: 1},
		HostKey:        apapi.PrivateKey{PrivateKey: l.host.pem, SecretVersion: 1}}
	var err error
	if p.AccountDigest, err = apapi.AccountDigest(p); err != nil {
		t.Fatal(err)
	}
	l.put = p
	start := time.Now()
	r := l.apTool(t, 3*time.Minute, p, "account", "put")
	var out apapi.AccountPutOutput
	_ = json.Unmarshal([]byte(r.Stdout), &out)
	l.note("account: put exit %d in %v: ok=%v changed=%v", r.Exit, time.Since(start).Round(time.Second), out.OK, out.Changed)
	if r.Exit != 0 || !out.OK || out.HostKeyFingerprint != ssh.FingerprintSHA256(l.host.signer.PublicKey()) {
		t.Fatalf("account put: %d %s %s", r.Exit, r.Stdout, r.Stderr)
	}
	r = l.apTool(t, 2*time.Minute, apapi.TenantInput{Schema: apapi.Schema, Tenant: apTenant}, "check")
	l.note("account: check %s", strings.TrimSpace(r.Stdout))
	if r.Exit != 0 || !strings.Contains(r.Stdout, `"`+apapi.CheckPass+`"`) {
		t.Fatalf("check: %d %s %s", r.Exit, r.Stdout, r.Stderr)
	}
	o := sh(t, l.ap, time.Minute, `ls /etc/ssh; rc-service sshd.`+apTenant+` status; ls /etc/runlevels/default | tr '\n' ' '
stat -c '%a %U %n' /etc/claudam-ap /etc/claudam-ap/keys /etc/claudam-ap/known /etc/claudam-ap/relay /etc/claudam-ap/keys/`+apTenant+` /home/`+apTenant+`
grep '^`+apTenant+`:' /etc/passwd /etc/group /etc/shadow | cut -d: -f1-4,7`)
	l.note("account: %s", oneLine(o))
	if strings.Contains(o, "ssh_host_") {
		t.Fatalf("the image's host keys came back: %s", o)
	}
}

// tenantRun logs in as the tenant through the forwarded port. An empty
// cmd is a terminal login (pty and shell), the only kind the access point
// lets through (08 §5.13); any other is sent as a command.
func (l *apLab) tenantRun(t *testing.T, cmd string) (string, error) {
	t.Helper()
	c, err := ssh.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", l.fwdPort), &ssh.ClientConfig{User: apTenant,
		Auth:            []ssh.AuthMethod{ssh.PublicKeys(l.tenant.signer)},
		HostKeyCallback: ssh.FixedHostKey(l.host.signer.PublicKey()), Timeout: time.Minute})
	if err != nil {
		return "", err
	}
	defer c.Close()
	s, err := c.NewSession()
	if err != nil {
		return "", err
	}
	defer s.Close()
	if cmd != "" {
		out, err := s.CombinedOutput(cmd)
		return string(out), err
	}
	// A terminal login: wait for the work shell's line, then hang up, as a
	// person would. The fake work shell stays open until then: if it ended
	// at once, its line could be lost on the way through the access
	// point's pty (sshd-session, then claudam-ap's ssh -tt), a race of the lab,
	// not of the access point.
	out := &lockedBuffer{}
	s.Stdout, s.Stderr = out, out
	if err := s.RequestPty("xterm", 24, 80, ssh.TerminalModes{}); err != nil {
		return "", err
	}
	if err := s.Shell(); err != nil {
		return "", err
	}
	done := make(chan error, 1)
	go func() { done <- s.Wait() }()
	deadline := time.After(30 * time.Second)
	for {
		select {
		case err := <-done:
			return out.String(), err
		case <-deadline:
			_ = s.Close()
			return out.String(), fmt.Errorf("no work shell line in 30s")
		case <-time.After(50 * time.Millisecond):
			if strings.Contains(out.String(), "work-shell") {
				_ = s.Close()
				<-done
				return out.String(), nil
			}
		}
	}
}

// lockedBuffer is a bytes.Buffer safe for the session's writers and the
// reader polling it.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func (l *apLab) login(t *testing.T) {
	start := time.Now()
	out, err := l.tenantRun(t, "")
	l.note("login: terminal login, tenant → access point → work in %v: %q err=%v", time.Since(start).Round(time.Second), out, err)
	if err != nil || !strings.Contains(out, "work-shell") || l.work.shells() != 1 {
		logs := sh(t, l.ap, time.Minute, `grep -E 'sshd|claudam-ap' /var/log/messages | tail -15`)
		t.Fatalf("login: %q %v\n%s", out, err, logs)
	}
	// A command is refused on the access point, before any relay.
	out, err = l.tenantRun(t, "hello")
	l.note("login: with a command: %q err=%v", out, err)
	if err == nil || !strings.Contains(out, "interactive terminal only") || l.work.shells() != 1 || len(l.work.execs()) != 0 {
		t.Fatalf("a command got through: %q %v", out, err)
	}
	// A key that is not the group's is refused.
	other := newSSHKey(t)
	_, err = ssh.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", l.fwdPort), &ssh.ClientConfig{User: apTenant,
		Auth: []ssh.AuthMethod{ssh.PublicKeys(other.signer)}, HostKeyCallback: ssh.FixedHostKey(l.host.signer.PublicKey()), Timeout: time.Minute})
	if err == nil {
		t.Fatal("a foreign key logged in")
	}
	logs := sh(t, l.ap, time.Minute, `grep -m1 'Accepted publickey for `+apTenant+` ' /var/log/messages; grep -m1 'claudam-ap\[[0-9]*\]: login tenant=`+apTenant+` ' /var/log/messages; stat -c '%a' /var/log/messages`)
	l.note("login: /var/log/messages: %s", oneLine(logs))
	if !strings.Contains(logs, "Accepted publickey for "+apTenant) || !strings.Contains(logs, "]: login tenant="+apTenant) {
		t.Fatalf("logins are not in /var/log/messages: %s", logs)
	}
}

func (l *apLab) logrotate(t *testing.T) {
	out := sh(t, l.ap, 2*time.Minute, `set -e
ls -l /etc/periodic/daily/logrotate
test -x /etc/periodic/15min/logrotate
grep -c periodic/15min /etc/crontabs/root
logrotate -f /etc/logrotate.d/claudam-ap
ls -l /var/log/ | grep messages
stat -c '%a %U %s' /var/log/messages`)
	l.note("logrotate: %s", oneLine(out))
	if !strings.Contains(out, "messages.1") || !strings.Contains(out, "600 root") {
		t.Fatalf("rotation: %s", out)
	}
	time.Sleep(2 * time.Second) // syslogd reopens on its next write in a new second
	if o, err := l.tenantRun(t, ""); err != nil || !strings.Contains(o, "work-shell") {
		t.Fatalf("login after rotation: %q %v", o, err)
	}
	logs := sh(t, l.ap, time.Minute, `grep -c 'Accepted publickey' /var/log/messages; grep -c 'Accepted publickey' /var/log/messages.1`)
	l.note("logrotate: Accepted lines in messages and messages.1: %s", oneLine(logs))
	if strings.HasPrefix(strings.TrimSpace(logs), "0") {
		t.Fatalf("the new file got no lines: %s", logs)
	}
}

func (l *apLab) reboot(t *testing.T) {
	l.ap.Stop(t, 3*time.Minute)
	l.ap = &VM{Name: "ap2", Dir: l.dir, Disk: l.apDisk, MiB: 2048, Nets: l.nets}
	l.ap.Start(l.root)
	start := time.Now()
	waitUp(t, l.ap, 15*time.Minute)
	var out string
	var err error
	for time.Since(start) < 5*time.Minute {
		if out, err = l.tenantRun(t, ""); err == nil {
			break
		}
		time.Sleep(5 * time.Second)
	}
	l.note("reboot: login %v after the Guest Agent: %q err=%v", time.Since(start).Round(time.Second), out, err)
	if err != nil || !strings.Contains(out, "work-shell") {
		t.Fatalf("login after reboot: %q %v", out, err)
	}
	o := sh(t, l.ap, time.Minute, `ls /etc/ssh/ssh_host_* 2>/dev/null | wc -l; rc-service sshd.`+apTenant+` status; nft list tables`)
	l.note("reboot: %s", oneLine(o))
	if !strings.HasPrefix(strings.TrimSpace(o), "0") {
		t.Fatalf("host keys after reboot: %s", o)
	}
	r := l.apTool(t, time.Minute, nil, "status")
	if !strings.Contains(r.Stdout, `"configDigest":"`+l.apply.ConfigDigest+`"`) || !strings.Contains(r.Stdout, l.put.AccountDigest) {
		t.Fatalf("status after reboot: %s", r.Stdout)
	}
}

// secrets: the two private keys sit only in their own files (04 §14.8).
func (l *apLab) secrets(t *testing.T) {
	var b strings.Builder
	b.WriteString("set -u\ncat > /tmp/.k <<'EOF'\n" + l.platform.body() + "\n" + l.host.body() + "\nEOF\n")
	b.WriteString(`hits=""
for d in /var/log /etc /root /tmp /var/lib /home; do
	h=$(grep -rlF -f /tmp/.k "$d" 2>/dev/null | grep -v -e '^/tmp/.k$' -e '^/etc/claudam-ap/hostkeys/` + apTenant + `$' -e '^/home/` + apTenant + `/platform$')
	[ -n "$h" ] && hits="$hits $h"
done
dmesg | grep -qF -f /tmp/.k && hits="$hits dmesg"
rm -f /tmp/.k
echo "hits:[$hits]"
`)
	out := sh(t, l.ap, 2*time.Minute, b.String())
	l.note("secrets: %s", oneLine(out))
	if !strings.Contains(out, "hits:[]") {
		t.Fatalf("a private key was found outside its file: %s", out)
	}
}

// shRExec runs argv with stdin in the guest.
func shRExec(t *testing.T, v *VM, timeout time.Duration, argv []string, stdin []byte) Result {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	r, err := v.QGA.Exec(ctx, argv, stdin)
	if err != nil {
		t.Fatalf("%s: %v\nconsole:\n%s", v.Name, err, v.Console())
	}
	return r
}

// ---------- the work VM stand-in ----------

type workServer struct {
	ln    net.Listener
	port  int
	mu    sync.Mutex
	cmds  []string
	shell int
}

func (w *workServer) shells() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.shell
}

func (w *workServer) execs() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.cmds...)
}

// startWorkServer answers as the work VM's sshd: host key workHost, user
// root with the platform key only; "work-shell" for a shell, and
// "work-ok:<command>" for an exec.
func startWorkServer(t *testing.T, workHost ssh.Signer, platform ssh.PublicKey) *workServer {
	t.Helper()
	cfg := &ssh.ServerConfig{PublicKeyCallback: func(c ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
		if c.User() == "root" && bytes.Equal(k.Marshal(), platform.Marshal()) {
			return nil, nil
		}
		return nil, fmt.Errorf("denied")
	}}
	cfg.AddHostKey(workHost)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	w := &workServer{ln: ln, port: ln.Addr().(*net.TCPAddr).Port}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go w.serve(c, cfg)
		}
	}()
	return w
}

func (w *workServer) close() { _ = w.ln.Close() }

func (w *workServer) serve(c net.Conn, cfg *ssh.ServerConfig) {
	defer c.Close()
	_, chans, reqs, err := ssh.NewServerConn(c, cfg)
	if err != nil {
		return
	}
	go ssh.DiscardRequests(reqs)
	for nc := range chans {
		if nc.ChannelType() != "session" {
			_ = nc.Reject(ssh.UnknownChannelType, "no")
			continue
		}
		ch, creqs, err := nc.Accept()
		if err != nil {
			return
		}
		go func() {
			defer ch.Close()
			for r := range creqs {
				switch r.Type {
				case "exec":
					var p struct{ Command string }
					_ = ssh.Unmarshal(r.Payload, &p)
					_ = r.Reply(true, nil)
					w.mu.Lock()
					w.cmds = append(w.cmds, p.Command)
					w.mu.Unlock()
					fmt.Fprintf(ch, "work-ok:%s\n", p.Command)
					_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
					return
				case "shell":
					_ = r.Reply(true, nil)
					w.mu.Lock()
					w.shell++
					w.mu.Unlock()
					fmt.Fprint(ch, "work-shell\n")
					// Stay open like a shell until the other side hangs up
					// (at most 30 s).
					closed := make(chan struct{})
					go func() { _, _ = io.Copy(io.Discard, ch); close(closed) }()
					select {
					case <-closed:
					case <-time.After(30 * time.Second):
					}
					_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
					return
				default:
					_ = r.Reply(r.Type == "env" || r.Type == "pty-req", nil)
				}
			}
		}()
	}
}
