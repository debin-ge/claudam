package guest

import (
	"bytes"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"claudam/internal/guest/apapi"
	"claudam/internal/guest/gwapi"
	"claudam/internal/resources"
)

// Every embedded access point file is installed where 04 §14.8 says, and
// the time-sync files are the gateway's own bytes.
func TestAccessFiles(t *testing.T) {
	files, err := AccessFiles([]byte("claudam-ap"))
	if err != nil {
		t.Fatal(err)
	}
	byDest := map[string]File{}
	byName := map[string]bool{}
	for _, f := range files {
		if byName[f.Name] {
			t.Fatalf("two files named %s on the ISO", f.Name)
		}
		byDest[f.Dest], byName[f.Name] = f, true
	}
	embedded, err := fs.Glob(accessFS, "files/access/*")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range embedded {
		if n := strings.TrimPrefix(p, "files/access/"); !byName[n] {
			t.Errorf("%s is embedded but not installed", n)
		}
	}
	if f := byDest[apapi.Bin]; string(f.Data) != "claudam-ap" || f.Mode != 0o755 {
		t.Fatalf("claudam-ap %+v", f)
	}
	gw, err := GatewayFiles([]byte("claudam-gw"))
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range gw {
		switch g.Dest {
		case "/etc/chrony/chrony.conf", "/etc/conf.d/chronyd", "/etc/modules", "/etc/periodic/15min/logrotate":
			if !bytes.Equal(byDest[g.Dest].Data, g.Data) {
				t.Errorf("%s differs from the gateway's", g.Dest)
			}
		}
	}
	if got := string(byDest["/etc/conf.d/syslog"].Data); !strings.Contains(got, "\nSYSLOGD_OPTS=\"-t -s 0\"\n") {
		t.Fatalf("conf.d/syslog %q", got)
	}
	lr := string(byDest["/etc/logrotate.d/claudam-ap"].Data)
	for _, w := range []string{"/var/log/messages {", "\tdaily\n", "\tmaxsize 20M\n", "\trotate 30\n", "\tnodateext\n", "\tcompress\n", "\tdelaycompress\n", "\tcreate 0600 root root\n"} {
		if !strings.Contains(lr, w) {
			t.Errorf("logrotate-claudam-ap lacks %q", w)
		}
	}
	// copytruncate would drop lines written between the copy and the
	// truncate; syslogd reopens the renamed file instead.
	if strings.Contains(lr, "copytruncate") {
		t.Error("logrotate-claudam-ap uses copytruncate")
	}
	nft := string(byDest["/etc/nftables.nft"].Data)
	if !strings.Contains(nft, "flush ruleset\ntable inet claudam-ap {") || strings.Count(nft, "policy drop;") != 2 ||
		strings.Count(nft, "accept") != 4 || strings.Contains(nft, "tcp dport") {
		t.Fatalf("initial rules:\n%s", nft)
	}
}

// Each role numbers its recipes from 1 (04 §14.9).
func TestSupportedRecipe(t *testing.T) {
	for _, c := range []struct {
		role string
		v    int
		ok   bool
	}{
		{resources.RoleGateway, gwapi.RecipeVersion, true},
		{resources.RoleGateway, 2, true},
		{resources.RoleGateway, 3, true},
		{resources.RoleGateway, gwapi.LegacyRecipeVersion, true},
		{resources.RoleGateway, 0, false},
		{resources.RoleWork, 1, true},
		{resources.RoleAccess, apapi.RecipeVersion, true},
		{resources.RoleAccess, apapi.RecipeVersion + 1, false},
		{resources.RoleGateway, gwapi.RecipeVersion + 1, false},
		{resources.RoleWork, 2, false},
		{"Other", 1, false},
	} {
		if got := SupportedRecipe(c.role, c.v); got != c.ok {
			t.Errorf("SupportedRecipe(%s, %d) = %v", c.role, c.v, got)
		}
	}
}

// The files step keeps /etc/claudam-ap readable: claudam-ap connect runs as the tenant
// account and reads relay/ and known/ under it (04 §14.8).
func TestAccessFilesScript(t *testing.T) {
	s := accessFilesScript()
	for _, w := range []string{
		"install -d -m 0755 /usr/local/sbin /etc/chrony /etc/logrotate.d /etc/periodic/15min /etc/claudam-ap\n",
		"install -m 0755 /mnt/claudam/claudam/logrotate-15min /etc/periodic/15min/logrotate\n",
		"install -m 0755 /mnt/claudam/claudam/claudam-ap /usr/local/sbin/claudam-ap\n",
		"install -m 0644 /mnt/claudam/claudam/syslog.confd /etc/conf.d/syslog\n",
		"grep -q '^claudamtenant:' /etc/group || addgroup -S claudamtenant\n",
		"rc-update add syslog boot",
		`rc-update del sshd "$l"`,
	} {
		if !strings.Contains(s, w) {
			t.Errorf("files step lacks %q", w)
		}
	}
	if strings.Contains(s, "ssh-keygen") || strings.Contains(s, "rc-update add sshd") {
		t.Error("files step makes host keys or starts the image's sshd")
	}
}

