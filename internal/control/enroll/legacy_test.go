package enroll

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"claudam/test/fakessh"
)

// toLegacy turns the enrolled host's layout into the one from before the
// rename to claudam (04 §15.1): /etc/cc-agent, /var/lib/cc-agent and
// /opt/cc-agent with the program cc-agent. Nothing named claudam is left.
func (v *env) toLegacy() {
	t := v.t
	t.Helper()
	r := v.host.Root
	for _, d := range []string{"/etc", "/var/lib", "/opt"} {
		if err := os.MkdirAll(r+d+"/claudam-agent", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(r+d+"/claudam-agent", r+d+"/cc-agent"); err != nil {
			t.Fatal(err)
		}
	}
	rel := r + "/opt/cc-agent/releases/1.0.0"
	for _, s := range []string{"", ".sig"} {
		if err := os.Rename(rel+"/claudam-agent"+s, rel+"/cc-agent"+s); err != nil {
			t.Fatal(err)
		}
	}
	v.link(rel)
	_ = os.RemoveAll(r + "/usr/local/lib/claudam-agent")
	units, _ := filepath.Glob(r + "/etc/systemd/system/claudam-*")
	for _, u := range units {
		_ = os.Remove(u)
	}
	installLegacyUnits(t, v.host)
	if left := v.claudamPaths(); len(left) > 0 {
		t.Fatalf("new layout left: %v", left)
	}
}

// legacyFiles are the old layout's scripts and units as the enroller
// installed them before the rename (testdata/legacy-layout holds them as
// they were in the tree before commit 8affee5).
var legacyFiles = []struct {
	name, path string
	mode       os.FileMode
}{
	{"agent-rollback.sh", "/usr/local/lib/cc-agent/agent-rollback.sh", 0o755},
	{"fw-rollback.sh", "/usr/local/lib/cc-agent/fw-rollback.sh", 0o755},
	{"cc-agent.service", "/etc/systemd/system/cc-agent.service", 0o644},
	{"cc-agent-rollback.service", "/etc/systemd/system/cc-agent-rollback.service", 0o644},
	{"cc-fw-guard.service", "/etc/systemd/system/cc-fw-guard.service", 0o644},
}

// installLegacyUnits puts the old layout's scripts and units on the fake
// host, with the old agent running and both old units enabled, and no unit
// of the new layout running or enabled.
func installLegacyUnits(t *testing.T, h *fakessh.Host) {
	t.Helper()
	for _, f := range legacyFiles {
		b, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "legacy-layout", f.name))
		if err != nil {
			t.Fatal(err)
		}
		p := h.Root + f.path
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, b, f.mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, f.mode); err != nil {
			t.Fatal(err)
		}
	}
	for _, u := range []struct {
		name            string
		active, enabled bool
	}{
		{"cc-agent.service", true, true}, {"cc-fw-guard.service", false, true},
		{"claudam-agent.service", false, false}, {"claudam-fw-guard.service", false, false},
	} {
		if err := h.SetUnit(u.name, u.active, u.enabled); err != nil {
			t.Fatal(err)
		}
	}
}

// link points current and last-confirmed of the old layout at dir.
func (v *env) link(dir string) {
	v.t.Helper()
	for _, l := range []string{"current", "last-confirmed"} {
		p := v.host.Root + "/opt/cc-agent/" + l
		_ = os.Remove(p)
		if err := os.Symlink(dir, p); err != nil {
			v.t.Fatal(err)
		}
	}
}

// claudamPaths lists what under the host's root is named after claudam.
func (v *env) claudamPaths() []string {
	var out []string
	_ = filepath.WalkDir(v.host.Root, func(p string, d os.DirEntry, err error) error {
		if err == nil && strings.Contains(d.Name(), "claudam") {
			out = append(out, strings.TrimPrefix(p, v.host.Root))
		}
		return nil
	})
	return out
}

