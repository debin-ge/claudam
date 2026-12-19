//go:build gwlab

package gwlab

import (
	"context"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// VM is one software-emulated x86 machine (07 §7: -accel tcg, one CPU).
type VM struct {
	Name string
	Dir  string
	Disk string
	ISO  string // attached as the IDE CD-ROM (/dev/sr0), optional
	MiB  int
	Nets []string // -netdev/-device pairs
	cmd  *exec.Cmd
	QGA  *QGA
}

func (v *VM) path(ext string) string { return filepath.Join(v.Dir, v.Name+"."+ext) }

// Start boots the VM; its serial console goes to <name>.console.log.
func (v *VM) Start(t *testing.T) {
	t.Helper()
	for _, ext := range []string{"qga", "mon"} {
		_ = os.Remove(v.path(ext))
	}
	args := []string{"-machine", "pc", "-accel", "tcg,thread=single", "-cpu", "max", "-smp", "1", "-m", fmt.Sprint(v.MiB),
		"-drive", "if=none,id=d0,file=" + v.Disk + ",format=qcow2,discard=unmap",
		"-device", "virtio-scsi-pci,id=scsi0", "-device", "scsi-hd,drive=d0,bus=scsi0.0",
		"-chardev", "socket,path=" + v.path("qga") + ",server=on,wait=off,id=qga0",
		"-device", "virtio-serial-pci", "-device", "virtserialport,chardev=qga0,name=org.qemu.guest_agent.0",
		"-serial", "file:" + v.path("console.log"), "-display", "none",
		"-monitor", "unix:" + v.path("mon") + ",server=on,wait=off"}
	if v.ISO != "" {
		args = append(args, "-drive", "file="+v.ISO+",media=cdrom,if=ide,index=2,readonly=on")
	}
	args = append(args, v.Nets...)
	v.cmd = exec.Command("qemu-system-x86_64", args...)
	log, err := os.Create(v.path("qemu.log"))
	if err != nil {
		t.Fatal(err)
	}
	v.cmd.Stdout, v.cmd.Stderr = log, log
	if err := v.cmd.Start(); err != nil {
		t.Fatalf("start %s: %v", v.Name, err)
	}
	go func() { _ = v.cmd.Wait(); log.Close() }()
	v.QGA = &QGA{Path: v.path("qga")}
	t.Cleanup(func() { v.Kill() })
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(v.path("qga")); err == nil {
			return
		}
		if time.Now().After(deadline) {
			b, _ := os.ReadFile(v.path("qemu.log"))
			t.Fatalf("%s did not start: %s", v.Name, b)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// Stop powers the guest off and waits for QEMU to exit.
func (v *VM) Stop(t *testing.T, wait time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	v.QGA.Shutdown(ctx)
	cancel()
	done := make(chan struct{})
	go func() {
		for v.cmd.ProcessState == nil {
			time.Sleep(200 * time.Millisecond)
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(wait):
		t.Logf("%s did not power off in %v; killing it", v.Name, wait)
		v.Kill()
	}
}

// Kill ends QEMU at once.
func (v *VM) Kill() {
	if v.cmd != nil && v.cmd.Process != nil && v.cmd.ProcessState == nil {
		_ = v.cmd.Process.Kill()
	}
}

// Console returns the tail of the serial console, for failure messages.
func (v *VM) Console() string {
	b, _ := os.ReadFile(v.path("console.log"))
	s := string(b)
	if len(s) > 3000 {
		s = s[len(s)-3000:]
	}
	return s
}

func run(t *testing.T, name string, args ...string) string {
	t.Helper()
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
	}
	return string(out)
}

// overlay makes a qcow2 on top of base, optionally grown to size.
func overlay(t *testing.T, base, path, size string) {
	t.Helper()
	_ = os.Remove(path)
	args := []string{"create", "-q", "-f", "qcow2", "-F", "qcow2", "-b", base, path}
	if size != "" {
		args = append(args, size)
	}
	run(t, "qemu-img", args...)
}

// fetchAlpine downloads the image into the cache once and checks it
// against the .sha512 file published next to it.
func fetchAlpine(t *testing.T, cache, url string) string {
	t.Helper()
	dst := filepath.Join(cache, filepath.Base(url))
	sumText := httpGet(t, url+".sha512")
	want := strings.Fields(sumText)
	if len(want) == 0 || len(want[0]) != 128 {
		t.Fatalf("unexpected checksum file: %q", sumText)
	}
	if got, err := fileSHA512(dst); err == nil && got == want[0] {
		return dst
	}
	t.Logf("downloading %s", url)
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("GET %s: %s", url, resp.Status)
	}
	tmp := dst + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(f, resp.Body); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()
	if got, _ := fileSHA512(tmp); got != want[0] {
		t.Fatalf("%s: sha512 %s, want %s", url, got, want[0])
	}
	if err := os.Rename(tmp, dst); err != nil {
		t.Fatal(err)
	}
	return dst
}

func fileSHA512(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha512.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func httpGet(t *testing.T, url string) string {
	t.Helper()
	c := http.Client{Timeout: 60 * time.Second}
	resp, err := c.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("GET %s: %s %v", url, resp.Status, err)
	}
	return string(b)
}
