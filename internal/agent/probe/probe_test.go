package probe

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"claudam/internal/agent/config"
	"claudam/internal/agent/executors/host"
	"claudam/internal/agent/executors/pve"
	"claudam/internal/agent/setup"
	"claudam/test/fakepve"
)

// cannedRunner answers fixed command lines.
type cannedRunner map[string]string

func (c cannedRunner) Run(_ context.Context, _ []byte, name string, args ...string) ([]byte, error) {
	key := strings.Join(append([]string{name}, args...), " ")
	if out, ok := c[key]; ok {
		return []byte(out), nil
	}
	if name == "smartctl" {
		return nil, &host.ExitError{Cmd: name, Code: 2}
	}
	return nil, &host.ExitError{Cmd: name, Code: 127, Stderr: "not canned: " + key}
}

func healthyRunner() cannedRunner {
	return cannedRunner{
		"ip -j addr show dev vmbr0":                   `[{"ifname":"vmbr0","addr_info":[{"family":"inet","local":"203.0.113.121","prefixlen":24}]}]`,
		"ip -j route show default":                    `[{"dst":"default","gateway":"203.0.113.1","dev":"vmbr0"}]`,
		"pveversion -v":                               "proxmox-ve: 9.3.0 (running kernel: 6.17.2-1-pve)\npve-manager: 9.3.1\nifupdown2: 3.3.0\n",
		"sshd -T":                                     "port 22\npermitrootlogin yes\npasswordauthentication yes\n",
		"dpkg-query -W -f=${Status} ifupdown2":        "install ok installed",
		"systemctl is-active pve-firewall":            "active\n",
		"systemctl is-active rpcbind":                 "inactive\n",
		"systemctl is-active ksmtuned":                "active\n",
		"timedatectl show -p NTPSynchronized --value": "yes\n",
		"lsblk -J -b -o NAME,SIZE,TYPE,MODEL,SERIAL,FSTYPE,MOUNTPOINT": `{"blockdevices":[
 {"name":"sda","size":480103981056,"type":"disk","model":"SSD","serial":"S1","children":[{"name":"sda1","type":"part","fstype":"vfat","mountpoint":"/boot/efi"},{"name":"sda3","type":"part","fstype":"ext4","mountpoint":"/"}]},
 {"name":"nvme0n1","size":3840755982336,"type":"disk","model":"NVMe","serial":"N1"}]}`,
		"smartctl -j -a /dev/sda":     `{"model_name":"SSD","smart_status":{"passed":true}}`,
		"smartctl -j -a /dev/nvme0n1": `{"model_name":"NVMe","smart_status":{"passed":true}}`,
		"ss -Hltnu":                   "tcp LISTEN 0 128 0.0.0.0:22 0.0.0.0:*\ntcp LISTEN 0 128 *:8006 *:*\ntcp LISTEN 0 128 127.0.0.1:85 0.0.0.0:*\n",
	}
}

