package host_test

import (
	"context"
	"os"
	"strings"
	"testing"

	"claudam/internal/agent/config"
	"claudam/internal/agent/executors/host"
	"claudam/internal/faults"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/test/fakehost"
	"claudam/test/fakepve"
)

func newSettings(t *testing.T) (*host.Settings, *fakehost.Host) {
	t.Helper()
	srv := fakepve.New("pve01", "claudam-agent@pve!agent=s3cret")
	h := fakehost.New(t, srv)
	s := &host.Settings{Host: &host.Host{Paths: config.Paths{Root: h.Root}, Run: h}, SSHProbeAddr: h.StartSSHD(t)}
	return s, h
}

var sshSpec = resources.SSHSpec{Exposure: "Open", MaxAuthTries: 3}

func reason(err error) string { return reconcile.ReasonOf(err) }

func count(calls []string, c string) int {
	n := 0
	for _, x := range calls {
		if x == c {
			n++
		}
	}
	return n
}

func TestEnsureSSH(t *testing.T) {
	s, h := newSettings(t)
	ctx := context.Background()
	if err := s.CheckSSH(ctx, sshSpec); err == nil {
		t.Fatal("fresh host reported hardened")
	}
	if err := s.EnsureSSH(ctx, sshSpec); err != nil {
		t.Fatal(err)
	}
	if h.SSHDRunning("passwordauthentication") != "no" || h.SSHDRunning("maxauthtries") != "3" {
		t.Fatalf("running sshd not hardened: pw=%s tries=%s", h.SSHDRunning("passwordauthentication"), h.SSHDRunning("maxauthtries"))
	}
	b, _ := os.ReadFile(h.Abs(host.SSHDropIn))
	if !strings.HasPrefix(string(b), host.ManagedHeader) {
		t.Fatal("drop-in lacks the managed header")
	}
	// Idempotent: a second pass neither rewrites nor reloads.
	if err := s.EnsureSSH(ctx, sshSpec); err != nil {
		t.Fatal(err)
	}
	if n := count(h.Calls(), "systemctl reload ssh.service"); n != 1 {
		t.Fatalf("%d reloads", n)
	}
	if h.PasswordsSeen() != 0 {
		t.Fatal("the probe sent a password")
	}
}

