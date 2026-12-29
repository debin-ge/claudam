//go:build installshtest

// The install shell (04 §7.3a) against a real sh, flock, setsid, timeout
// and python3: an Ubuntu 24.04 container (amd64, like the host; emulated
// on an arm Mac) stands in for the work VM. Each call goes in as the Guest
// Agent sends it, on stdin of /bin/sh -s, and like the Guest Agent the
// call only ends once nothing holds its output pipe (bash … | cat). Run
// with `make test-install-shell` (06 §3 「安装的壳」).
package guest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"claudam/internal/resources"
	"claudam/internal/resources/fixture"
)

const (
	shellImage      = "claudam-install-shell-test"
	shellDockerfile = `FROM ubuntu:24.04
RUN apt-get update && apt-get install -y --no-install-recommends python3 procps && rm -rf /var/lib/apt/lists/*
`
)

func TestMain(m *testing.M) {
	if err := exec.Command("docker", "info").Run(); err != nil {
		fmt.Fprintln(os.Stderr, "docker unavailable:", err)
		os.Exit(1)
	}
	dir, err := os.MkdirTemp("", "claudam-install-shell-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	err = os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(shellDockerfile), 0o644)
	if err == nil {
		var out []byte
		out, err = exec.Command("docker", "build", "-q", "--platform", "linux/amd64", "-t", shellImage, dir).CombinedOutput()
		if err != nil {
			err = fmt.Errorf("%v\n%s", err, out)
		}
	}
	os.RemoveAll(dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "build:", err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

// box is one container standing in for a work VM.
type box struct {
	t    *testing.T
	name string
}

var boxName = regexp.MustCompile(`[^a-zA-Z0-9]+`)

func newBox(t *testing.T) *box {
	t.Helper()
	t.Parallel()
	name := fmt.Sprintf("claudam-install-%d-%s", os.Getpid(), strings.ToLower(boxName.ReplaceAllString(t.Name(), "-")))
	// --init reaps orphans, as systemd does in the VM.
	out, err := exec.Command("docker", "run", "-d", "--rm", "--init", "--platform", "linux/amd64",
		"--name", name, shellImage, "sleep", "infinity").CombinedOutput()
	if err != nil {
		t.Fatalf("docker run: %v\n%s", err, out)
	}
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", name).Run() })
	return &box{t: t, name: name}
}

// call sends stdin to /bin/sh -s and returns stdout and stderr together,
// the exit status and how long the call took. It ends when nothing holds
// the output pipe any more, as a Guest Agent exec does (07 §2.21).
func (b *box) call(stdin []byte) (string, int, time.Duration) {
	b.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", "exec", "-i", b.name,
		"bash", "-c", `/bin/sh -s 2>&1 | cat; exit "${PIPESTATUS[0]}"`)
	cmd.Stdin = strings.NewReader(string(stdin))
	t0 := time.Now()
	out, err := cmd.Output()
	d := time.Since(t0)
	if ctx.Err() != nil {
		b.t.Fatalf("call did not end within 90s (something holds its output): %s", out)
	}
	rc := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		rc = ee.ExitCode()
	} else if err != nil {
		b.t.Fatalf("docker exec: %v", err)
	}
	return string(out), rc, d
}

// sh runs a command in the box as the test, not as the shell under test.
func (b *box) sh(cmd string) (string, int) {
	b.t.Helper()
	out, err := exec.Command("docker", "exec", b.name, "sh", "-c", cmd).CombinedOutput()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return string(out), ee.ExitCode()
	} else if err != nil {
		b.t.Fatalf("docker exec: %v", err)
	}
	return string(out), 0
}

func (b *box) write(path, content string) {
	b.t.Helper()
	cmd := exec.Command("docker", "exec", "-i", b.name, "sh", "-c", `cat >"$1"`, "sh", path)
	cmd.Stdin = strings.NewReader(content)
	if out, err := cmd.CombinedOutput(); err != nil {
		b.t.Fatalf("write %s: %v\n%s", path, err, out)
	}
}

