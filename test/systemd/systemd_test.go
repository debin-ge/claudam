//go:build systemdtest

// Package systemd runs the agent's units and rollback scripts under a real
// systemd (a Debian 13 container, 10 §6): the boot guard's ordering when
// the host restarts during a firewall transaction (06 M3 「中途重启」,
// M3-07), the rollback timer, and a rehearsal of the drill injections of
// 06 §9 (M3-11). Run with `make test-systemd`.
package systemd

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	agentfiles "claudam/deploy/agent"
	"claudam/internal/agent/executors/host"
	"claudam/internal/resources"
	"claudam/internal/store/pg/pgtest"
)

const image = "claudam-systemd-test"

func TestMain(m *testing.M) {
	if err := exec.Command("docker", "info").Run(); err != nil {
		fmt.Fprintln(os.Stderr, "docker unavailable:", err)
		os.Exit(1)
	}
	if err := buildImage(); err != nil {
		fmt.Fprintln(os.Stderr, "build:", err)
		os.Exit(1)
	}
	code := m.Run()
	pgtest.Stop() // the layout migration tests' database
	os.Exit(code)
}

// buildImage assembles a small context: the Dockerfile, the placeholders
// and the agent files with their install list (deploy/agent.Files).
func buildImage() error {
	ctx, err := os.MkdirTemp("", "claudam-systemd-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(ctx)
	if err := os.CopyFS(ctx, os.DirFS(".")); err != nil {
		return err
	}
	var list strings.Builder
	if err := os.MkdirAll(filepath.Join(ctx, "agent"), 0o755); err != nil {
		return err
	}
	for _, f := range agentfiles.Files {
		b, err := agentfiles.FS.ReadFile(f.Name)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(ctx, "agent", f.Name), b, 0o644); err != nil {
			return err
		}
		fmt.Fprintf(&list, "%s %s %s\n", f.Name, f.Path, f.Mode)
	}
	if err := os.WriteFile(filepath.Join(ctx, "install.list"), []byte(list.String()), 0o644); err != nil {
		return err
	}
	out, err := exec.Command("docker", "build", "-q", "-t", image, ctx).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v\n%s", err, out)
	}
	return nil
}

type box struct {
	t    *testing.T
	name string
}

func boot(t *testing.T) *box {
	t.Helper()
	name := fmt.Sprintf("claudam-systemd-%d", time.Now().UnixNano())
	out, err := exec.Command("docker", "run", "-d", "--name", name, "--privileged", "--cgroupns=host",
		"-v", "/sys/fs/cgroup:/sys/fs/cgroup:rw", "--tmpfs", "/run", "--tmpfs", "/run/lock", image).CombinedOutput()
	if err != nil {
		t.Fatalf("docker run: %v\n%s", err, out)
	}
	b := &box{t: t, name: name}
	t.Cleanup(func() {
		if t.Failed() {
			o, _ := b.sh("systemctl --no-pager list-units --failed; journalctl --no-pager -b -u claudam-fw-guard -u pve-cluster -u pve-firewall -u claudam-agent | tail -n 60")
			t.Logf("container %s:\n%s", name, o)
		}
		_ = exec.Command("docker", "rm", "-f", name).Run()
	})
	b.waitBoot()
	return b
}

// waitBoot waits until systemd has finished starting up.
func (b *box) waitBoot() {
	b.t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	for {
		out, _ := b.sh("systemctl is-system-running")
		s := strings.TrimSpace(out)
		if s == "running" || s == "degraded" {
			return
		}
		if time.Now().After(deadline) {
			o, _ := b.sh("systemctl --no-pager list-jobs; systemctl --no-pager list-units --failed")
			b.t.Fatalf("not booted: %q\n%s", s, o)
		}
		time.Sleep(300 * time.Millisecond)
	}
}

// reboot restarts the container: hard kills PID 1 first (power loss),
// otherwise systemd shuts down cleanly.
func (b *box) reboot(hard bool) {
	b.t.Helper()
	if hard {
		if out, err := exec.Command("docker", "kill", "-s", "KILL", b.name).CombinedOutput(); err != nil {
			b.t.Fatalf("kill: %v %s", err, out)
		}
		if out, err := exec.Command("docker", "start", b.name).CombinedOutput(); err != nil {
			b.t.Fatalf("start: %v %s", err, out)
		}
	} else if out, err := exec.Command("docker", "restart", "-t", "30", b.name).CombinedOutput(); err != nil {
		b.t.Fatalf("restart: %v %s", err, out)
	}
	b.waitBoot()
}

func (b *box) sh(script string) (string, error) {
	cmd := exec.Command("docker", "exec", "-i", b.name, "sh", "-c", script)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	return out.String(), err
}

func (b *box) must(script string) string {
	b.t.Helper()
	out, err := b.sh(script)
	if err != nil {
		b.t.Fatalf("%s: %v\n%s", script, err, out)
	}
	return out
}

