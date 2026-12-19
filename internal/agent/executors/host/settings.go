package host

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"

	"claudam/internal/agent/config"
	"claudam/internal/faults"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
)

// Host settings sections of HostConfig (04 §12.1–12.3). Each Ensure* is
// idempotent: it observes, changes only what differs and verifies; Check*
// only observes (health, HostSettingsInSync). Errors carry the 02 reason
// codes through reconcile errors.

// The files the agent owns are named after its layout (config.Paths: the
// legacy layout keeps the cc- names, 08 rule 3.5) and start with the
// layout's ManagedHeader (04 §1). The constants below are those of the
// current layout, for tests and tools.
var (
	ManagedHeader = config.Paths{}.ManagedHeader()
	SSHDropIn     = config.Paths{}.SSHDropIn()
	SysctlFile    = config.Paths{}.SysctlFile()
	SMTUnit       = config.Paths{}.SMTUnit()
	SMTUnitFile   = config.Paths{}.SMTUnitFile()
)

// Managed host paths.
const (
	SSHDConfig      = "/etc/ssh/sshd_config"
	AuthorizedKeys  = "/root/.ssh/authorized_keys"
	SMTControl      = "/sys/devices/system/cpu/smt/control"
	KSMRun          = "/sys/kernel/mm/ksm/run"
	KSMTunedUnit    = "ksmtuned.service"
	IPv6DefaultKey  = "net.ipv6.conf.default.disable_ipv6"
	DefaultSSHProbe = "127.0.0.1:22"
)

// RpcbindUnits are stopped and disabled (04 §12.3).
var RpcbindUnits = []string{"rpcbind.socket", "rpcbind.service"}

// Settings applies the host-side sections.
type Settings struct {
	*Host
	// SSHProbeAddr is where the loopback auth-method probe connects
	// (DefaultSSHProbe in production).
	SSHProbeAddr string
	Now          func() time.Time
}

func (s *Settings) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Settings) run(ctx context.Context, name string, args ...string) (string, error) {
	out, err := s.Run.Run(ctx, nil, name, args...)
	return string(out), err
}

// ---------- managed files ----------

// writeManaged writes content (which must start with ManagedHeader) to a
// host path atomically. A foreign file there is copied to host-backup once
// first (04 §1). It reports whether anything changed and the previous
// content (nil when there was no file).
func (s *Settings) writeManaged(path, content string, mode os.FileMode) (changed bool, prev []byte, err error) {
	abs := s.Paths.Abs(path)
	old, rerr := os.ReadFile(abs)
	if rerr == nil {
		prev = old
		if string(old) == content {
			return false, prev, nil
		}
		if !s.ours(old) {
			if err := s.backupOnce(path, old); err != nil {
				return false, prev, err
			}
		}
	} else if !errors.Is(rerr, os.ErrNotExist) {
		return false, nil, rerr
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return false, prev, err
	}
	tmp := abs + s.Paths.TmpSuffix()
	if err := os.WriteFile(tmp, []byte(content), mode); err != nil {
		return false, prev, err
	}
	if err := os.Rename(tmp, abs); err != nil {
		_ = os.Remove(tmp)
		return false, prev, err
	}
	return true, prev, nil
}

