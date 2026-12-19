package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"claudam/internal/guest/apapi"
)

// ---------- files ----------

// writeFile writes atomically (temporary file, fsync, rename). uid and gid
// of -1 leave the owner as created (root, since claudam-ap runs as root).
func (e *env) writeFile(path string, b []byte, mode fs.FileMode, uid, gid int) error {
	if err := mkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".claudam-ap-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := f.Chmod(mode); err != nil {
		f.Close()
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if uid >= 0 || gid >= 0 {
		if err := e.chown(f.Name(), uid, gid); err != nil {
			return err
		}
	}
	return os.Rename(f.Name(), path)
}

// mkdirAll makes dir and its missing parents with modes set explicitly,
// never through the umask (04 §14.8): under the Guest Agent claudam-ap inherits
// qemu-ga's umask, and a 0700 /etc/claudam-ap/keys keeps sshd, reading a
// tenant's keys as that account, from finding them. Missing parents get
// 0755, dir itself mode; directories that exist are left as they are.
func mkdirAll(dir string, mode fs.FileMode) error {
	fi, err := os.Stat(dir)
	if err == nil {
		if !fi.IsDir() {
			return &fs.PathError{Op: "mkdir", Path: dir, Err: syscall.ENOTDIR}
		}
		return nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if parent := filepath.Dir(dir); parent != dir {
		if err := mkdirAll(parent, 0o755); err != nil {
			return err
		}
	}
	if err := os.Mkdir(dir, mode); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return nil
		}
		return err
	}
	return os.Chmod(dir, mode)
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// fileHash is the SHA-256 of a file's content, "" when it cannot be read.
func fileHash(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return sha256Hex(b)
}

// sameFile reports whether path holds exactly b with the given mode.
func sameFile(path string, b []byte, mode fs.FileMode) bool {
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != mode {
		return false
	}
	cur, err := os.ReadFile(path)
	return err == nil && string(cur) == string(b)
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// statOwner returns a file's uid and gid.
func statOwner(path string) (int, int, bool) {
	fi, err := os.Lstat(path)
	if err != nil {
		return 0, 0, false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, false
	}
	return int(st.Uid), int(st.Gid), true
}

// ---------- users ----------

type passwdEntry struct {
	name        string
	uid, gid    int
	home, shell string
}

// readPasswd parses /etc/passwd.
func readPasswd(e *env) map[string]passwdEntry {
	m := map[string]passwdEntry{}
	b, err := os.ReadFile(e.abs(FilePasswd))
	if err != nil {
		return m
	}
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Split(l, ":")
		if len(f) != 7 {
			continue
		}
		uid, err1 := strconv.Atoi(f[2])
		gid, err2 := strconv.Atoi(f[3])
		if err1 != nil || err2 != nil {
			continue
		}
		m[f[0]] = passwdEntry{name: f[0], uid: uid, gid: gid, home: f[5], shell: f[6]}
	}
	return m
}

// groupGID is the gid of a group in /etc/group.
func groupGID(e *env, name string) (int, bool) {
	b, err := os.ReadFile(e.abs(FileGroup))
	if err != nil {
		return 0, false
	}
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Split(l, ":")
		if len(f) == 4 && f[0] == name {
			gid, err := strconv.Atoi(f[2])
			return gid, err == nil
		}
	}
	return 0, false
}

// tenantUsers are the system accounts whose primary group is claudamtenant:
// the only accounts claudam-ap ever creates, changes or removes.
func tenantUsers(e *env) map[string]passwdEntry {
	m := map[string]passwdEntry{}
	gid, ok := groupGID(e, TenantGroup)
	if !ok {
		return m
	}
	for n, p := range readPasswd(e) {
		if p.gid == gid {
			m[n] = p
		}
	}
	return m
}

// shadowField is the password field of name in /etc/shadow.
func shadowField(e *env, name string) (string, bool) {
	b, err := os.ReadFile(e.abs(FileShadow))
	if err != nil {
		return "", false
	}
	for _, l := range strings.Split(string(b), "\n") {
		if n, rest, ok := strings.Cut(l, ":"); ok && n == name {
			pw, _, _ := strings.Cut(rest, ":")
			return pw, true
		}
	}
	return "", false
}

// setShadowStar sets name's password field to "*" (04 §14.8: adduser -D
// writes "!", which sshd without PAM treats as locked, 07 §6.5 A2). The
// file keeps its mode and owner.
func setShadowStar(e *env, name string) error {
	path := e.abs(FileShadow)
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := strings.Split(string(b), "\n")
	found := false
	for i, l := range lines {
		n, rest, ok := strings.Cut(l, ":")
		if !ok || n != name {
			continue
		}
		_, tail, _ := strings.Cut(rest, ":")
		lines[i] = n + ":*:" + tail
		found = true
	}
	if !found {
		return errors.New("no shadow entry")
	}
	uid, gid, ok := e.owner(path)
	if !ok {
		uid, gid = -1, -1
	}
	return e.writeFile(path, []byte(strings.Join(lines, "\n")), fi.Mode().Perm(), uid, gid)
}

// ---------- processes and sockets ----------

type proc struct {
	pid  int
	uid  int // real uid
	comm string
}

