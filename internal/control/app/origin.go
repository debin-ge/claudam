package app

import (
	"fmt"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
)

// systemd owns the parent directory (0711, writable by control only).
// Its UMask=0077 keeps the socket private until its group has been set.
func listenOrigin(path string) (net.Listener, error) {
	group, err := user.LookupGroup("claudam-web")
	if err != nil {
		return nil, err
	}
	gid, err := strconv.Atoi(group.Gid)
	if err != nil {
		return nil, err
	}
	if fi, err := os.Lstat(path); err == nil && fi.Mode()&os.ModeSocket != 0 {
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err = os.Chown(path, -1, gid); err == nil {
		err = os.Chmod(path, 0660)
	}
	if err != nil {
		ln.Close()
		return nil, fmt.Errorf("origin socket: %w", err)
	}
	return ln, nil
}

// Only the public CA is exported, not the signing key. The directory is
// owned by control and UMask=0077 requires an explicit chmod.
func writeOriginRoot(path string, cert []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".ca-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(cert)
	if err == nil {
		err = f.Chmod(0644)
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
