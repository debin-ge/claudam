//go:build gwlab

// Package gwlab is the gateway lab (10 M4-01, 06 M4): the gateway template
// recipe and claudam-gw in a real, software-emulated x86 Alpine, on the
// developer's Mac with Homebrew's QEMU (10 §6). Run with `make gwlab`;
// it is slow and not part of `make ci`.
//
// Layout: the build VM gets the recipe exactly as the Template controller
// runs it (configuration ISO, guest commands). The gateway is then booted
// from the sealed disk with two NICs: egress on QEMU's user network
// 203.0.113.0/24, where this Mac is 203.0.113.1 (claudam-gw only takes a public
// proxy address; this test net passes), and inner on a socket link to a
// second Alpine that plays the work VM. The proxy is test/socks5 on
// 127.0.0.1; QEMU delivers the guests' TCP and UDP for 203.0.113.1 there.
package gwlab

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"claudam/internal/core"
	"claudam/internal/guest"
	"claudam/internal/guest/gwapi"
	"claudam/internal/resources"
	"claudam/internal/resources/fixture"
	"claudam/test/socks5"
)

const (
	vmid      = 19001
	buildAddr = "10.200.1.9/24"
	buildGW   = "10.200.1.1"
	hostAddr  = "203.0.113.1" // this Mac on the gateway's egress network
	egressMAC = "BC:24:11:AA:BB:01"
	innerMAC  = "BC:24:11:AA:BB:02"
	workMAC   = "BC:24:11:AA:BB:03"
	linkPort  = 37001
	svcPort   = 37002 // this Mac's way to the gateway's service port 3456
	svcPort2  = 37003 // and to 3459
	slow      = 3     // TCG factor on the recipe's own timeouts
)

type lab struct {
	t       *testing.T
	root    *testing.T // VMs and the proxy that outlive one step
	dir     string
	cache   string
	alpine  string
	tpl     string
	gw, wk  *VM
	proxy   *socks5.Server
	port    int
	user    string
	pass    string
	secrets []string // every password used, for the log search
	secVer  int64
	pubIP   string
	notes   []string
}

