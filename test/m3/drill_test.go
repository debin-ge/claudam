package m3

import (
	"context"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	agentfiles "claudam/deploy/agent"
	"claudam/internal/agent/config"
	"claudam/internal/agent/executors/host"
	"claudam/internal/agent/sdntx"
	"claudam/internal/resources"
	"claudam/test/fakehost"
	"claudam/test/fakepve"
)

// The drill injections of 06 §9 are typed by hand in the node Shell; they
// depend on paths, unit names and exact lines the agent writes. These
// tests fail if any of them changes without 06 §9 being updated (M3-11).

// sedLine mimics `sed -i 's/^<from>$/<to>/'`.
func sedLine(content, from, to string) string {
	re := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(from) + `$`)
	return re.ReplaceAllString(content, to)
}

func TestDrillPathsAndNames(t *testing.T) {
	if host.SMTControl != "/sys/devices/system/cpu/smt/control" {
		t.Fatal("SMT control path changed: update 06 §9")
	}
	if host.SSHDropIn != "/etc/ssh/sshd_config.d/00-claudam-hardening.conf" {
		t.Fatal("sshd drop-in path changed: update 06 §9")
	}
	for _, u := range []string{"rpcbind.socket", "rpcbind.service"} {
		if !slices.Contains(host.RpcbindUnits, u) {
			t.Fatalf("%s not among the rpcbind units: update 06 §9", u)
		}
	}
	if sdntx.InterfacesNew != "/etc/network/interfaces.new" {
		t.Fatal("interfaces.new path changed: update 06 §9")
	}
	if (config.Paths{}).Pause() != "/etc/claudam-agent/pause" {
		t.Fatal("pause file path changed: update 06 §9")
	}
	unit, err := agentfiles.FS.ReadFile("claudam-agent.service")
	if err != nil {
		t.Fatal(err)
	}
	// "Kill the agent" relies on the unit name and on 5 starts in 300 s
	// being the rollback threshold.
	for _, l := range []string{"StartLimitIntervalSec=300", "StartLimitBurst=5"} {
		if !strings.Contains(string(unit), l+"\n") {
			t.Fatalf("claudam-agent.service lacks %s: update 06 §9", l)
		}
	}
}

// "Allow SSH passwords": the sed touches exactly the PasswordAuthentication
// line, leaves PermitRootLogin alone, and its undo restores the managed
// file byte for byte.
func TestDrillSSHSed(t *testing.T) {
	orig := host.SSHDropInContent(resources.SSHSpec{Exposure: "Open", MaxAuthTries: 3})
	injected := sedLine(orig, "PasswordAuthentication no", "PasswordAuthentication yes")
	if injected == orig {
		t.Fatal("the injection does not match the drop-in")
	}
	diff := 0
	ol, il := strings.Split(orig, "\n"), strings.Split(injected, "\n")
	for i := range ol {
		if ol[i] != il[i] {
			diff++
		}
	}
	if diff != 1 || !strings.Contains(injected, "\nPermitRootLogin prohibit-password\n") {
		t.Fatalf("the injection changes %d lines", diff)
	}
	if sedLine(injected, "PasswordAuthentication yes", "PasswordAuthentication no") != orig {
		t.Fatal("the undo does not restore the drop-in")
	}
}

// Each host-setting injection is seen as drift and corrected by Ensure;
// the documented undo is accepted as converged.
func TestDrillInjectionsAreCorrected(t *testing.T) {
	srv := fakepve.New("pve01", "claudam-agent@pve!agent=s3cret")
	h := fakehost.New(t, srv)
	s := &host.Settings{Host: &host.Host{Paths: config.Paths{Root: h.Root}, Run: h}, SSHProbeAddr: h.StartSSHD(t)}
	ctx := context.Background()
	sp := resources.SSHSpec{Exposure: "Open", MaxAuthTries: 3}
	k := resources.KernelSpec{SMT: "Off", IPv6DefaultDisabled: true, KSM: "Off"}
	sv := resources.ServicesSpec{Rpcbind: "Disabled"}
	if err := s.EnsureSSH(ctx, sp); err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureKernel(ctx, k); err != nil {
		t.Fatal(err)
	}
	if err := s.EnsureServices(ctx, sv); err != nil {
		t.Fatal(err)
	}

	// echo on > /sys/devices/system/cpu/smt/control
	_ = os.WriteFile(h.Abs(host.SMTControl), []byte("on\n"), 0o644)
	if s.CheckKernel(ctx, k) == nil {
		t.Fatal("SMT on not seen")
	}
	if err := s.EnsureKernel(ctx, k); err != nil {
		t.Fatal(err)
	}

	// sed … 00-claudam-hardening.conf && systemctl reload ssh
	b, _ := os.ReadFile(h.Abs(host.SSHDropIn))
	_ = os.WriteFile(h.Abs(host.SSHDropIn), []byte(sedLine(string(b), "PasswordAuthentication no", "PasswordAuthentication yes")), 0o644)
	h.Reload("ssh")
	if s.CheckSSH(ctx, sp) == nil {
		t.Fatal("password login not seen")
	}
	if err := s.EnsureSSH(ctx, sp); err != nil {
		t.Fatal(err)
	}
	if h.SSHDRunning("passwordauthentication") != "no" {
		t.Fatal("not corrected")
	}

	// systemctl start rpcbind.socket rpcbind.service
	for _, u := range host.RpcbindUnits {
		h.EnableUnit(u)
	}
	if s.CheckServices(ctx, sv) == nil {
		t.Fatal("rpcbind not seen")
	}
	if err := s.EnsureServices(ctx, sv); err != nil {
		t.Fatal(err)
	}
	if h.PasswordsSeen() != 0 {
		t.Fatal("a password was sent")
	}
}
