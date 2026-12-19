package fakehost

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"claudam/test/fakepve"
)

// Host settings simulation (04 §12): sshd with its drop-in directory, sysfs
// switches, sysctl, systemd units for rpcbind and ksmtuned, and ss. The
// files live under Root like on a real host; sshd's running configuration
// is what was in effect at the last reload, and a loopback SSH server
// offers auth methods from it.

// AuthorizedKeyLine is a valid public key placed in authorized_keys.
const AuthorizedKeyLine = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGPYbQPpiwvNg8rKz2X8BWLqMlZb4jUxP5nO0UqsjT5V claudam-control\n"

// DefaultSSHDConfig is Debian's main config: it includes the drop-ins first.
const DefaultSSHDConfig = "Include /etc/ssh/sshd_config.d/*.conf\n\nKbdInteractiveAuthentication no\nUsePAM yes\nX11Forwarding yes\nPrintMotd no\nAcceptEnv LANG LC_*\nSubsystem sftp /usr/lib/openssh/sftp-server\n"

var sshdDefaults = map[string]string{
	"passwordauthentication": "yes", "kbdinteractiveauthentication": "yes", "permitrootlogin": "without-password",
	"pubkeyauthentication": "yes", "maxauthtries": "6", "logingracetime": "120", "usepam": "yes", "port": "22",
}

var sshdKnown = map[string]bool{
	"include": true, "passwordauthentication": true, "kbdinteractiveauthentication": true, "permitrootlogin": true,
	"pubkeyauthentication": true, "maxauthtries": true, "logingracetime": true, "usepam": true, "x11forwarding": true,
	"printmotd": true, "acceptenv": true, "subsystem": true, "port": true, "challengeresponseauthentication": true,
}

func (h *Host) initSettings() {
	files := map[string]string{
		"/etc/ssh/sshd_config":                DefaultSSHDConfig,
		"/etc/pve/priv/authorized_keys":       AuthorizedKeyLine,
		"/sys/devices/system/cpu/smt/control": "on\n",
		"/sys/devices/system/cpu/online":      "0-31\n", // fakepve's default Threads
		"/sys/kernel/mm/ksm/run":              "1\n",
	}
	for _, d := range []string{"/etc/ssh/sshd_config.d", "/etc/systemd/system", "/etc/sysctl.d", "/root/.ssh"} {
		_ = os.MkdirAll(h.Abs(d), 0o755)
	}
	for p, c := range files {
		_ = os.MkdirAll(filepath.Dir(h.Abs(p)), 0o755)
		if _, err := os.Stat(h.Abs(p)); err == nil {
			continue
		}
		_ = os.WriteFile(h.Abs(p), []byte(c), 0o644)
	}
	// root's authorized_keys is a link into /etc/pve/priv (07).
	_ = os.Symlink(h.Abs("/etc/pve/priv/authorized_keys"), h.Abs("/root/.ssh/authorized_keys"))
	for _, u := range []string{"rpcbind.socket", "rpcbind.service", "ksmtuned.service", "ssh.service"} {
		h.setUnit(u, "active")
		h.setUnit(u+".enabled", "enabled")
	}
	h.initDisks()
	h.sysctl = map[string]string{"net.ipv6.conf.default.disable_ipv6": "0"}
	h.sshdRunning = h.sshdEffective()

	h.handlers["sshd"] = func(h *Host, _ []byte, args []string) ([]byte, error) {
		switch strings.Join(args, " ") {
		case "-t":
			if err := h.sshdSyntax(); err != nil {
				return nil, exitErr("sshd", 255, err.Error())
			}
			return nil, nil
		case "-T":
			if err := h.sshdSyntax(); err != nil {
				return nil, exitErr("sshd", 255, err.Error())
			}
			eff := h.sshdEffective()
			var keys []string
			for k := range eff {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			var b strings.Builder
			for _, k := range keys {
				b.WriteString(k + " " + eff[k] + "\n")
			}
			return []byte(b.String()), nil
		}
		return nil, exitErr("sshd", 1, "not simulated")
	}
	h.handlers["sysctl"] = func(h *Host, _ []byte, args []string) ([]byte, error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		switch {
		case len(args) == 2 && args[0] == "-n":
			v, ok := h.sysctl[args[1]]
			if !ok {
				return nil, exitErr("sysctl", 255, "cannot stat /proc/sys/"+args[1])
			}
			return []byte(v + "\n"), nil
		case len(args) == 2 && args[0] == "-w":
			k, v, _ := strings.Cut(args[1], "=")
			h.sysctl[k] = v
			return []byte(k + " = " + v + "\n"), nil
		}
		return nil, exitErr("sysctl", 1, "not simulated")
	}
	h.handlers["ss"] = func(h *Host, _ []byte, args []string) ([]byte, error) {
		if strings.Join(args, " ") == "-Hlntu sport = :111" {
			if h.UnitActive("rpcbind.socket") || h.UnitActive("rpcbind.service") {
				return []byte("tcp LISTEN 0 4096 0.0.0.0:111 0.0.0.0:*\n"), nil
			}
			return nil, nil
		}
		return nil, exitErr("ss", 1, "not simulated")
	}
}

// sshdFiles lists the config files in the order sshd reads them.
func (h *Host) sshdFiles() []string {
	main := h.Abs("/etc/ssh/sshd_config")
	b, _ := os.ReadFile(main)
	var out []string
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) >= 2 && strings.EqualFold(f[0], "Include") {
			for _, pat := range f[1:] {
				if !strings.HasPrefix(pat, "/") {
					pat = "/etc/ssh/" + pat
				}
				m, _ := filepath.Glob(h.Abs(pat))
				sort.Strings(m)
				out = append(out, m...)
			}
		}
	}
	return append([]string{main}, out...)
}

