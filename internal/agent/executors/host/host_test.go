package host

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"claudam/internal/agent/config"
)

type canned map[string]string

func (c canned) Run(_ context.Context, _ []byte, name string, args ...string) ([]byte, error) {
	key := strings.Join(append([]string{name}, args...), " ")
	if out, ok := c[key]; ok {
		return []byte(out), nil
	}
	return nil, &ExitError{Cmd: name, Code: 2}
}

func TestFacts(t *testing.T) {
	p := config.Paths{Root: t.TempDir()}
	for path, data := range map[string]string{
		"/sys/devices/system/cpu/smt/control": "on\n",
		"/etc/pve/priv/tfa.cfg":               "",
	} {
		_ = os.MkdirAll(filepath.Dir(p.Abs(path)), 0o755)
		_ = os.WriteFile(p.Abs(path), []byte(data), 0o644)
	}
	_ = os.MkdirAll(p.Abs("/dev/disk/by-id"), 0o755)
	_ = os.Symlink("../../nvme0n1", p.Abs("/dev/disk/by-id/nvme-eui.0025"))
	_ = os.Symlink("../../nvme0n1", p.Abs("/dev/disk/by-id/nvme-Model_SN1"))
	_ = os.Symlink("../../nvme0n1p1", p.Abs("/dev/disk/by-id/nvme-Model_SN1-part1"))
	h := &Host{Paths: p, Run: canned{
		"pveversion -v": "proxmox-ve: 9.3.0 (running kernel: 6.17.2-1-pve)\npve-manager: 9.3.1 (running version: 9.3.1/abc)\nproxmox-kernel-6.17: 6.17.2-1\nunrelated: 1\n",
		"lsblk -J -b -o NAME,SIZE,TYPE,MODEL,SERIAL,FSTYPE,MOUNTPOINT": `{"blockdevices":[{"name":"nvme0n1","size":"3840755982336","type":"disk","model":"Model ","serial":"SN1"},{"name":"sr0","type":"rom"}]}`,
		"smartctl -j -a /dev/nvme0n1":                                  `{"smart_status":{"passed":true},"nvme_smart_health_information_log":{"percentage_used":3}}`,
		"timedatectl show -p NTPSynchronized --value":                  "yes\n",
	}}
	f, err := h.Facts(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if f.Packages["pve-manager"] == "" || f.Packages["proxmox-kernel-6.17"] == "" || f.Packages["unrelated"] != "" {
		t.Errorf("packages: %v", f.Packages)
	}
	if len(f.Disks) != 1 {
		t.Fatalf("disks: %+v", f.Disks)
	}
	d := f.Disks[0]
	if d.ByID != "nvme-eui.0025" || d.SizeBytes != 3840755982336 || d.Model != "Model" || d.Health != "ok" || d.WearPercent == nil || *d.WearPercent != 3 {
		t.Errorf("disk: %+v", d)
	}
	if !f.SMT || !f.TimeSynchronized || f.RootSecondFactor || f.PendingNetworkChanges {
		t.Errorf("facts: %+v", f)
	}
}

// exitCanned answers like smartctl does: output and an exit status.
type exitCanned map[string]struct {
	out  string
	code int
}

func (c exitCanned) Run(_ context.Context, _ []byte, name string, args ...string) ([]byte, error) {
	key := strings.Join(append([]string{name}, args...), " ")
	r, ok := c[key]
	if !ok {
		return nil, &ExitError{Cmd: name, Code: 2}
	}
	if r.code != 0 {
		return []byte(r.out), &ExitError{Cmd: name, Code: r.code}
	}
	return []byte(r.out), nil
}

func intelSSD(serial string, wearValue int) string {
	return `{"smartctl":{"exit_status":0},"model_name":"INTEL SSDSC2KB480G8","serial_number":"` + serial + `",` +
		`"smart_status":{"passed":true},"ata_smart_attributes":{"table":[{"id":5,"name":"Reallocated_Sector_Ct","value":100},` +
		`{"id":233,"name":"Media_Wearout_Indicator","value":` + strconv.Itoa(wearValue) + `}]}}`
}

// The shape seen on pve01 (07 §2.5): the virtual disks answer with
// the controller's identity and exit status 4; the SSDs answer through
// megaraid,N; the same disk answers through every virtual disk.
func raidHost() exitCanned {
	controller := `{"smartctl":{"exit_status":4},"model_name":"AVAGO SMC3108","serial_number":"00c1"}`
	return exitCanned{
		"smartctl -j -a /dev/sda":               {controller, 4},
		"smartctl -j -a /dev/sdb":               {controller, 4},
		"smartctl -j -a -d megaraid,0 /dev/sda": {intelSSD("BTYF0025032G480BGN", 100), 0},
		"smartctl -j -a -d megaraid,1 /dev/sda": {intelSSD("PHYF928304E5480BGN", 88), 0},
		// A later number answering with a disk already seen is not listed twice.
		"smartctl -j -a -d megaraid,9 /dev/sda": {intelSSD("BTYF0025032G480BGN", 100), 0},
		// Exit bit 2 only (some SMART command failed) still counts.
		"smartctl -j -a -d megaraid,4 /dev/sda": {`{"model_name":"X","serial_number":"S4","smart_status":{"passed":false}}`, 4},
	}
}

func TestReadHealthBehindRAID(t *testing.T) {
	disks := []BlockDisk{{Name: "sda"}, {Name: "sdb"}}
	direct, physical, unreadable := ReadHealth(context.Background(), raidHost(), disks)
	if len(direct) != 0 || len(unreadable) != 0 {
		t.Fatalf("direct %v unreadable %v", direct, unreadable)
	}
	if len(physical) != 3 {
		t.Fatalf("physical %+v", physical)
	}
	want := []struct {
		dev, serial, state string
		wear               int
	}{{"megaraid,0", "BTYF0025032G480BGN", "ok", 0}, {"megaraid,1", "PHYF928304E5480BGN", "ok", 12}, {"megaraid,4", "S4", "failing", -1}}
	for i, w := range want {
		pd := physical[i]
		st, wear := HealthSummary(pd.Raw)
		if pd.Device != w.dev || pd.Serial != w.serial || st != w.state {
			t.Errorf("%d: %+v %s", i, pd, st)
		}
		if (w.wear < 0) != (wear == nil) || (wear != nil && *wear != w.wear) {
			t.Errorf("%d: wear %v, want %d", i, wear, w.wear)
		}
	}
}

func TestReadHealthUnreadable(t *testing.T) {
	r := raidHost()
	for k := range r {
		if strings.Contains(k, "megaraid") {
			delete(r, k)
		}
	}
	_, physical, unreadable := ReadHealth(context.Background(), r, []BlockDisk{{Name: "sda"}, {Name: "sdb"}})
	if len(physical) != 0 || strings.Join(unreadable, ",") != "sda,sdb" {
		t.Fatalf("physical %v unreadable %v", physical, unreadable)
	}
	// Exit bit 1 (device open failed) is not a reading even with output.
	r = exitCanned{"smartctl -j -a /dev/sda": {`{"smart_status":{"passed":true}}`, 2}}
	if d, _, u := ReadHealth(context.Background(), r, []BlockDisk{{Name: "sda"}}); len(d) != 0 || len(u) != 1 {
		t.Fatalf("exit 2 read: %v %v", d, u)
	}
}

func TestReadHealthDirectSkipsMegaraid(t *testing.T) {
	r := exitCanned{
		"smartctl -j -a /dev/nvme0n1":               {`{"serial_number":"N1","smart_status":{"passed":true},"nvme_smart_health_information_log":{"percentage_used":3}}`, 0},
		"smartctl -j -a -d megaraid,0 /dev/nvme0n1": {intelSSD("X", 1), 0},
	}
	direct, physical, unreadable := ReadHealth(context.Background(), r, []BlockDisk{{Name: "nvme0n1"}})
	if len(direct) != 1 || physical != nil || unreadable != nil {
		t.Fatalf("%v %v %v", direct, physical, unreadable)
	}
	if st, w := HealthSummary(direct["nvme0n1"].Raw); st != "ok" || w == nil || *w != 3 {
		t.Fatalf("%s %v", st, w)
	}
	if st, w := HealthSummary(nil); st != "unknown" || w != nil {
		t.Fatal("nothing read should be unknown")
	}
}

func TestParseCPUList(t *testing.T) {
	for _, c := range []struct {
		in   string
		want int
		bad  bool
	}{
		{"0-19\n", 20, false}, {"0-39", 40, false}, {"0", 1, false}, {"0-3,8,10-11", 7, false},
		{"", 0, true}, {"3-1", 0, true}, {"a-b", 0, true}, {"0-", 0, true},
	} {
		n, err := ParseCPUList(c.in)
		if (err != nil) != c.bad || n != c.want {
			t.Errorf("%q: %d %v", c.in, n, err)
		}
	}
}
