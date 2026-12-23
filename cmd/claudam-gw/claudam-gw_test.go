package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"claudam/internal/guest/gwapi"
	"claudam/test/socks5"
)

const secretPass = "pa55-S3cret-in-test"

// fakeSys stands in for the gateway's commands.
type fakeSys struct {
	mu        sync.Mutex
	calls     [][]string
	nftBad    bool
	checkBad  bool
	checkEcho bool // sing-box check echoes the config (with the password)
	failStart map[string]bool
	// noListen: sing-box exits at once and supervise-daemon respawns it,
	// so OpenRC says "started" but nothing listens (04 §6.8).
	noListen bool
	// serviceTaken: another program holds the service inbound's port.
	serviceTaken bool
	state        map[string]string
	arping       bool
	root         string
}

func (f *fakeSys) run(_ context.Context, name string, args ...string) (string, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, append([]string{name}, args...))
	switch name {
	case "nft":
		if f.nftBad {
			return "Error: syntax error", 1, nil
		}
		return "", 0, nil
	case SingBoxBin:
		if args[0] == "version" {
			return "sing-box version 1.14.8\n\nEnvironment: go1.24\n", 0, nil
		}
		if f.checkBad {
			out := "FATAL decode config"
			if f.checkEcho {
				var c singBoxConfig
				b, _ := os.ReadFile(args[2])
				_ = json.Unmarshal(b, &c)
				out += ": outbound exit: bad password " + c.Outbounds[0].Password
			}
			return out, 1, nil
		}
		return "", 0, nil
	case "rc-service":
		svc, verb := args[0], args[1]
		switch verb {
		case "restart":
			if f.failStart[svc] {
				f.state[svc] = "crashed"
				return " * ERROR: " + svc + " failed to start", 1, nil
			}
			f.state[svc] = "started"
			if svc == "sing-box" {
				relay, service := 0, 0
				if c, err := readSingBox(&env{root: f.root}); err == nil {
					for _, in := range c.Inbounds {
						switch in.Tag {
						case "mgmt-in":
							relay = in.ListenPort
						case "svc-in":
							service = in.ListenPort
						}
					}
				}
				missing := 0
				if f.serviceTaken {
					missing = service
				}
				writeSockets(f.root, relay, missing, !f.noListen, service)
			}
			return "", 0, nil
		case "stop":
			f.state[svc] = "stopped"
			if svc == "sing-box" {
				_ = os.RemoveAll(filepath.Join(f.root, "proc", singBoxPID))
			}
			return "", 0, nil
		case "status":
			st := f.state[svc]
			if st == "" {
				st = "stopped"
			}
			code := 3
			if st == "started" {
				code = 0
			}
			return " * status: " + st + "\n", code, nil
		}
	case "rc-update":
		_ = os.MkdirAll(filepath.Join(f.root, filepath.Dir(RunlevelLink)), 0o755)
		_ = os.WriteFile(filepath.Join(f.root, RunlevelLink), nil, 0o644)
		return "", 0, nil
	case "arping":
		if f.arping {
			return "", 0, nil
		}
		return "", 1, nil
	}
	return "", 127, nil
}

func (f *fakeSys) count(name string, args ...string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c[0] == name && (len(args) == 0 || slices.Equal(c[1:], args)) {
			n++
		}
	}
	return n
}

func (f *fakeSys) reset() {
	f.mu.Lock()
	f.calls = nil
	f.mu.Unlock()
}

var (
	egMAC  = "BC:24:11:AA:BB:01"
	lanMAC = "BC:24:11:AA:BB:02"
)

func newEnv(t *testing.T) (*env, *fakeSys, *bytes.Buffer) {
	t.Helper()
	root := t.TempDir()
	f := &fakeSys{failStart: map[string]bool{}, state: map[string]string{"networking": "started", "nftables": "started", "chronyd": "started"},
		arping: true, root: root}
	out := &bytes.Buffer{}
	mac := func(s string) net.HardwareAddr { m, _ := net.ParseMAC(s); return m }
	e := &env{root: root, run: f.run, now: time.Now, stdout: out, targets: DefaultTargets(),
		ifaces: func() ([]net.Interface, error) {
			// Deliberately not in eth0/eth1 order.
			return []net.Interface{{Name: "lo"}, {Name: "eth1", HardwareAddr: mac(egMAC)}, {Name: "eth0", HardwareAddr: mac(lanMAC)}}, nil
		}}
	return e, f, out
}

