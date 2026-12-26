//go:build hostlab

// Package hostlab is the host lab of M12 (06 M12, the rows marked
// hostlab; 10 M12-07): the deployer (cmd/claudam-deploy) against
// throwaway Debian 13 containers with systemd as PID 1 and sshd, like the
// PVE host's base system without PVE, and a fake GitHub (fakegh/) serving
// release packages built here by deploy/release/package.sh. It covers the
// precheck and its failures, install, a second run that changes nothing,
// the sandbox, a PostgreSQL restart, the emergency entry through ssh -L,
// the work VM services turned on, kept through upgrades and turned off,
// the web admin's move to a name of its own (with Pebble as the certificate
// authority), upgrade and rollback (also over a migrated database), a package that
// does not match SHA256SUMS, fetch-backup, rotate-admin-token, credential,
// restart and stop, and the move: restore from a real backup of a Compose
// control plane, failing once at each step on the way.
//
// Run with `make hostlab` (it builds the agent first; Docker, no network
// beyond this computer's Docker; not in ci). HOSTLAB=<name> names the lab
// hostlab-<name> (default hostlab-lab); HOSTLAB_REUSE=1 keeps release
// packages already in dist/; HOSTLAB_KEEP=1 leaves the containers for a
// look afterwards. The containers publish only SSH, on a free port of
// 127.0.0.1.
package hostlab

import (
	"crypto/rand"
	"encoding/base32"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"claudam/internal/control/credential"
	"claudam/internal/control/keys"
	"claudam/internal/pki"
)

var randReader = rand.Reader

// The release packages of the lab: hostlab3 carries a migration the others
// do not know (internal/store/pg/hostlabschema.go), hostlab9 does not match
// its SHA256SUMS.
const (
	v1       = "hostlab1"
	v2       = "hostlab2"
	v3       = "hostlab3"
	tampered = "hostlab9"
)

func TestHostLab(t *testing.T) {
	l := setup(t)
	t.Run("check", func(t *testing.T) { testCheck(t, l) })
	t.Run("install", func(t *testing.T) { testInstall(t, l) })
	t.Run("restore", func(t *testing.T) { testRestore(t, l) })
}

func setup(t *testing.T) *lab {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Fatal("hostlab needs Docker")
	}
	if _, err := os.Stat(filepath.Join(root, "bin/linux-amd64/claudam-agent")); err != nil {
		t.Fatal("run `make agent` first: the Compose control plane of the restore carries bin/linux-amd64/claudam-agent")
	}
	l := &lab{root: root, name: "hostlab-" + envOr("HOSTLAB", "lab"), tmp: t.TempDir()}
	switch a := mustDocker(t, "info", "--format", "{{.Architecture}}"); a {
	case "aarch64", "arm64":
		l.arch = "arm64"
	case "x86_64", "amd64":
		l.arch = "amd64"
	default:
		t.Fatalf("Docker runs %s: no release package for it", a)
	}
	start := time.Now()
	l.image = l.name + "-host"
	mustDocker(t, "build", "-q", "-t", l.image, filepath.Join(root, "test/hostlab"))
	t.Logf("image %s (%s)", l.image, time.Since(start).Round(time.Second))

	// The packages, as the release workflow builds them, for the
	// containers' architecture.
	l.srv = filepath.Join(l.tmp, "srv")
	for _, p := range []struct{ ver, tags string }{{v1, ""}, {v2, ""}, {v3, "hostlabschema"}} {
		l.release(t, p.ver, p.tags)
	}
	pkg := func(v string) string { return "claudam-" + v + "-linux-" + l.arch + ".tar.gz" }
	b, err := os.ReadFile(filepath.Join(l.srv, v2, pkg(v2)))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(l.srv, tampered, pkg(tampered)), append(b, "tampered\n"...), 0o644)
	writeFile(t, filepath.Join(l.srv, tampered, "SHA256SUMS"),
		[]byte(fileSHA256(t, filepath.Join(l.srv, v2, pkg(v2)))+"  "+pkg(tampered)+"\n"), 0o644)

	// The deployer, for this computer.
	l.deploy = filepath.Join(l.tmp, "bin", "claudam-deploy")
	if out, err := command(root, nil, nil, "go", "build", "-o", l.deploy, "./cmd/claudam-deploy"); err != nil {
		t.Fatalf("go build claudam-deploy: %v\n%s", err, out)
	}

	// fakegh: github.com and objects.githubusercontent.com with a lab CA
	// the hosts trust.
	gh := filepath.Join(l.tmp, "fakegh")
	if out, err := command(root, nil, []string{"CGO_ENABLED=0", "GOOS=linux", "GOARCH=" + l.arch}, "go", "build",
		"-tags", "hostlab", "-o", filepath.Join(gh, "fakegh"), "./test/hostlab/fakegh"); err != nil {
		t.Fatalf("go build fakegh: %v\n%s", err, out)
	}
	now := time.Now()
	ca, err := pki.NewCA("hostlab download CA", 24*time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := pki.IssueLeaf(ca, pki.LeafSpec{CommonName: "github.com", DNSNames: []string{"github.com", "objects.githubusercontent.com", "oauth2.googleapis.com", smtpServer},
		Usage: pki.ServerAuth, Validity: 24 * time.Hour}, now)
	if err != nil {
		t.Fatal(err)
	}
	l.ghCA = ca.CertPEM
	writeFile(t, filepath.Join(gh, "cert.pem"), leaf.CertPEM, 0o644)
	writeFile(t, filepath.Join(gh, "key.pem"), leaf.KeyPEM, 0o644)
	l.ctl = filepath.Join(l.tmp, "ctl")
	if err := os.MkdirAll(l.ctl, 0o755); err != nil {
		t.Fatal(err)
	}
	l.network = l.name
	_, _ = docker("rm", "-f", "-v", l.name+"-fakegh")
	_, _ = docker("network", "rm", l.network)
	mustDocker(t, "network", "create", l.network)
	t.Cleanup(func() {
		if t.Failed() {
			out, _ := docker("logs", "--tail", "40", l.name+"-fakegh")
			t.Logf("fakegh:\n%s", out)
		}
		if os.Getenv("HOSTLAB_KEEP") == "" {
			_, _ = docker("rm", "-f", "-v", l.name+"-fakegh")
			_, _ = docker("network", "rm", l.network)
		}
	})
	mustDocker(t, "run", "-d", "--name", l.name+"-fakegh", "--network", l.network,
		"-v", gh+":/fakegh:ro", "-v", l.srv+":/srv:ro", "-v", l.ctl+":/ctl", debianImage,
		"/fakegh/fakegh", "-dir", "/srv", "-ctl", "/ctl", "-repo", repo, "-cert", "/fakegh/cert.pem", "-key", "/fakegh/key.pem")
	l.ghIP = mustDocker(t, "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", l.name+"-fakegh")

	// The key directory install uses, made the way claudam-control makes
	// its own; its recovery key is not needed.
	l.keys = filepath.Join(l.tmp, "keys")
	if _, _, err := keys.Ensure(l.keys, now); err != nil {
		t.Fatal(err)
	}
	return l
}

