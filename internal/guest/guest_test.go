package guest

import (
	"bytes"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"claudam/internal/guest/gwapi"
	"claudam/internal/resources"
)

func gwSpec() *resources.TemplateSpec {
	return &resources.TemplateSpec{State: "Present", Role: resources.RoleGateway, VMID: 19001, Storage: "local", BuildAddress: "10.200.1.9/24",
		Recipe: resources.RecipeSpec{Version: gwapi.RecipeVersion, SingBox: &resources.ArtifactRef{
			URL:      "https://github.com/SagerNet/sing-box/releases/download/v1.14.8/sing-box-1.14.8-linux-amd64-musl.tar.gz",
			Checksum: "sha256:b7d7d02a8a91e0173988acf345454e982feedb9d97a17e92eca787f17207dbee"}},
		Sizes: resources.Sizes{Cores: 1, MemoryMiB: 512, DiskGiB: 2}}
}

func apSpec() *resources.TemplateSpec {
	return &resources.TemplateSpec{State: "Present", Role: resources.RoleAccess, VMID: 19003, Storage: "local", BuildAddress: "10.200.1.9/24",
		Recipe: resources.RecipeSpec{Version: 2}, Sizes: resources.Sizes{Cores: 2, MemoryMiB: 2048, DiskGiB: 4}}
}

// readISO checks the image by its bytes: go-diskfs's reader fails on
// macOS, and the real check (Linux mounts it, blkid reads the label, Rock
// Ridge names survive) was done once with a Linux container (07 §2).
func readISO(t *testing.T, img []byte) string {
	t.Helper()
	const pvd = 16 * 2048
	if len(img) < pvd+2048 || img[pvd] != 1 || string(img[pvd+1:pvd+6]) != "CD001" {
		t.Fatal("no primary volume descriptor")
	}
	label := strings.TrimRight(string(img[pvd+40:pvd+72]), " \x00")
	return label
}

func TestBuildISO(t *testing.T) {
	fake := append([]byte("\x7fELF"), bytes.Repeat([]byte{0}, 4096)...)
	for _, role := range []string{resources.RoleGateway, resources.RoleWork, resources.RoleAccess} {
		files, err := BuildISOFiles(role, 19001, "10.200.1.9/24", "10.200.1.1", fake)
		if err != nil {
			t.Fatal(err)
		}
		img, err := BuildISO(t.TempDir(), files)
		if err != nil {
			t.Fatal(err)
		}
		label := readISO(t, img)
		if label != ISOLabel {
			t.Fatalf("%s: label %q", role, label)
		}
		for _, f := range files {
			if !bytes.Contains(img, f.Data) {
				t.Fatalf("%s: %s not in the image", role, f.Path)
			}
			// Rock Ridge keeps the long, lower-case names (NM entries).
			if base := filepath.Base(f.Path); !bytes.Contains(img, []byte(base)) {
				t.Fatalf("%s: name %s not in the image", role, base)
			}
		}
		paths := map[string][]byte{}
		for _, f := range files {
			paths[f.Path] = f.Data
		}
		// The access point is built like the gateway: a shell user-data
		// and its binary under claudam/ (04 §8.3, §14.9).
		if role != resources.RoleWork && !bytes.HasPrefix(paths["user-data"], []byte("#!/bin/sh\n")) {
			t.Fatalf("%s: user-data is not a shell script", role)
		}
		bin := map[string]string{resources.RoleGateway: "claudam/claudam-gw", resources.RoleAccess: "claudam/claudam-ap"}[role]
		if bin != "" && !bytes.Equal(paths[bin], fake) {
			t.Fatalf("%s: %s missing", role, bin)
		}
		if _, ok := paths["claudam/claudam-gw"]; ok && role == resources.RoleAccess {
			t.Fatal("claudam-gw on the access point ISO")
		}
		if role == resources.RoleWork && !bytes.Contains(img, []byte(`mac_address: "bc:24:11:00:4a:39"`)) {
			t.Fatal("network-config has no MAC")
		}
	}
}