func (s *Settings) backupOnce(path string, content []byte) error {
	dir := s.Paths.HostBackup()
	prefix := strings.ReplaceAll(strings.TrimPrefix(path, "/"), "/", "_") + "."
	if ents, err := os.ReadDir(dir); err == nil {
		for _, e := range ents {
			if strings.HasPrefix(e.Name(), prefix) {
				return nil
			}
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	name := prefix + s.now().UTC().Format("20060102T150405Z")
	return os.WriteFile(filepath.Join(dir, name), content, 0o600)
}

// restore puts prev back (or removes the file when there was none).
func (s *Settings) restore(path string, prev []byte) error {
	abs := s.Paths.Abs(path)
	if prev == nil {
		if err := os.Remove(abs); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	return os.WriteFile(abs, prev, 0o644)
}

func (s *Settings) removeManaged(path string) (bool, error) {
	abs := s.Paths.Abs(path)
	b, err := os.ReadFile(abs)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !s.ours(b) {
		return false, nil // not ours: leave it
	}
	return true, os.Remove(abs)
}

// ours reports whether a file carries the header of either layout: after
// the layout is migrated, the files written under the old one are still
// the agent's (08 rule 3.5).
func (s *Settings) ours(b []byte) bool {
	return bytes.HasPrefix(b, []byte(s.Paths.ManagedHeader())) || bytes.HasPrefix(b, []byte(s.Paths.Other().ManagedHeader()))
}

// legacyLeft reports a file of the legacy layout that is still the agent's
// (current layout only): health reports it, so the correction removes it.
func (s *Settings) legacyLeft(path string) bool {
	if s.Paths.Legacy {
		return false
	}
	b, err := os.ReadFile(s.Paths.Abs(path))
	return err == nil && s.ours(b)
}

// removeLegacy removes a file of the legacy layout once its replacement is
// in place; only in the current layout, and only a file that is the
// agent's. It reports whether a file was removed.
func (s *Settings) removeLegacy(path string) (bool, error) {
	if s.Paths.Legacy {
		return false, nil
	}
	return s.removeManaged(path)
}

func (s *Settings) readTrim(path string) (string, error) {
	b, err := os.ReadFile(s.Paths.Abs(path))
	return strings.TrimSpace(string(b)), err
}

// ---------- SSH (04 §12.1) ----------

// SSHDropInContent renders the hardening drop-in of the current layout
// (only written when the declaration does not allow password login).
func SSHDropInContent(sp resources.SSHSpec) string { return sshDropInContent(config.Paths{}, sp) }

func sshDropInContent(p config.Paths, sp resources.SSHSpec) string {
	return p.ManagedHeader() + "\n" +
		"PasswordAuthentication no\n" +
		"KbdInteractiveAuthentication no\n" +
		"PermitRootLogin prohibit-password\n" +
		"PubkeyAuthentication yes\n" +
		"MaxAuthTries " + strconv.Itoa(sp.MaxAuthTries) + "\n" +
		"LoginGraceTime 30\n"
}

// passwordAllowed is the declared transition state (04 §12.1): sshd is
// left as it is and the section reports PasswordAuthAllowed.
func passwordAllowed(sp resources.SSHSpec) error {
	if sp.PasswordAuthentication {
		return reconcile.Blocked("PasswordAuthAllowed", "the declaration allows password login; sshd is left as it is")
	}
	return nil
}

// EnsureSSH applies 04 §12.1.
func (s *Settings) EnsureSSH(ctx context.Context, sp resources.SSHSpec) error {
	if err := passwordAllowed(sp); err != nil {
		return err
	}
	if err := s.sshPreconditions(); err != nil {
		return err
	}
	dropIn := s.Paths.SSHDropIn()
	changed, prev, err := s.writeManaged(dropIn, sshDropInContent(s.Paths, sp), 0o644)
	if err != nil {
		return err
	}
	faults.Point("host.ssh:written")
	if changed {
		if _, err := s.run(ctx, "sshd", "-t"); err != nil {
			if rerr := s.restore(dropIn, prev); rerr != nil {
				return fmt.Errorf("restore %s after failed sshd -t: %w", dropIn, rerr)
			}
			return reconcile.Transient("SyntaxCheckFailed", "sshd -t rejected the hardening drop-in: %s", errText(err))
		}
	}
	// Reload when the file changed, and also when the running daemon may
	// not have it yet (a crash between write and reload).
	if changed || s.checkSSHProbe(ctx) != nil {
		if _, err := s.run(ctx, "systemctl", "reload", "ssh.service"); err != nil {
			return reconcile.Transient("", "reload ssh: %s", errText(err))
		}
	}
	faults.Point("host.ssh:reloaded")
	if err := s.checkSSH(ctx, sp); err != nil {
		return err
	}
	// The drop-in of the legacy layout has the same content and goes once
	// the current one is verified; sshd reads both until the reload.
	removed, err := s.removeLegacy(s.Paths.Other().SSHDropIn())
	if err != nil {
		return err
	}
	if removed {
		faults.Point("host.ssh:legacyRemoved")
		if _, err := s.run(ctx, "systemctl", "reload", "ssh.service"); err != nil {
			return reconcile.Transient("", "reload ssh: %s", errText(err))
		}
	}
	return s.CheckSSH(ctx, sp)
}

// CheckSSH verifies the effective configuration and the loopback probe,
// and that no drop-in of the old layout is left.
func (s *Settings) CheckSSH(ctx context.Context, sp resources.SSHSpec) error {
	if err := s.checkSSH(ctx, sp); err != nil {
		return err
	}
	if s.legacyLeft(s.Paths.Other().SSHDropIn()) {
		return reconcile.Transient("", "%s of the old layout is still there", s.Paths.Other().SSHDropIn())
	}
	return nil
}

func (s *Settings) checkSSH(ctx context.Context, sp resources.SSHSpec) error {
	if err := passwordAllowed(sp); err != nil {
		return err
	}
	if err := s.sshPreconditions(); err != nil {
		return err
	}
	cur, err := s.readTrim(s.Paths.SSHDropIn())
	if err != nil || cur != strings.TrimSpace(sshDropInContent(s.Paths, sp)) {
		return reconcile.Transient("", "%s is missing or differs", s.Paths.SSHDropIn())
	}
	out, err := s.run(ctx, "sshd", "-T")
	if err != nil {
		return reconcile.Transient("", "sshd -T: %s", errText(err))
	}
	eff := ParseSSHDT(out)
	want := map[string][]string{
		"passwordauthentication":       {"no"},
		"kbdinteractiveauthentication": {"no"},
		"permitrootlogin":              {"prohibit-password", "without-password"},
		"pubkeyauthentication":         {"yes"},
		"maxauthtries":                 {strconv.Itoa(sp.MaxAuthTries)},
		"logingracetime":               {"30"},
	}
	for k, vs := range want {
		ok := false
		for _, v := range vs {
			ok = ok || eff[k] == v
		}
		if !ok {
			return reconcile.Transient("DropInNotIncluded", "sshd -T: %s is %q, want %s (an earlier setting overrides the drop-in)", k, eff[k], vs[0])
		}
	}
	return s.checkSSHProbe(ctx)
}

func (s *Settings) checkSSHProbe(ctx context.Context) error {
	addr := s.SSHProbeAddr
	if addr == "" {
		addr = DefaultSSHProbe
	}
	offered, err := PasswordMethodsOffered(ctx, addr)
	if err != nil {
		return reconcile.Transient("", "loopback ssh probe: %v", err)
	}
	if len(offered) > 0 {
		return reconcile.Transient("PasswordStillAccepted", "sshd on loopback still offers %s", strings.Join(offered, ", "))
	}
	return nil
}

func (s *Settings) sshPreconditions() error {
	b, err := os.ReadFile(s.Paths.Abs(AuthorizedKeys))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if !hasPublicKey(b) {
		return reconcile.Blocked("NoAuthorizedKey", "%s has no public key; password login stays as it is", AuthorizedKeys)
	}
	cfg, err := os.ReadFile(s.Paths.Abs(SSHDConfig))
	if err != nil {
		return err
	}
	if !includesDropIns(cfg) {
		return reconcile.Blocked("DropInNotIncluded", "%s does not include sshd_config.d/*.conf", SSHDConfig)
	}
	return nil
}

func hasPublicKey(b []byte) bool {
	for len(b) > 0 {
		_, _, _, rest, err := ssh.ParseAuthorizedKey(b)
		if err == nil {
			return true
		}
		b = rest
		if rest == nil {
			break
		}
	}
	return false
}

func includesDropIns(cfg []byte) bool {
	sc := bufio.NewScanner(bytes.NewReader(cfg))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) < 2 || !strings.EqualFold(f[0], "Include") {
			continue
		}
		for _, arg := range f[1:] {
			if arg == "/etc/ssh/sshd_config.d/*.conf" || arg == "sshd_config.d/*.conf" {
				return true
			}
		}
	}
	return false
}

// ParseSSHDT reads `sshd -T` output: lowercase "key value" lines; the first
// value of a key wins.
func ParseSSHDT(out string) map[string]string {
	m := map[string]string{}
	for _, l := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(l), " ")
		if !ok {
			continue
		}
		k = strings.ToLower(k)
		if _, seen := m[k]; !seen {
			m[k] = strings.TrimSpace(v)
		}
	}
	return m
}

