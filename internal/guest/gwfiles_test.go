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
