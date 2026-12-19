package guest

import (
	"fmt"
	"net"
	"os/exec"
	"strings"
	"sync"
	"testing"
)

// The probe's private-target check judges by what happens after the
// handshake (04 §7.3): the gateway completes every handshake and then
// closes connections to private targets, so a close or reset without data
// is "blocked", while data or silence is "reachable". R6 met the old
// connect-only check reporting every private target as reachable.
func TestProbeReachable(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
	probe, err := WorkProbe(WorkProbeParams{ExpectIP: "1.2.3.161", GwoutGW: "10.200.1.1", PlatGW: "10.221.1.1", RelayPort: 2222})
	if err != nil {
		t.Fatal(err)
	}
	src := string(probe)
	start, end := strings.Index(src, "<<'PY'\n"), strings.Index(src, "# --- checks ---")
	if start < 0 || end < start {
		t.Fatal("probe helpers not found")
	}
	helpers := src[start+7 : end]

	var mu sync.Mutex
	var held []net.Conn
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		for _, c := range held {
			c.Close()
		}
	})
	serve := func(handle func(net.Conn)) int {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				handle(c)
			}
		}()
		return l.Addr().(*net.TCPAddr).Port
	}
	hold := func(c net.Conn) { mu.Lock(); held = append(held, c); mu.Unlock() }

	closePort := serve(func(c net.Conn) { c.Close() })
	resetPort := serve(func(c net.Conn) { c.(*net.TCPConn).SetLinger(0); c.Close() })
	bannerPort := serve(func(c net.Conn) { fmt.Fprint(c, "SSH-2.0-OpenSSH_9.6\r\n"); hold(c) })
	silentPort := serve(hold)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	deadPort := l.Addr().(*net.TCPAddr).Port
	l.Close()

	cases := []struct {
		name string
		port int
		want bool
	}{
		{"closed after handshake", closePort, false},
		{"reset after handshake", resetPort, false},
		{"sends a banner", bannerPort, true},
		{"waits for the client", silentPort, true},
		{"nothing listening", deadPort, false},
	}
	for _, c := range cases {
		code := helpers + fmt.Sprintf("print(reachable('127.0.0.1', %d, wait=1))\n", c.port)
		out, err := exec.Command(py, "-I", "-c", code).CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", c.name, err, out)
		}
		if got := strings.TrimSpace(string(out)) == "True"; got != c.want {
			t.Errorf("%s: reachable printed %q, want %v", c.name, out, c.want)
		}
	}
}
