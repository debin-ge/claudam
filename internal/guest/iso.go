package guest

import (
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strings"

	diskfs "github.com/diskfs/go-diskfs"
	"github.com/diskfs/go-diskfs/disk"
	"github.com/diskfs/go-diskfs/filesystem"
	"github.com/diskfs/go-diskfs/filesystem/iso9660"
)

// ISOFile is one file on the configuration ISO.
type ISOFile struct {
	Path string // relative, "/"-separated
	Data []byte
}

// ISOLabel is the NoCloud volume label both Alpine's tiny-cloud and
// Ubuntu's cloud-init look for (04 §8.3).
const ISOLabel = "cidata"

// BuildISO writes an ISO 9660 image with Rock Ridge and Joliet, labelled
// cidata, in pure Go (go-diskfs; 04 §8.3: no host commands). workDir
// holds the temporary files and must be on a local filesystem.
func BuildISO(workDir string, files []ISOFile) ([]byte, error) {
	dir, err := os.MkdirTemp(workDir, "iso-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	var total int64
	for _, f := range files {
		if f.Path == "" || strings.HasPrefix(f.Path, "/") || strings.Contains(f.Path, "..") {
			return nil, fmt.Errorf("bad ISO path %q", f.Path)
		}
		total += int64(len(f.Data))
	}
	if err := os.Mkdir(filepath.Join(dir, "work"), 0o700); err != nil {
		return nil, err
	}
	img := filepath.Join(dir, "out.iso")
	size := ((total+int64(len(files))*8192+4<<20)/2048 + 1) * 2048
	d, err := diskfs.Create(img, size, diskfs.SectorSizeDefault)
	if err != nil {
		return nil, err
	}
	d.LogicalBlocksize = 2048
	fsys, err := d.CreateFilesystem(disk.FilesystemSpec{Partition: 0, FSType: filesystem.TypeISO9660, VolumeLabel: ISOLabel, WorkDir: filepath.Join(dir, "work")})
	if err != nil {
		d.Close()
		return nil, err
	}
	sorted := append([]ISOFile(nil), files...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Path < sorted[j].Path })
	for _, f := range sorted {
		if p := filepath.Dir(f.Path); p != "." {
			if err := fsys.Mkdir("/" + p); err != nil {
				d.Close()
				return nil, err
			}
		}
		w, err := fsys.OpenFile("/"+f.Path, os.O_CREATE|os.O_RDWR)
		if err != nil {
			d.Close()
			return nil, err
		}
		if _, err := w.Write(f.Data); err != nil {
			d.Close()
			return nil, err
		}
		if err := w.Close(); err != nil {
			d.Close()
			return nil, err
		}
	}
	iso, ok := fsys.(*iso9660.FileSystem)
	if !ok {
		d.Close()
		return nil, fmt.Errorf("not an iso9660 filesystem")
	}
	if err := iso.Finalize(iso9660.FinalizeOptions{RockRidge: true, Joliet: true, VolumeIdentifier: ISOLabel}); err != nil {
		d.Close()
		return nil, err
	}
	if err := d.Close(); err != nil {
		return nil, err
	}
	return os.ReadFile(img)
}

// splitCIDR returns the address and dotted netmask of an IPv4 CIDR.
func splitCIDR(cidr string) (string, string, error) {
	p, err := netip.ParsePrefix(cidr)
	if err != nil || !p.Addr().Is4() {
		return "", "", fmt.Errorf("bad address %q", cidr)
	}
	m := ^uint32(0) << (32 - p.Bits())
	return p.Addr().String(), fmt.Sprintf("%d.%d.%d.%d", m>>24, (m>>16)&0xff, (m>>8)&0xff, m&0xff), nil
}