func TestSSHNoAuthorizedKeyBlocks(t *testing.T) {
	s, h := newSettings(t)
	_ = os.WriteFile(h.Abs("/etc/pve/priv/authorized_keys"), []byte("# nothing here\n"), 0o600)
	err := s.EnsureSSH(context.Background(), sshSpec)
	if reconcile.ClassOf(err) != reconcile.ClassBlocked || reason(err) != "NoAuthorizedKey" {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(h.Abs(host.SSHDropIn)); err == nil {
		t.Fatal("password login turned off without a key")
	}
	if h.SSHDRunning("passwordauthentication") != "yes" {
		t.Fatal("running sshd changed")
	}
}

func TestSSHNoIncludeBlocks(t *testing.T) {
	s, h := newSettings(t)
	_ = os.WriteFile(h.Abs(host.SSHDConfig), []byte("UsePAM yes\n"), 0o644)
	err := s.EnsureSSH(context.Background(), sshSpec)
	if reconcile.ClassOf(err) != reconcile.ClassBlocked || reason(err) != "DropInNotIncluded" {
		t.Fatalf("got %v", err)
	}
	if b, _ := os.ReadFile(h.Abs(host.SSHDConfig)); string(b) != "UsePAM yes\n" {
		t.Fatal("main config modified")
	}
}

// A failed syntax check restores what was there and never reloads; a
// foreign file is backed up once before it is first overwritten.
func TestSSHSyntaxFailureRestores(t *testing.T) {
	s, h := newSettings(t)
	foreign := "PasswordAuthentication yes\n"
	_ = os.WriteFile(h.Abs(host.SSHDropIn), []byte(foreign), 0o644)
	h.FailNext("sshd", 1)
	err := s.EnsureSSH(context.Background(), sshSpec)
	if reason(err) != "SyntaxCheckFailed" {
		t.Fatalf("got %v", err)
	}
	if b, _ := os.ReadFile(h.Abs(host.SSHDropIn)); string(b) != foreign {
		t.Fatalf("not restored: %q", b)
	}
	if count(h.Calls(), "systemctl reload ssh.service") != 0 {
		t.Fatal("reloaded after a failed check")
	}
	ents, _ := os.ReadDir(h.Abs("/var/lib/claudam-agent/host-backup"))
	if len(ents) != 1 || !strings.HasPrefix(ents[0].Name(), "etc_ssh_sshd_config.d_00-claudam-hardening.conf.") {
		t.Fatalf("backup: %v", ents)
	}
	// Next pass succeeds; the backup is not taken again.
	if err := s.EnsureSSH(context.Background(), sshSpec); err != nil {
		t.Fatal(err)
	}
	if ents, _ := os.ReadDir(h.Abs("/var/lib/claudam-agent/host-backup")); len(ents) != 1 {
		t.Fatalf("backup taken twice: %v", ents)
	}
}

// An earlier drop-in overriding ours: kept, reported.
func TestSSHOverridden(t *testing.T) {
	s, h := newSettings(t)
	_ = os.WriteFile(h.Abs("/etc/ssh/sshd_config.d/00-aaa.conf"), []byte("PasswordAuthentication yes\n"), 0o644)
	err := s.EnsureSSH(context.Background(), sshSpec)
	if reason(err) != "DropInNotIncluded" {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(h.Abs(host.SSHDropIn)); err != nil {
		t.Fatal("drop-in removed")
	}
}

func TestSSHProbeSeesPassword(t *testing.T) {
	s, h := newSettings(t)
	got, err := host.PasswordMethodsOffered(context.Background(), s.SSHProbeAddr)
	if err != nil {
		t.Fatal(err)
	}
	// Debian's main config already turns keyboard-interactive off.
	if strings.Join(got, ",") != "password" {
		t.Fatalf("offered %v", got)
	}
	_ = os.WriteFile(h.Abs(host.SSHDConfig), []byte("Include /etc/ssh/sshd_config.d/*.conf\n"), 0o644)
	h.Reload("ssh.service")
	got, err = host.PasswordMethodsOffered(context.Background(), s.SSHProbeAddr)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "password,keyboard-interactive" {
		t.Fatalf("offered %v", got)
	}
}

// Killed between writing the drop-in and reloading: the next pass reloads
// even though the file is already right.
func TestSSHCrashBeforeReload(t *testing.T) {
	for _, pt := range []string{"host.ssh:written", "host.ssh:reloaded"} {
		t.Run(pt, func(t *testing.T) {
			s, h := newSettings(t)
			restore := faults.Set(faults.CrashAt(pt, 1))
			func() {
				defer func() {
					if r := recover(); r != nil {
						if _, ok := r.(faults.Crash); !ok {
							panic(r)
						}
					}
				}()
				_ = s.EnsureSSH(context.Background(), sshSpec)
			}()
			restore()
			if err := s.EnsureSSH(context.Background(), sshSpec); err != nil {
				t.Fatal(err)
			}
			if h.SSHDRunning("passwordauthentication") != "no" {
				t.Fatal("not in effect after recovery")
			}
		})
	}
}

func TestEnsureKernel(t *testing.T) {
	s, h := newSettings(t)
	ctx := context.Background()
	k := resources.KernelSpec{SMT: "Off", IPv6DefaultDisabled: true, KSM: "Off"}
	if err := s.CheckKernel(ctx, k); err == nil {
		t.Fatal("fresh host reported configured")
	}
	if err := s.EnsureKernel(ctx, k); err != nil {
		t.Fatal(err)
	}
	read := func(p string) string { b, _ := os.ReadFile(h.Abs(p)); return strings.TrimSpace(string(b)) }
	if read(host.SMTControl) != "off" || read(host.KSMRun) != "0" || h.Sysctl(host.IPv6DefaultKey) != "1" {
		t.Fatalf("smt=%s ksm=%s ipv6=%s", read(host.SMTControl), read(host.KSMRun), h.Sysctl(host.IPv6DefaultKey))
	}
	if !strings.HasPrefix(read(host.SMTUnitFile), host.ManagedHeader) || !strings.Contains(read(host.SMTUnitFile), "Before=pve-guests.service") {
		t.Fatal("smt unit")
	}
	if h.UnitActive("ksmtuned.service") || !h.UnitActive("claudam-smt-off.service.enabled") {
		t.Fatal("units")
	}
	if err := s.EnsureKernel(ctx, k); err != nil {
		t.Fatal(err)
	}
	// SMT back on.
	k.SMT = "On"
	if err := s.EnsureKernel(ctx, k); err != nil {
		t.Fatal(err)
	}
	if read(host.SMTControl) != "on" {
		t.Fatal("smt not on")
	}
	if _, err := os.Stat(h.Abs(host.SMTUnitFile)); err == nil {
		t.Fatal("smt unit left")
	}
}

func TestSMTUnavailable(t *testing.T) {
	s, h := newSettings(t)
	_ = os.Remove(h.Abs(host.SMTControl))
	_ = os.Mkdir(h.Abs(host.SMTControl), 0o755) // unreadable as a value
	err := s.EnsureKernel(context.Background(), resources.KernelSpec{SMT: "Off", KSM: "Off"})
	if reconcile.ClassOf(err) != reconcile.ClassBlocked || reason(err) != "SMTControlUnavailable" {
		t.Fatalf("got %v", err)
	}
}

func TestSMTNotSupportedCounts(t *testing.T) {
	s, h := newSettings(t)
	_ = os.WriteFile(h.Abs(host.SMTControl), []byte("notsupported\n"), 0o644)
	if err := s.EnsureKernel(context.Background(), resources.KernelSpec{SMT: "Off", KSM: "Off"}); err != nil {
		t.Fatal(err)
	}
}

func TestEnsureServices(t *testing.T) {
	s, h := newSettings(t)
	ctx := context.Background()
	if err := s.CheckServices(ctx, resources.ServicesSpec{Rpcbind: "Disabled"}); err == nil {
		t.Fatal("rpcbind running but reported ok")
	}
	if err := s.EnsureServices(ctx, resources.ServicesSpec{Rpcbind: "Disabled"}); err != nil {
		t.Fatal(err)
	}
	for _, u := range host.RpcbindUnits {
		if h.UnitActive(u) || h.UnitActive(u+".enabled") {
			t.Fatalf("%s still on", u)
		}
	}
}

// legacyHeader is the first line of the files the agent wrote before the
// rename to claudam (08 rule 3.5).
const legacyHeader = "# managed by cc-agent"

func legacyDropIn() string {
	return strings.Replace(host.SSHDropInContent(sshSpec), host.ManagedHeader, legacyHeader, 1)
}

// After the layout migration the drop-in of the old layout is replaced: the
// new one is written and verified, then the old one goes and sshd reloads;
// health reports the old one while it is there. A crash at any point is
// finished by the next pass (04 §15.2).
func TestSSHLegacyDropInReplaced(t *testing.T) {
	old := config.Paths{Legacy: true}.SSHDropIn()
	for _, pt := range []string{"", "host.ssh:written", "host.ssh:reloaded", "host.ssh:legacyRemoved"} {
		t.Run("crash "+pt, func(t *testing.T) {
			s, h := newSettings(t)
			ctx := context.Background()
			if err := os.WriteFile(h.Abs(old), []byte(legacyDropIn()), 0o644); err != nil {
				t.Fatal(err)
			}
			// As the old agent left it: in effect.
			if _, err := h.Run(ctx, nil, "systemctl", "reload", "ssh.service"); err != nil || h.SSHDRunning("passwordauthentication") != "no" {
				t.Fatalf("old drop-in not in effect: %v", err)
			}
			if err := s.CheckSSH(ctx, sshSpec); err == nil {
				t.Fatal("health passed with only the old drop-in")
			}
			if pt != "" {
				restore := faults.Set(faults.CrashAt(pt, 1))
				func() {
					defer func() {
						if r := recover(); r != nil {
							if _, ok := r.(faults.Crash); !ok {
								panic(r)
							}
						}
					}()
					_ = s.EnsureSSH(ctx, sshSpec)
				}()
				restore()
				// Whatever the crash left, password login stays off.
				if h.SSHDRunning("passwordauthentication") != "no" {
					t.Fatal("password login on after the crash")
				}
			}
			if err := s.EnsureSSH(ctx, sshSpec); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(h.Abs(old)); !os.IsNotExist(err) {
				t.Fatal("old drop-in left")
			}
			if b, _ := os.ReadFile(h.Abs(host.SSHDropIn)); string(b) != host.SSHDropInContent(sshSpec) {
				t.Fatal("new drop-in")
			}
			if err := s.CheckSSH(ctx, sshSpec); err != nil {
				t.Fatal(err)
			}
			if h.SSHDRunning("passwordauthentication") != "no" {
				t.Fatal("not in effect")
			}
		})
	}
}

// A file at the old drop-in's path without the old header is not the
// agent's and stays; the legacy layout itself keeps writing the old name.
func TestSSHLegacyNamesLeftAlone(t *testing.T) {
	s, h := newSettings(t)
	ctx := context.Background()
	old := config.Paths{Legacy: true}.SSHDropIn()
	foreign := "# someone else's\nMaxAuthTries 3\n"
	_ = os.WriteFile(h.Abs(old), []byte(foreign), 0o644)
	if err := s.EnsureSSH(ctx, sshSpec); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(h.Abs(old)); string(b) != foreign {
		t.Fatal("foreign file touched")
	}

	l, h2 := newSettings(t)
	l.Paths.Legacy = true
	if err := l.EnsureSSH(ctx, sshSpec); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(h2.Abs(old)); string(b) != legacyDropIn() {
		t.Fatalf("legacy layout wrote %q", b)
	}
	if _, err := os.Stat(h2.Abs(host.SSHDropIn)); !os.IsNotExist(err) {
		t.Fatal("legacy layout wrote the new drop-in")
	}
}

// The SMT unit and the sysctl file of the old layout are replaced the same
// way: the new unit is enabled before the old one is disabled and removed.
func TestKernelLegacyFilesReplaced(t *testing.T) {
	s, h := newSettings(t)
	ctx := context.Background()
	old := config.Paths{Legacy: true}
	k := resources.KernelSpec{SMT: "Off", IPv6DefaultDisabled: true, KSM: "Off"}
	_ = os.MkdirAll(h.Abs("/etc/systemd/system"), 0o755)
	_ = os.MkdirAll(h.Abs("/etc/sysctl.d"), 0o755)
	_ = os.WriteFile(h.Abs(old.SMTUnitFile()), []byte(strings.Replace(host.SMTUnitContent, host.ManagedHeader, legacyHeader, 1)), 0o644)
	_ = os.WriteFile(h.Abs(old.SysctlFile()), []byte(strings.Replace(host.SysctlContent, host.ManagedHeader, legacyHeader, 1)), 0o644)
	if err := s.EnsureKernel(ctx, k); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{old.SMTUnitFile(), old.SysctlFile()} {
		if _, err := os.Stat(h.Abs(f)); !os.IsNotExist(err) {
			t.Fatalf("%s left", f)
		}
	}
	calls := strings.Join(h.Calls(), "\n")
	if strings.Index(calls, "systemctl enable "+host.SMTUnit) > strings.Index(calls, "systemctl disable "+old.SMTUnit()) {
		t.Fatalf("old unit disabled before the new one was enabled:\n%s", calls)
	}
	if err := s.CheckKernel(ctx, k); err != nil {
		t.Fatal(err)
	}
}

// 04 §15: on a host whose layout was not migrated, the files the old
// agent wrote are already what the agent wants: nothing is rewritten, so
// no daemon-reload either. The contents are the old agent's, verbatim.
func TestKernelLegacyLayoutUnchanged(t *testing.T) {
	s, h := newSettings(t)
	s.Host.Paths.Legacy = true
	ctx := context.Background()
	const oldUnit = `# managed by cc-agent
[Unit]
Description=cc: turn SMT off before guests start
DefaultDependencies=no
Before=pve-guests.service
After=local-fs.target

[Service]
Type=oneshot
ExecStart=/bin/sh -c 'echo off > /sys/devices/system/cpu/smt/control'

[Install]
WantedBy=multi-user.target
`
	const oldSysctl = "# managed by cc-agent\nnet.ipv6.conf.default.disable_ipv6 = 1\n"
	_ = os.MkdirAll(h.Abs("/etc/systemd/system"), 0o755)
	_ = os.MkdirAll(h.Abs("/etc/sysctl.d"), 0o755)
	_ = os.WriteFile(h.Abs("/etc/systemd/system/cc-smt-off.service"), []byte(oldUnit), 0o644)
	_ = os.WriteFile(h.Abs("/etc/sysctl.d/90-cc.conf"), []byte(oldSysctl), 0o644)
	k := resources.KernelSpec{SMT: "Off", IPv6DefaultDisabled: true, KSM: "Off"}
	if err := s.EnsureKernel(ctx, k); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(h.Abs("/etc/systemd/system/cc-smt-off.service")); string(b) != oldUnit {
		t.Fatalf("unit rewritten:\n%s", b)
	}
	if b, _ := os.ReadFile(h.Abs("/etc/sysctl.d/90-cc.conf")); string(b) != oldSysctl {
		t.Fatalf("sysctl file rewritten:\n%s", b)
	}
	if n := count(h.Calls(), "systemctl daemon-reload"); n != 0 {
		t.Fatalf("daemon-reload %d times: %v", n, h.Calls())
	}
	if _, err := os.Stat(h.Abs("/etc/systemd/system/claudam-smt-off.service")); !os.IsNotExist(err) {
		t.Fatal("new-layout unit written on the old layout")
	}
}