// Every script parses as POSIX shell.
func TestRecipeScriptsParse(t *testing.T) {
	g, err := RecipeFor(gwSpec())
	if err != nil {
		t.Fatal(err)
	}
	ws := gwSpec()
	ws.Role, ws.Recipe.SingBox, ws.Recipe.Version = resources.RoleWork, nil, 1
	w, err := RecipeFor(ws)
	if err != nil {
		t.Fatal(err)
	}
	probe, err := WorkProbe(WorkProbeParams{ExpectIP: "1.2.3.161", GwoutGW: "10.200.1.1", PlatGW: "10.221.1.1", RelayPort: 2222})
	if err != nil {
		t.Fatal(err)
	}
	a, err := RecipeFor(apSpec())
	if err != nil {
		t.Fatal(err)
	}
	scripts := map[string]string{"probe": string(probe)}
	for _, r := range []Recipe{g, w, a} {
		for _, c := range append(append(append([]Command{}, r.Install...), r.Seal...), r.Packages) {
			scripts[r.Role+"/"+c.Name] = c.Script
			if c.Timeout <= 0 {
				t.Fatalf("%s/%s has no timeout", r.Role, c.Name)
			}
		}
	}
	for name, s := range scripts {
		// PVE's input-data only carries ASCII intact (07 §2.1).
		for i, b := range []byte(s) {
			if b >= 0x80 {
				t.Fatalf("%s: byte %d is not ASCII: %q", name, i, s[max(0, i-30):min(len(s), i+10)])
			}
		}
		cmd := exec.Command("sh", "-n")
		cmd.Stdin = strings.NewReader(s)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s does not parse: %v\n%s", name, err, out)
		}
	}
	if !strings.Contains(scripts["Gateway/packages"], "b7d7d02a8a91e0173988acf345454e982feedb9d97a17e92eca787f17207dbee  sing-box.tgz") {
		t.Fatal("sing-box checksum not in the install script")
	}
	if g.ResizeGiB != 2 || w.ResizeGiB != 0 || !w.CloudInitDisk || g.CloudInitDisk || a.ResizeGiB != 4 || a.CloudInitDisk {
		t.Fatalf("recipe flags %+v %+v %+v", g, w, a)
	}
	var names []string
	for _, c := range a.Install {
		names = append(names, c.Name)
	}
	if strings.Join(names, ",") != "resize,packages,files,selftest" || a.Install[0].Script != resizeCommand(4).Script || a.Role != resources.RoleAccess {
		t.Fatalf("access recipe %v", names)
	}
	// 04 §14.9: the access point upgrades the image's openssh; the gateway
	// removes openssh while sealing and keeps the plain apk add.
	if !strings.Contains(a.Install[1].Script, "apk add --no-cache --upgrade qemu-guest-agent openssh-server openssh-client ") {
		t.Fatalf("access packages step does not upgrade:\n%s", a.Install[1].Script)
	}
	if !strings.Contains(a.Install[1].Script, "apk upgrade --no-cache $(apk info 2>/dev/null | grep '^openssh')\n") {
		t.Fatalf("access packages step leaves the image's openssh packages:\n%s", a.Install[1].Script)
	}
	if strings.Contains(scripts["Gateway/packages"], "--upgrade") || strings.Contains(scripts["Work/packages"], "--upgrade") {
		t.Fatal("only the access recipe upgrades installed packages")
	}
	// The python part of the probe compiles.
	if py, err := exec.LookPath("python3"); err == nil {
		src := string(probe)
		src = src[strings.Index(src, "<<'PY'\n")+7 : strings.LastIndex(src, "PY\n")]
		cmd := exec.Command(py, "-c", "import sys; compile(sys.stdin.read(), 'probe', 'exec')")
		cmd.Stdin = strings.NewReader(src)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("probe python: %v\n%s", err, out)
		}
	}
}