func (l *lab) note(f string, a ...any) {
	s := fmt.Sprintf(f, a...)
	l.notes = append(l.notes, s)
	l.t.Log(s)
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func TestGatewayLab(t *testing.T) {
	dir, _ := filepath.Abs(".work")
	_ = os.RemoveAll(dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	cache := os.Getenv("CLAUDAM_GWLAB_CACHE")
	if cache == "" {
		home, _ := os.UserHomeDir()
		cache = filepath.Join(home, "Library", "Caches", "claudam-gwlab")
	}
	if err := os.MkdirAll(cache, 0o755); err != nil {
		t.Fatal(err)
	}
	l := &lab{t: t, root: t, dir: dir, cache: cache}
	defer func() {
		_ = os.WriteFile(filepath.Join(dir, "notes.txt"), []byte(strings.Join(l.notes, "\n")+"\n"), 0o644)
	}()
	l.pubIP = strings.TrimSpace(httpGet(t, "https://checkip.amazonaws.com/"))
	l.note("network: this Mac's public IP %s (selfcheck's egressIP must equal it)", l.pubIP)

	steps := []struct {
		name string
		fn   func(t *testing.T)
	}{
		{"template", l.buildTemplate},
		{"workvm", l.prepareWork},
		{"boot", l.bootPair},
		{"apply", l.apply},
		{"selfcheck", l.selfcheck},
		{"forwarding", l.forwarding},
		{"services", l.services},
		{"restore", l.restore},
		{"failures", l.failures},
		{"secrets", l.secretsNotLogged},
	}
	for _, s := range steps {
		start := time.Now()
		ok := t.Run(s.name, func(t *testing.T) { l.t = t; s.fn(t) })
		l.t = t
		l.note("step %s: ok=%v in %v", s.name, ok, time.Since(start).Round(time.Second))
		if !ok {
			return
		}
	}
}

// sh runs a script in the VM and fails on a non-zero exit.
func sh(t *testing.T, v *VM, timeout time.Duration, script string) string {
	t.Helper()
	r := shR(t, v, timeout, script)
	if r.Exit != 0 {
		t.Fatalf("%s: exit %d\nstdout: %s\nstderr: %s", v.Name, r.Exit, r.Stdout, r.Stderr)
	}
	return r.Stdout
}

func shR(t *testing.T, v *VM, timeout time.Duration, script string) Result {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	r, err := v.QGA.Sh(ctx, script)
	if err != nil {
		t.Fatalf("%s: %v\nconsole:\n%s", v.Name, err, v.Console())
	}
	return r
}

func waitUp(t *testing.T, v *VM, d time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	start := time.Now()
	if err := v.QGA.WaitUp(ctx); err != nil {
		t.Fatalf("%s: %v\nconsole:\n%s", v.Name, err, v.Console())
	}
	t.Logf("%s: guest agent up after %v", v.Name, time.Since(start).Round(time.Second))
}

// ---------- template: the recipe exactly as the Template controller runs it ----------

func (l *lab) buildTemplate(t *testing.T) {
	spec := fixture.GatewayTemplateSpec()
	l.alpine = fetchAlpine(t, l.cache, spec.Image.URL)
	recipe, err := guest.RecipeFor(&spec)
	if err != nil {
		t.Fatal(err)
	}
	gwTool, err := guest.GW()
	if err != nil {
		t.Fatal(err)
	}
	files, err := guest.BuildISOFiles(resources.RoleGateway, vmid, buildAddr, buildGW, gwTool)
	if err != nil {
		t.Fatal(err)
	}
	iso, err := guest.BuildISO(l.dir, files)
	if err != nil {
		t.Fatal(err)
	}
	isoPath := filepath.Join(l.dir, guest.ISOName(core.Claudam, vmid))
	if err := os.WriteFile(isoPath, iso, 0o644); err != nil {
		t.Fatal(err)
	}
	l.tpl = filepath.Join(l.dir, "tpl.qcow2")
	overlay(t, l.alpine, l.tpl, fmt.Sprintf("%dG", recipe.ResizeGiB))
	b := &VM{Name: "build", Dir: l.dir, Disk: l.tpl, ISO: isoPath, MiB: int(spec.Sizes.MemoryMiB), Nets: []string{
		"-netdev", "user,id=n0,net=10.200.1.0/24,host=" + buildGW,
		"-device", "virtio-net-pci,netdev=n0,mac=" + strings.ToLower(guest.BuildMAC(vmid)) + ",romfile="}}
	b.Start(t)
	// 04 §8.4 step 4: the image's init runs user-data from the ISO, which
	// sets the build address and starts the Guest Agent.
	waitUp(t, b, 15*time.Minute)
	l.note("template: tiny-cloud ran the #!/bin/sh user-data from the cidata ISO (Guest Agent answered)")
	for _, c := range recipe.Install {
		start := time.Now()
		r := shR(t, b, c.Timeout*slow, c.Script)
		l.note("template: install %s exit %d in %v", c.Name, r.Exit, time.Since(start).Round(time.Second))
		if r.Exit != 0 {
			t.Fatalf("install %s: exit %d\nstdout: %s\nstderr: %s", c.Name, r.Exit, r.Stdout, r.Stderr)
		}
	}
	r := shR(t, b, recipe.Packages.Timeout*slow, recipe.Packages.Script)
	inv := guest.ParseInventory(r.Stdout, recipe.PackageNames)
	l.note("template: inventory %+v", inv)
	out := sh(t, b, time.Minute, `df -h / | tail -1; cat /etc/alpine-release; ls /dev/sr0; mount | grep -c /mnt/claudam || true`)
	l.note("template: root fs, release, ISO device: %s", strings.ReplaceAll(strings.TrimSpace(out), "\n", " | "))
	for _, c := range recipe.Seal {
		rr := shR(t, b, c.Timeout*slow, c.Script)
		l.note("template: seal %s exit %d", c.Name, rr.Exit)
		if rr.Exit != 0 {
			t.Fatalf("seal %s: %d %s %s", c.Name, rr.Exit, rr.Stdout, rr.Stderr)
		}
	}
	b.Stop(t, 3*time.Minute)
}

// ---------- the work VM: plain Alpine with the Guest Agent, curl and a static address ----------

func (l *lab) prepareWork(t *testing.T) {
	iso, err := guest.BuildISO(l.dir, []guest.ISOFile{
		{Path: "meta-data", Data: []byte("instance-id: gwlab-work\nlocal-hostname: gwlab-work\n")},
		{Path: "user-data", Data: []byte(`#!/bin/sh
ip link set eth0 up
ip addr add 10.0.2.15/24 dev eth0
ip route replace default via 10.0.2.2
printf 'nameserver 10.0.2.3\n' > /etc/resolv.conf
apk add --no-cache qemu-guest-agent
rc-update add qemu-guest-agent default
rc-service qemu-guest-agent start
`)}})
	if err != nil {
		t.Fatal(err)
	}
	isoPath := filepath.Join(l.dir, "work-prep.iso")
	if err := os.WriteFile(isoPath, iso, 0o644); err != nil {
		t.Fatal(err)
	}
	disk := filepath.Join(l.dir, "work.qcow2")
	overlay(t, l.alpine, disk, "")
	v := &VM{Name: "workprep", Dir: l.dir, Disk: disk, ISO: isoPath, MiB: 384, Nets: []string{
		"-netdev", "user,id=n0", "-device", "virtio-net-pci,netdev=n0,mac=" + strings.ToLower(workMAC) + ",romfile="}}
	v.Start(t)
	waitUp(t, v, 15*time.Minute)
	// Next boots: static address on the inner link, no image init.
	sh(t, v, 10*time.Minute, `set -eu
apk add --no-cache curl bind-tools
cat > /etc/network/interfaces <<'EOF'
auto lo
iface lo inet loopback
auto eth0
iface eth0 inet static
	address 10.210.0.2/30
	gateway 10.210.0.1
EOF
printf 'nameserver 10.210.0.1\n' > /etc/resolv.conf
for p in tiny-cloud tiny-cloud-alpine tiny-cloud-openrc tiny-cloud-network dhcpcd; do
	apk info -e "$p" >/dev/null 2>&1 && apk del --no-cache "$p" >/dev/null 2>&1 || true
done
rc-update add networking boot >/dev/null 2>&1 || true
sync
`)
	v.Stop(t, 3*time.Minute)
	l.wk = &VM{Name: "work", Dir: l.dir, Disk: disk, MiB: 384, Nets: []string{
		"-netdev", fmt.Sprintf("socket,id=n0,connect=127.0.0.1:%d", linkPort),
		"-device", "virtio-net-pci,netdev=n0,mac=" + strings.ToLower(workMAC) + ",romfile="}}
}

// ---------- gateway from the template, proxy on this Mac ----------

func (l *lab) bootPair(t *testing.T) {
	l.user, l.pass = "lab"+randHex(3), "pw-"+randHex(12)
	l.secrets = append(l.secrets, l.pass)
	srv, err := socks5.Start(l.user, l.pass, "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	relay := netip.MustParseAddr(hostAddr)
	srv.RelayIP.Store(&relay)
	l.proxy, l.port = srv, srv.Port()
	l.root.Cleanup(func() { l.proxy.Close() })
	gwDisk := filepath.Join(l.dir, "gw.qcow2")
	overlay(t, l.tpl, gwDisk, "")
	l.gw = &VM{Name: "gw", Dir: l.dir, Disk: gwDisk, MiB: 512, Nets: []string{
		// QEMU hands this Mac's connections to the guest as coming from host=.
		"-netdev", fmt.Sprintf("user,id=n0,net=203.0.113.0/24,host=%s,hostfwd=tcp:127.0.0.1:%d-203.0.113.17:3456,hostfwd=tcp:127.0.0.1:%d-203.0.113.17:3459",
			hostAddr, svcPort, svcPort2),
		"-device", "virtio-net-pci,netdev=n0,mac=" + strings.ToLower(egressMAC) + ",romfile=",
		"-netdev", fmt.Sprintf("socket,id=n1,listen=127.0.0.1:%d", linkPort),
		"-device", "virtio-net-pci,netdev=n1,mac=" + strings.ToLower(innerMAC) + ",romfile="}}
	l.gw.Start(l.root)
	waitUp(t, l.gw, 15*time.Minute)
	l.note("gateway: booted from the sealed template; Guest Agent up")
	out := sh(t, l.gw, time.Minute, `ip -o link | awk '{print $2, $(NF-2)}'; rc-status default 2>/dev/null | tr -s ' ' | head -20; ls /etc/ssh 2>&1 | head -3; which sshd dhcpcd 2>&1 || true`)
	l.note("gateway: links and services after first boot: %s", strings.ReplaceAll(strings.TrimSpace(out), "\n", " | "))
}

func (l *lab) input(mod func(*gwapi.ApplyInput)) gwapi.ApplyInput {
	udp := true
	in := gwapi.ApplyInput{Schema: gwapi.Schema, Tenant: "aB3xQ9",
		Egress: gwapi.Egress{MAC: egressMAC, Address: "203.0.113.17/24", Gateway: hostAddr},
		Inner:  gwapi.Inner{MAC: innerMAC, Address: "10.210.0.1/30", WorkAddress: "10.210.0.2"},
		Proxy: gwapi.Proxy{Address: hostAddr, Port: l.port, UDP: &udp, Username: l.user, Password: l.pass,
			SecretVersion: l.secVer},
		Relay:  gwapi.Relay{Port: 2222, AllowFrom: "10.221.1.2", Target: "10.210.0.2:22"},
		Limits: gwapi.Limits{MaxConnections: 2048, NewTCPPerSecond: 200, NewUDPPerSecond: 100},
		DNS:    gwapi.DNS{DoH: "1.1.1.1"}}
	if mod != nil {
		mod(&in)
	}
	d, err := gwapi.ConfigDigest(in)
	if err != nil {
		l.t.Fatal(err)
	}
	in.ConfigDigest = d
	return in
}

func (l *lab) gwTool(t *testing.T, timeout time.Duration, stdin []byte, args ...string) Result {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	r, err := l.gw.QGA.Exec(ctx, append([]string{"/usr/local/sbin/claudam-gw"}, args...), stdin)
	if err != nil {
		t.Fatalf("claudam-gw %v: %v", args, err)
	}
	return r
}

func (l *lab) applyIn(t *testing.T, in gwapi.ApplyInput) (gwapi.ApplyOutput, int) {
	t.Helper()
	b, _ := json.Marshal(in)
	r := l.gwTool(t, 120*time.Second*slow, b, "apply")
	var out gwapi.ApplyOutput
	if err := json.Unmarshal([]byte(strings.TrimSpace(r.Stdout)), &out); err != nil {
		t.Fatalf("apply output %q (stderr %q): %v", r.Stdout, r.Stderr, err)
	}
	for _, s := range l.secrets {
		if strings.Contains(r.Stdout+r.Stderr, s) {
			t.Fatal("apply output contains a password")
		}
	}
	return out, r.Exit
}

func (l *lab) status(t *testing.T) gwapi.StatusOutput {
	t.Helper()
	r := l.gwTool(t, 15*time.Second*slow, nil, "status")
	var st gwapi.StatusOutput
	if r.Exit != 0 || json.Unmarshal([]byte(strings.TrimSpace(r.Stdout)), &st) != nil {
		t.Fatalf("status: exit %d %q %q", r.Exit, r.Stdout, r.Stderr)
	}
	return st
}

const filesHash = `for f in /etc/network/interfaces /etc/nftables.nft /etc/sing-box/config.json; do
	if [ -e "$f" ]; then sha256sum "$f"; else echo "absent $f"; fi
done`

// ---------- 06 M4: claudam-gw apply ----------

func (l *lab) apply(t *testing.T) {
	if st := l.status(t); st.ConfigDigest != nil {
		t.Fatalf("fresh gateway has a config digest: %v", *st.ConfigDigest)
	}
	before := sh(t, l.gw, time.Minute, filesHash)
	l.secVer = 1
	// Invalid input: rejected with exit 10, nothing changed.
	bad, code := l.applyIn(t, l.input(func(in *gwapi.ApplyInput) { in.Proxy.Port = 0 }))
	if code != gwapi.ExitInvalid || bad.OK || bad.Stage != gwapi.StageValidate {
		t.Fatalf("invalid input: exit %d %+v", code, bad)
	}
	unk, code := l.applyIn(t, l.input(func(in *gwapi.ApplyInput) { in.Schema = 2 }))
	if code != gwapi.ExitSchema || unk.OK {
		t.Fatalf("unknown schema: exit %d %+v", code, unk)
	}
	if after := sh(t, l.gw, time.Minute, filesHash); after != before {
		t.Fatalf("rejected input changed files:\n%s\n%s", before, after)
	}
	l.note("apply: invalid input exit %d (%s), unknown schema exit %d; files unchanged", gwapi.ExitInvalid, bad.Error, gwapi.ExitSchema)
	in := l.input(nil)
	start := time.Now()
	out, code := l.applyIn(t, in)
	if code != 0 || !out.OK || out.ConfigDigest != in.ConfigDigest {
		t.Fatalf("apply: exit %d %+v", code, out)
	}
	l.note("apply: ok in %v (claudam-gw says %d ms), changed %v, services %v", time.Since(start).Round(time.Second), out.DurationMs, out.Changed, out.Services)
	st := l.status(t)
	if st.ConfigDigest == nil || *st.ConfigDigest != in.ConfigDigest || !st.FilesIntact || st.SecretVersion != 1 {
		t.Fatalf("status after apply: %+v", st)
	}
	for _, p := range []string{"7890", "7891", "5353", "1080", "2222"} {
		if !st.Listeners[p] {
			t.Fatalf("listener %s missing: %+v", p, st.Listeners)
		}
	}
	l.note("status: services %v, conntrack %+v, memAvailable %d KB, versions %+v", st.Services, st.Conntrack, st.MemAvailableKB, st.Versions)
	again, code := l.applyIn(t, in)
	if code != 0 || !again.OK || len(again.Changed) != 0 {
		t.Fatalf("second apply not idempotent: exit %d %+v", code, again)
	}
	l.note("apply: same input again: nothing changed")
	sh(t, l.gw, time.Minute, `rc-update show default | grep -q sing-box`)
}

// ---------- 06 M4: claudam-gw selfcheck ----------

func (l *lab) selfcheckRun(t *testing.T) gwapi.SelfcheckOutput {
	t.Helper()
	r := l.gwTool(t, 10*time.Minute, nil, "selfcheck", "--rounds", "2", "--interval", "10", "--timeout", "15")
	var out gwapi.SelfcheckOutput
	if r.Exit != 0 || json.Unmarshal([]byte(strings.TrimSpace(r.Stdout)), &out) != nil {
		t.Fatalf("selfcheck: exit %d %q %q", r.Exit, r.Stdout, r.Stderr)
	}
	return out
}

func detail(o gwapi.SelfcheckOutput) string {
	if o.Detail == nil {
		return ""
	}
	return *o.Detail
}

func (l *lab) selfcheck(t *testing.T) {
	o := l.selfcheckRun(t)
	b, _ := json.Marshal(o.Checks)
	l.note("selfcheck: %s %s egress %s in %d ms; checks %s", o.Verdict, detail(o), o.EgressIP, o.DurationMs, b)
	if o.Verdict != gwapi.VerdictPass {
		t.Fatalf("selfcheck %s %s", o.Verdict, detail(o))
	}
	if o.EgressIP != l.pubIP {
		t.Fatalf("egress IP %s, this Mac is %s", o.EgressIP, l.pubIP)
	}
}

// ---------- the work VM's traffic through the gateway ----------

func (l *lab) forwarding(t *testing.T) {
	l.wk.Start(l.root)
	waitUp(t, l.wk, 15*time.Minute)
	out := sh(t, l.wk, 3*time.Minute, `set -u
echo "trace: $(curl -s -m 30 https://1.1.1.1/cdn-cgi/trace | grep '^ip=')"
echo "dns: $(dig +short +time=10 +tries=2 example.com A | head -3 | tr '\n' ' ')"
echo "aaaa: [$(dig +short +time=10 +tries=2 example.com AAAA | tr '\n' ' ')]"
if ping -c 1 -W 5 1.1.1.1 >/dev/null 2>&1; then echo "ping: passes"; else echo "ping: blocked"; fi
if curl -s -m 15 -o /dev/null http://10.0.2.2/; then echo "private: reachable"; else echo "private: blocked"; fi
`)
	l.note("work VM through the gateway: %s", strings.ReplaceAll(strings.TrimSpace(out), "\n", " | "))
	if !strings.Contains(out, "trace: ip="+l.pubIP) {
		t.Fatalf("work VM's traffic does not leave through the proxy:\n%s", out)
	}
	if !strings.Contains(out, "ping: blocked") || !strings.Contains(out, "aaaa: []") || strings.Contains(out, "dns: \n") {
		t.Fatalf("work VM checks:\n%s", out)
	}
}

// ---------- 06 M13: service ports, opened, added and closed ----------

func (l *lab) services(t *testing.T) {
	sh(t, l.wk, time.Minute, `for p in 3456 3459; do
	(while true; do printf 'HTTP/1.1 200 OK\r\nContent-Length: 5\r\nConnection: close\r\n\r\nport\n' | nc -l -p $p >/dev/null 2>&1; done </dev/null >/dev/null 2>&1 &)
done`)
	get := func(port int) string {
		c := http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
		var last string
		for range 3 { // nc serves one connection at a time
			r, err := c.Get(fmt.Sprintf("http://127.0.0.1:%d/", port))
			if err == nil {
				b, err := io.ReadAll(r.Body)
				r.Body.Close()
				if err == nil {
					return strings.TrimSpace(string(b))
				}
			}
			last = "no answer"
			time.Sleep(time.Second)
		}
		return last
	}
	pid := func() string { return strings.TrimSpace(sh(t, l.gw, time.Minute, `pidof sing-box`)) }
	open := func(ports ...int) gwapi.ApplyInput {
		return l.input(func(in *gwapi.ApplyInput) {
			if len(ports) > 0 {
				in.Services = &gwapi.Services{AllowFrom: hostAddr, Ports: ports}
			}
		})
	}
	apply := func(what string, in gwapi.ApplyInput, wantListener bool) {
		t.Helper()
		out, code := l.applyIn(t, in)
		if code != 0 || !out.OK {
			t.Fatalf("%s: exit %d %+v", what, code, out)
		}
		st := l.status(t)
		if st.Listeners["7892"] != wantListener || !st.FilesIntact || *st.ConfigDigest != in.ConfigDigest {
			t.Fatalf("%s: status %+v", what, st)
		}
		l.note("services: %s: changed %v in %d ms, 7892 listens: %v", what, out.Changed, out.DurationMs, st.Listeners["7892"])
	}
	closed := sh(t, l.gw, time.Minute, filesHash)
	if g := get(svcPort); g != "no answer" {
		t.Fatalf("3456 answers before it is open: %q", g)
	}
	apply("open 3456", open(3456), true)
	if a, b := get(svcPort), get(svcPort2); a != "port" || b != "no answer" {
		t.Fatalf("3456 open, 3459 not: got %q and %q", a, b)
	}
	before := pid()
	apply("add 3459", open(3456, 3459), true)
	if after := pid(); after != before {
		t.Fatalf("adding a port restarted sing-box: %s then %s", before, after)
	}
	if a, b := get(svcPort), get(svcPort2); a != "port" || b != "port" {
		t.Fatalf("both open: got %q and %q", a, b)
	}

	// The gateway comes back by itself with the ports open and recipe 4's
	// connection tracking.
	boot := sh(t, l.gw, time.Minute, `cat /proc/sys/kernel/random/boot_id`)
	_ = shR(t, l.gw, time.Minute, `(sleep 2; reboot) >/dev/null 2>&1 </dev/null &`)
	deadline := time.Now().Add(10 * time.Minute)
	for {
		time.Sleep(5 * time.Second)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		r, err := l.gw.QGA.Sh(ctx, `[ "$(cat /proc/sys/kernel/random/boot_id)" != "`+strings.TrimSpace(boot)+`" ] && pidof sing-box`)
		cancel()
		if err == nil && r.Exit == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the gateway did not come back\nconsole:\n%s", l.gw.Console())
		}
	}
	time.Sleep(5 * time.Second)
	if a, b := get(svcPort), get(svcPort2); a != "port" || b != "port" {
		t.Fatalf("after a reboot: got %q and %q", a, b)
	}
	ct := strings.Join(strings.Fields(sh(t, l.gw, time.Minute, `cd /proc/sys/net
cat netfilter/nf_conntrack_max netfilter/nf_conntrack_buckets netfilter/nf_conntrack_tcp_timeout_time_wait ipv4/tcp_max_syn_backlog`)), " ")
	l.note("services: after a reboot both answer; conntrack max, buckets, TIME_WAIT and the SYN backlog: %s", ct)
	if ct != "65536 16384 30 1024" {
		t.Fatalf("connection tracking after a reboot: %s", ct)
	}

	apply("close both", open(), false)
	if a, b := get(svcPort), get(svcPort2); a != "no answer" || b != "no answer" {
		t.Fatalf("closed: got %q and %q", a, b)
	}
	if now := sh(t, l.gw, time.Minute, filesHash); now != closed {
		t.Fatalf("closing the last port does not bring the files back:\n%s\n%s", closed, now)
	}
}

// ---------- 06 M4: a service that does not come up is restored ----------

func (l *lab) restore(t *testing.T) {
	prev := l.status(t)
	before := sh(t, l.gw, time.Minute, filesHash)
	// Something else holds sing-box's redirect port: the new config passes
	// sing-box check but the service cannot listen.
	sh(t, l.gw, time.Minute, `rc-service sing-box stop >/dev/null 2>&1; (nc -lk -p 7890 </dev/null >/dev/null 2>&1 &) ; sleep 1; netstat -ltn | grep -q ':7890 '`)
	in := l.input(func(in *gwapi.ApplyInput) { in.Limits.MaxConnections = 1024 })
	out, code := l.applyIn(t, in)
	l.note("restore: apply with port 7890 taken: exit %d %+v", code, out)
	diag := sh(t, l.gw, 2*time.Minute, `set +e
p1=$(pidof sing-box); sleep 5; p2=$(pidof sing-box)
echo "status: $(rc-service sing-box status 2>&1 | tr '\n' ' ')"
echo "sing-box pids: [$p1] then [$p2]"
echo "7890 held by: $(netstat -ltnp 2>/dev/null | grep ':7890 ' | awk '{print $NF}' | tr '\n' ' ')"
echo "log: $(tail -n 3 /var/log/sing-box.log 2>/dev/null | cut -c1-200 | tr '\n' ' ')"
`)
	l.note("restore: diagnosis: %s", strings.ReplaceAll(strings.TrimSpace(diag), "\n", " | "))
	if code == 0 || out.OK {
		t.Fatalf("apply succeeded although sing-box cannot listen: %+v", out)
	}
	if after := sh(t, l.gw, time.Minute, filesHash); after != before {
		t.Fatalf("files not restored:\n%s\n%s", before, after)
	}
	sh(t, l.gw, time.Minute, `pkill -f 'nc -lk -p 7890' || true; sleep 1`)
	r := l.gwTool(t, 60*time.Second*slow, nil, "restart-services")
	var ro gwapi.RestartOutput
	_ = json.Unmarshal([]byte(strings.TrimSpace(r.Stdout)), &ro)
	st := l.status(t)
	l.note("restore: after freeing the port, restart-services exit %d %+v; status digest %v intact %v", r.Exit, ro, *st.ConfigDigest == *prev.ConfigDigest, st.FilesIntact)
	if r.Exit != 0 || !ro.OK || !st.FilesIntact || *st.ConfigDigest != *prev.ConfigDigest {
		t.Fatalf("not back to the previous config: %+v %+v", ro, st)
	}
}

// ---------- 06 M4: the four selfcheck outcomes ----------

func (l *lab) failures(t *testing.T) {
	// Wrong password.
	good := l.pass
	l.secVer++
	l.pass = "pw-" + randHex(12)
	l.secrets = append(l.secrets, l.pass)
	if out, code := l.applyIn(t, l.input(nil)); code != 0 || !out.OK {
		t.Fatalf("apply wrong password: %d %+v", code, out)
	}
	o := l.selfcheckRun(t)
	l.note("failures: wrong password -> %s %s", o.Verdict, detail(o))
	if o.Verdict != gwapi.VerdictProxyAuthFailed {
		t.Fatalf("wrong password: %s %s", o.Verdict, detail(o))
	}
	l.pass = good
	l.secVer++
	if out, code := l.applyIn(t, l.input(nil)); code != 0 || !out.OK {
		t.Fatalf("apply good password: %d %+v", code, out)
	}
	// No UDP.
	l.proxy.NoUDP.Store(true)
	o = l.selfcheckRun(t)
	l.proxy.NoUDP.Store(false)
	l.note("failures: proxy refuses UDP -> %s %s", o.Verdict, detail(o))
	if o.Verdict != gwapi.VerdictProxyNoUDP || detail(o) != gwapi.DetailRefused {
		t.Fatalf("no UDP: %s %s", o.Verdict, detail(o))
	}
	// Proxy down.
	l.proxy.Close()
	o = l.selfcheckRun(t)
	l.note("failures: proxy stopped -> %s %s", o.Verdict, detail(o))
	srv, err := socks5.Start(l.user, l.pass, fmt.Sprintf("127.0.0.1:%d", l.port))
	if err != nil {
		t.Fatal(err)
	}
	relay := netip.MustParseAddr(hostAddr)
	srv.RelayIP.Store(&relay)
	l.proxy = srv
	if o.Verdict != gwapi.VerdictProxyUnreachable || detail(o) != gwapi.DetailConnectFailed {
		t.Fatalf("proxy down: %s %s", o.Verdict, detail(o))
	}
	o = l.selfcheckRun(t)
	l.note("failures: proxy back -> %s", o.Verdict)
	if o.Verdict != gwapi.VerdictPass {
		t.Fatalf("after the failures: %s %s", o.Verdict, detail(o))
	}
}

// ---------- 06 M4: no password in the gateway's logs ----------

func (l *lab) secretsNotLogged(t *testing.T) {
	// The passwords travel on stdin (the script), never on a command line.
	var b strings.Builder
	b.WriteString("set -u\ncat > /tmp/.pw <<'EOF'\n")
	for _, s := range l.secrets {
		b.WriteString(s + "\n")
	}
	b.WriteString(`EOF
hits=""
for d in /var/log /etc /root /tmp /var/lib; do
	h=$(grep -rlF -f /tmp/.pw "$d" 2>/dev/null | grep -v -e '^/tmp/.pw$' -e '^/etc/sing-box/config.json$' -e '^/etc/claudam-gw/backup/')
	[ -n "$h" ] && hits="$hits $h"
done
dmesg | grep -qF -f /tmp/.pw && hits="$hits dmesg"
logread 2>/dev/null | grep -qF -f /tmp/.pw && hits="$hits logread"
rm -f /tmp/.pw
ls -l /var/log
echo "hits:[$hits]"
`)
	out := sh(t, l.gw, 2*time.Minute, b.String())
	l.note("secrets: %s", strings.ReplaceAll(strings.TrimSpace(out), "\n", " | "))
	if !strings.Contains(out, "hits:[]") {
		t.Fatalf("a password was found outside the sing-box config: %s", out)
	}
	// The Guest Agent did log commands (04 §6.8): show it only logged argv.
	logs := sh(t, l.gw, time.Minute, `grep -h guest-exec /var/log/messages 2>/dev/null | tail -3 || true`)
	l.note("secrets: Guest Agent log lines: %s", strings.ReplaceAll(strings.TrimSpace(logs), "\n", " | "))
}
