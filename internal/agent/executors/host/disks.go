package host

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"claudam/internal/agent/config"
)

// BlockDisk is a whole disk as lsblk and /dev/disk/by-id show it.
type BlockDisk struct {
	Name       string
	ByID       []string
	SizeBytes  int64
	Model      string
	Serial     string
	System     bool
	Partitions []string
	FSTypes    []string
}

type lsblkDev struct {
	Name       string     `json:"name"`
	Size       any        `json:"size"`
	Type       string     `json:"type"`
	Model      string     `json:"model"`
	Serial     string     `json:"serial"`
	FSType     string     `json:"fstype"`
	Mountpoint string     `json:"mountpoint"`
	Children   []lsblkDev `json:"children"`
}

// ListDisks enumerates whole disks (read-only).
func ListDisks(ctx context.Context, r Runner, p config.Paths) ([]BlockDisk, error) {
	out, err := r.Run(ctx, nil, "lsblk", "-J", "-b", "-o", "NAME,SIZE,TYPE,MODEL,SERIAL,FSTYPE,MOUNTPOINT")
	if err != nil {
		return nil, err
	}
	var v struct {
		Blockdevices []lsblkDev `json:"blockdevices"`
	}
	if err := json.Unmarshal(out, &v); err != nil {
		return nil, err
	}
	byID := map[string][]string{}
	dir := p.Abs("/dev/disk/by-id")
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		t, err := os.Readlink(filepath.Join(dir, e.Name()))
		if err == nil {
			byID[filepath.Base(t)] = append(byID[filepath.Base(t)], e.Name())
		}
	}
	var disks []BlockDisk
	for _, d := range v.Blockdevices {
		if d.Type != "disk" {
			continue
		}
		disk := BlockDisk{Name: d.Name, ByID: byID[d.Name], SizeBytes: toInt(d.Size), Model: strings.TrimSpace(d.Model),
			Serial: strings.TrimSpace(d.Serial), Partitions: []string{}, FSTypes: []string{}}
		sort.Strings(disk.ByID)
		if disk.ByID == nil {
			disk.ByID = []string{}
		}
		if d.FSType != "" {
			disk.FSTypes = append(disk.FSTypes, d.FSType)
		}
		var walk func(ds []lsblkDev)
		walk = func(ds []lsblkDev) {
			for _, c := range ds {
				disk.Partitions = append(disk.Partitions, c.Name)
				if c.FSType != "" {
					disk.FSTypes = append(disk.FSTypes, c.FSType)
				}
				if c.Mountpoint == "/" || c.Mountpoint == "/boot/efi" || c.Mountpoint == "/boot" {
					disk.System = true
				}
				walk(c.Children)
			}
		}
		walk(d.Children)
		disks = append(disks, disk)
	}
	return disks, nil
}

// PreferredByID picks the most stable by-id name: wwn- first, then nvme-/
// ata-/scsi- names, skipping the partition links.
func PreferredByID(names []string) string {
	best, rank := "", 99
	for _, n := range names {
		if strings.Contains(n, "-part") {
			continue
		}
		r := 5
		switch {
		case strings.HasPrefix(n, "wwn-"):
			r = 1
		case strings.HasPrefix(n, "nvme-eui."):
			r = 2
		case strings.HasPrefix(n, "nvme-"), strings.HasPrefix(n, "ata-"), strings.HasPrefix(n, "scsi-"):
			r = 3
		}
		if r < rank || (r == rank && n < best) {
			best, rank = n, r
		}
	}
	return best
}

// DiskHealth is one disk smartctl could read (04 §4.7).
type DiskHealth struct {
	// Device is the block device ("sda") or, behind a RAID controller,
	// the pass-through address ("megaraid,0").
	Device string
	Model  string
	Serial string
	// Raw is the part of smartctl's JSON the reports keep.
	Raw map[string]any
}

// MaxMegaraid bounds the pass-through numbers tried behind a controller.
const MaxMegaraid = 32