func (h *Host) sshdSyntax() error {
	for _, f := range h.sshdFiles() {
		b, _ := os.ReadFile(f)
		for _, l := range strings.Split(string(b), "\n") {
			l = strings.TrimSpace(l)
			if l == "" || strings.HasPrefix(l, "#") {
				continue
			}
			fs := strings.Fields(l)
			if len(fs) < 2 || !sshdKnown[strings.ToLower(fs[0])] {
				return errors.New(filepath.Base(f) + ": Bad configuration option: " + fs[0])
			}
		}
	}
	return nil
}

// sshdEffective computes what sshd -T prints: the first value read wins;
// the main file's Include directive pulls the drop-ins in at its position.
func (h *Host) sshdEffective() map[string]string {
	set := map[string]string{}
	apply := func(f string) {
		b, _ := os.ReadFile(f)
		for _, l := range strings.Split(string(b), "\n") {
			fs := strings.Fields(strings.TrimSpace(l))
			if len(fs) < 2 || strings.HasPrefix(fs[0], "#") || strings.EqualFold(fs[0], "Include") {
				continue
			}
			k := strings.ToLower(fs[0])
			if _, ok := set[k]; !ok {
				v := strings.ToLower(fs[1])
				if k == "permitrootlogin" && v == "prohibit-password" {
					v = "without-password" // older sshd -T spelling
				}
				set[k] = v
			}
		}
	}
	main := h.Abs("/etc/ssh/sshd_config")
	b, _ := os.ReadFile(main)
	// Process the main file line by line so the Include position matters.
	for _, l := range strings.Split(string(b), "\n") {
		fs := strings.Fields(strings.TrimSpace(l))
		if len(fs) >= 2 && strings.EqualFold(fs[0], "Include") {
			for _, f := range h.sshdFiles()[1:] {
				apply(f)
			}
			continue
		}
		if len(fs) < 2 || strings.HasPrefix(fs[0], "#") {
			continue
		}
		k := strings.ToLower(fs[0])
		if _, ok := set[k]; !ok {
			set[k] = strings.ToLower(fs[1])
		}
	}
	for k, v := range sshdDefaults {
		if _, ok := set[k]; !ok {
			set[k] = v
		}
	}
	return set
}

func (h *Host) reloadSSHD() {
	eff := h.sshdEffective()
	h.mu.Lock()
	h.sshdRunning = eff
	h.mu.Unlock()
}

// SSHDRunning returns a setting of the running sshd.
func (h *Host) SSHDRunning(key string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sshdRunning[key]
}

// Sysctl reads a simulated sysctl value.
func (h *Host) Sysctl(key string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sysctl[key]
}

// StartSSHD runs a loopback SSH server that offers auth methods from the
// running configuration, and returns its address.
func (h *Host) StartSSHD(t testing.TB) string {
	t.Helper()
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				cfg := &ssh.ServerConfig{
					PublicKeyCallback: func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error) {
						return nil, errors.New("denied")
					},
				}
				if h.SSHDRunning("passwordauthentication") == "yes" {
					cfg.PasswordCallback = func(ssh.ConnMetadata, []byte) (*ssh.Permissions, error) {
						h.mu.Lock()
						h.passwordsSeen++
						h.mu.Unlock()
						return nil, errors.New("denied")
					}
				}
				if h.SSHDRunning("kbdinteractiveauthentication") == "yes" {
					// Like PAM: a prompt first, then the answer is checked.
					cfg.KeyboardInteractiveCallback = func(_ ssh.ConnMetadata, ch ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
						ans, err := ch("", "", []string{"Password: "}, []bool{false})
						if err == nil && len(ans) > 0 {
							h.mu.Lock()
							h.passwordsSeen++
							h.mu.Unlock()
						}
						return nil, errors.New("denied")
					}
				}
				cfg.AddHostKey(signer)
				_, _, _, _ = ssh.NewServerConn(c, cfg)
			}()
		}
	}()
	return ln.Addr().String()
}

// PasswordsSeen counts password attempts the loopback sshd received.
func (h *Host) PasswordsSeen() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.passwordsSeen
}

