//go:build systemdtest

package systemd

// The layout migration (04 §15.5, M11-06) under a real systemd, sshd and
// Debian's /bin/sh (dash): the control plane's enroller migrates a host
// set up as enrolled before the rename to claudam, over SSH, and the host
// boots into the new layout; a failure at step 7 rolls back to an old
// layout that runs and boots again. The agent program and pvesh are fakes
// (test/systemd/layout); PVE's own behaviour is not tested here.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"claudam/internal/control/agentclient"
	"claudam/internal/control/enroll"
	"claudam/internal/control/keys"
	"claudam/internal/store/pg"
	"claudam/internal/store/pg/pgtest"
	"claudam/test/fakessh"
)

const layoutImage = "layout-migrate-test"

var (
	layoutOnce sync.Once
	layoutErr  error
)

// buildLayoutImage assembles test/systemd/layout with the old layout's
// files (testdata/legacy-layout), the placeholder pve-cluster unit and the
// fake pvesh.
func buildLayoutImage() error {
	ctx, err := os.MkdirTemp("", "layout-migrate-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(ctx)
	if err := os.CopyFS(ctx, os.DirFS("layout")); err != nil {
		return err
	}
	if err := os.CopyFS(filepath.Join(ctx, "legacy"), os.DirFS(filepath.Join("..", "..", "testdata", "legacy-layout"))); err != nil {
		return err
	}
	b, err := os.ReadFile(filepath.Join("files", "pve-cluster.service"))
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(ctx, "pve-cluster.service"), b, 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(ctx, "pvesh.pl"), []byte(fakessh.FakePVESH), 0o755); err != nil {
		return err
	}
	out, err := exec.Command("docker", "build", "-q", "-t", layoutImage, ctx).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v\n%s", err, out)
	}
	return nil
}

// legacyHost is a container with the old layout and the old agent
// running, and an enroller with the host in its database.
type legacyHost struct {
	*box
	db      *pg.DB
	e       *enroll.Enroller
	secret  string
	newDown atomic.Bool // the new agent does not answer on 9443
}