func input(t *testing.T, mut func(m map[string]any)) []byte {
	t.Helper()
	udp := true
	in := gwapi.ApplyInput{Schema: 1, Tenant: "aB3xQ9",
		Egress: gwapi.Egress{MAC: egMAC, Address: "10.200.1.17/24", Gateway: "10.200.1.1"},
		Inner:  gwapi.Inner{MAC: lanMAC, Address: "10.210.0.1/30", WorkAddress: "10.210.0.2"},
		Proxy:  gwapi.Proxy{Address: "1.2.3.161", Port: 17842, UDP: &udp, Username: "u-test", Password: secretPass, SecretVersion: 2},
		Relay:  gwapi.Relay{Port: 2222, AllowFrom: "10.221.1.2", Target: "10.210.0.2:22"},
		Limits: gwapi.Limits{MaxConnections: 2048, NewTCPPerSecond: 200, NewUDPPerSecond: 100},
		DNS:    gwapi.DNS{DoH: "1.1.1.1"}}
	d, err := gwapi.ConfigDigest(in)
	if err != nil {
		t.Fatal(err)
	}
	in.ConfigDigest = d
	b, _ := json.Marshal(in)
	if mut == nil {
		return b
	}
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	mut(m)
	b, _ = json.Marshal(m)
	return b
}

func doApply(t *testing.T, e *env, out *bytes.Buffer, in []byte) (gwapi.ApplyOutput, int) {
	t.Helper()
	out.Reset()
	code := run(context.Background(), e, []string{"apply"}, bytes.NewReader(in))
	var o gwapi.ApplyOutput
	if err := json.Unmarshal(out.Bytes(), &o); err != nil {
		t.Fatalf("apply output %q: %v", out.String(), err)
	}
	if strings.Contains(out.String(), secretPass) {
		t.Fatalf("password in the output: %s", out.String())
	}
	return o, code
}

func snapshot(t *testing.T, e *env) map[string]string {
	t.Helper()
	m := map[string]string{}
	for _, p := range []string{FileInterfaces, FileNftables, FileSingBox, FileApplied} {
		b, err := os.ReadFile(e.abs(p))
		if err == nil {
			m[p] = string(b)
		}
	}
	return m
}

func TestApply(t *testing.T) {
	e, f, out := newEnv(t)
	o, code := doApply(t, e, out, input(t, nil))
	if code != 0 || !o.OK || !slices.Equal(o.Changed, []string{"network", "nftables", "sing-box"}) {
		t.Fatalf("first apply: %d %+v", code, o)
	}
	// Restart order: networking, nftables, sing-box.
	var order []string
	for _, c := range f.calls {
		if c[0] == "rc-service" && c[2] == "restart" {
			order = append(order, c[1])
		}
	}
	if !slices.Equal(order, []string{"networking", "nftables", "sing-box"}) {
		t.Fatalf("restart order %v", order)
	}
	if f.count("rc-update", "add", "sing-box", "default") != 1 {
		t.Fatal("sing-box not enabled at boot")
	}
	ifs, _ := os.ReadFile(e.abs(FileInterfaces))
	if !strings.Contains(string(ifs), "iface eth1 inet static\n\taddress 10.200.1.17/24\n\tgateway 10.200.1.1") ||
		!strings.Contains(string(ifs), "iface eth0 inet static\n\taddress 10.210.0.1/30") {
		t.Fatalf("interfaces not by MAC:\n%s", ifs)
	}
	nft, _ := os.ReadFile(e.abs(FileNftables))
	for _, want := range []string{`define LAN_IF = "eth0"`, "define PROXY_IP = 1.2.3.161", "ct count over 2048",
		"iifname $EG_IF ip saddr $RELAY_FROM tcp dport $RELAY_PORT accept", "ip daddr $PROXY_IP meta l4proto udp accept"} {
		if !strings.Contains(string(nft), want) {
			t.Fatalf("nftables lacks %q", want)
		}
	}
	for p, mode := range map[string]os.FileMode{FileSingBox: 0o600, FileApplied: 0o600} {
		st, err := os.Stat(e.abs(p))
		if err != nil || st.Mode().Perm() != mode {
			t.Fatalf("%s mode %v %v", p, st.Mode(), err)
		}
	}
	var sb singBoxConfig
	b, _ := os.ReadFile(e.abs(FileSingBox))
	if json.Unmarshal(b, &sb) != nil || sb.Outbounds[0].Password != secretPass {
		t.Fatal("sing-box config does not carry the credentials")
	}

	// Idempotent.
	f.reset()
	o, code = doApply(t, e, out, input(t, nil))
	if code != 0 || len(o.Changed) != 0 || f.count("rc-service") != 3 /* status only */ {
		t.Fatalf("second apply: %d %+v %v", code, o, f.calls)
	}
	for _, c := range f.calls {
		if c[0] == "rc-service" && c[2] != "status" {
			t.Fatalf("idempotent apply restarted %v", c)
		}
	}

	// A new secret version with a new password: only sing-box changes.
	f.reset()
	in2 := input(t, func(m map[string]any) {
		p := m["proxy"].(map[string]any)
		p["password"], p["secretVersion"] = secretPass+"2", 3
	})
	o, code = doApply(t, e, out, in2)
	if code != 0 || !slices.Equal(o.Changed, []string{"sing-box"}) || f.count("rc-service", "networking", "restart") != 0 {
		t.Fatalf("password change: %d %+v", code, o)
	}

	// Nothing ever passed a secret on a command line.
	for _, c := range f.calls {
		if strings.Contains(strings.Join(c, " "), secretPass) {
			t.Fatalf("secret on a command line: %v", c)
		}
	}
}