// The self-test checks the exact text claudam-ap writes: its here-documents,
// run by sh, produce common.conf and a group configuration byte for byte.
func TestAccessSelfTestConfig(t *testing.T) {
	s := accessSelfTest()
	start := strings.Index(s, `cat > "$d/common.conf"`)
	endMark := "\n" + selfTestGroup + "\n"
	end := strings.Index(s, endMark)
	if start < 0 || end < 0 {
		t.Fatal("self-test has no configuration here-documents")
	}
	dir := t.TempDir()
	cmd := exec.Command("sh", "-c", "set -eu\nd="+dir+"\n"+s[start:end+len(endMark)])
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	common, err := os.ReadFile(filepath.Join(dir, "common.conf"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(common, apapi.SSHDCommonConf()) {
		t.Fatalf("common.conf differs:\n%s", common)
	}
	group, err := os.ReadFile(filepath.Join(dir, "sshd.conf"))
	if err != nil {
		t.Fatal(err)
	}
	want := apapi.SSHDGroupConf(selfTestDir+"/common.conf", "127.0.0.1:20000", selfTestDir+"/hostkey", selfTestAccount, selfTestDir+"/sshd.pid")
	if !bytes.Equal(group, want) {
		t.Fatalf("group configuration differs:\n%s", group)
	}
	if !strings.Contains(string(common), "AuthorizedKeysFile /etc/claudam-ap/keys/%u\n") {
		t.Fatal("%u did not survive")
	}
	if !strings.Contains(s, `/usr/sbin/sshd -t -f "$d/sshd.conf"`) || !strings.Contains(s, `ssh-keygen -q -t ed25519 -N '' -C '' -f "$d/hostkey"`) {
		t.Fatal("self-test does not run sshd -t on a throwaway key")
	}
	// The throwaway key is removed on every path out.
	if strings.Count(s, `rm -rf "$d"`) < 3 {
		t.Fatal("self-test may leave its key behind")
	}
}

// Log size caps (04 §6.8, §14.9): maxsize only acts when logrotate runs,
// so both templates run it every 15 minutes, and nodateext keeps a second
// rotation on the same day from being skipped (Alpine's logrotate.conf
// turns dateext on; 07 §6).
func TestLogCaps(t *testing.T) {
	gw, err := GatewayFiles([]byte("claudam-gw"))
	if err != nil {
		t.Fatal(err)
	}
	ap, err := AccessFiles([]byte("claudam-ap"))
	if err != nil {
		t.Fatal(err)
	}
	for _, set := range []struct {
		role  string
		files []File
		conf  string
	}{{"gateway", gw, "/etc/logrotate.d/sing-box"}, {"access", ap, "/etc/logrotate.d/claudam-ap"}} {
		byDest := map[string]File{}
		for _, f := range set.files {
			byDest[f.Dest] = f
		}
		job, ok := byDest["/etc/periodic/15min/logrotate"]
		if !ok || job.Mode != 0o755 || !strings.HasPrefix(string(job.Data), "#!/bin/sh\n") ||
			!strings.Contains(string(job.Data), "\n/usr/sbin/logrotate /etc/logrotate.conf\n") {
			t.Errorf("%s: 15-minute job %+v", set.role, job)
		}
		lr := string(byDest[set.conf].Data)
		for _, w := range []string{"\tmaxsize 20M\n", "\trotate 30\n", "\tnodateext\n"} {
			if !strings.Contains(lr, w) {
				t.Errorf("%s: %s lacks %q", set.role, set.conf, w)
			}
		}
	}
	if s := gatewayFilesScript(); !strings.Contains(s, "install -d -m 0755 /etc/chrony /etc/logrotate.d /etc/periodic/15min /usr/local/sbin\n") ||
		!strings.Contains(s, "install -m 0755 /mnt/claudam/claudam/logrotate-15min /etc/periodic/15min/logrotate\n") {
		t.Errorf("gateway files step:\n%s", s)
	}
}