// ReadHealth reads the health of the given disks (04 §4.7): each block
// device directly; when some cannot be read that way (a RAID controller's
// virtual disks only show the controller), every megaraid pass-through
// number once through the first of them. direct is keyed by block device;
// physical lists the disks behind the controller, without duplicates;
// unreadable names the block devices nothing was read for.
func ReadHealth(ctx context.Context, r Runner, disks []BlockDisk) (direct map[string]DiskHealth, physical []DiskHealth, unreadable []string) {
	direct = map[string]DiskHealth{}
	var behind []string
	for _, d := range disks {
		if h := smartRead(ctx, r, d.Name, "/dev/"+d.Name); h != nil {
			direct[d.Name] = *h
		} else {
			behind = append(behind, d.Name)
		}
	}
	if len(behind) == 0 {
		return direct, nil, nil
	}
	seen := map[string]bool{}
	for n := range MaxMegaraid {
		dev := "megaraid," + strconv.Itoa(n)
		h := smartRead(ctx, r, dev, "-d", dev, "/dev/"+behind[0])
		if h == nil || (h.Serial != "" && seen[h.Serial]) {
			continue
		}
		seen[h.Serial] = true
		physical = append(physical, *h)
	}
	if len(physical) == 0 {
		unreadable = behind
	}
	return direct, physical, unreadable
}

// smartRead runs `smartctl -j -a <args>`. It counts as read only when the
// command line and the device were usable (exit status bits 0 and 1 clear)
// and the output carries smart_status: a controller's virtual disk answers
// with the controller's identity only (07 §2.5).
func smartRead(ctx context.Context, r Runner, device string, args ...string) *DiskHealth {
	out, err := r.Run(ctx, nil, "smartctl", append([]string{"-j", "-a"}, args...)...)
	if err != nil && (ExitCode(err) < 0 || ExitCode(err)&0x3 != 0) {
		return nil
	}
	var v map[string]any
	if json.Unmarshal(out, &v) != nil {
		return nil
	}
	if _, ok := v["smart_status"].(map[string]any); !ok {
		return nil
	}
	keep := map[string]any{}
	for _, k := range []string{"model_name", "serial_number", "smart_status", "nvme_smart_health_information_log",
		"scsi_percentage_used_endurance_indicator"} {
		if x, ok := v[k]; ok {
			keep[k] = x
		}
	}
	if a := ataWearAttribute(v); a != nil {
		keep["ata_smart_attributes"] = map[string]any{"table": []any{a}}
	}
	model, _ := v["model_name"].(string)
	serial, _ := v["serial_number"].(string)
	return &DiskHealth{Device: device, Model: model, Serial: serial, Raw: keep}
}

// ataWearAttribute is the Media_Wearout_Indicator row of the ATA
// attribute table, or nil.
func ataWearAttribute(v map[string]any) map[string]any {
	attrs, _ := v["ata_smart_attributes"].(map[string]any)
	table, _ := attrs["table"].([]any)
	for _, row := range table {
		if m, ok := row.(map[string]any); ok && m["name"] == "Media_Wearout_Indicator" {
			return m
		}
	}
	return nil
}

// HealthSummary reduces kept smartctl output to "ok", "failing" or
// "unknown", and the wear percentage where the disk reports it: NVMe
// percentage_used, the SCSI endurance indicator, or for SATA 100 minus the
// normalized Media_Wearout_Indicator (04 §4.7).
func HealthSummary(s map[string]any) (string, *int) {
	if s == nil {
		return "unknown", nil
	}
	state := "unknown"
	if st, ok := s["smart_status"].(map[string]any); ok {
		if p, ok := st["passed"].(bool); ok {
			state = map[bool]string{true: "ok", false: "failing"}[p]
		}
	}
	var wear *int
	set := func(w int) { w = max(0, min(100, w)); wear = &w }
	if l, ok := s["nvme_smart_health_information_log"].(map[string]any); ok {
		if p, ok := l["percentage_used"].(float64); ok {
			set(int(p))
		}
	}
	if p, ok := s["scsi_percentage_used_endurance_indicator"].(float64); ok {
		set(int(p))
	}
	if a := ataWearAttribute(s); a != nil {
		if v, ok := a["value"].(float64); ok {
			set(100 - int(v))
		}
	}
	return state, wear
}

func toInt(v any) int64 {
	switch t := v.(type) {
	case float64:
		return int64(t)
	case string:
		n, _ := strconv.ParseInt(t, 10, 64)
		return n
	}
	return 0
}