func (b *box) read(path string) string {
	b.t.Helper()
	return b.must("cat " + path)
}

func (b *box) write(path, content string) {
	b.t.Helper()
	cmd := exec.Command("docker", "exec", "-i", b.name, "sh", "-c", "mkdir -p \"$(dirname \"$1\")\" && cat >\"$1\"", "sh", path)
	cmd.Stdin = strings.NewReader(content)
	if out, err := cmd.CombinedOutput(); err != nil {
		b.t.Fatalf("write %s: %v %s", path, err, out)
	}
}

func (b *box) prop(unit, name string) string {
	b.t.Helper()
	return strings.TrimSpace(b.must("systemctl show -P " + name + " " + unit))
}

func (b *box) mono(unit, name string) uint64 {
	b.t.Helper()
	v, err := strconv.ParseUint(b.prop(unit, name), 10, 64)
	if err != nil || v == 0 {
		b.t.Fatalf("%s %s = %q", unit, name, b.prop(unit, name))
	}
	return v
}

const (
	node     = "pve01"
	clusterF = "/etc/pve/firewall/cluster.fw"
	hostF    = "/etc/pve/nodes/" + node + "/host.fw"
	txRoot   = "/var/lib/claudam-agent/fw-tx"
	before   = "[OPTIONS]\n\nenable: 0\n"
	after    = "[OPTIONS]\n\nenable: 1\npolicy_in: DROP\npolicy_out: ACCEPT\n"
	hostRule = "[RULES]\n\nIN ACCEPT -i vmbr0 -p tcp -dport 9443 # claudam:base agent\n"
)

// openTx does what the agent does in steps 1 to 3 of 04 §9.3 for a first
// enable: snapshot (host.fw absent), pending link, rollback timer, rules
// written.
func (b *box) openTx(id string, timer time.Duration) {
	b.t.Helper()
	b.write(clusterF, before)
	b.must("rm -f " + hostF)
	d := txRoot + "/" + id
	b.must("mkdir -p " + d + " && cp " + clusterF + " " + d + "/cluster.fw.before && : >" + d + "/host.fw.absent")
	b.write(d+"/host.fw.path", hostF+"\n")
	b.write(d+"/manifest.json", `{"id":"`+id+`","firstEnable":true}`+"\n")
	b.must("cd " + txRoot + " && ln -s " + id + " pending.tmp && mv -T pending.tmp pending")
	b.must(fmt.Sprintf("systemd-run --unit=claudam-fw-rollback-%s --on-active=%d --timer-property=AccuracySec=1s /usr/local/lib/claudam-agent/fw-rollback.sh %s timer",
		id, int(timer/time.Second), id))
	b.must("systemctl is-active claudam-fw-rollback-" + id + ".timer")
	b.write(clusterF, after)
	b.write(hostF, hostRule)
	b.must("sync")
}

// 06 M3 「防火墙：中途重启」(M3-07): power loss while waiting for the
// confirmation. At the next boot the guard restores the files after
// pve-cluster mounted /etc/pve and before pve-firewall and the agent
// start; the transaction is finished as Reverted boot.
func TestRebootDuringTransaction(t *testing.T) {
	b := boot(t)
	if b.prop("claudam-fw-guard.service", "ConditionResult") != "no" {
		t.Fatal("the guard ran without a pending transaction")
	}
	b.openTx("01TESTREBOOT", 300*time.Second)
	b.reboot(true)

	if got := b.prop("claudam-fw-guard.service", "ConditionResult"); got != "yes" {
		t.Fatalf("guard condition %q", got)
	}
	if got := b.prop("claudam-fw-guard.service", "Result"); got != "success" {
		t.Fatalf("guard result %q", got)
	}
	pc := b.mono("pve-cluster.service", "ActiveEnterTimestampMonotonic")
	gStart := b.mono("claudam-fw-guard.service", "InactiveExitTimestampMonotonic")
	gDone := b.mono("claudam-fw-guard.service", "ActiveEnterTimestampMonotonic")
	fw := b.mono("pve-firewall.service", "InactiveExitTimestampMonotonic")
	ag := b.mono("claudam-agent.service", "InactiveExitTimestampMonotonic")
	if gStart < pc || gDone > fw || gDone > ag {
		t.Fatalf("order: pve-cluster up %d, guard %d..%d, pve-firewall %d, claudam-agent %d", pc, gStart, gDone, fw, ag)
	}
	// What pve-firewall and the agent saw when they started.
	for _, tag := range []string{"firewall-start", "agent-start"} {
		if got := b.read("/run/claudam-test/" + tag + ".cluster.fw"); got != before {
			t.Fatalf("%s: cluster.fw %q", tag, got)
		}
		if got := strings.TrimSpace(b.read("/run/claudam-test/" + tag + ".host.fw")); got != "ABSENT" {
			t.Fatalf("%s: host.fw %q", tag, got)
		}
		if got := strings.TrimSpace(b.read("/run/claudam-test/" + tag + ".pending")); got != "no" {
			t.Fatalf("%s: pending link still there", tag)
		}
	}
	if res := b.read(txRoot + "/01TESTREBOOT/result"); !strings.HasPrefix(res, "Reverted boot ") {
		t.Fatalf("result %q", res)
	}
	// Written through the mount, not underneath it.
	if got := b.read("/srv/pmxcfs/firewall/cluster.fw"); got != before {
		t.Fatalf("pmxcfs stand-in %q", got)
	}

	// Next boot: nothing pending, the guard stays out of the way and the
	// files are left as they are.
	b.write(clusterF, after)
	b.reboot(false)
	if b.prop("claudam-fw-guard.service", "ConditionResult") != "no" {
		t.Fatal("the guard ran again")
	}
	if got := b.read("/run/claudam-test/firewall-start.cluster.fw"); got != after {
		t.Fatalf("files changed without a pending transaction: %q", got)
	}
}