type item struct {
	name           string
	timeout        int
	script, verify string
}

func (b *box) startRaw(it item) (InstallState, error, time.Duration) {
	b.t.Helper()
	in, err := installStartScript(it.name, 1, it.timeout, it.script, it.verify)
	if err != nil {
		b.t.Fatal(err)
	}
	out, rc, d := b.call(in)
	if rc != 0 {
		b.t.Fatalf("start %s: exit %d: %s", it.name, rc, out)
	}
	st, err := ParseInstall(CallInstallStart, []byte(out))
	if err != nil {
		return st, fmt.Errorf("%w (output %q)", err, out), d
	}
	return st, nil, d
}

func (b *box) start(it item) InstallState {
	b.t.Helper()
	st, err, _ := b.startRaw(it)
	if err != nil {
		b.t.Fatal(err)
	}
	return st
}

func (b *box) statusRaw(name string) (InstallState, error) {
	b.t.Helper()
	in, err := InstallStatus(name, 1)
	if err != nil {
		b.t.Fatal(err)
	}
	out, rc, _ := b.call(in)
	if rc != 0 {
		b.t.Fatalf("status %s: exit %d: %s", name, rc, out)
	}
	st, err := ParseInstall(CallInstallStatus, []byte(out))
	if err != nil {
		return st, fmt.Errorf("%w (output %q)", err, out)
	}
	return st, nil
}

func (b *box) status(name string) InstallState {
	b.t.Helper()
	st, err := b.statusRaw(name)
	if err != nil {
		b.t.Fatal(err)
	}
	return st
}

// wait polls status until the item is no longer running.
func (b *box) wait(name string, within time.Duration) InstallState {
	b.t.Helper()
	deadline := time.Now().Add(within)
	for {
		st := b.status(name)
		if st.State != InstallRunning {
			return st
		}
		if time.Now().After(deadline) {
			b.t.Fatalf("%s still running after %s", name, within)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func (b *box) log(name string) string {
	b.t.Helper()
	out, rc := b.sh("cat /var/log/claudam-install/" + name + ".1.log")
	if rc != 0 {
		b.t.Fatalf("no log for %s: %s", name, out)
	}
	return out
}

func (b *box) alive(pattern string) bool {
	b.t.Helper()
	// [s]leep: the pattern must not match the sh -c running pgrep.
	_, rc := b.sh("pgrep -f '" + pattern + "' >/dev/null")
	return rc == 0
}

func want(t *testing.T, what string, got InstallState, state, stage string, exit int) {
	t.Helper()
	if got.State != state || got.Stage != stage || got.Exit != exit {
		t.Fatalf("%s: got %+v, want state %s stage %q exit %d", what, got, state, stage, exit)
	}
}

func TestInContainerBackground(t *testing.T) {
	b := newBox(t)
	it := item{"bg", 600, "echo begin\nsleep 15\necho finished\n", "grep -q finished /var/log/claudam-install/bg.1.log"}
	st, err, d := b.startRaw(it)
	if err != nil {
		t.Fatal(err)
	}
	want(t, "first start", st, InstallStarted, "", 0)
	// The script sleeps 15 s; the call has to end long before that.
	if d > 10*time.Second {
		t.Fatalf("start took %s: the background install holds the call", d)
	}
	want(t, "start while running", b.start(it), InstallRunning, "", 0)
	if st := b.status("bg"); st.State != InstallRunning {
		t.Fatalf("status while running: %+v", st)
	}
	st = b.wait("bg", 60*time.Second)
	want(t, "finished", st, InstallDone, "verify", 0)
	if st.Seconds < 14 || st.Seconds > 60 {
		t.Errorf("seconds %d, want about 15", st.Seconds)
	}
	// Installed: start answers done and runs nothing.
	want(t, "start after done", b.start(it), InstallDone, "verify", 0)
	log := b.log("bg")
	if n := strings.Count(log, "=== claudam-install bg revision 1 started "); n != 1 {
		t.Errorf("started %d times:\n%s", n, log)
	}
	if n := strings.Count(log, "finished\n"); n != 1 {
		t.Errorf("ran %d times:\n%s", n, log)
	}
	if !strings.Contains(log, "=== claudam-install bg revision 1: done (verify, exit 0)") {
		t.Errorf("no result line:\n%s", log)
	}
	out, _ := b.sh("stat -c '%a %U %n' /var/lib/claudam-install /var/log/claudam-install /var/log/claudam-install/bg.1.log /var/lib/claudam-install/bg.1.sh")
	for _, w := range []string{"700 root /var/lib/claudam-install\n", "700 root /var/log/claudam-install\n",
		"600 root /var/log/claudam-install/bg.1.log\n", "700 root /var/lib/claudam-install/bg.1.sh\n"} {
		if !strings.Contains(out, w) {
			t.Errorf("want %q in:\n%s", w, out)
		}
	}
}

func TestInContainerConcurrentStarts(t *testing.T) {
	b := newBox(t)
	it := item{"once", 600, "echo x >>/tmp/runs\nsleep 5\n", "true"}
	var mu sync.Mutex
	states := map[string]int{}
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			st, err, _ := b.startRaw(it)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				states["error: "+err.Error()]++
				return
			}
			states[st.State]++
		}()
	}
	wg.Wait()
	if states[InstallStarted] != 1 || states[InstallStarted]+states[InstallRunning]+states[InstallDone] != 4 {
		t.Fatalf("four starts at once: %v", states)
	}
	want(t, "finished", b.wait("once", 60*time.Second), InstallDone, "verify", 0)
	if out, _ := b.sh("wc -l </tmp/runs"); strings.TrimSpace(out) != "1" {
		t.Fatalf("script ran %s times", strings.TrimSpace(out))
	}
}