// snapshot describes every file, directory and link under the host's root.
func (v *env) snapshot() string {
	var lines []string
	_ = filepath.WalkDir(v.host.Root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		fi, _ := os.Lstat(p)
		line := strings.TrimPrefix(p, v.host.Root) + " " + fi.Mode().String()
		switch {
		case fi.Mode()&os.ModeSymlink != 0:
			tgt, _ := os.Readlink(p)
			line += " -> " + tgt
		case fi.Mode().IsRegular():
			b, _ := os.ReadFile(p)
			line += fmt.Sprintf(" %q", b)
		}
		lines = append(lines, line)
		return nil
	})
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

// 04 §10.4, §15.1: on a host still in the layout from before the rename,
// the reinstall uses that layout's program name, links, trial.json, store
// and unit, and writes nothing of the new layout.
func TestReinstallOnLegacyLayout(t *testing.T) {
	v := setup(t)
	ctx := context.Background()
	const host = "pve01"
	v.enrolled()
	v.toLegacy()
	r := v.host.Root
	_ = os.MkdirAll(r+"/var/lib/cc-agent/upgrade", 0o700)
	_ = os.WriteFile(r+"/var/lib/cc-agent/agent.db", []byte("db"), 0o600)
	_ = os.WriteFile(r+"/var/lib/cc-agent/upgrade/trial.json", []byte("{}"), 0o600)
	// The version to install is not on the host; a failed upgrade left
	// both links at another one.
	_ = os.RemoveAll(r + "/opt/cc-agent/releases/1.0.0")
	_ = os.MkdirAll(r+"/opt/cc-agent/releases/2.0.0", 0o755)
	v.link(r + "/opt/cc-agent/releases/2.0.0")
	if err := v.db.UpdateAgentInfo(ctx, host, "1.0.0", 1, "boot-1"); err != nil {
		t.Fatal(err)
	}

	callsBefore := v.calls()
	if err := v.e.Reinstall(ctx, host, ReinstallOptions{ResetStore: true}); err != nil {
		t.Fatalf("%v (%s)", err, v.hostRow().EnrollError)
	}
	if b, _ := os.ReadFile(r + "/opt/cc-agent/releases/1.0.0/cc-agent"); string(b) != v.agent {
		t.Fatal("program not uploaded under the old name")
	}
	if _, err := os.Stat(r + "/opt/cc-agent/releases/1.0.0/cc-agent.sig"); err != nil {
		t.Fatal(err)
	}
	for _, l := range []string{"current", "last-confirmed"} {
		if tgt, err := os.Readlink(r + "/opt/cc-agent/" + l); err != nil || filepath.Base(tgt) != "1.0.0" {
			t.Fatalf("%s -> %s %v", l, tgt, err)
		}
	}
	if _, err := os.Stat(r + "/var/lib/cc-agent/upgrade/trial.json"); !os.IsNotExist(err) {
		t.Fatal("trial.json kept")
	}
	if m, _ := filepath.Glob(r + "/var/lib/cc-agent/agent.db.reset-*"); len(m) != 1 {
		t.Fatalf("store not kept aside: %v", m)
	}
	calls := strings.TrimPrefix(v.calls(), callsBefore)
	if !strings.Contains(calls, "systemctl stop cc-agent.service") || !strings.Contains(calls, "systemctl restart cc-agent.service") ||
		strings.Contains(calls, "claudam-agent.service") {
		t.Fatalf("calls: %s", calls)
	}
	if left := v.claudamPaths(); len(left) > 0 {
		t.Fatalf("new layout written: %v", left)
	}
	if h := v.hostRow(); h.EnrollStep != "Reinstall/"+StepDone || h.EnrollError != "" {
		t.Fatalf("host %+v", h)
	}

	// Renewing the certificate runs init, which refuses this layout: the
	// reinstall stops before it stops the agent, and nothing changes.
	snap, callsBefore, cmdsBefore := v.snapshot(), v.calls(), v.host.Commands()
	if err := v.e.Reinstall(ctx, host, ReinstallOptions{RenewCertificate: true}); !errors.Is(err, ErrLegacyLayout) {
		t.Fatalf("renewCertificate on the old layout: %v", err)
	}
	if v.calls() != callsBefore || v.snapshot() != snap {
		t.Fatalf("host touched: %s", strings.TrimPrefix(v.calls(), callsBefore))
	}
	for _, c := range strings.Split(strings.TrimPrefix(v.host.Commands(), cmdsBefore), "\n") {
		if c != "" && !strings.HasPrefix(c, "if [ -e ") {
			t.Fatalf("command beyond the layout check: %q", c)
		}
	}
	if h := v.hostRow(); !strings.Contains(h.EnrollError, "cc-agent layout") || h.Phase != PhaseConverging {
		t.Fatalf("host %+v", h)
	}
}