func TestApplyRefusals(t *testing.T) {
	e, f, out := newEnv(t)
	if _, code := doApply(t, e, out, input(t, nil)); code != 0 {
		t.Fatal("setup apply failed")
	}
	before := snapshot(t, e)
	cases := []struct {
		name string
		in   []byte
		code int
	}{
		{"not json", []byte("{"), gwapi.ExitInvalid},
		{"schema", input(t, func(m map[string]any) { m["schema"] = 2 }), gwapi.ExitSchema},
		{"unknown field", input(t, func(m map[string]any) { m["extra"] = 1 }), gwapi.ExitInvalid},
		{"missing udp", input(t, func(m map[string]any) { delete(m["proxy"].(map[string]any), "udp") }), gwapi.ExitInvalid},
		{"missing tenant", input(t, func(m map[string]any) { delete(m, "tenant") }), gwapi.ExitInvalid},
		{"bad address", input(t, func(m map[string]any) { m["egress"].(map[string]any)["address"] = "10.200.1.300/24" }), gwapi.ExitInvalid},
		{"private proxy", input(t, func(m map[string]any) { m["proxy"].(map[string]any)["address"] = "10.0.0.1" }), gwapi.ExitInvalid},
		{"port", input(t, func(m map[string]any) { m["proxy"].(map[string]any)["port"] = 70000 }), gwapi.ExitInvalid},
		{"unknown mac", input(t, func(m map[string]any) { m["egress"].(map[string]any)["mac"] = "BC:24:11:00:00:09" }), gwapi.ExitInvalid},
		{"relay target", input(t, func(m map[string]any) { m["relay"].(map[string]any)["target"] = "10.210.0.1:22" }), gwapi.ExitInvalid},
	}
	for _, tc := range cases {
		f.reset()
		o, code := doApply(t, e, out, tc.in)
		if code != tc.code || o.OK {
			t.Fatalf("%s: %d %+v", tc.name, code, o)
		}
		if f.count("rc-service", "sing-box", "restart") != 0 {
			t.Fatalf("%s restarted services", tc.name)
		}
		if !mapsEqual(before, snapshot(t, e)) {
			t.Fatalf("%s changed files", tc.name)
		}
	}

	// Precheck failures: exit 20, nothing replaced, nothing restarted. The
	// tool output quoting the password is scrubbed.
	changedIn := input(t, func(m map[string]any) { m["limits"].(map[string]any)["maxConnections"] = 1024 })
	f.nftBad = true
	if o, code := doApply(t, e, out, changedIn); code != gwapi.ExitPrecheck || o.Stage != gwapi.StagePrecheck {
		t.Fatalf("nft -c: %d %+v", code, o)
	}
	f.nftBad, f.checkBad, f.checkEcho = false, true, true
	o, code := doApply(t, e, out, changedIn)
	if code != gwapi.ExitPrecheck || !strings.Contains(o.Error, "<redacted>") {
		t.Fatalf("sing-box check: %d %+v", code, o)
	}
	if !mapsEqual(before, snapshot(t, e)) || f.count("rc-service", "nftables", "restart") != 0 {
		t.Fatal("a failed precheck changed something")
	}
	if left, _ := filepath.Glob(e.abs("/etc/*.claudam-gw-new")); len(left) > 0 {
		t.Fatalf("temporary files left: %v", left)
	}
}

