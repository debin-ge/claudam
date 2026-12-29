package guest

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"claudam/internal/resources"
	"claudam/internal/resources/fixture"
)

func TestInstallStartLayout(t *testing.T) {
	for _, it := range fixture.SoftwareItems() {
		b, err := InstallStart(it)
		if err != nil {
			t.Fatal(err)
		}
		s := string(b)
		if !strings.HasPrefix(s, "NAME="+it.Name+"\nREV=1\nTIMEOUT=") {
			t.Errorf("%s: header: %q", it.Name, s[:40])
		}
		for _, p := range []string{"@DELIM@", "@SCRIPT@", "@VERIFY@", "@RUNNER@", "@TAIL@"} {
			if strings.Contains(s, p) {
				t.Errorf("%s: placeholder %s left", it.Name, p)
			}
		}
		// The script goes in verbatim between two delimiter lines.
		d := heredocDelimiter(strings.TrimRight(it.Script, "\n"), it.Verify)
		want := "<<'" + d + "'\n" + strings.TrimRight(it.Script, "\n") + "\n" + d + "\n"
		if !strings.Contains(s, want) {
			t.Errorf("%s: script not embedded verbatim", it.Name)
		}
		if !strings.Contains(s, "<<'"+d+"'\n"+it.Verify+"\n"+d+"\n") {
			t.Errorf("%s: verify not embedded verbatim", it.Name)
		}
		if strings.Count(s, "\n"+d+"\n") != 3 {
			t.Errorf("%s: want 3 here-documents", it.Name)
		}
	}
}

func TestInstallShellSize(t *testing.T) {
	// 04 §7.3a: the shell without an item is about 2 KiB; with the largest
	// item it stays well inside input-data's 64 KiB.
	b, err := installStartScript("x", 1, 60, "true", "true")
	if err != nil {
		t.Fatal(err)
	}
	if len(b) > 3*1024 {
		t.Errorf("empty start is %d bytes", len(b))
	}
	big := resources.SoftwareItem{Name: "big", Revision: 1, TimeoutSeconds: 60,
		Script: strings.Repeat("x", resources.SoftwareScriptMaxBytes),
		Verify: strings.Repeat("y", resources.SoftwareVerifyMaxBytes)}
	if b, err = InstallStart(big); err != nil || len(b) > MaxInstallInput {
		t.Errorf("largest item: %d bytes, %v", len(b), err)
	}
}

func TestHeredocDelimiterAvoidsContent(t *testing.T) {
	d := heredocDelimiter("echo hi", "true")
	// A script that contains the delimiter it would have got.
	script := "echo hi\n" + d + "\necho after\n"
	d2 := heredocDelimiter(script, "true")
	if strings.Contains(script, d2) || !strings.HasPrefix(d2, delimiterBase) {
		t.Fatalf("delimiter %q clashes", d2)
	}
	// When the first candidates are taken, a suffix.
	if got := pickDelimiter("X", "a X b", "X_1"); got != "X_2" {
		t.Fatalf("got %q, want X_2", got)
	}
	if got := pickDelimiter("X", "none"); got != "X" {
		t.Fatalf("got %q, want X", got)
	}
	// Different content, different delimiter: one item cannot guess it.
	if heredocDelimiter("a", "b") == heredocDelimiter("a", "c") {
		t.Fatal("delimiter does not depend on content")
	}
}

func TestInstallStartRejects(t *testing.T) {
	ok := fixture.SoftwareItems()[0]
	cases := map[string]func(*resources.SoftwareItem){
		"name with quote":  func(it *resources.SoftwareItem) { it.Name = "a'b" },
		"name with slash":  func(it *resources.SoftwareItem) { it.Name = "../x" },
		"zero revision":    func(it *resources.SoftwareItem) { it.Revision = 0 },
		"short timeout":    func(it *resources.SoftwareItem) { it.TimeoutSeconds = 5 },
		"verify two lines": func(it *resources.SoftwareItem) { it.Verify = "true\nfalse" },
		"script non-ascii": func(it *resources.SoftwareItem) { it.Script = "echo é\n" },
		"script with CR":   func(it *resources.SoftwareItem) { it.Script = "echo a\r\n" },
		"empty verify":     func(it *resources.SoftwareItem) { it.Verify = "" },
	}
	for name, mut := range cases {
		it := ok
		mut(&it)
		if _, err := InstallStart(it); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := installStartScript("x", 1, 60, "\n\n", "true"); err == nil {
		t.Error("blank script accepted")
	}
	if _, err := InstallStatus("A", 1); err == nil {
		t.Error("status: bad name accepted")
	}
	if _, err := InstallStatus("a", 0); err == nil {
		t.Error("status: zero revision accepted")
	}
}

func TestInstallStatusLayout(t *testing.T) {
	b, err := InstallStatus("nodejs", 2)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if !strings.HasPrefix(s, "NAME=nodejs\nREV=2\nset -eu\n") {
		t.Errorf("header: %q", s[:30])
	}
	if strings.Contains(s, "TIMEOUT=") || strings.Contains(s, "@") {
		t.Error("status carries a timeout or a placeholder")
	}
	if !strings.Contains(s, "f.tell() - 1024") {
		t.Error("tail size not filled in")
	}
}

// TestInstallShellSyntax runs sh -n (and python3's compiler on the
// embedded program) over both calls. The behaviour is tested against a
// real shell in install_shell_test.go.
func TestInstallShellSyntax(t *testing.T) {
	start, err := InstallStart(fixture.SoftwareItems()[1])
	if err != nil {
		t.Fatal(err)
	}
	status, err := InstallStatus("meridian", 1)
	if err != nil {
		t.Fatal(err)
	}
	for name, b := range map[string][]byte{"start": start, "status": status, "runner": []byte(installRunner)} {
		cmd := exec.Command("sh", "-n")
		cmd.Stdin = strings.NewReader(string(b))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%s: sh -n: %v: %s", name, err, out)
		}
	}
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no python3")
	}
	s := string(status)
	i := strings.Index(s, "<<'")
	j := strings.Index(s[i:], "\n")
	d := s[i+3 : i+j-1]
	prog := s[i+j+1 : strings.LastIndex(s, "\n"+d+"\n")+1]
	f := filepath.Join(t.TempDir(), "status.py")
	if err := os.WriteFile(f, []byte(prog), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(py, "-I", "-m", "py_compile", f).CombinedOutput(); err != nil {
		t.Errorf("python3: %v: %s", err, out)
	}
}