// procs lists the live processes in /proc. A zombie is left out (04
// §14.8): it has ended and holds no connection; on the access point
// busybox init reaps the ones it inherits only once a second (07 §6.5).
func procs(e *env) []proc {
	var ps []proc
	dirs, err := os.ReadDir(e.abs("/proc"))
	if err != nil {
		return nil
	}
	for _, d := range dirs {
		pid, err := strconv.Atoi(d.Name())
		if err != nil {
			continue
		}
		dir := filepath.Join(e.abs("/proc"), d.Name())
		comm, err := os.ReadFile(filepath.Join(dir, "comm"))
		if err != nil {
			continue
		}
		st, err := os.ReadFile(filepath.Join(dir, "status"))
		if err != nil {
			continue
		}
		uid, zombie := -1, false
		for _, l := range strings.Split(string(st), "\n") {
			if rest, ok := strings.CutPrefix(l, "State:"); ok {
				// Z: ended, waiting for its parent to reap it; X: gone.
				if f := strings.Fields(rest); len(f) > 0 && (f[0] == "Z" || f[0] == "X") {
					zombie = true
				}
			}
			if rest, ok := strings.CutPrefix(l, "Uid:"); ok {
				if f := strings.Fields(rest); len(f) > 0 {
					uid, _ = strconv.Atoi(f[0])
				}
			}
		}
		if uid < 0 || zombie {
			continue
		}
		ps = append(ps, proc{pid: pid, uid: uid, comm: strings.TrimSpace(string(comm))})
	}
	return ps
}

// socketsOf returns the socket inodes a process holds open.
func socketsOf(e *env, pid int) map[string]bool {
	own := map[string]bool{}
	dir := filepath.Join(e.abs("/proc"), strconv.Itoa(pid), "fd")
	fds, err := os.ReadDir(dir)
	if err != nil {
		return own
	}
	for _, fd := range fds {
		l, err := os.Readlink(filepath.Join(dir, fd.Name()))
		if inode, ok := strings.CutPrefix(l, "socket:["); err == nil && ok {
			own[strings.TrimSuffix(inode, "]")] = true
		}
	}
	return own
}

// tcpListeners maps "addr:port" of every listening TCP socket in
// /proc/net/tcp to its inode.
func tcpListeners(e *env) map[string]string {
	m := map[string]string{}
	f, err := os.Open(e.abs("/proc/net/tcp"))
	if err != nil {
		return m
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fl := strings.Fields(sc.Text())
		if len(fl) < 10 || fl[0] == "sl" || fl[3] != "0A" {
			continue
		}
		ipHex, portHex, ok := strings.Cut(fl[1], ":")
		if !ok || len(ipHex) != 8 {
			continue
		}
		v, err1 := strconv.ParseUint(ipHex, 16, 32)
		port, err2 := strconv.ParseUint(portHex, 16, 16)
		if err1 != nil || err2 != nil {
			continue
		}
		// The address is in host byte order; the access point is x86-64.
		ip := netip.AddrFrom4([4]byte{byte(v), byte(v >> 8), byte(v >> 16), byte(v >> 24)})
		m[netip.AddrPortFrom(ip, uint16(port)).String()] = fl[9]
	}
	return m
}

// pidFromFile reads a pid file; 0 when there is none.
func pidFromFile(path string) int {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid < 1 {
		return 0
	}
	return pid
}

// listening reports whether the process in pidFile holds the listening
// socket on listen ("addr:port"): another program on the same port does
// not count (04 §14.8).
func listening(e *env, listeners map[string]string, pidFile, listen string) bool {
	inode, ok := listeners[listen]
	if !ok {
		return false
	}
	pid := pidFromFile(e.abs(pidFile))
	if pid == 0 {
		return false
	}
	return socketsOf(e, pid)[inode]
}

// ---------- groups ----------

// groupFiles are the paths of one group's files (04 §14.8).
type groupFiles struct {
	conf, confD, initD, runlevel, pid, hostKey, keys, known, relay, record, home, platform string
}

func filesOf(id string) groupFiles {
	return groupFiles{
		conf:     filepath.Join(DirSSHD, id+".conf"),
		confD:    filepath.Join(DirConfD, "sshd."+id),
		initD:    filepath.Join(DirInitD, "sshd."+id),
		runlevel: filepath.Join(DirRunlevel, "sshd."+id),
		pid:      filepath.Join(DirRun, "sshd."+id+".pid"),
		hostKey:  filepath.Join(DirHostKeys, id),
		keys:     filepath.Join(DirKeys, id),
		known:    filepath.Join(DirKnown, id),
		relay:    filepath.Join(DirRelay, id),
		record:   filepath.Join(DirAccounts, id+".json"),
		home:     filepath.Join(DirHome, id),
		platform: filepath.Join(DirHome, id, "platform"),
	}
}

func service(id string) string { return "sshd." + id }

// groupConf is one group's sshd configuration (04 §14.8). claudam-ap apply uses
// the same shape, with a throwaway key, to check common.conf.
func groupConf(include, listen, hostKey, user, pidFile string) []byte {
	return apapi.SSHDGroupConf(include, listen, hostKey, user, pidFile)
}

// confD is the OpenRC conf.d file of one group's sshd (04 §14.8; 07 §6.5 B1).
func confD(id string) []byte {
	return fmt.Appendf(nil, "cfgfile=%q\nsshd_disable_keygen=\"yes\"\nrc_need=\"networking\"\n", filepath.Join(DirSSHD, id+".conf"))
}