// release builds the package of version v (or reuses dist/v with
// HOSTLAB_REUSE=1) and puts it where fakegh serves it.
func (l *lab) release(t *testing.T, v, tags string) {
	t.Helper()
	dist := filepath.Join(l.root, "dist", v)
	pkg := "claudam-" + v + "-linux-" + l.arch + ".tar.gz"
	if _, err := os.Stat(filepath.Join(dist, pkg)); err != nil || os.Getenv("HOSTLAB_REUSE") == "" {
		start := time.Now()
		out, err := command(l.root, nil, []string{"VERSION=" + v, "ARCH=" + l.arch, "GOTAGS=" + tags},
			"bash", "deploy/release/package.sh")
		if err != nil {
			t.Fatalf("package %s: %v\n%s", v, err, out)
		}
		t.Logf("package %s built (%s)", v, time.Since(start).Round(time.Second))
	}
	for _, f := range []string{pkg, "SHA256SUMS"} {
		b, err := os.ReadFile(filepath.Join(dist, f))
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(l.srv, v, f), b, 0o644)
	}
}

// testCheck: the read-only precheck (09 §13.6 step 1) passes on a fresh
// host, changes nothing, and fails on each item it checks.
func testCheck(t *testing.T, l *lab) {
	h := l.newHost(t, "check", l.keys)
	out := h.mustDeploy(t, "check")
	if !strings.Contains(out, "precheck passed") || strings.Contains(out, "[FAIL]") {
		t.Fatal("check did not pass")
	}
	for _, item := range []string{"SSH host key", "node name", "Debian", "architecture", "tools",
		"agent on 127.0.0.1:9443 from the host itself", "SSH port forward (ssh -L) to 127.0.0.1:9443",
		"domain " + domain + " resolves on the host to HOST only", "ports 7080 and 443 free", "/opt/claudam absent",
		"PostgreSQL not installed", "free space on /", "clock synchronized"} {
		if !strings.Contains(out, "[ok  ] "+item) {
			t.Errorf("check: no passed item %q", item)
		}
	}
	h.must(t, "[ ! -e /opt/claudam ] && [ ! -e /etc/claudam ] && ! id claudam-control >/dev/null 2>&1 && "+
		"! dpkg-query -W postgresql-17 >/dev/null 2>&1 && [ ! -e /run/claudam-deploy ]")

	// HOST is 127.0.0.1 in the lab, so the agent on 127.0.0.1 and on HOST
	// is one item.
	for _, c := range []struct {
		name          string
		items         []string
		breakIt, mend string
	}{
		{"domain elsewhere", []string{"domain " + domain},
			`cp /etc/hosts /run/hosts.orig && { sed '/` + domain + `/d' /run/hosts.orig; echo '192.0.2.7 ` + domain + `'; } >/etc/hosts`,
			`cat /run/hosts.orig >/etc/hosts`},
		{"an AAAA record", []string{"domain " + domain},
			`cp /etc/hosts /run/hosts.orig && echo '2001:db8::7 ` + domain + `' >>/etc/hosts`,
			`cat /run/hosts.orig >/etc/hosts`},
		{"no port forwarding", []string{"SSH port forward"},
			`printf 'AllowTcpForwarding no\n' >/etc/ssh/sshd_config.d/00-hostlab.conf && systemctl reload ssh`,
			`rm /etc/ssh/sshd_config.d/00-hostlab.conf && systemctl reload ssh`},
		{"agent stopped", []string{"agent on 127.0.0.1:9443", "SSH port forward"},
			`systemctl stop claudam-agent`,
			`systemctl start claudam-agent && for i in $(seq 50); do ss -Hltn | grep -q ':9443 ' && exit 0; sleep 0.2; done; exit 1`},
		{"443 taken", []string{"ports 7080 and 443 free"},
			`systemd-run -q --unit hostlab-443 openssl s_server -quiet -accept 443 -cert /etc/hostlab/agent.crt -key /etc/hostlab/agent.key && ` +
				`for i in $(seq 50); do ss -Hltn | grep -q ':443 ' && exit 0; sleep 0.2; done; exit 1`,
			`systemctl stop hostlab-443`},
		{"/opt/claudam there", []string{"/opt/claudam absent"}, `mkdir /opt/claudam`, `rmdir /opt/claudam`},
		{"clock not synchronized", []string{"clock synchronized"}, `touch /run/hostlab/ntp-unsynced`, `rm /run/hostlab/ntp-unsynced`},
	} {
		t.Run(c.name, func(t *testing.T) {
			h.must(t, c.breakIt)
			defer h.must(t, c.mend)
			out := h.failDeploy(t, "precheck failed", "check")
			for _, item := range c.items {
				if !strings.Contains(out, "[FAIL] "+item) {
					t.Errorf("check did not fail on %q", item)
				}
			}
			if n := strings.Count(out, "[FAIL]"); n != len(c.items) {
				t.Errorf("%d items failed, want %d", n, len(c.items))
			}
		})
	}
	t.Run("another host key", func(t *testing.T) {
		h.writeEnv(t, "SHA256:"+strings.Repeat("A", 43), node)
		defer h.writeEnv(t, h.hostKey, node)
		out := h.failDeploy(t, "not SSH_HOST_KEY: not connecting", "check")
		if strings.Contains(out, "host#") {
			t.Error("a script was shown: the deployer went on after the host key")
		}
	})
	t.Run("another node", func(t *testing.T) {
		h.writeEnv(t, h.hostKey, "pve02")
		defer h.writeEnv(t, h.hostKey, node)
		h.failDeploy(t, "wrong machine?", "check")
	})
}

