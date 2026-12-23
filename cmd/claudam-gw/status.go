package main

import (
	"bufio"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"claudam/internal/guest/gwapi"
	"claudam/internal/version"
)

// status is `claudam-gw status` (04 §6.3): read-only, quick.
func status(ctx context.Context, e *env) (gwapi.StatusOutput, error) {
	out := gwapi.StatusOutput{Schema: gwapi.Schema, Services: map[string]string{}, Listeners: map[string]bool{}}
	if rec, ok := readApplied(e); ok {
		d := rec.ConfigDigest
		out.ConfigDigest = &d
		out.SecretVersion = rec.SecretVersion
		out.AppliedAt = rec.AppliedAt
		out.FilesIntact = rec.FilesDigest == filesDigest(e)
	}
	for _, s := range []string{"sing-box", "nftables", "chronyd"} {
		out.Services[s] = serviceState(ctx, e, s)
	}
	out.Listeners = listeners(e)
	out.Conntrack.Count = readInt(e, "/proc/sys/net/netfilter/nf_conntrack_count")
	out.Conntrack.Max = readInt(e, "/proc/sys/net/netfilter/nf_conntrack_max")
	out.MemAvailableKB = memAvailable(e)
	if b, err := os.ReadFile(e.abs("/proc/uptime")); err == nil {
		if f := strings.Fields(string(b)); len(f) > 0 {
			v, _ := strconv.ParseFloat(f[0], 64)
			out.UptimeSeconds = int64(v)
		}
	}
	out.Versions = gwapi.Versions{GW: version.Version, Recipe: gwapi.RecipeVersion, SingBox: singBoxVersion(ctx, e)}
	if b, err := os.ReadFile(e.abs(FileAlpine)); err == nil {
		out.Versions.Alpine = strings.TrimSpace(string(b))
	}
	return out, nil
}

// listeners reports the ports of 04 §6.3: TCP 7890, 1080 and the relay
// port listening; UDP 7891 and 5353 bound (5353 also on TCP); and TCP 7892
// when the configuration in place has the service inbound. A
// port counts only when a sing-box process holds the socket: another
// program on the same port does not (04 §6.2, §6.8).
func listeners(e *env) map[string]bool {
	own := singBoxSockets(e)
	tcp := procPorts(e, "/proc/net/tcp", true, own)
	udp := procPorts(e, "/proc/net/udp", false, own)
	l := map[string]bool{
		strconv.Itoa(gwapi.PortTCPRedirect): tcp[gwapi.PortTCPRedirect],
		strconv.Itoa(gwapi.PortUDPTproxy):   udp[gwapi.PortUDPTproxy],
		strconv.Itoa(gwapi.PortDNS):         tcp[gwapi.PortDNS] && udp[gwapi.PortDNS],
		strconv.Itoa(gwapi.PortSelf):        tcp[gwapi.PortSelf],
	}
	if c, err := readSingBox(e); err == nil {
		for _, in := range c.Inbounds {
			if (in.Tag == tagRelay || in.Tag == tagService) && in.ListenPort > 0 {
				l[strconv.Itoa(in.ListenPort)] = tcp[in.ListenPort]
			}
		}
	}
	return l
}

// singBoxSockets returns the socket inodes open in sing-box processes
// (/proc/<pid>/comm is "sing-box"; /proc/<pid>/fd/* -> "socket:[N]").
func singBoxSockets(e *env) map[string]bool {
	own := map[string]bool{}
	dirs, err := os.ReadDir(e.abs("/proc"))
	if err != nil {
		return own
	}
	for _, d := range dirs {
		if _, err := strconv.Atoi(d.Name()); err != nil {
			continue
		}
		pdir := filepath.Join(e.abs("/proc"), d.Name())
		comm, err := os.ReadFile(filepath.Join(pdir, "comm"))
		if err != nil || strings.TrimSpace(string(comm)) != "sing-box" {
			continue
		}
		fds, err := os.ReadDir(filepath.Join(pdir, "fd"))
		if err != nil {
			continue
		}
		for _, fd := range fds {
			l, err := os.Readlink(filepath.Join(pdir, "fd", fd.Name()))
			if inode, ok := strings.CutPrefix(l, "socket:["); err == nil && ok {
				own[strings.TrimSuffix(inode, "]")] = true
			}
		}
	}
	return own
}

// procPorts parses /proc/net/{tcp,udp}: local ports in LISTEN state (TCP,
// st 0A) or bound (UDP, st 07) whose socket inode is in own.
func procPorts(e *env, path string, tcp bool, own map[string]bool) map[int]bool {
	ports := map[int]bool{}
	f, err := os.Open(e.abs(path))
	if err != nil {
		return ports
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fl := strings.Fields(sc.Text())
		if len(fl) < 4 || fl[0] == "sl" {
			continue
		}
		_, portHex, ok := strings.Cut(fl[1], ":")
		if !ok {
			continue
		}
		port, err := strconv.ParseInt(portHex, 16, 32)
		if err != nil {
			continue
		}
		if len(fl) < 10 || !own[fl[9]] {
			continue
		}
		if (tcp && fl[3] == "0A") || (!tcp && fl[3] == "07") {
			ports[int(port)] = true
		}
	}
	return ports
}

func readInt(e *env, path string) int64 {
	b, err := os.ReadFile(e.abs(path))
	if err != nil {
		return 0
	}
	v, _ := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	return v
}

func memAvailable(e *env) int64 {
	b, err := os.ReadFile(e.abs("/proc/meminfo"))
	if err != nil {
		return 0
	}
	for _, l := range strings.Split(string(b), "\n") {
		if rest, ok := strings.CutPrefix(l, "MemAvailable:"); ok {
			f := strings.Fields(rest)
			if len(f) > 0 {
				v, _ := strconv.ParseInt(f[0], 10, 64)
				return v
			}
		}
	}
	return 0
}

// singBoxVersion reads "sing-box version 1.14.8" from `sing-box version`.
func singBoxVersion(ctx context.Context, e *env) string {
	out, code, err := e.run(ctx, SingBoxBin, "version")
	if err != nil || code != 0 {
		return ""
	}
	first, _, _ := strings.Cut(out, "\n")
	f := strings.Fields(first)
	if len(f) >= 3 && f[1] == "version" {
		return f[2]
	}
	return ""
}