// Reload simulates `systemctl reload <unit>` done by someone else.
func (h *Host) Reload(unit string) {
	if unit == "ssh" || unit == "ssh.service" || unit == "sshd" {
		h.reloadSSHD()
	}
}

// System disk layout reported next to the PVE-visible data disks: sda with
// the EFI partition, /boot and an LVM physical volume carrying root.
const systemDiskJSON = `{"name":"sda","size":479559942144,"type":"disk","model":"PERC H730P","serial":"","fstype":null,"mountpoint":null,
"children":[{"name":"sda1","size":1048576,"type":"part","fstype":null,"mountpoint":null},
{"name":"sda2","size":1073741824,"type":"part","fstype":"vfat","mountpoint":"/boot/efi"},
{"name":"sda3","size":478484103168,"type":"part","fstype":"LVM2_member","mountpoint":null,
"children":[{"name":"pve-root","size":100000000000,"type":"lvm","fstype":"ext4","mountpoint":"/"}]}]}`

// AddDisk adds a data disk visible to PVE and to the host tools, with its
// /dev/disk/by-id link.
func (h *Host) AddDisk(d fakepve.Disk) {
	h.PVE.AddDisk(d)
	dir := h.Abs("/dev/disk/by-id")
	_ = os.MkdirAll(dir, 0o755)
	_ = os.Symlink("../../"+filepath.Base(d.DevPath), filepath.Join(dir, d.ByID))
}

func (h *Host) diskByDev(dev string) (fakepve.Disk, bool) {
	for _, d := range h.PVE.Disks() {
		if d.DevPath == dev {
			return d, true
		}
	}
	return fakepve.Disk{}, false
}

func (h *Host) initDisks() {
	_ = os.MkdirAll(h.Abs("/dev/disk/by-id"), 0o755)
	_ = os.Symlink("../../sda", h.Abs("/dev/disk/by-id/scsi-36d0946606d7a8c002f2f4ddc1a2b3c4d"))
	h.handlers["lsblk"] = func(h *Host, _ []byte, args []string) ([]byte, error) {
		a := strings.Join(args, " ")
		switch {
		case strings.HasPrefix(a, "-J -b -o "):
			var parts []string
			parts = append(parts, systemDiskJSON)
			for _, d := range h.PVE.Disks() {
				name := filepath.Base(d.DevPath)
				children := ""
				if d.Mount != "" {
					children = `,"children":[{"name":"` + name + `1","size":` + itoa(d.Size-1048576) + `,"type":"part","fstype":"ext4","mountpoint":"` + d.Mount + `"}]`
				}
				parts = append(parts, `{"name":"`+name+`","size":`+itoa(d.Size)+`,"type":"disk","model":"`+d.Model+`","serial":"","fstype":null,"mountpoint":null`+children+`}`)
			}
			return []byte(`{"blockdevices":[` + strings.Join(parts, ",") + `]}`), nil
		case strings.HasPrefix(a, "-n -o PKNAME "):
			src := strings.TrimPrefix(a, "-n -o PKNAME ")
			for _, d := range h.PVE.Disks() {
				if src == d.DevPath+"1" {
					return []byte(filepath.Base(d.DevPath) + "\n"), nil
				}
			}
			return nil, exitErr("lsblk", 32, src+": not a block device")
		}
		return nil, exitErr("lsblk", 1, "not simulated: "+a)
	}
	h.handlers["pvs"] = func(*Host, []byte, []string) ([]byte, error) { return []byte("  /dev/sda3\n"), nil }
	h.handlers["wipefs"] = func(h *Host, _ []byte, args []string) ([]byte, error) {
		if len(args) != 2 || args[0] != "-n" {
			return nil, exitErr("wipefs", 1, "not simulated")
		}
		if args[1] == "/dev/sda" {
			return []byte("DEVICE OFFSET TYPE UUID LABEL\nsda 0x200 gpt\n"), nil
		}
		d, ok := h.diskByDev(args[1])
		if !ok {
			return nil, exitErr("wipefs", 1, "error: "+args[1]+": probing initialization failed: No such file or directory")
		}
		switch {
		case d.Mount != "":
			return []byte("DEVICE OFFSET TYPE UUID LABEL\n" + filepath.Base(d.DevPath) + " 0x200 gpt\n"), nil
		case d.Signature != "":
			return []byte("DEVICE OFFSET TYPE UUID LABEL\n" + filepath.Base(d.DevPath) + " 0x438 " + d.Signature + "\n"), nil
		}
		return nil, nil
	}
	h.handlers["findmnt"] = func(h *Host, _ []byte, args []string) ([]byte, error) {
		mp := args[len(args)-1]
		for _, d := range h.PVE.Disks() {
			if d.Mount == mp {
				return []byte(`{"filesystems":[{"source":"` + d.DevPath + `1"}]}`), nil
			}
		}
		return nil, exitErr("findmnt", 1, "")
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