// 04 §15.1: an enrollment or re-enrollment of a host with /etc/cc-agent
// stops after the key login, before it writes anything: init would refuse
// only after the program, the units and agent.yaml were in place.
func TestEnrollRefusesLegacyLayout(t *testing.T) {
	v := setup(t)
	ctx := context.Background()
	r := v.host.Root
	_ = os.MkdirAll(r+"/etc/cc-agent", 0o700)
	_ = os.WriteFile(r+"/etc/cc-agent/agent.yaml", []byte("schema: 1\nnode: pve01\n"), 0o600)
	for _, reenroll := range []bool{false, true} {
		var pw []byte
		if !reenroll {
			pw = []byte(testPassword)
		}
		if err := v.e.Enroll(ctx, "pve01", pw, reenroll); !errors.Is(err, ErrLegacyLayout) {
			t.Fatalf("reenroll=%v: %v", reenroll, err)
		}
		if h := v.hostRow(); h.Phase != PhaseEnrollFailed || h.EnrollStep != StepKeyLogin || !strings.Contains(h.EnrollError, "cc-agent layout") {
			t.Fatalf("reenroll=%v: host %+v", reenroll, h)
		}
		if left := v.claudamPaths(); len(left) > 0 {
			t.Fatalf("reenroll=%v: written %v", reenroll, left)
		}
		if c := v.calls(); c != "" {
			t.Fatalf("reenroll=%v: calls %s", reenroll, c)
		}
	}
}

// 04 §10.3, §15.1: the trial-write probe runs the old layout's program and
// records under its data directory.
func TestProbeTrialOnLegacyLayout(t *testing.T) {
	v := setup(t)
	v.enrolled()
	v.toLegacy()
	dir := t.TempDir()
	v.e.o.RecordDir = dir
	rec, _ := json.Marshal(map[string]any{"path": "/version", "status": 200, "body": map[string]any{"data": map[string]any{"version": "9.3.1"}}})
	_ = os.WriteFile(filepath.Join(v.host.Fake, "record.json"), rec, 0o644)
	v.writeTrial(goodTrial)
	cmdsBefore := v.host.Commands()
	if err := v.e.ProbeTrial(context.Background(), "pve01"); err != nil {
		t.Fatalf("%v (%s)", err, v.hostRow().EnrollError)
	}
	cmds := strings.TrimPrefix(v.host.Commands(), cmdsBefore)
	if !strings.Contains(cmds, "/opt/cc-agent/current/cc-agent' probe --record") || !strings.Contains(cmds, "/var/lib/cc-agent/tmp/probe-trial-record") {
		t.Fatalf("commands: %s", cmds)
	}
	if files, _ := filepath.Glob(filepath.Join(dir, "pve01", "*-trial", "*.json")); len(files) != 1 {
		t.Fatalf("recordings %v", files)
	}
	if left := v.claudamPaths(); len(left) > 0 {
		t.Fatalf("new layout written: %v", left)
	}
}
