package main

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// fakeSys is a small Alpine for claudam-ap's tests: the files under a temporary
// root, and OpenRC, adduser, deluser, nft and sshd -t as a Runner. A
// started sshd.<id> is a process under /proc that holds a listening
// socket in /proc/net/tcp, as on the access point.
type fakeSys struct {
	t    *testing.T
	root string

	mu        sync.Mutex
	state     map[string]string // OpenRC state per service
	failStart map[string]bool   // the service crashes at once
	noListen  map[string]bool   // sshd starts but does not listen
	nftFail   bool
	sshdTFail bool
	nextPID   int
	nextUID   int
	listeners map[string]listener // "addr:port"
	owners    map[uint64][2]int   // inode -> uid, gid (chown without root)
	calls     []string
	killed    []int
	logs      []string
	// zombies have ended and wait for their parent: SIGKILL does nothing
	// and they stay in /proc (busybox init reaps once a second, 07 §6.5).
	zombies map[int]bool
	// immortal processes ignore SIGKILL (a delete that fails part-way).
	immortal map[int]bool
}

type listener struct {
	inode string
	pid   int
}

const (
	fakeMAC    = "BC:24:11:AA:BB:03"
	tenantGID  = 1500
	firstUID   = 2000
	testTenant = "aB3xQ9"
)