// The agent wrote result=Confirmed and died before removing the pending
// link: at boot the guard only drops the link, the confirmed rules stay.
func TestRebootAfterConfirmBeforeUnlink(t *testing.T) {
	b := boot(t)
	b.openTx("01TESTCONFIRMED", 300*time.Second)
	b.write(txRoot+"/01TESTCONFIRMED/result", "Confirmed 2026-12-09T00:00:00Z\n")
	b.must("sync")
	b.reboot(true)
	if b.prop("claudam-fw-guard.service", "ConditionResult") != "yes" || b.prop("claudam-fw-guard.service", "Result") != "success" {
		t.Fatal("guard did not run cleanly")
	}
	if got := b.read("/run/claudam-test/firewall-start.cluster.fw"); got != after {
		t.Fatalf("confirmed rules were reverted: %q", got)
	}
	if got := b.read("/run/claudam-test/firewall-start.host.fw"); got != hostRule {
		t.Fatalf("host.fw %q", got)
	}
	if strings.TrimSpace(b.read("/run/claudam-test/firewall-start.pending")) != "no" {
		t.Fatal("pending link kept")
	}
	if got := b.read(txRoot + "/01TESTCONFIRMED/result"); !strings.HasPrefix(got, "Confirmed ") {
		t.Fatalf("result rewritten: %q", got)
	}
}