var errProbe = errors.New("probe: method offered")

// PasswordMethodsOffered connects to addr without credentials and reports
// which of password and keyboard-interactive the server offers (04 §12.1).
// No key is offered and no password is ever sent: the callbacks run only
// when the server lists their method, and they abort the connection.
func PasswordMethodsOffered(ctx context.Context, addr string) ([]string, error) {
	var offered []string
	for _, m := range []struct {
		name string
		auth ssh.AuthMethod
	}{
		{"password", ssh.PasswordCallback(func() (string, error) { return "", errProbe })},
		{"keyboard-interactive", ssh.KeyboardInteractive(func(string, string, []string, []bool) ([]string, error) {
			return nil, errProbe
		})},
	} {
		got, err := probeOne(ctx, addr, m.auth)
		if err != nil {
			return nil, err
		}
		if got {
			offered = append(offered, m.name)
		}
	}
	return offered, nil
}

func probeOne(ctx context.Context, addr string, auth ssh.AuthMethod) (bool, error) {
	d := net.Dialer{Timeout: 10 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return false, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	cfg := &ssh.ClientConfig{
		User: "root",
		Auth: []ssh.AuthMethod{auth},
		// Loopback, read-only: the probe only learns which auth methods
		// the server lists and sends nothing secret.
		HostKeyCallback: ssh.InsecureIgnoreHostKey(), //nolint:gosec
		Timeout:         10 * time.Second,
	}
	c, _, _, err := ssh.NewClientConn(conn, addr, cfg)
	if err == nil {
		c.Close()
		return false, errors.New("loopback ssh accepted a connection without credentials")
	}
	switch {
	case errors.Is(err, errProbe) || strings.Contains(err.Error(), errProbe.Error()):
		return true, nil
	case strings.Contains(err.Error(), "unable to authenticate"):
		return false, nil
	}
	return false, err
}

// ---------- kernel (04 §12.2) ----------

// SMTUnitContent is the boot-time unit writing off before guests start, in
// the current layout.
var SMTUnitContent = smtUnitContent(config.Paths{})

// smtUnitContent is the unit of layout p: the legacy layout's is the one
// the agent wrote before the rename, byte for byte (04 §15).
func smtUnitContent(p config.Paths) string {
	family := strings.TrimSuffix(p.SMTUnit(), "-smt-off.service")
	return p.ManagedHeader() + "\n[Unit]\nDescription=" + family + ": turn SMT off before guests start" + smtUnitBody
}

const smtUnitBody = `
DefaultDependencies=no
Before=pve-guests.service
After=local-fs.target

[Service]
Type=oneshot
ExecStart=/bin/sh -c 'echo off > /sys/devices/system/cpu/smt/control'

[Install]
WantedBy=multi-user.target
`

// SysctlContent is /etc/sysctl.d/90-claudam.conf.
var SysctlContent = sysctlContent(config.Paths{})

func sysctlContent(p config.Paths) string {
	return p.ManagedHeader() + "\n" + IPv6DefaultKey + " = 1\n"
}

// dropLegacySMTUnit disables and removes the legacy layout's SMT unit
// (current layout only).
func (s *Settings) dropLegacySMTUnit(ctx context.Context) error {
	old := s.Paths.Other()
	if s.Paths.Legacy {
		return nil
	}
	if _, err := os.Stat(s.Paths.Abs(old.SMTUnitFile())); err != nil {
		return nil
	}
	b, err := os.ReadFile(s.Paths.Abs(old.SMTUnitFile()))
	if err != nil || !s.ours(b) {
		return err
	}
	_, _ = s.run(ctx, "systemctl", "disable", old.SMTUnit())
	if _, err := s.removeManaged(old.SMTUnitFile()); err != nil {
		return err
	}
	faults.Point("host.kernel:legacySMTRemoved")
	_, _ = s.run(ctx, "systemctl", "daemon-reload")
	return nil
}

func smtOff(v string) bool { return v == "off" || v == "forceoff" || v == "notsupported" }

// EnsureKernel applies 04 §12.2.
func (s *Settings) EnsureKernel(ctx context.Context, k resources.KernelSpec) error {
	cur, err := s.readTrim(SMTControl)
	if err != nil {
		return reconcile.Blocked("SMTControlUnavailable", "read %s: %v", SMTControl, err)
	}
	if k.SMT == "Off" {
		if !smtOff(cur) {
			if err := os.WriteFile(s.Paths.Abs(SMTControl), []byte("off"), 0o644); err != nil {
				return reconcile.Blocked("SMTControlUnavailable", "write off to %s: %v", SMTControl, err)
			}
			if cur, err := s.readTrim(SMTControl); err != nil || !smtOff(cur) {
				return reconcile.Blocked("SMTControlUnavailable", "%s reads %q after writing off", SMTControl, cur)
			}
		}
		unit := s.Paths.SMTUnit()
		changed, _, err := s.writeManaged(s.Paths.SMTUnitFile(), smtUnitContent(s.Paths), 0o644)
		if err != nil {
			return err
		}
		if changed {
			if _, err := s.run(ctx, "systemctl", "daemon-reload"); err != nil {
				return reconcile.Transient("", "daemon-reload: %s", errText(err))
			}
		}
		if _, err := s.run(ctx, "systemctl", "is-enabled", "--quiet", unit); err != nil {
			if _, err := s.run(ctx, "systemctl", "enable", unit); err != nil {
				return reconcile.Transient("", "enable %s: %s", unit, errText(err))
			}
		}
		// The legacy unit does the same; it goes once this one is enabled.
		if err := s.dropLegacySMTUnit(ctx); err != nil {
			return err
		}
	} else {
		if cur == "off" {
			if err := os.WriteFile(s.Paths.Abs(SMTControl), []byte("on"), 0o644); err != nil {
				return reconcile.Blocked("SMTControlUnavailable", "write on to %s: %v", SMTControl, err)
			}
		}
		if _, err := os.Stat(s.Paths.Abs(s.Paths.SMTUnitFile())); err == nil {
			_, _ = s.run(ctx, "systemctl", "disable", s.Paths.SMTUnit())
			if _, err := s.removeManaged(s.Paths.SMTUnitFile()); err != nil {
				return err
			}
			_, _ = s.run(ctx, "systemctl", "daemon-reload")
		}
		if err := s.dropLegacySMTUnit(ctx); err != nil {
			return err
		}
	}
	faults.Point("host.kernel:smt")
	// IPv6 default.
	want := "0"
	if k.IPv6DefaultDisabled {
		want = "1"
		if _, _, err := s.writeManaged(s.Paths.SysctlFile(), sysctlContent(s.Paths), 0o644); err != nil {
			return err
		}
	} else if _, err := s.removeManaged(s.Paths.SysctlFile()); err != nil {
		return err
	}
	if _, err := s.removeLegacy(s.Paths.Other().SysctlFile()); err != nil {
		return err
	}
	if v, _ := s.run(ctx, "sysctl", "-n", IPv6DefaultKey); strings.TrimSpace(v) != want {
		if _, err := s.run(ctx, "sysctl", "-w", IPv6DefaultKey+"="+want); err != nil {
			return reconcile.Transient("SysctlFailed", "sysctl -w %s=%s: %s", IPv6DefaultKey, want, errText(err))
		}
	}
	// KSM off.
	if s.unitEnabledOrActive(ctx, KSMTunedUnit) {
		if _, err := s.run(ctx, "systemctl", "disable", "--now", KSMTunedUnit); err != nil {
			return reconcile.Transient("", "disable %s: %s", KSMTunedUnit, errText(err))
		}
	}
	if v, err := s.readTrim(KSMRun); err == nil && v != "0" {
		if err := os.WriteFile(s.Paths.Abs(KSMRun), []byte("0"), 0o644); err != nil {
			return reconcile.Transient("", "write 0 to %s: %v", KSMRun, err)
		}
	}
	faults.Point("host.kernel:done")
	return s.CheckKernel(ctx, k)
}

// CheckKernel verifies the kernel section.
func (s *Settings) CheckKernel(ctx context.Context, k resources.KernelSpec) error {
	cur, err := s.readTrim(SMTControl)
	if err != nil {
		return reconcile.Blocked("SMTControlUnavailable", "read %s: %v", SMTControl, err)
	}
	if k.SMT == "Off" {
		if !smtOff(cur) {
			return reconcile.Transient("SMTEnabled", "%s reads %q, want off", SMTControl, cur)
		}
		if _, err := s.run(ctx, "systemctl", "is-enabled", "--quiet", s.Paths.SMTUnit()); err != nil {
			return reconcile.Transient("", "%s is not enabled", s.Paths.SMTUnit())
		}
	} else if cur == "off" {
		return reconcile.Transient("", "%s reads off, want on", SMTControl)
	}
	want := "0"
	if k.IPv6DefaultDisabled {
		want = "1"
	}
	if v, err := s.run(ctx, "sysctl", "-n", IPv6DefaultKey); err != nil || strings.TrimSpace(v) != want {
		return reconcile.Transient("SysctlFailed", "%s reads %q, want %s", IPv6DefaultKey, strings.TrimSpace(v), want)
	}
	if k.IPv6DefaultDisabled {
		if c, err := s.readTrim(s.Paths.SysctlFile()); err != nil || c != strings.TrimSpace(sysctlContent(s.Paths)) {
			return reconcile.Transient("SysctlFailed", "%s is missing or differs", s.Paths.SysctlFile())
		}
	}
	for _, f := range []string{s.Paths.Other().SMTUnitFile(), s.Paths.Other().SysctlFile()} {
		if s.legacyLeft(f) {
			return reconcile.Transient("", "%s of the old layout is still there", f)
		}
	}
	if s.unitEnabledOrActive(ctx, KSMTunedUnit) {
		return reconcile.Transient("", "%s is still enabled or running", KSMTunedUnit)
	}
	if v, err := s.readTrim(KSMRun); err == nil && v != "0" {
		return reconcile.Transient("", "%s reads %s", KSMRun, v)
	}
	return nil
}

// ---------- services (04 §12.3) ----------

// EnsureServices applies 04 §12.3.
func (s *Settings) EnsureServices(ctx context.Context, sv resources.ServicesSpec) error {
	busy := false
	for _, u := range RpcbindUnits {
		busy = busy || s.unitEnabledOrActive(ctx, u)
	}
	if busy {
		args := append([]string{"disable", "--now"}, RpcbindUnits...)
		if _, err := s.run(ctx, "systemctl", args...); err != nil {
			return reconcile.Transient("", "disable rpcbind: %s", errText(err))
		}
	}
	faults.Point("host.services:done")
	return s.CheckServices(ctx, sv)
}

// CheckServices verifies the services section.
func (s *Settings) CheckServices(ctx context.Context, _ resources.ServicesSpec) error {
	for _, u := range RpcbindUnits {
		if s.unitEnabledOrActive(ctx, u) {
			return reconcile.Transient("", "%s is still enabled or running", u)
		}
	}
	out, err := s.run(ctx, "ss", "-Hlntu", "sport", "=", ":111")
	if err != nil {
		return reconcile.Transient("", "ss: %s", errText(err))
	}
	if strings.TrimSpace(out) != "" {
		return reconcile.Transient("", "something listens on port 111")
	}
	return nil
}

func (s *Settings) unitEnabledOrActive(ctx context.Context, u string) bool {
	if _, err := s.run(ctx, "systemctl", "is-active", "--quiet", u); err == nil {
		return true
	}
	_, err := s.run(ctx, "systemctl", "is-enabled", "--quiet", u)
	return err == nil
}

func errText(err error) string {
	var ee *ExitError
	if errors.As(err, &ee) && ee.Stderr != "" {
		return strings.TrimSpace(ee.Stderr)
	}
	return err.Error()
}