// snapshot is what installing must not change on the host (06 M12 「装一
// 次」): iptables, the forwarding switches, the network interfaces.
func (h *host) snapshot(t *testing.T) string {
	t.Helper()
	return h.must(t, `{ iptables-save; ip6tables-save; } 2>&1 | grep -v '^#'
sysctl net.ipv4.ip_forward net.ipv4.conf.all.forwarding net.ipv6.conf.all.forwarding
ip -o link | cut -d ' ' -f 2-
ip -o addr | awk '{print $2, $3, $4}'`)
}

// testInstall: install, the second run, the sandbox, a PostgreSQL restart,
// the emergency entry, the login, the services, the web admin's move,
// upgrade and rollback, a tampered package, fetch-backup,
// rotate-admin-token, the move back, restart, stop.
func testInstall(t *testing.T, l *lab) {
	h := l.newHost(t, "install", l.keys)
	before := h.snapshot(t)
	secrets := secretsOf(t, l.keys)

	s := h.sample(t)
	out := h.mustDeploy(t, "install", "--version", v1, "--keys", l.keys)
	cmdlines := s.stop(t)
	noSecrets(t, "install's output", out, secrets...)
	noSecrets(t, "command lines on the host during install", cmdlines, secrets...)
	if !strings.Contains(cmdlines, "flock -n /run/claudam-deploy.lock") {
		t.Error("the sampler did not see the deployer's commands")
	}
	if !strings.Contains(out, "installed: claudam-control "+v1) {
		t.Fatal("install did not report the version")
	}
	token := h.token(t)
	t.Run("once", func(t *testing.T) {
		h.must(t, "systemctl is-active -q claudam-control claudam-web postgresql@17-main.service && "+
			"systemctl is-enabled -q claudam-control claudam-web postgresql.service")
		b := h.brief(t, token)
		if b.Controller.Version != v1 || string(b.Controller.ReadOnly) != "null" {
			t.Errorf("brief: %+v", b.Controller)
		}
		// claudam-control is connected as claudam over the socket; nothing
		// connects over TCP, nothing listens on 5432.
		if n := h.must(t, `runuser -u postgres -- psql -X -tA -c "SELECT count(*) FROM pg_stat_activity WHERE usename = 'claudam' AND client_addr IS NULL AND client_port = -1"`); n == "0" {
			t.Error("claudam-control has no connection over the socket")
		}
		if n := h.must(t, `runuser -u postgres -- psql -X -tA -c "SELECT count(*) FROM pg_stat_activity WHERE client_addr IS NOT NULL"`); n != "0" {
			t.Errorf("%s connections over TCP", n)
		}
		listen := h.must(t, "ss -Hltn | awk '{print $4}' | sort")
		if strings.Contains(listen, ":5432") {
			t.Errorf("something listens on 5432:\n%s", listen)
		}
		if !strings.Contains(listen, "127.0.0.1:7080") || strings.Contains(listen, "*:7080") || strings.Contains(listen, "0.0.0.0:7080") {
			t.Errorf("claudam-control is not on 127.0.0.1:7080 only:\n%s", listen)
		}
		if h.must(t, `runuser -u postgres -- psql -X -tA -c 'SHOW listen_addresses'`) != "" {
			t.Error("listen_addresses is not empty")
		}
		if after := h.snapshot(t); after != before {
			t.Errorf("install changed iptables, forwarding or the interfaces:\nbefore:\n%s\nafter:\n%s", before, after)
		}
		h.must(t, `[ "$(readlink /opt/claudam/current)" = releases/`+v1+` ] && [ "$(stat -c '%U:%G %a' /var/lib/claudam/keys)" = "claudam-control:claudam-control 700" ] && `+
			`[ "$(stat -c '%U:%G %a' /etc/claudam/control.env)" = "root:root 644" ] && grep -qx 'CLAUDAM_PUBLIC_HOSTS=`+domain+`' /etc/claudam/control.env && `+
			`[ "$(stat -c '%G %a' /var/run/postgresql/.s.PGSQL.5432)" = "claudam-db 770" ] && `+
			`[ "$(getent group claudam-db | cut -d: -f4 | tr , '\n' | sort | tr '\n' ' ')" = "claudam-control postgres " ]`)
	})

	t.Run("again changes nothing", func(t *testing.T) {
		ids := h.must(t, "systemctl show -p InvocationID --value claudam-control claudam-web postgresql@17-main.service")
		out := h.mustDeploy(t, "install", "--version", v1, "--keys", l.keys)
		if c := changes(out); len(c) > 0 {
			t.Errorf("the second install changed: %q", c)
		}
		if after := h.must(t, "systemctl show -p InvocationID --value claudam-control claudam-web postgresql@17-main.service"); after != ids {
			t.Error("the second install restarted a service")
		}
	})

	t.Run("sandbox", func(t *testing.T) { testSandbox(t, h) })

	t.Run("postgres restart", func(t *testing.T) {
		id := h.prop(t, "claudam-control", "InvocationID")
		h.must(t, "systemctl restart postgresql@17-main.service")
		deadline := time.Now().Add(30 * time.Second)
		for {
			a, err := h.api(t, "GET", "/api/v1/status", "127.0.0.1:7080", token, nil)
			if err == nil && a.code == 200 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("after the restart: %v %d %s", err, a.code, a.body)
			}
			time.Sleep(time.Second)
		}
		if h.prop(t, "claudam-control", "InvocationID") != id || h.prop(t, "claudam-control", "NRestarts") != "0" {
			t.Error("claudam-control restarted with the database")
		}
	})

	t.Run("emergency entry", func(t *testing.T) { testEmergency(t, h, token) })

	var password string
	t.Run("credential", func(t *testing.T) { password = testCredential(t, h, token) })

	t.Run("services on", func(t *testing.T) { testServicesOn(t, h) })

	var mv *move
	t.Run("the web admin moves", func(t *testing.T) { mv = testMove(t, h, password) })
	if mv == nil {
		t.FailNow()
	}

	t.Run("the user portal opens", func(t *testing.T) { testPortalOn(t, h, mv) })

	t.Run("upgrade and rollback", func(t *testing.T) {
		// Two older releases, to see the pruning keep three.
		h.must(t, "mkdir /opt/claudam/releases/old-a /opt/claudam/releases/old-b && "+
			"touch -d '3 days ago' /opt/claudam/releases/old-a && touch -d '2 days ago' /opt/claudam/releases/old-b")
		backups := h.must(t, "ls /var/lib/claudam/backups | wc -l")
		out := h.mustDeploy(t, "upgrade", "--version", v2)
		if !strings.Contains(out, "upgraded: "+v1+" -> "+v2) || h.brief(t, token).Controller.Version != v2 {
			t.Fatal("upgrade to " + v2 + " did not report it")
		}
		if h.must(t, "ls /var/lib/claudam/backups | wc -l") == backups {
			t.Error("no backup before the upgrade")
		}
		if got := h.must(t, "ls /opt/claudam/releases | sort | tr '\\n' ' '"); got != "hostlab1 hostlab2 old-b" {
			t.Errorf("releases after the upgrade: %q", got)
		}
		if c := changes(h.mustDeploy(t, "upgrade", "--version", v2)); len(c) > 0 {
			t.Errorf("upgrading to the current version changed: %q", c)
		}

		out = h.mustDeploy(t, "rollback", "--version", v1)
		if !strings.Contains(out, "rolled back: "+v2+" -> "+v1) || h.brief(t, token).Controller.Version != v1 {
			t.Fatal("rollback to " + v1 + " did not report it")
		}

		h.mustDeploy(t, "upgrade", "--version", v3)
		if h.brief(t, token).Controller.Version != v3 ||
			h.must(t, `runuser -u postgres -- psql -X -tA -d claudam -c "SELECT to_regclass('public.hostlab_schema_marker') IS NOT NULL"`) != "t" {
			t.Fatal(v3 + " did not migrate the database")
		}
		out = h.failDeploy(t, "rollback refused", "rollback", "--version", v1)
		if !strings.Contains(out, "newer than this program") {
			t.Error("the refusal does not say why")
		}
		if h.must(t, "readlink /opt/claudam/current") != "releases/"+v3 || h.brief(t, token).Controller.Version != v3 {
			t.Error("current did not stay at " + v3)
		}
		// Through all of that, the refused rollback included, the web admin
		// kept its name, and the user portal stayed open with its trial.
		portalIs(t, h, true, true)
		mv.pages(t, "status 200", "status 200")
	})

	t.Run("the user portal closes", func(t *testing.T) { testPortalOff(t, h, mv) })

	t.Run("services off", func(t *testing.T) { testServicesOff(t, h) })

	t.Run("package does not match SHA256SUMS", func(t *testing.T) {
		ids := h.must(t, "systemctl show -p InvocationID --value claudam-control claudam-web")
		h.failDeploy(t, "does not match SHA256SUMS", "upgrade", "--version", tampered)
		h.must(t, `[ ! -e /opt/claudam/releases/`+tampered+` ] && [ -z "$(ls -A /opt/claudam/releases | grep '^\.')" ] && `+
			`[ "$(readlink /opt/claudam/current)" = releases/`+v3+` ]`)
		if h.must(t, "systemctl show -p InvocationID --value claudam-control claudam-web") != ids {
			t.Error("a service restarted")
		}
	})

	t.Run("fetch-backup", func(t *testing.T) {
		dir := filepath.Join(h.dir, "fetched")
		out := h.mustDeploy(t, "fetch-backup", "--dir", dir)
		onHost := strings.Fields(h.must(t, "cd /var/lib/claudam/backups && sha256sum *.tar.age | sort -k 2"))
		if len(onHost) < 4 {
			t.Fatalf("backups on the host: %q", onHost)
		}
		for i := 0; i+1 < len(onHost); i += 2 {
			if got := fileSHA256(t, filepath.Join(dir, onHost[i+1])); got != onHost[i] {
				t.Errorf("%s differs", onHost[i+1])
			}
			if st, err := os.Stat(filepath.Join(dir, onHost[i+1])); err != nil || st.Mode().Perm() != 0o600 {
				t.Errorf("%s: %v %v", onHost[i+1], st.Mode(), err)
			}
		}
		if !strings.Contains(out, fmt.Sprintf("%d copied", len(onHost)/2)) {
			t.Error("fetch-backup did not report the copies")
		}
		if out := h.mustDeploy(t, "fetch-backup", "--dir", dir); !strings.Contains(out, "0 copied") {
			t.Error("the second fetch-backup copied again")
		}
	})

	t.Run("rotate-admin-token", func(t *testing.T) {
		old := h.token(t)
		s := h.sample(t)
		out := h.mustDeploy(t, "rotate-admin-token")
		cmdlines := s.stop(t)
		token = h.token(t)
		if token == old || len(token) < 32 {
			t.Fatal("the local admin.token did not change")
		}
		noSecrets(t, "rotate-admin-token's output", out, old, token)
		noSecrets(t, "command lines on the host during rotate-admin-token", cmdlines, old, token)
		if a, err := h.api(t, "GET", "/api/v1/status", "127.0.0.1:7080", old, nil); err != nil || a.code != 401 {
			t.Errorf("the old token: %v %d", err, a.code)
		}
		h.brief(t, token)
		if h.must(t, "sha256sum </var/lib/claudam/keys/admin.token | cut -d ' ' -f 1") != fileSHA256(t, filepath.Join(l.keys, keys.AdminToken)) {
			t.Error("the host's admin.token is not the local one")
		}
		if _, err := os.Stat(filepath.Join(l.keys, keys.AdminToken+".new")); err == nil {
			t.Error("admin.token.new is left")
		}
	})

	t.Run("the web admin moves back", func(t *testing.T) { testMoveBack(t, h, mv) })

	t.Run("restart and stop", func(t *testing.T) {
		ids := h.must(t, "systemctl show -p InvocationID --value claudam-control claudam-web")
		h.mustDeploy(t, "restart")
		if h.must(t, "systemctl show -p InvocationID --value claudam-control claudam-web") == ids {
			t.Error("restart did not restart")
		}
		h.brief(t, token)
		h.mustDeploy(t, "stop")
		h.must(t, "! systemctl is-active -q claudam-control && ! systemctl is-active -q claudam-web && "+
			"! systemctl is-enabled -q claudam-control && ! systemctl is-enabled -q claudam-web")
		if _, err := h.api(t, "GET", "/api/v1/status", "127.0.0.1:7080", token, nil); err == nil {
			t.Error("claudam-control answers after stop")
		}
		h.failDeploy(t, "not enabled", "restart")
		h.must(t, "! systemctl is-active -q claudam-control")
	})
}