// 06 M3 「防火墙：不确认」 under systemd: the transient timer the agent arms
// fires and reverts by itself (the agent placeholder does nothing).
func TestRollbackTimerFires(t *testing.T) {
	b := boot(t)
	b.openTx("01TESTTIMER", 3*time.Second)
	deadline := time.Now().Add(30 * time.Second)
	for {
		if out, err := b.sh("cat " + txRoot + "/01TESTTIMER/result"); err == nil {
			if !strings.HasPrefix(out, "Reverted timer ") {
				t.Fatalf("result %q", out)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the timer never reverted")
		}
		time.Sleep(500 * time.Millisecond)
	}
	if got := b.read(clusterF); got != before {
		t.Fatalf("cluster.fw %q", got)
	}
	if _, err := b.sh("test -e " + hostF); err == nil {
		t.Fatal("host.fw not removed")
	}
	if _, err := b.sh("test -L " + txRoot + "/pending"); err == nil {
		t.Fatal("pending link kept")
	}
}

// drill returns the injection and undo commands of one row of the 06 §9
// table, exactly as the owner will type them.
func drill(t *testing.T, name string) (inject, undo string) {
	t.Helper()
	doc, err := os.ReadFile("../../docs/06-implementation-plan.md")
	if err != nil {
		t.Fatal(err)
	}
	code := regexp.MustCompile("`([^`]+)`")
	for _, line := range strings.Split(string(doc), "\n") {
		cells := strings.Split(line, " | ")
		if len(cells) < 5 || strings.TrimPrefix(cells[0], "| ") != name {
			continue
		}
		inj, und := code.FindStringSubmatch(cells[2]), code.FindStringSubmatch(cells[4])
		if inj == nil || und == nil {
			t.Fatalf("row %q has no commands", name)
		}
		return inj[1], und[1]
	}
	t.Fatalf("no row %q in 06 §9", name)
	return "", ""
}

// M3-11: each drill injection of 06 §9 that has a counterpart here, and
// its undo, run as written; the undo brings the state back. 「打开超线程」
// has no counterpart in a container and is only done on the host.
func TestDrillRehearsal(t *testing.T) {
	b := boot(t)

	t.Run("allow SSH passwords", func(t *testing.T) {
		b.t = t
		dropIn := host.SSHDropInContent(resources.SSHSpec{Exposure: "Open", MaxAuthTries: 3})
		b.write(host.SSHDropIn, dropIn)
		b.must("systemctl reload ssh")
		inject, undo := drill(t, "允许 SSH 密码")
		b.must(inject)
		eff := b.must("sshd -T")
		if !strings.Contains(eff, "\npasswordauthentication yes\n") || !strings.Contains(eff, "\npermitrootlogin without-password\n") {
			t.Fatalf("after the injection:\n%s", eff)
		}
		b.must(undo)
		if got := b.read(host.SSHDropIn); got != dropIn {
			t.Fatalf("undo left %q", got)
		}
		if eff := b.must("sshd -T"); !strings.Contains(eff, "\npasswordauthentication no\n") {
			t.Fatal("password login still on after the undo")
		}
	})

	t.Run("start rpcbind", func(t *testing.T) {
		b.t = t
		b.must("systemctl disable --now rpcbind.socket rpcbind.service") // as left by R3
		inject, undo := drill(t, "启动 rpcbind")
		b.must(inject)
		if _, err := b.sh("systemctl is-active --quiet rpcbind.service"); err != nil {
			t.Fatal("rpcbind not running after the injection")
		}
		b.must(undo)
		for _, u := range []string{"rpcbind.socket", "rpcbind.service"} {
			if _, err := b.sh("systemctl is-active --quiet " + u); err == nil {
				t.Fatalf("%s still active", u)
			}
			if out, _ := b.sh("systemctl is-enabled " + u); strings.TrimSpace(out) == "enabled" {
				t.Fatalf("%s still enabled", u)
			}
		}
	})

	t.Run("pending network changes", func(t *testing.T) {
		b.t = t
		b.write("/etc/network/interfaces", "auto lo\niface lo inet loopback\n")
		b.must("chmod 0644 /etc/network/interfaces")
		inject, undo := drill(t, "留一份待应用的网络改动")
		b.must(inject)
		b.must("cmp /etc/network/interfaces /etc/network/interfaces.new")
		if a, n := b.must("stat -c %a /etc/network/interfaces"), b.must("stat -c %a /etc/network/interfaces.new"); a != n {
			t.Fatalf("mode %s vs %s", a, n)
		}
		b.must(undo)
		if _, err := b.sh("test -e /etc/network/interfaces.new"); err == nil {
			t.Fatal("interfaces.new still there")
		}
	})

	t.Run("pause file", func(t *testing.T) {
		b.t = t
		inject, undo := drill(t, "建暂停文件")
		b.must(inject)
		b.must("test -f /etc/claudam-agent/pause")
		b.must(undo)
		if _, err := b.sh("test -e /etc/claudam-agent/pause"); err == nil {
			t.Fatal("pause file still there")
		}
	})

	t.Run("kill the agent", func(t *testing.T) {
		b.t = t
		pid := b.prop("claudam-agent.service", "MainPID")
		inject, undo := drill(t, "杀掉 agent")
		b.must(inject)
		deadline := time.Now().Add(20 * time.Second)
		for {
			if p := b.prop("claudam-agent.service", "MainPID"); p != "0" && p != pid {
				if _, err := b.sh("systemctl is-active --quiet claudam-agent"); err == nil {
					break
				}
			}
			if time.Now().After(deadline) {
				t.Fatal("claudam-agent was not restarted")
			}
			time.Sleep(300 * time.Millisecond)
		}
		if out := b.must(undo); strings.TrimSpace(out) != "active" {
			t.Fatalf("%s printed %q", undo, out)
		}
	})
}

// systemd 257 (Debian 13, as on PVE 9) starts OnFailure= units on every
// crash, also while Restart= is about to restart the service; only the
// state of the unit at that moment tells a crash (auto-restart) from the
// start limit (failed). 07 §2.7; agent-rollback.sh relies on the current
// version being the confirmed one outside a trial (04 §2).
func TestOnFailureOnEveryCrash(t *testing.T) {
	b := boot(t)
	for i := 1; i <= 5; i++ {
		b.must("systemctl kill -s KILL claudam-agent")
		time.Sleep(4 * time.Second)
	}
	lines := strings.Split(strings.TrimSpace(b.read("/run/claudam-test/agent-rollback")), "\n")
	if len(lines) < 5 {
		t.Fatalf("OnFailure= ran %d times for 5 kills: %q", len(lines), lines)
	}
	for _, l := range lines[:4] {
		if l != "activating auto-restart signal" {
			t.Fatalf("a crash before the start limit was seen as %q", l)
		}
	}
	if last := lines[len(lines)-1]; !strings.HasPrefix(last, "failed failed ") {
		t.Fatalf("the start limit was seen as %q", last)
	}
	if b.prop("claudam-agent.service", "ActiveState") != "failed" {
		t.Fatal("claudam-agent not failed after 5 starts in 300 s")
	}
}