func TestApplyRestoresWhenAServiceFails(t *testing.T) {
	for _, tc := range []struct {
		svc  string
		code int
	}{{"nftables", gwapi.ExitNftables}, {"sing-box", gwapi.ExitSingBox}, {"networking", gwapi.ExitNetwork}} {
		e, f, out := newEnv(t)
		if _, code := doApply(t, e, out, input(t, nil)); code != 0 {
			t.Fatal("setup apply failed")
		}
		before := snapshot(t, e)
		f.failStart[tc.svc] = true
		in := input(t, func(m map[string]any) {
			m["egress"].(map[string]any)["address"] = "10.200.1.18/24" // touches every file
		})
		o, code := doApply(t, e, out, in)
		if code != tc.code || o.OK {
			t.Fatalf("%s: %d %+v", tc.svc, code, o)
		}
		if !mapsEqual(before, snapshot(t, e)) {
			t.Fatalf("%s: files not restored", tc.svc)
		}
		// The previous configuration was restarted after the restore.
		if f.count("rc-service", tc.svc, "restart") < 2 {
			t.Fatalf("%s: not restarted after restore", tc.svc)
		}
		// A later apply with working services succeeds.
		f.failStart[tc.svc] = false
		if o, code := doApply(t, e, out, in); code != 0 || !o.OK {
			t.Fatalf("%s: retry %d %+v", tc.svc, code, o)
		}
	}
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

const singBoxPID = "4242"

// writeSockets writes /proc/net/{tcp,udp} with the five ports (but
// missing) and, when owned, a sing-box process holding those sockets.
// Without owned the ports are held by some other program. extra are further
// TCP ports.
func writeSockets(root string, relay, missing int, owned bool, extra ...int) {
	line := func(port int, st string) string {
		return fmt.Sprintf("   0: 00000000:%04X 00000000:0000 %s 00000000:00000000 00:00000000 00000000     0        0 %d 1\n", port, st, inode(port, st))
	}
	tcp := "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n"
	udp := "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode ref pointer drops\n"
	var held []int
	for _, p := range append([]int{gwapi.PortTCPRedirect, gwapi.PortDNS, gwapi.PortSelf, relay}, extra...) {
		if p != missing && p > 0 {
			tcp += line(p, "0A")
			held = append(held, inode(p, "0A"))
		}
	}
	for _, p := range []int{gwapi.PortUDPTproxy, gwapi.PortDNS} {
		if p != missing {
			udp += line(p, "07")
			held = append(held, inode(p, "07"))
		}
	}
	_ = os.MkdirAll(filepath.Join(root, "proc", "net"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "proc", "net", "tcp"), []byte(tcp), 0o644)
	_ = os.WriteFile(filepath.Join(root, "proc", "net", "udp"), []byte(udp), 0o644)
	pdir := filepath.Join(root, "proc", singBoxPID)
	_ = os.RemoveAll(pdir)
	if !owned {
		return
	}
	_ = os.MkdirAll(filepath.Join(pdir, "fd"), 0o755)
	_ = os.WriteFile(filepath.Join(pdir, "comm"), []byte("sing-box\n"), 0o644)
	for i, n := range held {
		_ = os.Symlink(fmt.Sprintf("socket:[%d]", n), filepath.Join(pdir, "fd", strconv.Itoa(i+3)))
	}
}

func inode(port int, st string) int {
	if st == "07" {
		return 20000 + port
	}
	return 10000 + port
}

func writeProc(t *testing.T, e *env, relay int, missing int) {
	t.Helper()
	writeSockets(e.root, relay, missing, true)
	files := map[string]string{
		"/proc/sys/net/netfilter/nf_conntrack_count": "312\n", "/proc/sys/net/netfilter/nf_conntrack_max": "16384\n",
		"/proc/meminfo": "MemTotal: 500000 kB\nMemAvailable:   301232 kB\n", "/proc/uptime": "86400.12 170000.00\n",
		FileAlpine: "3.24.1\n"}
	for p, c := range files {
		if err := os.MkdirAll(filepath.Dir(e.abs(p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(e.abs(p), []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestStatus(t *testing.T) {
	e, _, out := newEnv(t)
	writeProc(t, e, 2222, 0)
	out.Reset()
	if code := run(context.Background(), e, []string{"status"}, nil); code != 0 {
		t.Fatal(code)
	}
	var st gwapi.StatusOutput
	_ = json.Unmarshal(out.Bytes(), &st)
	if st.ConfigDigest != nil || !strings.Contains(out.String(), `"configDigest":null`) {
		t.Fatalf("unapplied status %s", out)
	}
	if _, code := doApply(t, e, out, input(t, nil)); code != 0 {
		t.Fatal("apply failed")
	}
	out.Reset()
	_ = run(context.Background(), e, []string{"status"}, nil)
	st = gwapi.StatusOutput{}
	_ = json.Unmarshal(out.Bytes(), &st)
	if st.ConfigDigest == nil || !st.FilesIntact || st.SecretVersion != 2 || st.Conntrack.Max != 16384 || st.MemAvailableKB != 301232 ||
		st.UptimeSeconds != 86400 || st.Versions.SingBox != "1.14.8" || st.Versions.Alpine != "3.24.1" || st.Versions.Recipe != gwapi.RecipeVersion {
		t.Fatalf("status %s", out)
	}
	for _, p := range []string{"7890", "7891", "5353", "1080", "2222"} {
		if !st.Listeners[p] {
			t.Fatalf("listener %s not seen: %s", p, out)
		}
	}
	if strings.Contains(out.String(), secretPass) {
		t.Fatal("password in status")
	}
	// Someone edits a rendered file.
	_ = os.WriteFile(e.abs(FileNftables), []byte("flush ruleset\n"), 0o644)
	out.Reset()
	_ = run(context.Background(), e, []string{"status"}, nil)
	st = gwapi.StatusOutput{}
	_ = json.Unmarshal(out.Bytes(), &st)
	if st.FilesIntact {
		t.Fatal("tampering not seen")
	}
}

// ---------- self-check against local servers ----------

// dnsServer answers A queries with ip and AAAA queries with no records.
func dnsServer(t *testing.T, ip net.IP) string {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	go func() {
		buf := make([]byte, 512)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			q := buf[:n]
			end := 12
			for end < n && q[end] != 0 {
				end += int(q[end]) + 1
			}
			end += 5
			if end > n {
				continue
			}
			qtype := binary.BigEndian.Uint16(q[end-4:])
			resp := append([]byte(nil), q[:end]...)
			resp[2] |= 0x80
			resp[3] = 0x80
			if qtype == typeA {
				binary.BigEndian.PutUint16(resp[6:], 1)
				resp = append(resp, 0xC0, 12, 0, 1, 0, 1, 0, 0, 0, 60, 0, 4)
				resp = append(resp, ip.To4()...)
			}
			_, _ = pc.WriteTo(resp, from)
		}
	}()
	return pc.LocalAddr().String()
}

func tcpServer(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	return ln.Addr().String()
}

func closedAddr(t *testing.T) string {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	a := ln.Addr().String()
	ln.Close()
	return a
}

type lab struct {
	e     *env
	f     *fakeSys
	out   *bytes.Buffer
	proxy *socks5.Server
}

const egressIP = "1.2.3.161"

func newLab(t *testing.T) *lab {
	t.Helper()
	e, f, out := newEnv(t)
	proxy, err := socks5.Start("u-test", secretPass, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(proxy.Close)
	self, err := socks5.Start("", "", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(self.Close)
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/trace" {
			fmt.Fprintf(w, "fl=1\nh=1.1.1.1\nip=%s\nts=1\n", egressIP)
			return
		}
		fmt.Fprintf(w, "%s\n", egressIP)
	}))
	t.Cleanup(web.Close)
	public := net.ParseIP("93.184.215.14")
	e.targets = Targets{
		DirectBlocked: closedAddr(t),
		TCP:           [2]string{tcpServer(t), tcpServer(t)},
		EgressIP:      [2]string{web.URL + "/trace", web.URL + "/checkip"},
		UDP:           [2]string{dnsServer(t, public), dnsServer(t, public)},
		DNSNames:      [2]string{"example.com", "www.gstatic.com"},
		DNSServer:     dnsServer(t, public),
		SelfProxy:     self.Addr(),
	}
	// The applied state, with the local proxy as the exit (validation
	// would refuse 127.0.0.1, so render directly).
	udp := true
	in := gwapi.ApplyInput{Schema: 1, Tenant: "aB3xQ9", ConfigDigest: "sha256:" + strings.Repeat("0", 64),
		Egress: gwapi.Egress{MAC: egMAC, Address: "10.200.1.17/24", Gateway: "10.200.1.1"},
		Inner:  gwapi.Inner{MAC: lanMAC, Address: "10.210.0.1/30", WorkAddress: "10.210.0.2"},
		Proxy:  gwapi.Proxy{Address: "127.0.0.1", Port: proxy.Port(), UDP: &udp, Username: "u-test", Password: secretPass, SecretVersion: 1},
		Relay:  gwapi.Relay{Port: 2222, AllowFrom: "10.221.1.2", Target: "10.210.0.2:22"},
		Limits: gwapi.Limits{MaxConnections: 2048, NewTCPPerSecond: 200, NewUDPPerSecond: 100},
		DNS:    gwapi.DNS{DoH: "1.1.1.1"}}
	files, err := render(&in, "eth1", "eth0")
	if err != nil {
		t.Fatal(err)
	}
	for p, b := range map[string][]byte{FileInterfaces: files.interfaces, FileNftables: files.nftables, FileSingBox: files.singBox,
		FileApplied: []byte(`{"configDigest":"` + in.ConfigDigest + `","secretVersion":1,"filesDigest":"x","appliedAt":"x"}`)} {
		if err := writeFile(e.abs(p), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f.state["sing-box"] = "started"
	writeProc(t, e, 2222, 0)
	return &lab{e: e, f: f, out: out, proxy: proxy}
}

func (l *lab) check(t *testing.T) gwapi.SelfcheckOutput {
	t.Helper()
	l.out.Reset()
	code := run(context.Background(), l.e, []string{"selfcheck", "--rounds", "2", "--interval", "0", "--timeout", "1"}, nil)
	if code != 0 {
		t.Fatalf("selfcheck exit %d", code)
	}
	if strings.Contains(l.out.String(), secretPass) {
		t.Fatal("password in the self-check output")
	}
	var o gwapi.SelfcheckOutput
	if err := json.Unmarshal(l.out.Bytes(), &o); err != nil {
		t.Fatal(err)
	}
	return o
}

func detail(o gwapi.SelfcheckOutput) string {
	if o.Detail == nil {
		return ""
	}
	return *o.Detail
}

func TestSelfcheckPass(t *testing.T) {
	l := newLab(t)
	o := l.check(t)
	if o.Verdict != gwapi.VerdictPass || o.EgressIP != egressIP || o.Rounds != 2 || !o.Checks.UDPRelay.OK || !o.Checks.DNS.AAAAEmpty {
		t.Fatalf("pass: %s", l.out)
	}
}

func TestSelfcheckProxyFaults(t *testing.T) {
	cases := []struct {
		name    string
		mut     func(l *lab)
		verdict string
		detail  string
	}{
		{"proxy closed", func(l *lab) { l.proxy.Close() }, gwapi.VerdictProxyUnreachable, gwapi.DetailConnectFailed},
		{"wrong password", func(l *lab) { l.proxy.Pass = "other" }, gwapi.VerdictProxyAuthFailed, ""},
		{"no udp", func(l *lab) { l.proxy.NoUDP.Store(true) }, gwapi.VerdictProxyNoUDP, gwapi.DetailRefused},
		{"udp dropped", func(l *lab) { l.proxy.DropUDP.Store(true) }, gwapi.VerdictProxyNoUDP, gwapi.DetailNoReply},
		{"relay elsewhere", func(l *lab) {
			ip := netipMust("127.0.0.2")
			l.proxy.RelayIP.Store(&ip)
		}, gwapi.VerdictProxyNoUDP, gwapi.DetailRelayAddressMismatch},
		{"upstream down", func(l *lab) { l.e.targets.TCP = [2]string{closedAddr(t), closedAddr(t)} }, gwapi.VerdictProxyUnreachable, gwapi.DetailUpstreamFailed},
		{"one tcp target down", func(l *lab) { l.e.targets.TCP[1] = closedAddr(t) }, gwapi.VerdictInconclusive, "tcp"},
		{"dns down", func(l *lab) { l.e.targets.DNSServer = closedUDP(t) }, gwapi.VerdictProxyDNSFailed, ""},
		{"direct reachable", func(l *lab) { l.e.targets.DirectBlocked = tcpServer(t) }, gwapi.VerdictLocalFault, gwapi.DetailDirectNotBlocked},
		{"sing-box down", func(l *lab) { l.f.state["sing-box"] = "crashed" }, gwapi.VerdictLocalFault, gwapi.DetailServiceDown},
		{"port missing", func(l *lab) { writeProc(t, l.e, 2222, gwapi.PortUDPTproxy) }, gwapi.VerdictLocalFault, gwapi.DetailServiceDown},
		{"no gateway", func(l *lab) { l.f.arping = false }, gwapi.VerdictLocalFault, gwapi.DetailNoGateway},
		{"never applied", func(l *lab) { _ = os.Remove(l.e.abs(FileApplied)) }, gwapi.VerdictLocalFault, gwapi.DetailServiceDown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := newLab(t)
			tc.mut(l)
			o := l.check(t)
			if o.Verdict != tc.verdict || detail(o) != tc.detail || o.EgressIP != "" {
				t.Fatalf("got %s/%s: %s", o.Verdict, detail(o), l.out)
			}
			if tc.verdict == gwapi.VerdictLocalFault && o.Rounds != 1 {
				t.Fatalf("a local fault ran %d rounds", o.Rounds)
			}
		})
	}
}

// R7 (07 §2.12): once the handshake or tcp decides the verdict, the
// checks after it are not run (04 §6.5); against a proxy that does not
// answer each would wait out its timeout.
func TestSelfcheckSkipsAfterDecision(t *testing.T) {
	notRun := func(s string) bool { return strings.HasPrefix(s, "not run: ") }
	for _, tc := range []struct {
		name string
		mut  func(l *lab)
		tcp  bool // tcp is skipped too
	}{
		{"proxy closed", func(l *lab) { l.proxy.Close() }, true},
		{"wrong password", func(l *lab) { l.proxy.Pass = "other" }, true},
		{"upstream down", func(l *lab) { l.e.targets.TCP = [2]string{closedAddr(t), closedAddr(t)} }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newLab(t)
			tc.mut(l)
			c := l.check(t).Checks
			if got := notRun(c.TCP.Targets[0].Error) && notRun(c.TCP.Targets[1].Error); got != tc.tcp {
				t.Fatalf("tcp skipped %v: %s", got, l.out)
			}
			for _, e := range []string{c.EgressIP.Targets[0].Error, c.EgressIP.Targets[1].Error, c.UDPRelay.Error,
				c.UDPRelay.Targets[0].Error, c.DNS.Targets[1].Error} {
				if !notRun(e) {
					t.Fatalf("a check after the decision ran: %s", l.out)
				}
			}
			if c.EgressIP.OK || c.UDPRelay.OK || c.DNS.OK || c.DNS.AAAAEmpty || len(c.DNS.Targets[0].Answers) != 0 {
				t.Fatalf("skipped checks reported ok: %s", l.out)
			}
		})
	}
}

// The self-check answers within --budget: Inconclusive/deadline, exit 0,
// whether the budget runs out in a round or between rounds (04 §6.5).
func TestSelfcheckBudget(t *testing.T) {
	for _, tc := range []struct {
		name string
		mut  func(l *lab)
		args []string
	}{
		// Each round waits 1 s on the handshake; five would take 5 s.
		{"in a round", func(l *lab) { l.proxy.Mute.Store(true) }, []string{"--rounds", "5", "--interval", "0"}},
		{"between rounds", func(*lab) {}, []string{"--rounds", "2", "--interval", "30"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := newLab(t)
			tc.mut(l)
			l.out.Reset()
			start := time.Now()
			code := run(context.Background(), l.e, append([]string{"selfcheck", "--timeout", "1", "--budget", "2"}, tc.args...), nil)
			took := time.Since(start)
			var o gwapi.SelfcheckOutput
			if err := json.Unmarshal(l.out.Bytes(), &o); err != nil || code != 0 {
				t.Fatalf("exit %d: %s", code, l.out)
			}
			if o.Verdict != gwapi.VerdictInconclusive || detail(o) != "deadline" || o.EgressIP != "" {
				t.Fatalf("got %s/%s: %s", o.Verdict, detail(o), l.out)
			}
			if took < 2*time.Second || took > 3*time.Second {
				t.Fatalf("took %s with a 2 s budget", took)
			}
		})
	}
}

func TestCombineNeedsMatchingRounds(t *testing.T) {
	a := roundResult{verdict: gwapi.VerdictProxyAuthFailed}
	b := roundResult{verdict: gwapi.VerdictPass, egressIP: egressIP}
	if v, d := combine([]roundResult{a, b}); v != gwapi.VerdictInconclusive || d != "rounds" {
		t.Fatalf("%s %s", v, d)
	}
	c := roundResult{verdict: gwapi.VerdictPass, egressIP: "1.2.3.162"}
	if v, _ := combine([]roundResult{b, c}); v != gwapi.VerdictInconclusive {
		t.Fatal("different egress IPs passed")
	}
	if v, _ := combine([]roundResult{b, b}); v != gwapi.VerdictPass {
		t.Fatal("matching rounds did not pass")
	}
}

func closedUDP(t *testing.T) string {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	a := pc.LocalAddr().String()
	pc.Close()
	return a
}

func TestUsage(t *testing.T) {
	e, _, _ := newEnv(t)
	for _, args := range [][]string{nil, {"bogus"}, {"apply", "x"}, {"selfcheck", "--rounds", "9"}, {"selfcheck", "--budget", "0"}} {
		if code := run(context.Background(), e, args, nil); code != gwapi.ExitUsage {
			t.Fatalf("%v: %d", args, code)
		}
	}
}

func netipMust(s string) netip.Addr { return netip.MustParseAddr(s) }

// Gateway lab (07 §4.4): with the port taken, sing-box exits at once and
// supervise-daemon respawns it, so OpenRC keeps saying "started". apply
// must still see that sing-box is not up, restore the files and fail.
func TestApplyRestoresWhenSingBoxCrashLoops(t *testing.T) {
	e, f, out := newEnv(t)
	e.upWait, e.upPoll = 300*time.Millisecond, 20*time.Millisecond
	if _, code := doApply(t, e, out, input(t, nil)); code != 0 {
		t.Fatal("setup apply failed")
	}
	before := snapshot(t, e)
	f.noListen = true
	in := input(t, func(m map[string]any) { m["proxy"].(map[string]any)["password"] = secretPass + "2" })
	o, code := doApply(t, e, out, in)
	if code != gwapi.ExitSingBox || o.OK || o.Stage != gwapi.StageSingBox || !strings.Contains(o.Error, "not listening") {
		t.Fatalf("crash loop: %d %+v", code, o)
	}
	if !mapsEqual(before, snapshot(t, e)) {
		t.Fatal("files not restored")
	}
	// restart-services reports the same.
	out.Reset()
	if code := run(context.Background(), e, []string{"restart-services"}, nil); code != gwapi.ExitSingBox {
		t.Fatalf("restart-services: %d %s", code, out)
	}
	f.noListen = false
	if o, code := doApply(t, e, out, in); code != 0 || !o.OK {
		t.Fatalf("after the port is free: %d %+v", code, o)
	}
}

// Another program on one of the ports does not count as sing-box
// listening (04 §6.3).
func TestListenersOwnedBySingBox(t *testing.T) {
	e, _, _ := newEnv(t)
	writeSockets(e.root, 2222, 0, false)
	for p, ok := range listeners(e) {
		if ok {
			t.Fatalf("port %s counted without a sing-box process", p)
		}
	}
	writeSockets(e.root, 2222, 0, true)
	l := listeners(e)
	if len(l) != 4 { // no sing-box config: the relay port is not known
		t.Fatalf("listeners %v", l)
	}
	for p, ok := range l {
		if !ok {
			t.Fatalf("port %s not counted: %v", p, l)
		}
	}
}

// sing-box that takes a while to bind (TCG, a loaded host) is waited for.
func TestApplyWaitsForSlowSingBox(t *testing.T) {
	e, f, out := newEnv(t)
	e.upWait, e.upPoll = 2*time.Second, 20*time.Millisecond
	f.noListen = true
	go func() {
		time.Sleep(300 * time.Millisecond)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.noListen = false
		c, _ := readSingBox(&env{root: f.root})
		relay := 0
		for _, in := range c.Inbounds {
			if in.Tag == "mgmt-in" {
				relay = in.ListenPort
			}
		}
		writeSockets(f.root, relay, 0, true)
	}()
	if o, code := doApply(t, e, out, input(t, nil)); code != 0 || !o.OK {
		t.Fatalf("slow start: %d %+v", code, o)
	}
}