func TestInContainerFailures(t *testing.T) {
	b := newBox(t)
	f1 := item{"f1", 600, "echo oops\nprintf 'bad\\033[31m\\001\\n'\nexit 7\n", "true"}
	b.start(f1)
	st := b.wait("f1", 60*time.Second)
	want(t, "script fails", st, InstallFailed, "script", 7)
	if !strings.Contains(st.Tail, "oops\nbad?[31m?\n") || !strings.HasSuffix(st.Tail, "=== claudam-install f1 revision 1: failed (script, exit 7)\n") {
		t.Errorf("tail %q", st.Tail)
	}
	// Failed is not installed: the next start runs the whole item again.
	want(t, "retry", b.start(f1), InstallStarted, "", 0)
	want(t, "fails again", b.wait("f1", 60*time.Second), InstallFailed, "script", 7)
	if n := strings.Count(b.log("f1"), "oops\n"); n != 2 {
		t.Errorf("ran %d times, want 2", n)
	}

	b.start(item{"f2", 600, "true\n", "echo checking; false"})
	st = b.wait("f2", 60*time.Second)
	want(t, "verify fails", st, InstallFailed, "verify", 1)
	if !strings.Contains(st.Tail, "checking\n") {
		t.Errorf("tail %q", st.Tail)
	}

	// A lot of output: the tail is the last 1024 bytes and ends with the
	// result line.
	b.start(item{"f3", 600, "yes 0123456789 | head -n 20000\nexit 3\n", "true"})
	st = b.wait("f3", 60*time.Second)
	want(t, "big output", st, InstallFailed, "script", 3)
	if len(st.Tail) != 1024 || !strings.HasSuffix(st.Tail, "0123456789\n=== claudam-install f3 revision 1: failed (script, exit 3)\n") {
		t.Errorf("tail is %d bytes: %q", len(st.Tail), st.Tail)
	}
}

