package guest

import (
	"io/fs"
	"strings"
	"testing"
)

// Every embedded gateway file is installed, and chronyd runs with seccomp
// level 2: Alpine's init script forces level 1, which kills chronyd when it
// reads /dev/ptp0 (07 §2.1, R6).
func TestGatewayFiles(t *testing.T) {
	files, err := GatewayFiles([]byte("claudam-gw"))
	if err != nil {
		t.Fatal(err)
	}
	byDest := map[string]string{}
	byName := map[string]bool{}
	for _, f := range files {
		byDest[f.Dest], byName[f.Name] = string(f.Data), true
	}
	embedded, err := fs.Glob(gatewayFS, "files/gateway/*")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range embedded {
		if n := strings.TrimPrefix(p, "files/gateway/"); !byName[n] {
			t.Errorf("%s is embedded but not installed", n)
		}
	}
	confd, ok := byDest["/etc/conf.d/chronyd"]
	if !ok {
		t.Fatal("no /etc/conf.d/chronyd")
	}
	var args []string
	for _, l := range strings.Split(confd, "\n") {
		if strings.HasPrefix(l, "command_args=") {
			args = append(args, l)
		}
	}
	if len(args) != 1 || args[0] != `command_args="-F 2"` {
		t.Fatalf("chronyd arguments %q", args)
	}
	if !strings.Contains(byDest["/etc/chrony/chrony.conf"], "refclock PHC /dev/ptp0") || !strings.Contains(byDest["/etc/modules"], "ptp_kvm") {
		t.Fatal("chrony no longer reads the KVM PTP clock")
	}
}

// The connection table of 04 §6.1 is set at boot and again right before
// sing-box starts (the module may not be loaded when sysctl runs); the two
// places hold the same values.
func TestGatewayConntrack(t *testing.T) {
	conf, err := gatewayFS.ReadFile("files/gateway/91-claudam-gw-conntrack.conf")
	if err != nil {
		t.Fatal(err)
	}
	initd, err := gatewayFS.ReadFile("files/gateway/sing-box.initd")
	if err != nil {
		t.Fatal(err)
	}
	set := map[string]bool{}
	for _, l := range strings.Split(strings.TrimSpace(string(conf)), "\n") {
		k, v, _ := strings.Cut(l, " = ")
		set[k+"="+v] = true
		if !strings.Contains(string(initd), k+"="+v) {
			t.Errorf("sing-box.initd does not set %s=%s", k, v)
		}
	}
	for _, want := range []string{"net.netfilter.nf_conntrack_max=65536", "net.netfilter.nf_conntrack_buckets=16384",
		"net.netfilter.nf_conntrack_tcp_timeout_time_wait=30", "net.ipv4.tcp_max_syn_backlog=1024"} {
		if !set[want] {
			t.Errorf("%s is not set", want)
		}
	}
}