func bootLegacy(t *testing.T) *legacyHost {
	t.Helper()
	layoutOnce.Do(func() { layoutErr = buildLayoutImage() })
	if layoutErr != nil {
		t.Fatal(layoutErr)
	}
	name := fmt.Sprintf("layout-migrate-%d", time.Now().UnixNano())
	out, err := exec.Command("docker", "run", "-d", "--name", name, "--privileged", "--cgroupns=host",
		"-v", "/sys/fs/cgroup:/sys/fs/cgroup:rw", "--tmpfs", "/run", "--tmpfs", "/run/lock", "-p", "127.0.0.1::22", layoutImage).CombinedOutput()
	if err != nil {
		t.Fatalf("docker run: %v\n%s", err, out)
	}
	b := &box{t: t, name: name}
	t.Cleanup(func() {
		if t.Failed() {
			o, _ := b.sh("systemctl --no-pager list-units --all 'cc-*' 'claudam-*'; journalctl --no-pager -b -u cc-agent -u claudam-agent -u cc-agent-rollback -u claudam-agent-rollback | tail -n 60")
			t.Logf("container %s:\n%s", name, o)
		}
		_ = exec.Command("docker", "rm", "-f", name).Run()
	})
	b.waitBoot()

	k, _, err := keys.Ensure(t.TempDir(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	b.write("/root/.ssh/authorized_keys", k.SSHPublic+"\n")
	r := make([]byte, 16)
	_, _ = rand.Read(r)
	secret := hex.EncodeToString(r)
	b.write("/etc/cc-agent/pve-token", "cc-agent@pve!agent="+secret+"\n")
	pve, _ := json.Marshal(map[string]any{
		"roles":    map[string]string{"CCAgent": "Sys.Audit,VM.Audit,SDN.Use"},
		"users":    map[string]any{"cc-agent@pve": map[string]any{"comment": "cc agent", "tokens": map[string]any{"agent": map[string]any{"privsep": 0}}}},
		"acl":      []map[string]any{{"path": "/", "type": "user", "ugid": "cc-agent@pve", "roleid": "CCAgent", "propagate": 1}},
		"tokencfg": map[string]string{"cc-agent@pve!agent": secret},
	})
	b.write("/var/lib/fakepve/pve.json", string(pve))
	b.must("chmod 0600 /root/.ssh/authorized_keys; chmod 0400 /etc/cc-agent/pve-token; systemctl enable --now cc-agent.service")
	if s := b.prop("cc-agent.service", "ActiveState"); s != "active" {
		t.Fatalf("old agent: %s", s)
	}

	var fps []string
	for _, kt := range []string{"ed25519", "ecdsa", "rsa"} {
		f := strings.Fields(b.must("ssh-keygen -lf /etc/ssh/ssh_host_" + kt + "_key.pub"))
		fps = append(fps, f[1])
	}
	port := sshPort(t, name)

	ctx := context.Background()
	db, err := pg.Open(ctx, pgtest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if err := db.AddHost(ctx, pg.Host{Name: node, HostNumber: 1, Address: "127.0.0.1", SSHPort: port, SSHHostKeyFPs: fps,
		PVECertFP: "AA:BB", Phase: enroll.PhaseConverging}, "pin"); err != nil {
		t.Fatal(err)
	}
	if err := db.UpdateAgentInfo(ctx, node, "1.0.0", enroll.MinLayoutRevision, "boot-1"); err != nil {
		t.Fatal(err)
	}
	if err := db.AdoptStoreID(ctx, node, "store-1"); err != nil {
		t.Fatal(err)
	}
	lh := &legacyHost{box: b, db: db, secret: secret}
	lh.e = enroll.New(enroll.Options{DB: db, Keys: k, Log: slog.New(slog.DiscardHandler), DialTimeout: 10 * time.Second,
		AgentWait: 15 * time.Second, AgentInfo: lh.info})
	return lh
}

// sshPort is the host port docker gave the container's sshd (another one
// after each restart).
func sshPort(t *testing.T, name string) int {
	t.Helper()
	po, err := exec.Command("docker", "port", name, "22/tcp").Output()
	if err != nil {
		t.Fatal(err)
	}
	_, ps, _ := strings.Cut(strings.TrimSpace(strings.Split(string(po), "\n")[0]), ":")
	port, err := strconv.Atoi(ps)
	if err != nil {
		t.Fatalf("docker port: %q", po)
	}
	return port
}

// restart reboots the container and records sshd's new port.
func (lh *legacyHost) restart() {
	lh.t.Helper()
	lh.reboot(false)
	if _, err := lh.db.Pool.Exec(context.Background(), `UPDATE hosts SET ssh_port = $2 WHERE name = $1`, node, sshPort(lh.t, lh.name)); err != nil {
		lh.t.Fatal(err)
	}
}

// info answers /v1/info as the agent systemd runs: the one whose unit is
// active and which sent READY=1, from what it wrote at start.
func (lh *legacyHost) info(_ context.Context, h pg.Host, pin string) (agentclient.Info, error) {
	if pin != "pin" {
		return agentclient.Info{}, errors.New("pin")
	}
	for _, l := range []string{"claudam-agent", "cc-agent"} {
		if l == "claudam-agent" && lh.newDown.Load() {
			continue
		}
		out, err := lh.sh("systemctl is-active --quiet " + l + ".service && cat /run/fake-agent." + l)
		if err != nil {
			continue
		}
		var st struct{ Node, Store string }
		if err := json.Unmarshal([]byte(out), &st); err != nil {
			return agentclient.Info{}, err
		}
		return agentclient.Info{Version: "1.0.0", SchemaRevision: enroll.MinLayoutRevision, Node: st.Node, HostNumber: h.HostNumber,
			StoreID: st.Store, Layout: l}, nil
	}
	return agentclient.Info{}, errors.New("connection refused")
}

func (lh *legacyHost) running(layout string) map[string]any {
	lh.t.Helper()
	var st map[string]any
	if err := json.Unmarshal([]byte(lh.read("/run/fake-agent."+layout)), &st); err != nil {
		lh.t.Fatal(err)
	}
	return st
}

func (lh *legacyHost) lastEvent(code string) map[string]any {
	lh.t.Helper()
	var d []byte
	if err := lh.db.Pool.QueryRow(context.Background(), `SELECT details FROM events WHERE code = $1 ORDER BY id DESC LIMIT 1`, code).Scan(&d); err != nil {
		lh.t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(d, &m)
	return m
}

func (lh *legacyHost) migrate() error {
	err := lh.e.MigrateLayout(context.Background(), node)
	var n int
	_ = lh.db.Pool.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM events x WHERE x::text LIKE '%'||$1||'%')
		+ (SELECT count(*) FROM hosts x WHERE x::text LIKE '%'||$1||'%')`, lh.secret).Scan(&n)
	if n != 0 {
		lh.t.Fatal("token secret in the database")
	}
	return err
}

// checkNew checks the new layout running under systemd and nothing of the
// old one left.
func (lh *legacyHost) checkNew() {
	lh.t.Helper()
	for unit, want := range map[string]string{"claudam-agent.service": "enabled", "claudam-fw-guard.service": "enabled"} {
		if got := strings.TrimSpace(lh.must("systemctl is-enabled " + unit)); got != want {
			lh.t.Fatalf("%s is %s", unit, got)
		}
	}
	if s := lh.prop("claudam-agent.service", "ActiveState"); s != "active" {
		lh.t.Fatalf("new agent: %s", s)
	}
	for _, u := range []string{"cc-agent.service", "cc-agent-rollback.service", "cc-fw-guard.service"} {
		if s := lh.prop(u, "LoadState"); s != "not-found" {
			lh.t.Fatalf("%s: %s", u, s)
		}
	}
	st := lh.running("claudam-agent")
	if st["config"] != "/etc/claudam-agent/agent.yaml" || st["program"] != "/opt/claudam-agent/current/claudam-agent" || st["store"] != "store-1" {
		lh.t.Fatalf("new agent runs with %v", st)
	}
	lh.must("for p in /etc/cc-agent /var/lib/cc-agent /opt/cc-agent /usr/local/lib/cc-agent /var/lib/claudam-agent/layout-migration; do " +
		"if [ -e $p ]; then echo $p left; exit 1; fi; done; test \"$(stat -c %a /etc/claudam-agent/pve-token)\" = 400; " +
		"test \"$(readlink /opt/claudam-agent/current)\" = /opt/claudam-agent/releases/1.0.0")
	pve := lh.read("/var/lib/fakepve/pve.json")
	if strings.Contains(pve, "cc-agent@pve") || strings.Contains(pve, "CCAgent") || strings.Contains(pve, lh.secret) {
		lh.t.Fatalf("old identity left: %s", pve)
	}
}

// 04 §15.5 under systemd: the old agent is replaced by the new one, the
// host boots into the new layout, and a second run changes nothing (the
// new agent is not restarted).
func TestLayoutMigration(t *testing.T) {
	lh := bootLegacy(t)
	if err := lh.migrate(); err != nil {
		h, _ := lh.db.GetHost(context.Background(), node)
		t.Fatalf("%v (%s)", err, h.EnrollError)
	}
	lh.checkNew()
	if lh.lastEvent("CP_HOST_LAYOUT_MIGRATED") == nil {
		t.Fatal("no event")
	}

	lh.restart()
	lh.checkNew()

	inv := lh.prop("claudam-agent.service", "InvocationID")
	if err := lh.migrate(); err != nil {
		t.Fatalf("rerun: %v", err)
	}
	if d := lh.lastEvent("CP_HOST_LAYOUT_MIGRATED"); len(d["changed"].([]any)) != 0 {
		t.Fatalf("rerun changed %v", d["changed"])
	}
	if lh.prop("claudam-agent.service", "InvocationID") != inv {
		t.Fatal("the rerun restarted the agent")
	}
}

// A failure at step 7 rolls back under systemd, whether the new unit does
// not start (its agent exits before READY=1, Restart= and OnFailure= of
// the new unit at work) or starts and does not answer: the old units are
// back, enabled and running, survive a reboot, and the rerun migrates.
func TestLayoutMigrationRollback(t *testing.T) {
	for _, tc := range []struct {
		name string
		brk  func(lh *legacyHost)
		fix  func(lh *legacyHost)
		want string
	}{
		{"new unit does not start", func(lh *legacyHost) { lh.must("touch /var/lib/fakepve/new-agent-fails") },
			func(lh *legacyHost) { lh.must("rm /var/lib/fakepve/new-agent-fails") }, "claudam-agent.service"},
		{"new agent does not answer", func(lh *legacyHost) { lh.newDown.Store(true) }, func(lh *legacyHost) { lh.newDown.Store(false) }, "not reachable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lh := bootLegacy(t)
			sums := "sha256sum /etc/cc-agent/agent.yaml /etc/cc-agent/pve-token /etc/systemd/system/cc-*.service /usr/local/lib/cc-agent/*.sh " +
				"/opt/cc-agent/releases/1.0.0/cc-agent /opt/cc-agent/releases/1.0.0/cc-agent.sig /var/lib/cc-agent/agent.db; readlink /opt/cc-agent/current /opt/cc-agent/last-confirmed"
			before := lh.must(sums)
			tc.brk(lh)
			err := lh.migrate()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v", err)
			}
			d := lh.lastEvent("CP_HOST_LAYOUT_MIGRATION_FAILED")
			if d["step"] != "Start" || d["rolledBack"] != true || d["agentAnswers"] != true {
				t.Fatalf("event %v", d)
			}
			check := func() {
				t.Helper()
				if got := lh.must(sums); got != before {
					t.Fatalf("old layout after the rollback:\n%s\nbefore:\n%s", got, before)
				}
				for _, u := range []string{"cc-agent.service", "cc-fw-guard.service"} {
					if got := strings.TrimSpace(lh.must("systemctl is-enabled " + u)); got != "enabled" {
						t.Fatalf("%s is %s", u, got)
					}
				}
				if s := lh.prop("cc-agent.service", "ActiveState"); s != "active" {
					t.Fatalf("old agent: %s", s)
				}
				for _, u := range []string{"claudam-agent.service", "claudam-fw-guard.service"} {
					if s := lh.prop(u, "LoadState"); s != "not-found" {
						t.Fatalf("%s: %s", u, s)
					}
				}
				if st := lh.running("cc-agent"); st["program"] != "/opt/cc-agent/current/cc-agent" || st["store"] != "store-1" {
					t.Fatalf("old agent runs with %v", st)
				}
				lh.must("for p in /etc/claudam-agent /var/lib/claudam-agent /opt/claudam-agent /usr/local/lib/claudam-agent /var/lib/cc-agent/layout-migration; do " +
					"if [ -e $p ]; then echo $p left; exit 1; fi; done")
			}
			check()
			if s := lh.prop("cc-agent-rollback.service", "ActiveState"); s != "inactive" {
				t.Fatalf("the old version rollback ran: %s", s)
			}

			lh.restart()
			check()

			tc.fix(lh)
			if err := lh.migrate(); err != nil {
				h, _ := lh.db.GetHost(context.Background(), node)
				t.Fatalf("rerun: %v (%s)", err, h.EnrollError)
			}
			lh.checkNew()
		})
	}
}