// testSandbox: 06 M12 「沙箱」. The running services' own namespaces and
// credentials, then probes run with exactly the units' [Service] settings.
func testSandbox(t *testing.T, h *host) {
	status := func(unit string) string {
		pid := h.prop(t, unit, "MainPID")
		return h.must(t, "grep -E '^(Uid|CapEff|CapBnd|CapAmb|NoNewPrivs|Seccomp):' /proc/"+pid+"/status | tr -s '\\t ' ' '")
	}
	for unit, want := range map[string][]string{
		"claudam-control": {"CapEff: 0000000000000000", "CapBnd: 0000000000000000", "CapAmb: 0000000000000000", "NoNewPrivs: 1", "Seccomp: 2"},
		"claudam-web":     {"CapEff: 0000000000000400", "CapBnd: 0000000000000400", "CapAmb: 0000000000000400", "NoNewPrivs: 1", "Seccomp: 2"},
	} {
		st := status(unit)
		for _, w := range want {
			if !strings.Contains(st, w) {
				t.Errorf("%s: no %q in\n%s", unit, w, st)
			}
		}
		if strings.Contains(st, "Uid: 0 ") {
			t.Errorf("%s runs as root", unit)
		}
	}
	// claudam-web's mount namespace: the key directory and control.env are
	// not there; everything is read-only but its state directory.
	web := h.prop(t, "claudam-web", "MainPID")
	h.must(t, "nsenter -t "+web+" -m -- sh -c '[ -z \"$(ls -A /var/lib/claudam)\" ] && [ ! -e /var/lib/claudam/keys/admin.token ] && "+
		"[ ! -e /etc/claudam/control.env ] && ! touch /opt/claudam/x 2>/dev/null && ! touch /etc/x 2>/dev/null && "+
		"touch /var/lib/claudam-web/x && rm /var/lib/claudam-web/x && [ -z \"$(ls -A /root)\" ]'")
	ctl := h.prop(t, "claudam-control", "MainPID")
	h.must(t, "nsenter -t "+ctl+" -m -- sh -c '! touch /opt/claudam/x 2>/dev/null && ! touch /etc/x 2>/dev/null && "+
		"! touch /usr/x 2>/dev/null && touch /var/lib/claudam/x && rm /var/lib/claudam/x && [ -z \"$(ls -A /root)\" ]'")

	psql := "/usr/lib/postgresql/17/bin/psql -X -tA -h /var/run/postgresql -U claudam -d claudam -c 'SELECT current_user'"
	if got, err := h.probe(t, "claudam-control.service", psql); err != nil || got != "claudam" {
		t.Errorf("claudam-control's sandbox cannot use the database: %v %s", err, got)
	}
	for _, probe := range []string{psql, "cat /var/lib/claudam/keys/admin.token", "cat /etc/claudam/control.env", "ls /var/lib/claudam/keys"} {
		got, err := h.probe(t, "claudam-web.service", probe)
		if err == nil || probe == psql && strings.Contains(got, "claudam") {
			t.Errorf("claudam-web's sandbox: %s: %v %s", probe, err, got)
		}
		t.Logf("claudam-web's sandbox: %s: %v: %s", probe, err, got)
	}
	// The socket is refused by RestrictAddressFamilies itself, not only by
	// the socket file's group: the same probe as claudam-control with only
	// that setting.
	if got, err := h.probe2(t, psql, "User=claudam-control", "RestrictAddressFamilies=AF_INET AF_INET6"); err == nil {
		t.Errorf("RestrictAddressFamilies alone lets psql in: %s", got)
	} else {
		t.Logf("claudam-control with only RestrictAddressFamilies=AF_INET AF_INET6: %v: %s", err, got)
	}
	// Other system users reach neither the socket nor the role claudam;
	// nothing listens on TCP.
	for _, probe := range []string{
		"runuser -u nobody -- " + psql,
		"runuser -u claudam-web -- " + psql,
		"runuser -u postgres -- " + psql,
		"/usr/lib/postgresql/17/bin/psql -X -h 127.0.0.1 -U claudam -d claudam -c 'SELECT 1'",
	} {
		if out, err := h.sh(probe); err == nil {
			t.Errorf("%s: it got in: %s", probe, out)
		}
	}
	for _, unit := range []string{"claudam-control.service", "claudam-web.service", "postgresql@17-main.service"} {
		out, _ := h.sh("systemd-analyze security --no-pager " + unit)
		t.Logf("systemd-analyze security %s:\n%s", unit, out)
	}
}