func newFake(t *testing.T) *fakeSys {
	t.Helper()
	f := &fakeSys{t: t, root: t.TempDir(), state: map[string]string{"networking": "started", "nftables": "started", "chronyd": "started"},
		failStart: map[string]bool{}, noListen: map[string]bool{}, nextPID: 100, nextUID: firstUID,
		listeners: map[string]listener{}, owners: map[uint64][2]int{}, zombies: map[int]bool{}, immortal: map[int]bool{}}
	f.write("/etc/passwd", "root:x:0:0:root:/root:/bin/sh\nsshd:x:22:22:sshd:/dev/null:/sbin/nologin\n", 0o644)
	f.write("/etc/group", "root:x:0:root\nsshd:x:22:\nclaudamtenant:x:"+strconv.Itoa(tenantGID)+":\n", 0o644)
	f.write("/etc/shadow", "root:*::0:::::\nsshd:!::0:::::\n", 0o640)
	f.write("/etc/alpine-release", "3.24.1\n", 0o644)
	f.write("/lib/apk/db/installed", "C:Q1x\nP:openssh-client-default\nV:10.2_p1-r0\n\nC:Q1y\nP:openssh-server\nV:10.2_p1-r0\nA:x86_64\n\n", 0o644)
	f.write("/etc/init.d/sshd", "#!/sbin/openrc-run\n", 0o755)
	f.write("/proc/meminfo", "MemTotal: 2000000 kB\nMemAvailable: 1730000 kB\n", 0o444)
	f.write("/proc/uptime", "86400.12 1000.00\n", 0o444)
	for _, d := range []string{"/etc/runlevels/default", "/etc/conf.d", "/run", "/home", "/proc/net"} {
		if err := os.MkdirAll(f.abs(d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f.writeTCP()
	return f
}

func (f *fakeSys) abs(p string) string { return filepath.Join(f.root, p) }

func (f *fakeSys) write(p, s string, mode os.FileMode) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(f.abs(p)), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(f.abs(p), []byte(s), mode); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fakeSys) read(p string) string {
	b, _ := os.ReadFile(f.abs(p))
	return string(b)
}

func inodeOf(path string) uint64 {
	fi, err := os.Lstat(path)
	if err != nil {
		return 0
	}
	return fi.Sys().(*syscall.Stat_t).Ino
}

func (f *fakeSys) chown(path string, uid, gid int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, err := os.Lstat(path); err != nil {
		return err
	}
	f.owners[inodeOf(path)] = [2]int{uid, gid}
	return nil
}

func (f *fakeSys) owner(path string) (int, int, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, err := os.Lstat(path); err != nil {
		return 0, 0, false
	}
	o, ok := f.owners[inodeOf(path)]
	if !ok {
		return 0, 0, true
	}
	return o[0], o[1], true
}

// addProc puts a process under /proc.
func (f *fakeSys) addProc(uid int, comm string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.addProcLocked(uid, comm)
}

func (f *fakeSys) addProcLocked(uid int, comm string) int {
	f.nextPID++
	pid := f.nextPID
	dir := f.abs("/proc/" + strconv.Itoa(pid))
	_ = os.MkdirAll(filepath.Join(dir, "fd"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "comm"), []byte(comm+"\n"), 0o444)
	_ = os.WriteFile(filepath.Join(dir, "status"), fmt.Appendf(nil, "Name:\t%s\nUid:\t%d\t%d\t%d\t%d\n", comm, uid, uid, uid, uid), 0o444)
	return pid
}

// addZombie puts a zombie of uid under /proc: State Z, Uid still there.
func (f *fakeSys) addZombie(uid int, comm string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	pid := f.addProcLocked(uid, comm)
	st := f.abs("/proc/" + strconv.Itoa(pid) + "/status")
	_ = os.Remove(st) // written read-only by addProcLocked
	_ = os.WriteFile(st,
		fmt.Appendf(nil, "Name:\t%s\nState:\tZ (zombie)\nUid:\t%d\t%d\t%d\t%d\n", comm, uid, uid, uid, uid), 0o444)
	f.zombies[pid] = true
	return pid
}

// listenAs makes a new process of comm hold a listening socket on listen.
func (f *fakeSys) listenAs(comm, listen string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	pid := f.addProcLocked(0, comm)
	inode := strconv.Itoa(pid * 10)
	_ = os.Symlink("socket:["+inode+"]", f.abs("/proc/"+strconv.Itoa(pid)+"/fd/3"))
	f.listeners[listen] = listener{inode: inode, pid: pid}
	f.writeTCP()
	return pid
}

func (f *fakeSys) kill(pid int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.killed = append(f.killed, pid)
	if f.zombies[pid] || f.immortal[pid] {
		return nil
	}
	f.removeProcLocked(pid)
	return nil
}

func (f *fakeSys) removeProcLocked(pid int) {
	_ = os.RemoveAll(f.abs("/proc/" + strconv.Itoa(pid)))
	for k, l := range f.listeners {
		if l.pid == pid {
			delete(f.listeners, k)
		}
	}
	f.writeTCP()
}

// writeTCP renders /proc/net/tcp from the listeners.
func (f *fakeSys) writeTCP() {
	var b strings.Builder
	b.WriteString("  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n")
	keys := make([]string, 0, len(f.listeners))
	for k := range f.listeners {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for i, k := range keys {
		ap := netip.MustParseAddrPort(k)
		a := ap.Addr().As4()
		local := fmt.Sprintf("%02X%02X%02X%02X:%04X", a[3], a[2], a[1], a[0], ap.Port())
		fmt.Fprintf(&b, "%4d: %s 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 %s 1 0000000000000000 100 0 0 10 0\n",
			i, local, f.listeners[k].inode)
	}
	_ = os.WriteFile(f.abs("/proc/net/tcp"), []byte(b.String()), 0o644)
}

// confValue reads a keyword's value from an sshd configuration.
func confValue(conf, key string) string {
	for _, l := range strings.Split(conf, "\n") {
		if v, ok := strings.CutPrefix(l, key+" "); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func (f *fakeSys) startLocked(svc string) (string, int) {
	f.stopLocked(svc)
	if f.failStart[svc] {
		f.state[svc] = "crashed"
		return " * ERROR: " + svc + " failed to start\n", 1
	}
	id, isSSHD := strings.CutPrefix(svc, "sshd.")
	if !isSSHD {
		f.state[svc] = "started"
		return "", 0
	}
	cd := f.read("/etc/conf.d/sshd." + id)
	cfg := ""
	for _, l := range strings.Split(cd, "\n") {
		if v, ok := strings.CutPrefix(l, "cfgfile="); ok {
			cfg, _ = strconv.Unquote(v)
		}
	}
	conf := f.read(cfg)
	listen, pidFile := confValue(conf, "ListenAddress"), confValue(conf, "PidFile")
	if cfg == "" || listen == "" || pidFile == "" || f.read(confValue(conf, "HostKey")) == "" {
		f.state[svc] = "crashed"
		return " * ERROR: bad configuration\n", 1
	}
	if _, taken := f.listeners[listen]; taken {
		// sshd cannot bind and exits; OpenRC notices on the next status.
		f.state[svc] = "crashed"
		return "", 0
	}
	pid := f.addProcLocked(0, "sshd")
	_ = os.WriteFile(f.abs(pidFile), []byte(strconv.Itoa(pid)+"\n"), 0o644)
	if !f.noListen[svc] {
		inode := strconv.Itoa(pid * 10)
		_ = os.Symlink("socket:["+inode+"]", f.abs("/proc/"+strconv.Itoa(pid)+"/fd/3"))
		f.listeners[listen] = listener{inode: inode, pid: pid}
		f.writeTCP()
	}
	f.state[svc] = "started"
	return "", 0
}

func (f *fakeSys) stopLocked(svc string) {
	if id, ok := strings.CutPrefix(svc, "sshd."); ok {
		pidFile := f.abs("/run/sshd." + id + ".pid")
		if pid := pidFromFile(pidFile); pid > 0 {
			f.removeProcLocked(pid)
		}
		_ = os.Remove(pidFile)
	}
	f.state[svc] = "stopped"
}

func (f *fakeSys) run(_ context.Context, name string, args ...string) (string, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, strings.TrimSpace(name+" "+strings.Join(args, " ")))
	switch name {
	case "rc-service":
		svc, action := args[0], args[1]
		switch action {
		case "status":
			st := f.state[svc]
			if st == "" {
				st = "stopped"
			}
			// A started sshd whose process is gone is "crashed" (OpenRC
			// checks the pid file).
			if id, ok := strings.CutPrefix(svc, "sshd."); ok && st == "started" {
				pid := pidFromFile(f.abs("/run/sshd." + id + ".pid"))
				if pid == 0 || !exists(f.abs("/proc/"+strconv.Itoa(pid))) {
					st = "crashed"
				}
			}
			code := 3
			if st == "started" {
				code = 0
			}
			return " * status: " + st + "\n", code, nil
		case "start", "restart":
			out, code := f.startLocked(svc)
			return out, code, nil
		case "stop":
			f.stopLocked(svc)
			return "", 0, nil
		}
	case "rc-update":
		link := f.abs("/etc/runlevels/default/" + args[1])
		switch args[0] {
		case "add":
			_ = os.Symlink("/etc/init.d/"+args[1], link)
		case "del":
			_ = os.Remove(link)
		}
		return "", 0, nil
	case "nft":
		if f.nftFail {
			return "Error: syntax error, unexpected junk\n", 1, nil
		}
		return "", 0, nil
	case SSHDBin:
		conf := f.read(strings.TrimPrefix(args[2], f.root))
		key := confValue(conf, "HostKey")
		inc := confValue(conf, "Include")
		has := func(p string) bool { return p != "" && (exists(p) || exists(f.abs(p))) }
		if f.sshdTFail || !has(key) || !has(inc) {
			return "sshd: cannot load host key " + key + "\n", 255, nil
		}
		return "", 0, nil
	case "adduser":
		id := args[len(args)-1]
		uid := f.nextUID
		f.nextUID++
		home := args[len(args)-2]
		f.appendLocked("/etc/passwd", fmt.Sprintf("%s:x:%d:%d:Linux User,,,:%s:/bin/sh\n", id, uid, tenantGID, home))
		f.appendLocked("/etc/shadow", id+":!:20000:0:99999:7:::\n")
		_ = os.MkdirAll(f.abs(home), 0o755)
		f.owners[inodeOf(f.abs(home))] = [2]int{uid, tenantGID}
		return "", 0, nil
	case "deluser":
		id := args[0]
		for _, p := range []string{"/etc/passwd", "/etc/shadow"} {
			var keep []string
			for _, l := range strings.Split(f.read(p), "\n") {
				if !strings.HasPrefix(l, id+":") {
					keep = append(keep, l)
				}
			}
			_ = os.WriteFile(f.abs(p), []byte(strings.Join(keep, "\n")), 0o644)
		}
		return "", 0, nil
	}
	return "unknown command", 127, nil
}

func (f *fakeSys) appendLocked(p, s string) {
	fh, err := os.OpenFile(f.abs(p), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		f.t.Fatal(err)
	}
	defer fh.Close()
	_, _ = fh.WriteString(s)
}

func (f *fakeSys) callsMatching(prefix string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakeSys) resetCalls() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = nil
}

func (f *fakeSys) env() (*env, *bytes.Buffer) {
	out := &bytes.Buffer{}
	mac, _ := net.ParseMAC(fakeMAC)
	e := &env{root: f.root, run: f.run,
		ifaces: func() ([]net.Interface, error) {
			return []net.Interface{{Name: "lo"}, {Name: "eth0", HardwareAddr: mac}}, nil
		},
		now: time.Now, settle: 0, upWait: 300 * time.Millisecond, upPoll: 10 * time.Millisecond,
		stdout: out, stderr: &bytes.Buffer{}, chown: f.chown, owner: f.owner, kill: f.kill,
		dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
			return nil, fmt.Errorf("dial %s: no route", addr)
		},
		checkTimeout: 2 * time.Second,
		getuid:       func() int { return 0 },
		lookupEnv:    func(string) (string, bool) { return "", false },
		exec:         func(string, []string, []string) error { return fmt.Errorf("no exec in tests") },
		syslog: func(msg string) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.logs = append(f.logs, msg)
		}}
	return e, out
}
