package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"claudam/internal/agent/config"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
)

// Data disk checks (04 §12.5). The declared name under /dev/disk/by-id/ is
// resolved to a whole-disk device; size, system-disk and blankness are
// verified before PVE is asked to format it.

// ResolvedDisk is a declared data disk found on the host.
type ResolvedDisk struct {
	Dev       string // /dev/sdb
	SizeBytes int64
}

// ResolveDataDisk finds the device behind a by-id name and checks its
// identity (not blankness). Reasons: DiskNotFound, DiskSizeMismatch,
// DiskIsSystemDisk.
func (s *Settings) ResolveDataDisk(ctx context.Context, d resources.DataDiskSpec) (ResolvedDisk, error) {
	link := s.Paths.Abs("/dev/disk/by-id/" + d.DeviceByID)
	t, err := os.Readlink(link)
	if err != nil {
		return ResolvedDisk{}, reconcile.Blocked("DiskNotFound", "/dev/disk/by-id/%s does not exist", d.DeviceByID)
	}
	name := filepath.Base(t)
	disks, err := ListDisks(ctx, s.Run, s.Paths)
	if err != nil {
		return ResolvedDisk{}, err
	}
	var disk *BlockDisk
	for i := range disks {
		if disks[i].Name == name {
			disk = &disks[i]
		}
	}
	if disk == nil {
		return ResolvedDisk{}, reconcile.Blocked("DiskNotFound", "%s resolves to %s, which is not a whole disk", d.DeviceByID, name)
	}
	diff := disk.SizeBytes - d.SizeBytes
	if diff < 0 {
		diff = -diff
	}
	if diff*100 > d.SizeBytes {
		return ResolvedDisk{}, reconcile.Blocked("DiskSizeMismatch", "%s is %d bytes, declared %d", d.DeviceByID, disk.SizeBytes, d.SizeBytes)
	}
	dev := "/dev/" + name
	if disk.System {
		return ResolvedDisk{}, reconcile.Blocked("DiskIsSystemDisk", "%s holds a system mount", d.DeviceByID)
	}
	pvs, err := s.run(ctx, "pvs", "--noheadings", "-o", "pv_name")
	if err != nil {
		return ResolvedDisk{}, fmt.Errorf("pvs: %s", errText(err))
	}
	for _, pv := range strings.Fields(pvs) {
		if pv == dev || strings.HasPrefix(pv, dev) && isPartitionOf(strings.TrimPrefix(pv, dev)) {
			return ResolvedDisk{}, reconcile.Blocked("DiskIsSystemDisk", "%s is an LVM physical volume (%s)", d.DeviceByID, pv)
		}
	}
	return ResolvedDisk{Dev: dev, SizeBytes: disk.SizeBytes}, nil
}

func isPartitionOf(suffix string) bool {
	suffix = strings.TrimPrefix(suffix, "p")
	if suffix == "" {
		return false
	}
	for _, c := range suffix {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// CheckBlank verifies the disk has no partitions, no partition table, no
// filesystem signature and PVE does not list it as used. pveUsed is the
// "used" column of GET /nodes/{node}/disks/list for the device.
func (s *Settings) CheckBlank(ctx context.Context, dev, pveUsed string) error {
	disks, err := ListDisks(ctx, s.Run, s.Paths)
	if err != nil {
		return err
	}
	for _, d := range disks {
		if "/dev/"+d.Name != dev {
			continue
		}
		if len(d.Partitions) > 0 || len(d.FSTypes) > 0 {
			return reconcile.Blocked("DiskNotBlank", "%s has partitions or a filesystem", dev)
		}
	}
	out, err := s.run(ctx, "wipefs", "-n", dev)
	if err != nil {
		return fmt.Errorf("wipefs: %s", errText(err))
	}
	if strings.TrimSpace(out) != "" {
		return reconcile.Blocked("DiskNotBlank", "%s carries signatures: %s", dev, firstLine(out))
	}
	if pveUsed != "" {
		return reconcile.Blocked("DiskNotBlank", "PVE lists %s as used (%s)", dev, pveUsed)
	}
	return nil
}

// MountedDisk returns the whole disk (/dev/sdb) whose partition is mounted
// at mountpoint, or "" when nothing is mounted there.
func (s *Settings) MountedDisk(ctx context.Context, mountpoint string) (string, error) {
	out, err := s.run(ctx, "findmnt", "-J", "-n", "-o", "SOURCE", "--mountpoint", mountpoint)
	if err != nil {
		var ee *ExitError
		if ok := asExit(err, &ee); ok && ee.Code == 1 {
			return "", nil // nothing mounted
		}
		return "", fmt.Errorf("findmnt: %s", errText(err))
	}
	var v struct {
		Filesystems []struct {
			Source string `json:"source"`
		} `json:"filesystems"`
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil || len(v.Filesystems) == 0 {
		return "", fmt.Errorf("findmnt: unexpected output")
	}
	src := v.Filesystems[0].Source
	pk, err := s.run(ctx, "lsblk", "-n", "-o", "PKNAME", src)
	if err != nil {
		return "", fmt.Errorf("lsblk: %s", errText(err))
	}
	parent := strings.TrimSpace(pk)
	if parent == "" {
		return src, nil
	}
	return "/dev/" + parent, nil
}

func asExit(err error, target **ExitError) bool { return errors.As(err, target) }

func firstLine(s string) string {
	l, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return l
}

// SystemDiskIDs returns the /dev/disk/by-id names of every whole disk that
// holds a system mount or an LVM physical volume (invariant 7).
func SystemDiskIDs(ctx context.Context, run Runner, p config.Paths) ([]string, error) {
	disks, err := ListDisks(ctx, run, p)
	if err != nil {
		return nil, err
	}
	out, err := run.Run(ctx, nil, "pvs", "--noheadings", "-o", "pv_name")
	if err != nil {
		return nil, fmt.Errorf("pvs: %s", errText(err))
	}
	pvs := strings.Fields(string(out))
	var ids []string
	for _, d := range disks {
		sys := d.System
		dev := "/dev/" + d.Name
		for _, pv := range pvs {
			if pv == dev || strings.HasPrefix(pv, dev) && isPartitionOf(strings.TrimPrefix(pv, dev)) {
				sys = true
			}
		}
		if sys {
			ids = append(ids, d.ByID...)
		}
	}
	return ids, nil
}