// probe runs a command as a transient service with the [Service] settings
// of an installed unit (all but how it starts and restarts).
func (h *host) probe(t *testing.T, unit, command string) (string, error) {
	t.Helper()
	text := h.must(t, "cat /etc/systemd/system/"+unit)
	args := []string{"exec", h.name, "systemd-run", "--wait", "--pipe", "--quiet", "--collect"}
	in := false
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			in = line == "[Service]"
			continue
		}
		if !in || line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		switch k, _, _ := strings.Cut(line, "="); k {
		case "Type", "ExecStart", "Restart", "RestartSec":
			continue
		}
		args = append(args, "-p", line)
	}
	out, err := docker(append(args, "--", "sh", "-c", command)...)
	return strings.TrimSpace(out), err
}

// probe2 runs a command as a transient service with only the given
// properties.
func (h *host) probe2(t *testing.T, command string, props ...string) (string, error) {
	t.Helper()
	args := []string{"exec", h.name, "systemd-run", "--wait", "--pipe", "--quiet", "--collect"}
	for _, p := range props {
		args = append(args, "-p", p)
	}
	out, err := docker(append(args, "--", "sh", "-c", command)...)
	return strings.TrimSpace(out), err
}

// testEmergency: 09 §13.3 with this computer's ssh: the admin token works
// through ssh -L on the local name; on the public name it is refused.
func testEmergency(t *testing.T, h *host, token string) {
	ssh, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("no ssh on this computer")
	}
	kh := filepath.Join(h.dir, "known_hosts")
	writeFile(t, kh, []byte("[127.0.0.1]:"+h.sshPort+" "+h.pubKey+"\n"), 0o600)
	local := freeAddr(t)
	cmd := exec.Command(ssh, "-F", "/dev/null", "-N", "-L", local+":127.0.0.1:7080", "-i", h.sshKey, "-p", h.sshPort,
		"-o", "UserKnownHostsFile="+kh, "-o", "StrictHostKeyChecking=yes", "-o", "IdentitiesOnly=yes",
		"-o", "BatchMode=yes", "-o", "ExitOnForwardFailure=yes", "root@127.0.0.1")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	get := func(hostHeader string) int {
		req, _ := http.NewRequest("GET", "http://"+local+"/api/v1/status", nil)
		req.Host = hostHeader
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0
		}
		_, _ = io.Copy(io.Discard, res.Body)
		_ = res.Body.Close()
		return res.StatusCode
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		if c, err := net.Dial("tcp", local); err == nil {
			_ = c.Close()
			if code := get("127.0.0.1:7080"); code == 200 {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("ssh -L did not come up: %s", stderr.String())
		}
		time.Sleep(300 * time.Millisecond)
	}
	// This computer's 7080 is not used here (the control plane may run on
	// it): the browser's Host is set to what ssh -L 7080:… gives.
	// 03 §4.1: the admin token is no good on the public name (401).
	if code := get(domain); code != 401 {
		t.Errorf("the admin token on the public name: %d, want 401", code)
	}
}

