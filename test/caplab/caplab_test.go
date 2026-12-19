//go:build caplab

// Package caplab is the claudam-ap lab (10 M8-03): the real claudam-ap binary in a
// throwaway privileged alpine:3.24 container on the developer's Mac, with
// OpenRC, busybox adduser/deluser, OpenSSH and nftables as on the access
// point. Run with `make caplab`; it needs Docker and network access for
// apk, and is not part of `make ci`.
//
// The test makes every key for this run in a temporary directory (none is
// committed), builds the inputs with the agent's own builders, and runs
// caplab.sh; every "FAIL" line fails the test.
package caplab

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"claudam/internal/core"
	"claudam/internal/guest/apapi"
)

type key struct {
	pem    string
	signer ssh.Signer
}

func newKey(t *testing.T) key {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	blk, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return key{string(pem.EncodeToMemory(blk)), s}
}

func (k key) pub() string {
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k.signer.PublicKey())))
}

func TestAPToolLab(t *testing.T) {
	if err := exec.Command("docker", "info").Run(); err != nil {
		t.Skip("docker is not available")
	}
	dir := t.TempDir()
	in := filepath.Join(dir, "in")
	keys := filepath.Join(in, "keys")
	if err := os.MkdirAll(keys, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(p, s string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(in, p), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	marshal := func(p string, v any) {
		t.Helper()
		b, err := apapi.MarshalInput(v)
		if err != nil {
			t.Fatal(err)
		}
		write(p, string(b))
	}

	// claudam-ap for the container's architecture.
	arch := runtime.GOARCH
	if out, err := exec.Command("docker", "info", "--format", "{{.Architecture}}").Output(); err == nil {
		switch strings.TrimSpace(string(out)) {
		case "aarch64", "arm64":
			arch = "arm64"
		case "x86_64", "amd64":
			arch = "amd64"
		}
	}
	build := exec.Command("go", "build", "-trimpath", "-ldflags", "-X claudam/internal/version.Version=caplab", "-o", filepath.Join(in, "claudam-ap"), "claudam/cmd/claudam-ap")
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+arch)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building claudam-ap: %v\n%s", err, out)
	}

	apply, err := apapi.NewApplyInput(1, "BC:24:11:AA:BB:03", core.AccessBasePortDefault)
	if err != nil {
		t.Fatal(err)
	}
	marshal("apply.json", apply)
	write("apply.digest", apply.ConfigDigest)

	work := newKey(t)
	writeKey := func(name string, k key) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(keys, name), []byte(k.pem), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(keys, name+".pub"), []byte(k.pub()+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeKey("work_host", work)
	write("work_host.fp", ssh.FingerprintSHA256(work.signer.PublicKey()))
	// The work VM's host key after a reinstall (06 M8 主机公钥校验).
	work2 := newKey(t)
	writeKey("work_host2", work2)
	write("work_host2.fp", ssh.FingerprintSHA256(work2.signer.PublicKey()))

	put := func(file, id string, slot int, tenantKey, platform, host key) apapi.AccountPutInput {
		p := apapi.AccountPutInput{Schema: apapi.Schema, Tenant: id,
			AuthorizedKeys: []string{tenantKey.pub()},
			Relay:          apapi.RelayAddr{Address: "10.200.1.17", Port: 2222},
			WorkHostKey:    work.pub(),
			Port:           core.AccessPort(core.AccessBasePortDefault, slot),
			PlatformKey:    apapi.PrivateKey{PrivateKey: platform.pem, SecretVersion: 1},
			HostKey:        apapi.PrivateKey{PrivateKey: host.pem, SecretVersion: 1}}
		p.AccountDigest, err = apapi.AccountDigest(p)
		if err != nil {
			t.Fatal(err)
		}
		marshal(file, p)
		return p
	}
	tenantA, tenantA2, tenantB, tenantC := newKey(t), newKey(t), newKey(t), newKey(t)
	platA, platB, platC := newKey(t), newKey(t), newKey(t)
	hostA, hostB, hostC := newKey(t), newKey(t), newKey(t)
	for name, k := range map[string]key{"tenant_A": tenantA, "tenant_A2": tenantA2, "tenant_B": tenantB, "platform_A": platA, "platform_B": platB} {
		writeKey(name, k)
	}
	pa := put("putA.json", "aB3xQ9", 7, tenantA, platA, hostA)
	write("putA.digest", pa.AccountDigest)
	write("aphost_A.fp", ssh.FingerprintSHA256(hostA.signer.PublicKey()))
	write("known_A", "[10.221.1.2]:20007 "+hostA.pub()+"\n")
	put("putA2.json", "aB3xQ9", 7, tenantA2, platA, hostA)
	put("putB.json", "Zk7mP2", 8, tenantB, platB, hostB)
	put("putC.json", "Hq4wR7", 7, tenantC, platC, hostC)
	marshal("checkA.json", apapi.TenantInput{Schema: 1, Tenant: "aB3xQ9"})
	marshal("checkC.json", apapi.TenantInput{Schema: 1, Tenant: "Hq4wR7"})
	marshal("delA.json", apapi.TenantInput{Schema: 1, Tenant: "aB3xQ9"})

	script, err := filepath.Abs("caplab.sh")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	name := fmt.Sprintf("caplab-%d", time.Now().UnixNano())
	// The container outlives a killed docker client; remove it either way.
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", "-v", name).Run() })
	// PID 1 is busybox init, as on the access point: it reaps what it
	// inherits only once a second (R13 step 5, 07 §6.5), which Docker's
	// --init hid. The lab is its one action; SIGUSR2 then powers off.
	inittab := filepath.Join(dir, "inittab")
	line := "::once:/bin/sh -c 'PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin; export PATH; sh /caplab.sh; kill -USR2 1'\n"
	if err := os.WriteFile(inittab, []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, "docker", "run", "--rm", "--privileged", "--name", name,
		"-v", in+":/in:ro", "-v", script+":/caplab.sh:ro", "-v", inittab+":/etc/inittab:ro", "alpine:3.24", "/sbin/init")
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err = cmd.Run()
	t.Log(out.String())
	// 130: the power-off ends the container's PID namespace with SIGINT.
	var ee *exec.ExitError
	if err != nil && !(errors.As(err, &ee) && ee.ExitCode() == 130) {
		t.Fatalf("the lab did not finish: %v", err)
	}
	var fails, passes int
	for _, l := range strings.Split(out.String(), "\n") {
		switch {
		case strings.HasPrefix(l, "FAIL"):
			fails++
		case strings.HasPrefix(l, "PASS"):
			passes++
		}
	}
	// No private key made for this run may appear in what the lab printed
	// (claudam-ap's output, its logs, the commands).
	for _, k := range []key{platA, platB, hostA, hostB} {
		body := strings.Split(k.pem, "\n")[2]
		if strings.Contains(out.String(), body) {
			t.Error("a private key appears in the lab's output")
		}
	}
	if fails > 0 || !strings.Contains(out.String(), "== done") {
		t.Fatalf("%d FAIL, %d PASS", fails, passes)
	}
	fmt.Printf("claudam-ap lab: %d PASS\n", passes)
}