func TestInContainerTimeout(t *testing.T) {
	b := newBox(t)
	// The script and the child it starts are both killed: timeout(1)
	// signals its whole process group.
	b.start(item{"t1", 3, "sleep 1001 &\nsleep 1002\n", "true"})
	st := b.wait("t1", 60*time.Second)
	want(t, "timeout", st, InstallTimeout, "script", 124)
	if st.Seconds < 2 || st.Seconds > 20 {
		t.Errorf("seconds %d, want about 3", st.Seconds)
	}
	if b.alive("[s]leep 100[12]") {
		t.Error("a process of the timed-out script survived")
	}
	// A script that ignores SIGTERM gets SIGKILL 10 s later: 137.
	b.start(item{"t2", 2, "trap '' TERM\nsleep 1003\n", "true"})
	st = b.wait("t2", 60*time.Second)
	want(t, "timeout after SIGKILL", st, InstallTimeout, "script", 137)
	if b.alive("[s]leep 1003") {
		t.Error("the script survived SIGKILL")
	}
	// The verify command has its own 60 s limit; not waited for here.
}

func TestInContainerDaemonLeavesLock(t *testing.T) {
	b := newBox(t)
	// Two kinds of leftovers: one that detaches properly, one that keeps
	// the script's process group and its output (the log file).
	b.start(item{"d1", 600, "setsid sleep 1004 </dev/null >/dev/null 2>&1 &\nsleep 1005 &\necho started daemons\n", "true"})
	want(t, "with daemons", b.wait("d1", 60*time.Second), InstallDone, "verify", 0)
	if !b.alive("[s]leep 1004") || !b.alive("[s]leep 1005") {
		t.Fatal("the daemons did not survive")
	}
	// The lock is free: the next item starts instead of answering running.
	want(t, "next item", b.start(item{"d2", 600, "echo second\n", "true"}), InstallStarted, "", 0)
	want(t, "next item done", b.wait("d2", 60*time.Second), InstallDone, "verify", 0)
	want(t, "first item still done", b.status("d1"), InstallDone, "verify", 0)
}

func TestInContainerShebangAndEnvironment(t *testing.T) {
	b := newBox(t)
	// Whether the lock reached the script is read from the descriptors'
	// targets, not from fd 9: an emulator (Rosetta on an arm Mac) opens
	// low descriptors of its own.
	script := `#!/bin/bash
set -eu
echo "bash=${BASH_VERSION:+yes}"
echo "home=$HOME user=$USER logname=$LOGNAME lang=$LANG fe=$DEBIAN_FRONTEND"
echo "path=$PATH"
echo "item=$CLAUDAM_ITEM_NAME/$CLAUDAM_ITEM_REVISION"
echo "pwd=$(pwd) umask=$(umask) uid=$(id -u)"
echo "stdin=$(readlink /proc/self/fd/0)"
if ls -l /proc/$$/fd | grep -q claudam-install/lock; then echo lock=held; else echo lock=free; fi
if [ -t 1 ]; then echo tty=yes; else echo tty=no; fi
`
	b.start(item{"e1", 600, script, `test "$CLAUDAM_ITEM_NAME" = e1 && test "$HOME" = /root && ! ls -l /proc/$$/fd | grep -q claudam-install/lock`})
	want(t, "bash script", b.wait("e1", 60*time.Second), InstallDone, "verify", 0)
	log := b.log("e1")
	for _, w := range []string{
		"bash=yes\n",
		"home=/root user=root logname=root lang=C.UTF-8 fe=noninteractive\n",
		"path=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin\n",
		"item=e1/1\n",
		"pwd=/root umask=0022 uid=0\n",
		"stdin=/dev/null\n",
		"lock=free\n",
		"tty=no\n",
	} {
		if !strings.Contains(log, w) {
			t.Errorf("want %q in the log:\n%s", w, log)
		}
	}
	b.start(item{"e2", 600, "#!/usr/bin/env python3\nprint('py=ok')\n", "true"})
	want(t, "python script", b.wait("e2", 60*time.Second), InstallDone, "verify", 0)
	if log := b.log("e2"); !strings.Contains(log, "py=ok\n") {
		t.Errorf("python script did not run:\n%s", log)
	}
}