// testCredential: 09 §13.2 through the deployer: the password twice, the
// link only in the --save file, the code from it. It returns the password.
func testCredential(t *testing.T, h *host, token string) string {
	save := filepath.Join(h.dir, "otpauth.txt")
	pw := randomHex(12)
	cmd := exec.Command(h.l.deploy, "--config", h.env, "credential", "--save", save)
	cmd.Dir = h.dir
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(in, pw+"\n"+pw+"\n")
	var link string
	deadline := time.Now().Add(60 * time.Second)
	for link == "" {
		if b, err := os.ReadFile(save); err == nil && strings.HasSuffix(string(b), "\n") {
			link = strings.TrimSpace(string(b))
			break
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			t.Fatalf("no link in --save:\n%s", out.String())
		}
		time.Sleep(200 * time.Millisecond)
	}
	if st, _ := os.Stat(save); st.Mode().Perm() != 0o600 {
		t.Errorf("--save is %v", st.Mode())
	}
	u, err := url.Parse(link)
	if err != nil {
		t.Fatal("the saved link is not a URL")
	}
	secret, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.ToUpper(u.Query().Get("secret")))
	if err != nil {
		t.Fatal("the saved link has no base32 secret")
	}
	step := credential.Step(time.Now())
	_, _ = io.WriteString(in, credential.Code(secret, step)+"\n")
	_ = in.Close()
	err = cmd.Wait()
	t.Logf("claudam-deploy credential (%v):\n%s", err, out.String())
	if err != nil || !strings.Contains(out.String(), "confirmed") {
		t.Fatal("credential did not confirm")
	}
	noSecrets(t, "credential's output", out.String(), pw, link, u.Query().Get("secret"))
	var st struct {
		Set     bool `json:"set"`
		Pending bool `json:"pending"`
	}
	h.get(t, "/api/v1/system/admin-credential", token, &st)
	if !st.Set || st.Pending {
		t.Errorf("admin-credential: %+v", st)
	}
	// The login of 03 §4.9 on the public name (the Host Caddy passes on),
	// with the next time step's code: control.env's CLAUDAM_PUBLIC_HOSTS.
	a, err := h.api(t, "POST", "/api/v1/session", domain, "",
		map[string]string{"password": pw, "code": credential.Code(secret, step+1), "label": "hostlab"})
	if err != nil || a.code != 200 || !strings.Contains(string(a.body), `"scope":"operate"`) {
		t.Errorf("login on the public name: %v %d %s", err, a.code, a.body)
	}
	if a, err := h.api(t, "POST", "/api/v1/session", "127.0.0.1:7080", "",
		map[string]string{"password": pw, "code": credential.Code(secret, step+1)}); err != nil || a.code != 403 {
		t.Errorf("login on the local name: %v %d %s", err, a.code, a.body)
	}
	return pw
}