func writeFile(t *testing.T, p config.Paths, path, data string) {
	t.Helper()
	abs := p.Abs(path)
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(abs, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func healthyFS(t *testing.T) config.Paths {
	p := config.Paths{Root: t.TempDir()}
	writeFile(t, p, "/etc/ssh/sshd_config", "# comment\nInclude /etc/ssh/sshd_config.d/*.conf\nPort 22\n")
	writeFile(t, p, "/etc/ssh/sshd_config.d/50-local.conf", "")
	writeFile(t, p, "/etc/pve/priv/authorized_keys", "")
	if err := os.MkdirAll(p.Abs("/root/.ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/pve/priv/authorized_keys", p.Abs("/root/.ssh/authorized_keys")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, p, "/proc/cpuinfo", "processor\t: 0\n\nprocessor\t: 1\n")
	writeFile(t, p, "/proc/meminfo", "MemTotal:       131072000 kB\n")
	writeFile(t, p, "/sys/devices/system/cpu/smt/control", "on\n")
	writeFile(t, p, "/dev/kvm", "")
	if err := os.MkdirAll(p.Abs("/dev/disk/by-id"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.Symlink("../../sda", p.Abs("/dev/disk/by-id/ata-SSD_S1"))
	_ = os.Symlink("../../nvme0n1", p.Abs("/dev/disk/by-id/nvme-NVMe_N1"))
	return p
}

func newEnv(t *testing.T, p config.Paths, r host.Runner) (Env, *fakepve.Server) {
	t.Helper()
	srv := fakepve.New("pve01", "claudam-agent@pve!agent=s3cret")
	url, fp := srv.Start()
	t.Cleanup(srv.Close)
	c := pve.New(pve.Config{Endpoint: url, Node: "pve01", TokenID: "claudam-agent@pve!agent", TokenSecret: "s3cret",
		CertFingerprint: fp, RequestTimeout: 5 * time.Second})
	y := &config.AgentYAML{Node: "pve01", HostNumber: 1, PublicAddress: "203.0.113.121", WANBridge: "vmbr0"}
	return Env{Paths: p, Y: y, PVE: c, Run: r, IsRoot: func() bool { return true },
		Now: func() time.Time { return time.Unix(0, 0) }}, srv
}

func find(r *Report, id string) Check {
	for _, c := range r.Checks {
		if c.ID == id {
			return c
		}
	}
	return Check{}
}

func TestHealthyHostPasses(t *testing.T) {
	env, _ := newEnv(t, healthyFS(t), healthyRunner())
	r := Run(context.Background(), env)
	for _, c := range r.Checks {
		if c.Required && c.Result != Pass {
			t.Errorf("required check %s: %s (%s) %v", c.ID, c.Result, c.Message, c.Value)
		}
	}
	if !r.Pass {
		t.Fatal("report not passing")
	}
	if len(r.Disks) != 2 || !r.Disks[0].System || r.Disks[1].System || r.Disks[1].ByID[0] != "nvme-NVMe_N1" {
		t.Fatalf("disks: %+v", r.Disks)
	}
}

func TestFailuresAreReported(t *testing.T) {
	p := healthyFS(t)
	writeFile(t, p, "/etc/network/interfaces.new", "auto vmbr9\n")
	writeFile(t, p, "/etc/ssh/sshd_config", "Port 22\nInclude /etc/ssh/sshd_config.d/*.conf\n")
	writeFile(t, p, "/etc/ssh/sshd_config.d/00-aaa.conf", "")
	writeFile(t, p, "/etc/pve/corosync.conf", "")
	run := healthyRunner()
	run["ip -j route show default"] = `[{"dst":"default","dev":"vmbr0"},{"dst":"default","dev":"enp3s0f1"}]`
	env, srv := newEnv(t, p, run)
	root := map[string]int{}
	for _, pr := range setup.Privileges {
		if pr != "VM.Clone" && pr != setup.AccessNetwork {
			root[pr] = 1
		}
	}
	srv.Permissions = map[string]map[string]int{"/": root}
	env.Y.PublicAddress = "203.0.113.122"
	r := Run(context.Background(), env)
	if r.Pass {
		t.Fatal("report passes")
	}
	for _, id := range []string{"network.noPendingChanges", "ssh.includeFirst", "ssh.noEarlierDropins", "identity.singleNode",
		"network.defaultRoute", "token.permissions", "identity.publicAddress"} {
		if c := find(r, id); c.Result != Fail {
			t.Errorf("%s = %q", id, c.Result)
		}
	}
	if c := find(r, "token.accessNetwork"); c.Result != Warn {
		t.Errorf("missing %s should warn: %+v", setup.AccessNetwork, c)
	}
	if m := find(r, "token.permissions").Value.(map[string]any)["missing"].([]string); len(m) != 1 || m[0] != "VM.Clone" {
		t.Errorf("missing privileges: %v", m)
	}
}

func TestProbeWritesNothing(t *testing.T) {
	env, srv := newEnv(t, healthyFS(t), healthyRunner())
	Run(context.Background(), env)
	if w := srv.Writes(); len(w) != 0 {
		t.Fatalf("probe wrote to PVE: %v", w)
	}
}

// The fake PVE's notion of the agent role must follow setup.Privileges.
func TestFakePVEPrivilegesMatchSetup(t *testing.T) {
	a := strings.Join(fakepve.FullPrivileges, ",")
	b := strings.Join(setup.Privileges, ",")
	if a != b {
		t.Fatalf("fakepve.FullPrivileges drifted from setup.Privileges:\n%s\n%s", a, b)
	}
}

func TestRecordingRedacts(t *testing.T) {
	dir := t.TempDir()
	rec := &Recorder{Dir: dir}
	rec.Record("/access/users/claudam-agent@pve/token?full=1", 200,
		[]byte(`{"data":[{"tokenid":"agent","value":"abc","comment":"x","nested":{"password":"p","cipassword":"q"}}]}`))
	rec.Record("/nodes/pve01/qemu/100/config", 200, []byte(`not json s3cret`))
	if errs := rec.Errors(); len(errs) != 0 {
		t.Fatal(errs)
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 2 {
		t.Fatalf("files: %v", ents)
	}
	for _, e := range ents {
		b, _ := os.ReadFile(filepath.Join(dir, e.Name()))
		for _, bad := range []string{`"abc"`, `"p"`, `"q"`, "s3cret"} {
			if strings.Contains(string(b), bad) {
				t.Fatalf("%s leaks %s: %s", e.Name(), bad, b)
			}
		}
	}
	if FileName("/nodes/pve01/qemu?full=1") != "nodes_pve01_qemu_full_1.json" {
		t.Fatal(FileName("/nodes/pve01/qemu?full=1"))
	}
}

func TestProbeRecordsThroughClient(t *testing.T) {
	p := healthyFS(t)
	srv := fakepve.New("pve01", "claudam-agent@pve!agent=s3cret")
	url, fp := srv.Start()
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	rec := &Recorder{Dir: dir}
	c := pve.New(pve.Config{Endpoint: url, Node: "pve01", TokenID: "claudam-agent@pve!agent", TokenSecret: "s3cret",
		CertFingerprint: fp, RequestTimeout: 5 * time.Second, Record: rec.Record})
	env, _ := newEnv(t, p, healthyRunner())
	env.PVE = c
	Run(context.Background(), env)
	if _, err := os.Stat(filepath.Join(dir, "access_permissions.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "version.json")); err != nil {
		t.Fatal(err)
	}
}

// R1 on pve01 (07 §2.5): the block devices are the RAID controller's
// virtual disks. Health counts as readable only through megaraid,N.
func TestDisksBehindRAID(t *testing.T) {
	run := healthyRunner()
	run["smartctl -j -a /dev/sda"] = `{"smartctl":{"exit_status":4},"model_name":"AVAGO SMC3108"}`
	env, _ := newEnv(t, healthyFS(t), run)
	r := Run(context.Background(), env)
	if c := find(r, "disks.health"); c.Result != Warn {
		t.Fatalf("no disk behind the controller read: %+v", c)
	}
	run["smartctl -j -a -d megaraid,0 /dev/sda"] = `{"model_name":"INTEL SSDSC2KB480G8","serial_number":"BTYF","smart_status":{"passed":true}}`
	r = Run(context.Background(), env)
	if c := find(r, "disks.health"); c.Result != Pass {
		t.Fatalf("disks.health %+v", c)
	}
	if len(r.PhysicalDisks) != 1 || r.PhysicalDisks[0].Device != "megaraid,0" || r.PhysicalDisks[0].Serial != "BTYF" {
		t.Fatalf("physical disks %+v", r.PhysicalDisks)
	}
	if r.Disks[0].Health != nil || r.Disks[1].Health == nil {
		t.Fatalf("direct health %+v", r.Disks)
	}
}