func TestParseInstall(t *testing.T) {
	type want struct {
		state, stage string
		exit         int
		seconds      int64
		tail         string
	}
	good := []struct {
		call InstallCall
		out  string
		want want
	}{
		{CallInstallStart, `{"schema":1,"state":"started"}` + "\n", want{state: "started", seconds: -1}},
		{CallInstallStart, `{"schema":1,"state":"running"}`, want{state: "running", seconds: -1}},
		{CallInstallStart, `{"schema":1,"state":"done","stage":"verify","exit":0,"seconds":42}`, want{"done", "verify", 0, 42, ""}},
		{CallInstallStatus, `{"schema": 1, "seconds": 3, "state": "running"}`, want{state: "running", seconds: 3}},
		{CallInstallStatus, `{"schema":1,"state":"absent"}`, want{state: "absent", seconds: -1}},
		{CallInstallStatus, `{"exit": 0, "schema": 1, "seconds": 9, "stage": "verify", "state": "done"}`, want{"done", "verify", 0, 9, ""}},
		{CallInstallStatus, `{"exit": 7, "schema": 1, "seconds": 1, "stage": "script", "state": "failed", "tail": "E: no\n"}`, want{"failed", "script", 7, 1, "E: no\n"}},
		{CallInstallStatus, `{"exit": 1, "schema": 1, "seconds": 1, "stage": "verify", "state": "failed", "tail": ""}`, want{"failed", "verify", 1, 1, ""}},
		{CallInstallStatus, `{"exit": 124, "schema": 1, "seconds": 600, "stage": "script", "state": "timeout", "tail": "x"}`, want{"timeout", "script", 124, 600, "x"}},
		{CallInstallStatus, `{"exit": 137, "schema": 1, "seconds": 610, "stage": "verify", "state": "timeout"}`, want{"timeout", "verify", 137, 610, ""}},
		// The shell filters the tail; the parser does it again.
		{CallInstallStatus, `{"exit": 2, "schema": 1, "stage": "script", "state": "failed", "tail": "a\u001b[31mb\tcé"}`, want{"failed", "script", 2, -1, "a?[31mb?c??"}},
	}
	for _, c := range good {
		got, err := ParseInstall(c.call, []byte(c.out))
		if err != nil {
			t.Errorf("%s: %v", c.out, err)
			continue
		}
		if g := (want{got.State, got.Stage, got.Exit, got.Seconds, got.Tail}); g != c.want {
			t.Errorf("%s: got %+v, want %+v", c.out, g, c.want)
		}
	}
	bad := []struct {
		call InstallCall
		out  string
	}{
		{CallInstallStatus, ``},
		{CallInstallStatus, `not json`},
		{CallInstallStatus, `[1]`},
		{CallInstallStatus, `{"schema":1,"state":"done"`},
		{CallInstallStatus, `{"schema":1,"state":"done"}{"schema":1,"state":"done"}`},
		{CallInstallStatus, `{"schema":1,"state":"done"} x`},
		{CallInstallStatus, `{"state":"done"}`},
		{CallInstallStatus, `{"schema":2,"state":"done"}`},
		{CallInstallStatus, `{"schema":"1","state":"done"}`},
		{CallInstallStatus, `{"schema":1}`},
		{CallInstallStatus, `{"schema":1,"state":"invalid"}`},
		{CallInstallStatus, `{"schema":1,"state":"DONE"}`},
		{CallInstallStatus, `{"schema":1,"state":"started"}`},
		{CallInstallStart, `{"schema":1,"state":"absent"}`},
		{CallInstallStart, `{"schema":1,"state":"failed","stage":"script","exit":1}`},
		{CallInstallStatus, `{"schema":1,"state":"done","extra":1}`},
		{CallInstallStatus, `{"schema":1,"state":"done","stage":"output"}`},
		{CallInstallStatus, `{"schema":1,"state":"done","exit":3}`},
		{CallInstallStatus, `{"schema":1,"state":"done","exit":-1}`},
		{CallInstallStatus, `{"schema":1,"state":"done","exit":256}`},
		{CallInstallStatus, `{"schema":1,"state":"done","exit":1.5}`},
		{CallInstallStatus, `{"schema":1,"state":"running","seconds":-1}`},
		{CallInstallStatus, `{"schema":1,"state":"running","seconds":99999999999}`},
		{CallInstallStatus, `{"schema":1,"state":"running","tail":""}`},
		{CallInstallStatus, `{"schema":1,"state":"done","stage":"verify","exit":0,"tail":"x"}`},
		{CallInstallStatus, `{"schema":1,"state":"failed","stage":"script"}`},
		{CallInstallStatus, `{"schema":1,"state":"failed","exit":1}`},
		{CallInstallStatus, `{"schema":1,"state":"failed","stage":"script","exit":0}`},
		{CallInstallStatus, `{"schema":1,"state":"timeout","stage":"script","exit":1}`},
		{CallInstallStatus, `{"schema":1,"state":"timeout","exit":124}`},
		{CallInstallStatus, `{"schema":1,"state":"failed","stage":"script","exit":1,"tail":"` + strings.Repeat("x", 1025) + `"}`},
		{CallInstallStatus, `{"schema":1,"state":"failed","stage":"script","exit":1,"tail":1}`},
		{CallInstallStatus, `{"schema":1,"state":"done","Schema":1}`},
		{CallInstallStatus, `{"schema":1,"State":"done"}`},
		{CallInstallStatus, `{"schema":1,"state":"done","seconds":1e2}`},
		{CallInstallStatus, `{"schema":1,"state":null}`},
		{CallInstallStatus, `{"schema":1,"state":"done",` + strings.Repeat(" ", 64*1024) + `}`},
	}
	for _, c := range bad {
		_, err := ParseInstall(c.call, []byte(c.out))
		if !errors.Is(err, ErrInstallOutput) {
			t.Errorf("%.60q: got %v, want ErrInstallOutput", c.out, err)
			continue
		}
		// The error never quotes what the VM said.
		if len(c.out) > 8 && strings.Contains(err.Error(), c.out) {
			t.Errorf("%.60q: error repeats the output", c.out)
		}
	}
}

