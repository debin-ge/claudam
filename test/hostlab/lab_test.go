//go:build hostlab

package hostlab

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"claudam/internal/control/keys"
	"claudam/internal/deploy"
	"claudam/internal/pki"
)

// debianImage is the base of the lab's containers (the same pin as
// test/hostlab/Dockerfile and deploy/release/package.sh).
const debianImage = "debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0"

// The lab's fixed names: the host's node name and domain as in deploy.env,
// and the repository fakegh serves.
const (
	node   = "pve01"
	domain = "claudam.example"
	// adminDomain is the web admin's name after the move (move_test.go).
	adminDomain = "admin." + domain
	repo        = "hostlab/claudam"
)

// lab is what every host of the lab shares.
type lab struct {
	root    string // the repository
	name    string // hostlab-<HOSTLAB>: prefix of containers, network, image
	tmp     string
	arch    string // the containers' architecture: the packages' (amd64 or arm64)
	image   string
	network string
	srv     string // fakegh's release files, <srv>/<version>/<file>
	ctl     string // fakegh's fault flags
	deploy  string // the deployer, built for this computer
	keys    string // the key directory install uses
	ghIP    string // fakegh's address on the lab network
	ghCA    []byte // the CA of fakegh's certificate, trusted by the hosts
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// command runs a program on this computer and returns its combined output.
func command(dir string, stdin io.Reader, env []string, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Stdin = stdin
	if env != nil {
		cmd.Env = append(os.Environ(), env...)
	}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func docker(args ...string) (string, error) { return command("", nil, nil, "docker", args...) }

func mustDocker(t *testing.T, args ...string) string {
	t.Helper()
	out, err := docker(args...)
	if err != nil {
		t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(out)
}

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := io.ReadFull(randReader, b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func writeFile(t *testing.T, name string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, data, mode); err != nil {
		t.Fatal(err)
	}
}

func fileSHA256(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// host is one lab container: Debian 13 with systemd and sshd, the agent's
// stand-in on 9443, and a deploy.env for the deployer.
type host struct {
	l       *lab
	name    string // container
	dir     string // this host's files on this computer
	env     string // deploy.env
	keys    string // KEYS: the local copy of the key directory
	admin   string // ADMIN_DOMAIN, "" for none
	contact string // USER_CONTACT, "" for none
	sshKey  string
	sshPort string
	hostKey string // SHA256:…
	pubKey  string // the host key, authorized_keys format
}

// newHost starts a lab host that trusts keysDir's SSH key and whose agent
// stand-in shows a certificate from keysDir's agent CA.
func (l *lab) newHost(t *testing.T, suffix, keysDir string) *host {
	t.Helper()
	h := &host{l: l, name: l.name + "-" + suffix, dir: filepath.Join(l.tmp, suffix), keys: keysDir,
		sshKey: filepath.Join(keysDir, keys.SSHKey)}
	_, _ = docker("rm", "-f", "-v", h.name)
	mustDocker(t, "run", "-d", "--name", h.name, "--hostname", node,
		"--privileged", "--cgroupns=private", "--tmpfs", "/run", "--tmpfs", "/run/lock",
		"--network", l.network, "-p", "127.0.0.1::22",
		"--add-host", "github.com:"+l.ghIP, "--add-host", "objects.githubusercontent.com:"+l.ghIP,
		"--add-host", "oauth2.googleapis.com:"+l.ghIP, "--add-host", smtpServer+":"+l.ghIP,
		"--add-host", domain+":127.0.0.1", "--add-host", adminDomain+":127.0.0.1",
		// Never the real ACME CAs, whatever the configuration says.
		"--add-host", "acme-v02.api.letsencrypt.org:127.0.0.1", "--add-host", "acme.zerossl.com:127.0.0.1",
		l.image)
	t.Cleanup(func() {
		if t.Failed() {
			out, _ := h.sh("journalctl --no-pager -n 120 -u claudam-control -u claudam-web -u postgresql@17-main -u ssh 2>&1")
			t.Logf("journal of %s:\n%s", h.name, redact(out))
			// apt keeps to itself what dpkg said; its own log has it.
			out, _ = h.sh("dpkg --audit; grep -ah -B2 -A4 'dpkg: error\\|rror:\\|annot ' /var/log/apt/term.log | tail -n 80")
			t.Logf("dpkg on %s:\n%s", h.name, redact(out))
		}
		if os.Getenv("HOSTLAB_KEEP") == "" {
			_, _ = docker("rm", "-f", "-v", h.name, h.name+"-pebble") // newMove starts the second
		}
	})
	// systemd answers once its private socket is there.
	if out, err := h.sh("for i in $(seq 240); do [ -S /run/systemd/private ] && [ -S /run/dbus/system_bus_socket ] && break; sleep 0.25; done; " +
		"timeout 120 systemctl is-system-running --wait"); err != nil && !strings.Contains(out, "degraded") {
		failed, _ := h.sh("systemctl --failed --no-legend")
		t.Fatalf("%s did not boot: %s\n%s", h.name, out, failed)
	}
	addr := mustDocker(t, "port", h.name, "22/tcp")
	_, h.sshPort, _ = net.SplitHostPort(strings.Split(addr, "\n")[0])

	d, err := keys.Load(keysDir)
	if err != nil {
		t.Fatal(err)
	}
	h.put(t, "/root/.ssh/authorized_keys", "600", []byte(d.SSHPublic+"\n"))
	h.put(t, "/usr/local/share/ca-certificates/hostlab.crt", "644", l.ghCA)
	agent, err := pki.IssueLeaf(d.AgentCA, keys.AgentLeafSpec(node, "127.0.0.1"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	h.put(t, "/etc/hostlab/agent.crt", "644", agent.CertPEM)
	h.put(t, "/etc/hostlab/agent.key", "600", agent.KeyPEM)
	h.put(t, "/etc/hostlab/ca-control.crt", "644", d.ControlCA.CertPEM)
	// Caddy asks a CA that is not there: the lab never gets a certificate
	// and never asks Let's Encrypt (weblab does the certificate).
	h.put(t, "/etc/systemd/system/claudam-web.service.d/hostlab.conf", "644",
		[]byte("[Service]\nEnvironment=CLAUDAM_ACME_CA=https://127.0.0.1:9/directory\n"))
	h.must(t, "update-ca-certificates >/dev/null 2>&1 && systemctl daemon-reload && systemctl start claudam-agent && "+
		"for i in $(seq 50); do ss -Hltn | grep -q ':9443 ' && exit 0; sleep 0.2; done; exit 1")

	pub := h.must(t, "cat /etc/ssh/ssh_host_ed25519_key.pub")
	f := strings.Fields(pub)
	h.pubKey = f[0] + " " + f[1]
	h.hostKey = strings.Fields(h.must(t, "ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub"))[1]
	h.writeEnv(t, h.hostKey, node)
	return h
}

// writeEnv writes deploy.env; hostKey and nodeName vary in check's negative
// cases.
func (h *host) writeEnv(t *testing.T, hostKey, nodeName string) {
	t.Helper()
	h.env = filepath.Join(h.dir, "deploy.env")
	admin := ""
	if h.admin != "" {
		admin = "ADMIN_DOMAIN=" + h.admin + "\n"
	}
	if h.contact != "" {
		admin += "USER_CONTACT=" + h.contact + "\n"
	}
	writeFile(t, h.env, fmt.Appendf(nil, `# test/hostlab: %s
HOST=127.0.0.1
SSH_PORT=%s
SSH_KEY=%s
SSH_HOST_KEY=%s
DOMAIN=%s
REPO=%s
NODE=%s
KEYS=%s
%s`, h.name, h.sshPort, h.sshKey, hostKey, domain, repo, nodeName, h.keys, admin), 0o600)
}

// put writes a file on the host from standard input, never from argv.
func (h *host) put(t *testing.T, path, mode string, data []byte) {
	t.Helper()
	cmd := exec.Command("docker", "exec", "-i", h.name, "sh", "-c",
		`mkdir -p "$(dirname "$1")" && cat >"$1" && chmod "$2" "$1"`, "sh", path, mode)
	cmd.Stdin = bytes.NewReader(data)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("put %s: %v\n%s", path, err, out)
	}
}

// sh runs a script on the host as root (bash, like sshd's).
func (h *host) sh(script string) (string, error) {
	out, err := docker("exec", h.name, "bash", "-c", script)
	return strings.TrimSpace(out), err
}

func (h *host) must(t *testing.T, script string) string {
	t.Helper()
	out, err := h.sh(script)
	if err != nil {
		t.Fatalf("%s: %s: %v\n%s", h.name, script, err, out)
	}
	return out
}

// prop is a unit's property.
func (h *host) prop(t *testing.T, unit, p string) string {
	t.Helper()
	return h.must(t, "systemctl show -p "+p+" --value "+unit)
}

// deploy runs claudam-deploy against the host and returns what it printed.
func (h *host) deploy(t *testing.T, stdin io.Reader, args ...string) (string, error) {
	t.Helper()
	start := time.Now()
	out, err := command(h.dir, stdin, nil, h.l.deploy, append([]string{"--config", h.env}, args...)...)
	t.Logf("claudam-deploy %s (%s, %v):\n%s", strings.Join(args, " "), time.Since(start).Round(time.Second), err, out)
	return out, err
}

// mustDeploy runs claudam-deploy and fails the test on an error.
func (h *host) mustDeploy(t *testing.T, args ...string) string {
	t.Helper()
	out, err := h.deploy(t, nil, args...)
	if err != nil {
		t.Fatalf("claudam-deploy %s: %v", strings.Join(args, " "), err)
	}
	return out
}

// failDeploy runs claudam-deploy and expects an error that mentions want.
func (h *host) failDeploy(t *testing.T, want string, args ...string) string {
	t.Helper()
	out, err := h.deploy(t, nil, args...)
	if err == nil {
		t.Fatalf("claudam-deploy %s did not fail", strings.Join(args, " "))
	}
	if !strings.Contains(out, want) {
		t.Fatalf("claudam-deploy %s: the error does not say %q", strings.Join(args, " "), want)
	}
	return out
}

// changes are the lines that report a change on the host ("+ …").
func changes(out string) []string {
	var c []string
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "  + ") {
			c = append(c, l)
		}
	}
	return c
}

// answer is an HTTP answer from claudam-control through the forward.
type answer struct {
	code int
	body []byte
}

// api calls claudam-control on the host's 127.0.0.1:7080 through an SSH
// forward (direct-tcpip, as ssh -L), with the given Host header.
func (h *host) api(t *testing.T, method, path, hostHeader, token string, body any) (answer, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r, err := deploy.DialSSH(ctx, "127.0.0.1:"+h.sshPort, h.sshKey, h.hostKey)
	if err != nil {
		return answer{}, err
	}
	defer r.Close()
	c := &http.Client{Transport: &http.Transport{DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return r.DialContext(ctx, "tcp", "127.0.0.1:7080")
		}}}
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://127.0.0.1:7080"+path, rd)
	if err != nil {
		return answer{}, err
	}
	req.Host = hostHeader
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := c.Do(req)
	if err != nil {
		return answer{}, err
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return answer{res.StatusCode, b}, nil
}

// get calls GET path with the admin token on the local name and decodes a
// 200 into out.
func (h *host) get(t *testing.T, path, token string, out any) {
	t.Helper()
	a, err := h.api(t, "GET", path, "127.0.0.1:7080", token, nil)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	if a.code != 200 {
		t.Fatalf("GET %s: %d %s", path, a.code, a.body)
	}
	if out != nil {
		if err := json.Unmarshal(a.body, out); err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
	}
}

// brief is GET /api/v1/status/brief's controller.
type brief struct {
	Controller struct {
		ID         string          `json:"id"`
		Epoch      int64           `json:"epoch"`
		EpochLabel string          `json:"epochLabel"`
		ReadOnly   json.RawMessage `json:"readOnly"`
		Version    string          `json:"version"`
	} `json:"controller"`
}

func (h *host) brief(t *testing.T, token string) brief {
	t.Helper()
	var b brief
	h.get(t, "/api/v1/status/brief", token, &b)
	return b
}

func (h *host) token(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(h.keys, keys.AdminToken))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

// sampler records every distinct command line on the host while it runs
// (06 M12 「密钥不外泄」): /proc/*/cmdline every 20 ms.
type sampler struct {
	h    *host
	once sync.Once
	out  string
}

func (h *host) sample(t *testing.T) *sampler {
	t.Helper()
	h.must(t, "rm -f /run/hostlab/cmdlines")
	if out, err := docker("exec", "-d", h.name, "hostlab-sampler"); err != nil {
		t.Fatalf("sampler: %v %s", err, out)
	}
	h.must(t, "for i in $(seq 50); do [ -s /run/hostlab/cmdlines ] && exit 0; sleep 0.1; done; exit 1")
	return &sampler{h: h}
}

// stop ends the sampling and returns the command lines seen.
func (s *sampler) stop(t *testing.T) string {
	t.Helper()
	s.once.Do(func() {
		// The pattern does not match the shell that runs pkill.
		_, _ = s.h.sh("pkill -f '^/bin/sh /usr/local/bin/hostlab-sampler'; sleep 0.3")
		s.out = s.h.must(t, "cat /run/hostlab/cmdlines")
	})
	return s.out
}

// secretsOf lists what must never show in argv or output from a key
// directory: the private keys' PEM lines, the master key, the admin token.
func secretsOf(t *testing.T, dir string) []string {
	t.Helper()
	var s []string
	for _, name := range keys.All {
		if !strings.HasSuffix(name, ".key") && name != keys.SSHKey && name != keys.AdminToken {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(b, []byte("-----BEGIN")) {
			s = append(s, strings.TrimSpace(string(b)), hex.EncodeToString(b), base64.StdEncoding.EncodeToString(b))
			continue
		}
		for _, l := range strings.Split(string(b), "\n") {
			if l = strings.TrimSpace(l); len(l) >= 24 && !strings.HasPrefix(l, "-----") {
				s = append(s, l)
			}
		}
	}
	return s
}

// noSecrets fails when any of secrets, or a recovery key, shows in text.
func noSecrets(t *testing.T, where, text string, secrets ...string) {
	t.Helper()
	if strings.Contains(text, "AGE-SECRET-KEY-") {
		t.Errorf("%s: a recovery key", where)
	}
	for _, s := range secrets {
		if s != "" && strings.Contains(text, s) {
			t.Errorf("%s: a secret (%d characters, starting %.4s…)", where, len(s), s)
		}
	}
}

var ageKeyRE = regexp.MustCompile(`AGE-SECRET-KEY-1[0-9A-Z]+`)

func redact(s string) string { return ageKeyRE.ReplaceAllString(s, "AGE-SECRET-KEY-…") }