func TestRecipeRefusals(t *testing.T) {
	s := gwSpec()
	s.Recipe.Version = 5
	if _, err := RecipeFor(s); err == nil {
		t.Fatal("unknown recipe accepted")
	}
	// The gateway's recipe 2 is retired by recipe 3 (08 rule 5.19), 3 by 4
	// (08 rule 5.20).
	for _, v := range []int{2, 3} {
		s = gwSpec()
		s.Recipe.Version = v
		if r, err := RecipeFor(s); err != nil || !r.Retired || r.Version != v {
			t.Fatalf("gateway recipe %d: %+v %v", v, r.Retired, err)
		}
	}
	// Recipe 1 (ccgw, ccap) is retired: still carried for the templates
	// built with it, never built again (08 rule 3.5).
	for _, s := range []*resources.TemplateSpec{gwSpec(), apSpec()} {
		s.Recipe.Version = 1
		r, err := RecipeFor(s)
		if err != nil || !r.Retired || r.Version != 1 {
			t.Fatalf("%s recipe 1: %+v %v", s.Role, r.Retired, err)
		}
	}
	if r, err := RecipeFor(gwSpec()); err != nil || r.Retired || r.Version != 4 {
		t.Fatalf("gateway recipe 4: retired %v, %v", r.Retired, err)
	}
	s = gwSpec()
	s.Recipe.SingBox = nil
	if _, err := RecipeFor(s); err == nil {
		t.Fatal("gateway without sing-box accepted")
	}
	s = apSpec()
	s.Recipe.SingBox = gwSpec().Recipe.SingBox
	if _, err := RecipeFor(s); err == nil {
		t.Fatal("access point with sing-box accepted")
	}
	s = apSpec()
	s.Recipe.Version = 3
	if _, err := RecipeFor(s); err == nil {
		t.Fatal("unknown access recipe accepted")
	}
	if _, err := WorkProbe(WorkProbeParams{ExpectIP: "x; reboot", GwoutGW: "10.200.1.1", PlatGW: "10.221.1.1", RelayPort: 2222}); err == nil {
		t.Fatal("bad probe parameter accepted")
	}
}

func TestParseWorkProbe(t *testing.T) {
	good := `{"schema":1,"ok":true,"checks":{"httpByIP":{"ok":true},"httpsByName":{"ok":true,"ips":["1.2.3.161","1.2.3.161"]},
"dnsReal":{"ok":true},"aaaaEmpty":{"ok":true},"udp":{"ok":true},"pingBlocked":{"ok":true},"privateBlocked":{"ok":true,"reachable":[]},"sshd":{"ok":true}},
"sshHostKeys":[{"type":"ssh-ed25519","key":"AAAAC3Nza","fingerprint":"SHA256:abc"}],"extra":"ignored"}`
	r, ok, err := ParseWorkProbe([]byte(good), false)
	if err != nil || !ok || len(r.SSHHostKeys) != 1 {
		t.Fatalf("good: %v %v %+v", ok, err, r)
	}
	bad := strings.Replace(good, `"pingBlocked":{"ok":true}`, `"pingBlocked":{"ok":false}`, 1)
	if _, ok, _ := ParseWorkProbe([]byte(bad), false); ok {
		t.Fatal("a failed check passed")
	}
	noEd := strings.Replace(good, "ssh-ed25519", "ssh-rsa", 1)
	if _, ok, _ := ParseWorkProbe([]byte(noEd), false); ok {
		t.Fatal("passed without an ed25519 key")
	}
	// ok:true at the top does not override a missing check.
	missing := strings.Replace(good, `"udp":{"ok":true},`, "", 1)
	if _, ok, _ := ParseWorkProbe([]byte(missing), false); ok {
		t.Fatal("passed with a missing check")
	}
	if _, _, err := ParseWorkProbe([]byte("not json"), false); err == nil {
		t.Fatal("garbage parsed")
	}
	// Recipe 3 gateways: pingAllowed replaces pingBlocked (04 §7.3).
	if _, ok, _ := ParseWorkProbe([]byte(good), true); ok {
		t.Fatal("pingBlocked passed where pingAllowed is required")
	}
	allowed := strings.Replace(good, `"pingBlocked"`, `"pingAllowed"`, 1)
	r, ok, err = ParseWorkProbe([]byte(allowed), true)
	if err != nil || !ok || !slices.Contains(r.Required, "pingAllowed") || slices.Contains(r.Required, "pingBlocked") {
		t.Fatalf("pingAllowed: %v %v %v", ok, err, r.Required)
	}
	if _, ok, _ := ParseWorkProbe([]byte(allowed), false); ok {
		t.Fatal("pingAllowed passed where pingBlocked is required")
	}
	if _, ok, _ := ParseWorkProbe([]byte(strings.Replace(allowed, `"pingAllowed":{"ok":true}`, `"pingAllowed":{"ok":false}`, 1)), true); ok {
		t.Fatal("a failed pingAllowed passed")
	}
}

