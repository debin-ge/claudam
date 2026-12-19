// Package fakehost simulates the PVE host's local side for agent tests: it
// implements the host executor's Runner, keeps systemd unit state in files
// that the real rollback scripts' stubs see as well, and fires transient
// timers by running the real deploy/agent scripts against a temporary root
// (CLAUDAM_ROOT). PVE-related commands (pve-firewall, iptables) answer from a
// fakepve.Server, so a script restoring firewall files changes what both
// the API and the "kernel" report.
package fakehost

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"

	"claudam/internal/agent/executors/host"
	"claudam/test/fakepve"
)

// Host is a simulated host rooted at Root.
type Host struct {
	Root  string // the host's "/"
	Bin   string // stubs on the scripts' PATH (CLAUDAM_TEST_BIN)
	Units string // systemd unit state: <name> files
	PVE   *fakepve.Server

	mu       sync.Mutex
	calls    []string
	handlers map[string]Handler
	// FailNext makes the next command with this name fail (exit 1).
	failNext map[string]int

	sysctl        map[string]string
	sshdRunning   map[string]string
	passwordsSeen int
	nat           *natTable
}

// Handler answers one command.
type Handler func(h *Host, stdin []byte, args []string) ([]byte, error)

var (
	shimOnce sync.Once
	shimPath string
	shimErr  error
)

// repoRoot finds the module root from this source file.
func repoRoot() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

// ScriptPath returns a deploy/agent script in the source tree.
func ScriptPath(name string) string { return filepath.Join(repoRoot(), "deploy", "agent", name) }

func flockShim(t testing.TB) string {
	shimOnce.Do(func() {
		dir, err := os.MkdirTemp("", "claudam-flock-shim")
		if err != nil {
			shimErr = err
			return
		}
		shimPath = filepath.Join(dir, "flock")
		goBin, err := exec.LookPath("go")
		if err != nil {
			shimErr = err
			return
		}
		cmd := exec.Command(goBin, "build", "-o", shimPath, "./test/fakehost/flockshim")
		cmd.Dir = repoRoot()
		if out, err := cmd.CombinedOutput(); err != nil {
			shimErr = fmt.Errorf("building flock shim: %v: %s", err, out)
		}
	})
	if shimErr != nil {
		t.Fatal(shimErr)
	}
	return shimPath
}