// PVE's input-data only carries ASCII intact (07 §2.1): the shell itself
// must be ASCII, or every call is refused before it reaches the VM.
func TestInstallCallsAreASCII(t *testing.T) {
	start, err := InstallStart(resources.SoftwareItem{Name: "nodejs", Revision: 1, Script: "echo hi\n", Verify: "true", TimeoutSeconds: 60})
	if err != nil {
		t.Fatal(err)
	}
	status, err := InstallStatus("nodejs", 1)
	if err != nil {
		t.Fatal(err)
	}
	for name, s := range map[string][]byte{"start": start, "status": status} {
		for i, b := range s {
			if b >= 0x80 {
				t.Fatalf("%s: byte %d is not ASCII: %q", name, i, s[max(0, i-30):min(len(s), i+10)])
			}
		}
	}
}

func TestMeridianEnvelope(t *testing.T) {
	it := resources.SoftwareItem{Name: "meridian", Revision: 3, TimeoutSeconds: 90, Script: resources.MeridianInstallMark + "\ntrue", Verify: "true"}
	key := fixture.MeridianIdentity()
	if _, err := InstallStart(it); err == nil {
		t.Fatal("managed item without credential")
	}
	if _, err := InstallMeridianStart(it, 23456, resources.MeridianKeyData{}); err == nil {
		t.Fatal("accepted empty key")
	}
	if _, err := InstallMeridianStart(it, 23456, key); err == nil {
		t.Fatal("marker alone authorized delivery")
	}
	it.Script, it.Verify = resources.MeridianInstaller(23456), resources.MeridianVerify
	if _, err := InstallMeridianStart(it, 23457, key); err == nil {
		t.Fatal("wrong port authorized delivery")
	}
	b, err := InstallMeridianStart(it, 23456, key)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	start := strings.Index(s, `cat >"$S.sh.tmp"`)
	if strings.Count(s, key.Key) != 1 || start < 0 || strings.Contains(s[start:], key.Key) || strings.Index(s, key.Key) < strings.Index(s, "flock -n") {
		t.Fatal("credential outside locked setup")
	}
	c := exec.Command("sh", "-n")
	c.Stdin = strings.NewReader(s)
	if err := c.Run(); err != nil {
		t.Fatal(err)
	}
}