// source is a control plane in Compose (deploy/compose.yaml, as on the
// owner's computer before the move) and the backup it made.
type source struct {
	keys, backup, recovery string
	controllerID, bucket   string
	epoch                  int64
	s3Secret               string
}

// composeSource starts deploy/compose.yaml's db and claudam-control as
// Compose project <lab>-src, gives it something to carry (the backup
// upload configuration, with a secret under the master key), makes a
// backup and stops it (09 §13.6 steps 2 and 3).
func (l *lab) composeSource(t *testing.T) source {
	t.Helper()
	dir := filepath.Join(l.tmp, "src")
	for _, d := range []string{"keys", "backups", "recordings", "data/postgres"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	pw := randomHex(24)
	writeFile(t, filepath.Join(dir, "db_password"), []byte(pw), 0o600)
	writeFile(t, filepath.Join(dir, "db_url"), []byte("postgres://claudam:"+pw+"@db:5432/claudam?sslmode=disable"), 0o600)
	api := freeAddr(t)
	writeFile(t, filepath.Join(dir, "override.yaml"), fmt.Appendf(nil, `services:
  db:
    volumes: !override
      - %[1]s/data/postgres:/var/lib/postgresql/data
  claudam-control:
    ports: !override
      - "%[2]s:7080"
    volumes: !override
      - %[1]s/keys:/keys
      - %[1]s/backups:/backups
      - %[1]s/recordings:/recordings
secrets:
  db_password:
    file: %[1]s/db_password
  db_url:
    file: %[1]s/db_url
`, dir, api), 0o600)
	project := l.name + "-src"
	compose := func(args ...string) (string, error) {
		return command(l.root, nil, []string{"CLAUDAM_VERSION=hostlabsrc"}, "docker",
			append([]string{"compose", "-p", project, "-f", "deploy/compose.yaml", "-f", filepath.Join(dir, "override.yaml")}, args...)...)
	}
	down := func() {
		if out, err := compose("down", "-v", "--remove-orphans"); err != nil {
			t.Logf("compose down: %v\n%s", err, out)
		}
	}
	t.Cleanup(down)
	if out, err := compose("up", "-d", "--build", "--wait", "--wait-timeout", "300", "db", "claudam-control"); err != nil {
		logs, _ := compose("logs", "--no-color", "--tail", "60")
		t.Fatalf("compose up: %v\n%s\n%s", err, out, redact(logs))
	}
	try := func(method, path, token string, body any) (int, []byte, error) {
		var rd io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rd = strings.NewReader(string(b))
		}
		req, _ := http.NewRequest(method, "http://"+api+path, rd)
		req.Host = "127.0.0.1:7080"
		req.Header.Set("Authorization", "Bearer "+token)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, nil, err
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, b, nil
	}
	call := func(method, path, token string, body any, out any) {
		t.Helper()
		code, b, err := try(method, path, token, body)
		if err != nil || code != 200 {
			t.Fatalf("%s %s: %v %d %s", method, path, err, code, b)
		}
		if out != nil {
			if err := json.Unmarshal(b, out); err != nil {
				t.Fatal(err)
			}
		}
	}
	var token string
	deadline := time.Now().Add(90 * time.Second)
	for {
		if b, err := os.ReadFile(filepath.Join(dir, "keys", keys.AdminToken)); err == nil && len(strings.TrimSpace(string(b))) >= 32 {
			token = strings.TrimSpace(string(b))
			if code, _, err := try("GET", "/api/v1/status/brief", token, nil); err == nil && code == 200 {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("the Compose claudam-control did not come up")
		}
		time.Sleep(time.Second)
	}
	src := source{keys: filepath.Join(dir, "keys"), recovery: filepath.Join(dir, "recovery.key"),
		bucket: "hostlab-" + randomHex(4), s3Secret: randomHex(20)}
	logs, _ := compose("logs", "--no-color", "claudam-control")
	key := ageKeyRE.FindString(logs)
	if key == "" {
		t.Fatal("no recovery key in the Compose claudam-control's log")
	}
	writeFile(t, src.recovery, []byte(key+"\n"), 0o600)
	// Uploads go to a closed port on the Compose machine and on the host.
	call("PUT", "/api/v1/system/backup-remote", token, map[string]any{"endpoint": "https://127.0.0.1:9", "bucket": src.bucket,
		"accessKeyId": "hostlab", "secretAccessKey": src.s3Secret, "pathStyle": true}, nil)
	var b struct {
		Path string `json:"path"`
	}
	call("POST", "/api/v1/system/backup", token, nil, &b)
	src.backup = filepath.Join(dir, "backups", filepath.Base(b.Path))
	var st brief
	call("GET", "/api/v1/status/brief", token, nil, &st)
	src.controllerID, src.epoch = st.Controller.ID, st.Controller.Epoch
	down()
	if _, err := os.Stat(src.backup); err != nil {
		t.Fatal(err)
	}
	return src
}

// testRestore: the move (09 §13.6 step 4, 06 M12 「搬家」, 「中途失败」):
// restore from a real backup, failing once at each step, then once
// through; a third run changes nothing.
func testRestore(t *testing.T, l *lab) {
	src := l.composeSource(t)
	h := l.newHost(t, "restore", src.keys)
	key, err := os.ReadFile(src.recovery)
	if err != nil {
		t.Fatal(err)
	}
	secrets := append(secretsOf(t, src.keys), strings.TrimSpace(string(key)), src.s3Secret)
	args := []string{"restore", "--version", v1, "--backup", src.backup, "--recovery-key", src.recovery}
	s := h.sample(t)
	var outs strings.Builder

	for _, f := range []struct {
		fault, check string
	}{
		// 1. apt-get killed halfway: dpkg is left half done.
		{"apt", `[ "$(dpkg-query -W -f='${db:Status-Eflag} ${db:Status-Status}' postgresql-17)" = "reinstreq unpacked" ] && [ ! -e /opt/claudam ]`},
		// 2. claudam-web cannot be created.
		{"useradd", `id claudam-control >/dev/null && ! id claudam-web >/dev/null 2>&1 && [ ! -e /opt/claudam ]`},
		// 3. the download breaks off: nothing unpacked, nothing left.
		{"truncate", `[ -z "$(ls -A /opt/claudam/releases)" ]`},
		// 4. PostgreSQL does not restart with the new settings.
		// (After the interrupted installation the cluster may not run at
		// all: the restart is what starts it.)
		{"pg-restart", `[ -e /etc/postgresql/17/main/conf.d/claudam.conf ] && [ "$(stat -c %G /var/run/postgresql/.s.PGSQL.5432 2>/dev/null)" != claudam-db ] && ` +
			`! runuser -u claudam-control -- /usr/lib/postgresql/17/bin/psql -X -h /var/run/postgresql -U claudam -d claudam -c 'SELECT 1' >/dev/null 2>&1 && [ ! -e /etc/claudam/control.env ]`},
		// 5. the import fails at its end: the database stays empty.
		{"import", `[ -d /var/lib/claudam/keys ] && [ ! -e /var/lib/claudam/restore/db.sql ] && ` +
			`[ "$(runuser -u postgres -- psql -X -tA -d claudam -c "SELECT count(*) FROM pg_tables WHERE schemaname = 'public'")" = 0 ] && ` +
			`[ ! -e /etc/systemd/system/claudam-control.service ]`},
		// 6. claudam-web does not start.
		{"web-start", `systemctl is-active -q claudam-control && ! systemctl is-active -q claudam-web && ! systemctl is-enabled -q claudam-web`},
	} {
		t.Run("fails at "+f.fault, func(t *testing.T) {
			flag := "/run/hostlab/fault-" + f.fault
			if f.fault == "truncate" {
				writeFile(t, filepath.Join(l.ctl, "truncate"), nil, 0o644)
			} else {
				h.must(t, "touch "+flag)
			}
			out, err := h.deploy(t, nil, args...)
			outs.WriteString(out)
			if err == nil {
				t.Fatal("restore did not fail")
			}
			if f.fault == "truncate" {
				if _, err := os.Stat(filepath.Join(l.ctl, "truncate")); err == nil {
					t.Fatal("fakegh did not break the download off")
				}
			} else {
				h.must(t, "[ ! -e "+flag+" ]")
			}
			if out, err := h.sh(f.check); err != nil {
				t.Errorf("after the failure: %s: %v %s", f.check, err, out)
			}
		})
	}

	out := h.mustDeploy(t, args...)
	outs.WriteString(out)
	if !strings.Contains(out, "restored: claudam-control "+v1) || !strings.Contains(out, "  + epoch") {
		t.Fatal("restore did not finish with a takeover")
	}
	token := h.token(t)
	b := h.brief(t, token)
	if b.Controller.ID != src.controllerID || b.Controller.Epoch <= src.epoch || string(b.Controller.ReadOnly) != "null" ||
		b.Controller.Version != v1 {
		t.Errorf("after the move: %+v; the backup was controller %s, epoch %d", b.Controller, src.controllerID, src.epoch)
	}
	var rem struct {
		Bucket string `json:"bucket"`
	}
	h.get(t, "/api/v1/system/backup-remote", token, &rem)
	if rem.Bucket != src.bucket {
		t.Errorf("the backup's data is not there: bucket %q, want %q", rem.Bucket, src.bucket)
	}
	again := h.mustDeploy(t, args...)
	outs.WriteString(again)
	if c := changes(again); len(c) > 0 {
		t.Errorf("restore again changed: %q", c)
	}
	if !strings.Contains(again, "taken over before") || !strings.Contains(again, "not imported again") {
		t.Error("restore again did not see the earlier run")
	}
	cmdlines := s.stop(t)
	noSecrets(t, "restore's output", outs.String(), secrets...)
	noSecrets(t, "command lines on the host during restore", cmdlines, secrets...)
	if out := h.must(t, "journalctl --no-pager -u claudam-control -u claudam-web | grep -c AGE-SECRET-KEY || true"); out != "0" {
		t.Error("a recovery key in the journal")
	}
	if regexp.MustCompile(`(?m)^\s*\+ .*recovery`).MatchString(outs.String()) {
		t.Error("restore reports something about the recovery key")
	}
}