func TestInContainerInterrupted(t *testing.T) {
	b := newBox(t)
	want(t, "never started", b.status("k1"), InstallAbsent, "", 0)
	it := item{"k1", 600, "if [ -f /tmp/k1-second ]; then echo second run; exit 0; fi\ntouch /tmp/k1-second\nsleep 1006\n", "true"}
	want(t, "start", b.start(it), InstallStarted, "", 0)
	for i := 0; ; i++ {
		if _, rc := b.sh("test -f /tmp/k1-second"); rc == 0 {
			break
		}
		if i > 60 {
			t.Fatal("script did not start")
		}
		time.Sleep(500 * time.Millisecond)
	}
	st := b.status("k1")
	if st.State != InstallRunning || st.Seconds < 0 {
		t.Fatalf("while running: %+v", st)
	}
	// What a reboot leaves: no processes, the files on disk.
	b.sh("pkill -9 -f '[/]var/lib/claudam-install/'; pkill -9 -f '[s]leep 1006'")
	for i := 0; b.alive("[s]leep 1006") || b.alive("[/]var/lib/claudam-install/"); i++ {
		if i > 20 {
			t.Fatal("could not kill the install")
		}
		time.Sleep(250 * time.Millisecond)
	}
	want(t, "after the kill", b.status("k1"), InstallAbsent, "", 0)
	want(t, "start again", b.start(it), InstallStarted, "", 0)
	want(t, "second run", b.wait("k1", 60*time.Second), InstallDone, "verify", 0)
	if log := b.log("k1"); !strings.Contains(log, "second run\n") {
		t.Errorf("did not run again:\n%s", log)
	}
}

func TestInContainerVerbatimAndUntrusted(t *testing.T) {
	b := newBox(t)
	// Nothing in the script is expanded by the shell that writes it.
	script := "# $(touch /tmp/pwned1) `touch /tmp/pwned2` ${HOME} \\ '\"' @SCRIPT@ @DELIM@ @RUNNER@ CLAUDAM_INSTALL_EOF_\n" +
		"cat <<'EOF'\n$HOME\nEOF\n\texit 0\n"
	verify := `test "$(printf '%s' '$HOME')" = '$HOME' && echo '@VERIFY@ CLAUDAM_INSTALL_EOF_'`
	b.start(item{"v1", 600, script, verify})
	want(t, "tricky script", b.wait("v1", 60*time.Second), InstallDone, "verify", 0)
	if out, _ := b.sh("cat /var/lib/claudam-install/v1.1.sh"); out != script {
		t.Errorf("script file differs:\n%q\n%q", out, script)
	}
	if out, _ := b.sh("cat /var/lib/claudam-install/v1.1.verify"); out != verify+"\n" {
		t.Errorf("verify file differs:\n%q", out)
	}
	if _, rc := b.sh("ls /tmp/pwned1 /tmp/pwned2"); rc == 0 {
		t.Error("the script was expanded while being written")
	}

	// The item can write its own state file. What it writes is parsed as
	// untrusted data; a forged "done" fools only itself (04 §7.3a).
	const state = "/var/lib/claudam-install/v1.1.state"
	for _, c := range []struct {
		name, content string
		rejected      bool
		state         string
	}{
		{"extra field", `{"schema":1,"state":"done","extra":1}`, true, ""},
		{"not an object", `[1]`, true, ""},
		{"unknown state", `{"schema":1,"state":"installed"}`, true, ""},
		{"too long for the shell", `{"schema":1,"state":"done","x":"` + strings.Repeat("a", 5000) + `"}`, false, InstallAbsent},
		{"not json", `garbage`, false, InstallAbsent},
		{"forged done", `{"schema":1,"state":"done"}`, false, InstallDone},
		{"forged exit", `{"schema":1,"state":"failed","stage":"script","exit":300}`, true, ""},
	} {
		b.write(state, c.content)
		st, err := b.statusRaw("v1")
		if c.rejected {
			if !errors.Is(err, ErrInstallOutput) {
				t.Errorf("%s: status got %+v, %v; want rejected", c.name, st, err)
			}
			continue
		}
		if err != nil || st.State != c.state {
			t.Errorf("%s: status got %+v, %v; want %s", c.name, st, err, c.state)
		}
	}
	// start answers with the state file when it says done.
	b.write(state, `{"schema":1,"state":"done","extra":1}`)
	if _, err, _ := b.startRaw(item{"v1", 600, script, verify}); !errors.Is(err, ErrInstallOutput) {
		t.Errorf("start with a forged state: %v", err)
	}
}