func TestPickPackages(t *testing.T) {
	out := "musl-1.2.5-r10\nnftables-1.1.6-r0\nnftables-doc-1.1.6-r0\nqemu-guest-agent-10.1.0-r1\nchrony-4.8-r0\n"
	got := PickPackages(out, gatewayPackages)
	want := []string{"nftables-1.1.6-r0", "qemu-guest-agent-10.1.0-r1", "chrony-4.8-r0"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("%v", got)
	}
}

func TestParseInventory(t *testing.T) {
	out := "nftables-1.1.6-r0\nqemu-guest-agent-10.1.0-r1\n#sing-box 1.14.8\n#claudam-gw 0.4.0\n#claudam-gw bad value\n"
	inv := ParseInventory(out, gatewayPackages)
	if inv.SingBox != "1.14.8" || inv.GW != "0.4.0" || inv.AP != "" || len(inv.Packages) != 2 {
		t.Fatalf("%+v", inv)
	}
	// openssh-client is virtual: the manifest records its provider, and
	// openssh-server-common is not openssh-server (04 §14.9).
	out = "openssh-server-10.3_p1-r2\nopenssh-server-common-10.3_p1-r2\nopenssh-client-default-10.3_p1-r2\n#claudam-ap 0.5.0\n#claudam-ap \n"
	inv = ParseInventory(out, accessManifestPackages)
	if inv.AP != "0.5.0" || strings.Join(inv.Packages, ",") != "openssh-server-10.3_p1-r2,openssh-client-default-10.3_p1-r2" {
		t.Fatalf("%+v", inv)
	}
	if inv := ParseInventory("#sing-box $(rm -rf /)\n", gatewayPackages); inv.SingBox != "" {
		t.Fatalf("unsafe version accepted: %+v", inv)
	}
}

// TestWorkProbeVariables guards the hand-off between the header WorkProbe
// writes, the shell part and the Python part: every variable Python reads
// is exported, and every exported variable is assigned. The M11 rename
// left the header writing CCPLAT_GW while the script read PLAT_GW, so
// privateBlocked failed with a KeyError on every new tenant.
func TestWorkProbeVariables(t *testing.T) {
	probe, err := WorkProbe(WorkProbeParams{ExpectIP: "1.2.3.161", GwoutGW: "10.200.1.1", PlatGW: "10.221.1.1", RelayPort: 2222})
	if err != nil {
		t.Fatal(err)
	}
	s := string(probe)
	exported := map[string]bool{}
	for _, line := range strings.Split(s, "\n") {
		if rest, ok := strings.CutPrefix(line, "export "); ok {
			for _, n := range strings.Fields(rest) {
				exported[n] = true
			}
		}
	}
	if len(exported) == 0 {
		t.Fatal("the probe exports nothing")
	}
	for n := range exported {
		if !regexp.MustCompile(`(?m)(^|[\s;])` + n + `=`).MatchString(s) {
			t.Errorf("%s is exported but never assigned", n)
		}
	}
	reads := regexp.MustCompile(`os\.environ(?:\.get\(|\[)"([A-Z_]+)"`).FindAllStringSubmatch(s, -1)
	if len(reads) == 0 {
		t.Fatal("found no os.environ reads; the pattern is out of date")
	}
	for _, m := range reads {
		if !exported[m[1]] {
			t.Errorf("Python reads %s, which the shell does not export", m[1])
		}
	}
	for _, want := range []string{"EXPECT_IP=1.2.3.161\n", "GWOUT_GW=10.200.1.1\n", "PLAT_GW=10.221.1.1\n", "RELAY_PORT=2222\n", "PING_ALLOWED=0\n"} {
		if !strings.Contains(s, want) {
			t.Errorf("header lacks %q", want)
		}
	}
}