// New builds a host with an empty root, the PVE files under
// <root>/etc/pve (pve.EtcPVE is set), pve-firewall running and stubs for
// the scripts.
func New(t testing.TB, pve *fakepve.Server) *Host {
	t.Helper()
	root := t.TempDir()
	h := &Host{Root: filepath.Join(root, "root"), Bin: filepath.Join(root, "bin"), Units: filepath.Join(root, "units"), PVE: pve,
		handlers: map[string]Handler{}, failNext: map[string]int{}}
	for _, d := range []string{h.Root, h.Bin, h.Units, h.Abs("/etc/pve/firewall"), h.Abs("/etc/pve/nodes/" + pve.Node),
		h.Abs("/var/lib/claudam-agent/fw-tx"), h.Abs("/usr/local/lib/claudam-agent"), h.Abs("/etc/network")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	pve.EtcPVE = h.Abs("/etc/pve")
	pve.InterfacesNew = h.Abs("/etc/network/interfaces.new")
	// Real scripts at their installed paths.
	for _, s := range []string{"fw-rollback.sh", "agent-rollback.sh"} {
		b, err := os.ReadFile(ScriptPath(s))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(h.Abs("/usr/local/lib/claudam-agent/"+s), b, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	shim, err := os.ReadFile(flockShim(t))
	if err != nil {
		t.Fatal(err)
	}
	stubs := map[string]string{
		"flock":  string(shim),
		"logger": "#!/bin/sh\nexit 0\n",
		// systemctl as the scripts use it: stop, is-active [--quiet],
		// start --no-block, restart --no-block, reset-failed.
		"systemctl": `#!/bin/sh
echo "systemctl $*" >> "$CLAUDAM_FAKE_UNITS/.calls"
case "$1" in
is-active)
	u="$2"
	[ "$2" = "--quiet" ] && u="$3"
	[ -f "$CLAUDAM_FAKE_UNITS/$u" ] && exit 0
	exit 3
	;;
stop) rm -f "$CLAUDAM_FAKE_UNITS/$2" ;;
*) ;;
esac
exit 0
`,
		"pve-firewall": "#!/bin/sh\necho 'Status: enabled/running'\n",
	}
	for name, body := range stubs {
		if err := os.WriteFile(filepath.Join(h.Bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	h.setUnit("pve-firewall.service", "active")
	h.installDefaults()
	h.initSettings()
	// The forwarding switches as read back on pve01 (07 §2.16), with
	// the platform VNet of either naming family (08 rule 3.5).
	for _, ifc := range []string{"all", "default", "vmbr0", "plat", "ccplat", "gwout"} {
		v := "1"
		if ifc == "all" || ifc == "default" {
			v = "0"
		}
		h.SetForwarding(ifc, v)
	}
	return h
}

// Abs maps a host path into the root.
func (h *Host) Abs(p string) string { return filepath.Join(h.Root, p) }

// Handle overrides or adds a command handler.
func (h *Host) Handle(name string, fn Handler) {
	h.mu.Lock()
	h.handlers[name] = fn
	h.mu.Unlock()
}

// Handler returns the current handler of a command (to restore it after
// a test overrode it).
func (h *Host) Handler(name string) Handler {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.handlers[name]
}

// FailNext makes the next n invocations of a command fail.
func (h *Host) FailNext(name string, n int) {
	h.mu.Lock()
	h.failNext[name] += n
	h.mu.Unlock()
}

// Calls returns every command run through the Runner and by the scripts'
// systemctl stub.
func (h *Host) Calls() []string {
	h.mu.Lock()
	out := append([]string(nil), h.calls...)
	h.mu.Unlock()
	if b, err := os.ReadFile(filepath.Join(h.Units, ".calls")); err == nil {
		for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			if l != "" {
				out = append(out, "script: "+l)
			}
		}
	}
	return out
}

// Run implements host.Runner.
func (h *Host) Run(ctx context.Context, stdin []byte, name string, args ...string) ([]byte, error) {
	h.mu.Lock()
	h.calls = append(h.calls, strings.TrimSpace(name+" "+strings.Join(args, " ")))
	fail := h.failNext[name] > 0
	if fail {
		h.failNext[name]--
	}
	fn := h.handlers[name]
	if fn == nil && strings.HasSuffix(name, ".sh") {
		fn = runScript(name)
	}
	h.mu.Unlock()
	if fail {
		return nil, &host.ExitError{Cmd: name, Code: 1, Stderr: "injected failure"}
	}
	if fn == nil {
		return nil, &host.ExitError{Cmd: name, Code: 127, Stderr: "command not simulated"}
	}
	return fn(h, stdin, args)
}

// ScriptEnv is the environment the real scripts run with.
func (h *Host) ScriptEnv() []string {
	return []string{"CLAUDAM_ROOT=" + h.Root, "CLAUDAM_TEST_BIN=" + h.Bin, "CLAUDAM_FAKE_UNITS=" + h.Units, "PATH=" + h.Bin + ":/usr/bin:/bin:/usr/sbin:/sbin"}
}

func runScript(path string) Handler {
	return func(h *Host, stdin []byte, args []string) ([]byte, error) {
		// path is the absolute host path; run the copy inside the root.
		return h.RunScript(h.Abs(path), args...)
	}
}

// RunScript runs a script file with the test environment.
func (h *Host) RunScript(file string, args ...string) ([]byte, error) {
	cmd := exec.Command("sh", append([]string{file}, args...)...)
	cmd.Env = h.ScriptEnv()
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return out.Bytes(), &host.ExitError{Cmd: filepath.Base(file), Code: ee.ExitCode(), Stderr: errb.String()}
		}
		return out.Bytes(), err
	}
	return out.Bytes(), nil
}

// ---------- systemd units ----------

func (h *Host) setUnit(name, content string) {
	_ = os.WriteFile(filepath.Join(h.Units, name), []byte(content), 0o644)
}

// UnitActive reports whether a unit is active.
func (h *Host) UnitActive(name string) bool {
	if name == "pve-firewall" || name == "pve-firewall.service" {
		return h.PVE.FirewallServiceRunning()
	}
	_, err := os.Stat(filepath.Join(h.Units, name))
	return err == nil
}

// Timers lists active transient timers.
func (h *Host) Timers() []string {
	ents, _ := os.ReadDir(h.Units)
	var out []string
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".timer") {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out
}

// Fire runs the command of an active transient timer and removes it, as
// systemd does when it elapses.
func (h *Host) Fire(timer string) ([]byte, error) {
	b, err := os.ReadFile(filepath.Join(h.Units, timer))
	if err != nil {
		return nil, fmt.Errorf("timer %s is not active", timer)
	}
	_ = os.Remove(filepath.Join(h.Units, timer))
	argv := strings.Split(strings.TrimSpace(string(b)), "\x00")
	if len(argv) == 0 || argv[0] == "" {
		return nil, nil
	}
	if strings.HasSuffix(argv[0], ".sh") {
		return h.RunScript(h.Abs(argv[0]), argv[1:]...)
	}
	return h.Run(context.Background(), nil, argv[0], argv[1:]...)
}

// Reboot simulates a reboot: transient units vanish, then the boot guard
// runs (claudam-fw-guard.service, condition: fw-tx/pending is a symlink).
func (h *Host) Reboot() ([]byte, error) {
	for _, t := range h.Timers() {
		_ = os.Remove(filepath.Join(h.Units, t))
	}
	h.FlushNAT() // the nat table is not saved (04 §14.4)
	if fi, err := os.Lstat(h.Abs("/var/lib/claudam-agent/fw-tx/pending")); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return h.RunScript(h.Abs("/usr/local/lib/claudam-agent/fw-rollback.sh"), "--pending", "boot")
	}
	return nil, nil
}

func exitErr(name string, code int, msg string) error {
	return &host.ExitError{Cmd: name, Code: code, Stderr: msg}
}

func (h *Host) installDefaults() {
	h.handlers["systemd-run"] = func(h *Host, _ []byte, args []string) ([]byte, error) {
		unit := ""
		var rest []string
		for i, a := range args {
			if v, ok := strings.CutPrefix(a, "--unit="); ok {
				unit = v
				continue
			}
			if strings.HasPrefix(a, "--") {
				continue
			}
			rest = args[i:]
			break
		}
		if unit == "" || len(rest) == 0 {
			return nil, exitErr("systemd-run", 1, "bad arguments")
		}
		if h.UnitActive(unit + ".timer") {
			return nil, exitErr("systemd-run", 1, "Unit "+unit+".timer already exists")
		}
		h.setUnit(unit+".timer", strings.Join(rest, "\x00"))
		return []byte("Running timer as unit: " + unit + ".timer\n"), nil
	}
	h.handlers["systemctl"] = func(h *Host, _ []byte, args []string) ([]byte, error) {
		var flags, rest []string
		for _, a := range args {
			if strings.HasPrefix(a, "--") {
				flags = append(flags, a)
			} else {
				rest = append(rest, a)
			}
		}
		if len(rest) == 0 {
			return nil, exitErr("systemctl", 1, "no verb")
		}
		verb, units := rest[0], rest[1:]
		isFW := func(u string) bool { return u == "pve-firewall" || u == "pve-firewall.service" }
		switch verb {
		case "is-active":
			for _, u := range units {
				if !h.UnitActive(u) {
					return []byte("inactive\n"), exitErr("systemctl", 3, "")
				}
			}
			return []byte("active\n"), nil
		case "stop":
			for _, u := range units {
				if isFW(u) {
					h.PVE.SetFirewallService(false)
				}
				_ = os.Remove(filepath.Join(h.Units, u))
			}
		case "start", "restart":
			for _, u := range units {
				if isFW(u) {
					h.PVE.SetFirewallService(true)
				}
				h.setUnit(u, "active")
			}
		case "reload":
			for _, u := range units {
				if u == "ssh" || u == "ssh.service" || u == "sshd" {
					h.reloadSSHD()
				}
			}
		case "daemon-reload", "reset-failed":
		case "enable", "disable":
			now := false
			for _, f := range flags {
				now = now || f == "--now"
			}
			for _, u := range units {
				if verb == "enable" {
					h.setUnit(u+".enabled", "enabled")
					if now {
						h.setUnit(u, "active")
					}
				} else {
					_ = os.Remove(filepath.Join(h.Units, u+".enabled"))
					if now {
						_ = os.Remove(filepath.Join(h.Units, u))
					}
				}
			}
		case "is-enabled":
			for _, u := range units {
				if _, err := os.Stat(filepath.Join(h.Units, u+".enabled")); err != nil {
					return []byte("disabled\n"), exitErr("systemctl", 1, "")
				}
			}
			return []byte("enabled\n"), nil
		default:
			return nil, exitErr("systemctl", 1, "verb not simulated: "+verb)
		}
		return nil, nil
	}
	h.handlers["pve-firewall"] = func(h *Host, _ []byte, args []string) ([]byte, error) {
		if len(args) == 1 && args[0] == "status" {
			return []byte(h.PVE.FirewallStatus() + "\n"), nil
		}
		return nil, exitErr("pve-firewall", 1, "not simulated")
	}
	// ip -j addr show dev BR | ip -j link show | ip -j route show default. A reload that put a
	// pending interfaces.new into effect moves the uplink (the failure
	// invariant 9 prevents).
	h.handlers["ip"] = func(h *Host, _ []byte, args []string) ([]byte, error) {
		bad := h.PVE.UplinkReplaced()
		a := strings.Join(args, " ")
		switch {
		case strings.HasPrefix(a, "-j addr show dev "):
			dev := strings.TrimPrefix(a, "-j addr show dev ")
			addr := "203.0.113.121"
			if bad {
				addr = "10.99.0.2"
			}
			if dev != "vmbr0" {
				addrs, ok := h.PVE.BridgeAddrs(dev)
				if !ok {
					return nil, exitErr("ip", 1, "Device \""+dev+"\" does not exist.")
				}
				var info []string
				for _, p := range addrs {
					ip, n, _ := strings.Cut(p, "/")
					info = append(info, `{"family":"inet","local":"`+ip+`","prefixlen":`+n+`}`)
				}
				return []byte(`[{"ifname":"` + dev + `","addr_info":[` + strings.Join(info, ",") + `]}]`), nil
			}
			return []byte(`[{"ifname":"vmbr0","addr_info":[{"family":"inet","local":"` + addr + `","prefixlen":26},{"family":"inet6","local":"fe80::1","prefixlen":64}]}]`), nil
		case a == "-j link show":
			// The kernel's bridges and the devices on them (07 §2.31).
			var items []string
			for _, l := range h.PVE.KernelLinks() {
				item := `{"ifname":"` + l.Name + `","flags":["BROADCAST","MULTICAST","UP","LOWER_UP"]`
				if l.Master != "" {
					item += `,"master":"` + l.Master + `"`
				}
				items = append(items, item+`}`)
			}
			return []byte(`[` + strings.Join(items, ",") + `]`), nil
		case a == "-j route show default":
			dev := "vmbr0"
			if bad {
				dev = "eno1"
			}
			return []byte(`[{"dst":"default","gateway":"203.0.113.126","dev":"` + dev + `","flags":[]}]`), nil
		}
		return nil, exitErr("ip", 1, "unsupported: ip "+a)
	}
	h.handlers["iptables"] = func(h *Host, _ []byte, args []string) ([]byte, error) {
		if len(args) >= 3 && args[0] == "-w" && args[1] == "-t" && args[2] == "nat" {
			return h.iptablesNAT(args[3:])
		}
		if len(args) >= 1 && args[0] == "-S" {
			return []byte(h.PVE.IPTables()), nil
		}
		return nil, exitErr("iptables", 1, "not simulated")
	}
	h.handlers["iptables-restore"] = func(h *Host, stdin []byte, args []string) ([]byte, error) {
		if strings.Join(args, " ") != "-w -T nat -n" {
			return nil, exitErr("iptables-restore", 2, "not simulated: iptables-restore "+strings.Join(args, " "))
		}
		return h.iptablesRestoreNAT(stdin)
	}
}

// EnableUnit marks a unit enabled and active (initial host state).
func (h *Host) EnableUnit(name string) {
	h.setUnit(name+".enabled", "enabled")
	h.setUnit(name, "active")
}