// TestInContainerSeconds: running reports how long so far.
func TestInContainerSeconds(t *testing.T) {
	b := newBox(t)
	b.start(item{"s1", 600, "sleep 1007\n", "true"})
	time.Sleep(4 * time.Second)
	st := b.status("s1")
	if st.State != InstallRunning || st.Seconds < 2 || st.Seconds > 30 {
		t.Fatalf("got %+v", st)
	}
	// Another item asked about while s1 holds the lock reads as running:
	// the agent only ever has one item in flight. Its start time left
	// from before a reboot (later than the uptime now) is not reported.
	b.write("/var/lib/claudam-install/other.1.started", "99999999\n")
	if st := b.status("other"); st.State != InstallRunning || st.Seconds != -1 {
		t.Fatalf("other item while the lock is held: %+v", st)
	}
	b.sh("pkill -9 -f '[s]leep 1007'")
	st = b.wait("s1", 60*time.Second)
	// Killed before its time (as the kernel does when memory runs out):
	// 137 but not a timeout.
	want(t, "killed by a signal", st, InstallFailed, "script", 137)
}

func TestInContainerMeridianCredentialDelivery(t *testing.T) {
	b := newBox(t)
	d := fixture.MeridianIdentity()
	it := resources.SoftwareItem{Name: "meridian", Revision: 1, TimeoutSeconds: 60,
		Script: resources.MeridianInstaller(23456), Verify: resources.MeridianVerify}
	in, err := InstallMeridianStart(it, 23456, d)
	if err != nil {
		t.Fatal(err)
	}
	// Only run the delivery wrapper. This box has no systemd or network.
	wrapped := strings.Replace(string(in), strings.TrimRight(it.Script, "\n"), "test -s /etc/meridian/instance.key", 1)
	in = []byte(strings.Replace(wrapped, it.Verify, `test "$(stat -c '%u:%a:%s' /etc/meridian/instance.key)" = 0:600:65`, 1))
	for range 2 {
		out, rc, _ := b.call(in)
		if rc != 0 || strings.Contains(out, d.Key) {
			t.Fatalf("credential delivery failed, exit=%d", rc)
		}
		if st := b.wait("meridian", 15*time.Second); st.State != InstallDone {
			t.Fatalf("credential delivery %s, stage=%s exit=%v", st.State, st.Stage, st.Exit)
		}
	}
	if _, rc := b.sh(`test "$(stat -c '%u:%a' /etc/meridian)" = 0:700 || exit 1
 for f in tls.key tls.crt ca.crt server.name; do
   test -s /etc/meridian/$f && test "$(stat -c '%u:%a' /etc/meridian/$f)" = 0:600 || exit 1
 done
 grep -rqFf /etc/meridian/instance.key /var/lib/claudam-install /var/log/claudam-install; test $? = 1`); rc != 0 {
		t.Fatal("credential found in persisted scripts or log")
	}
}
