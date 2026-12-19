package enroll

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	agentfiles "claudam/deploy/agent"
	"claudam/internal/agent/config"
	agentsetup "claudam/internal/agent/setup"
	"claudam/internal/control/agentclient"
	"claudam/internal/pki"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// oldSecret is the old token's secret on the fake host; it must never leave
// the host.
const oldSecret = "5f0c2d9e-7b41-4e8a-a3c6-0d1e2f3a4b5c"

const testPin = "test-agent-pin"

// oldPrivs is the old role as PVE lists it (unsorted, as PVE may).
const oldPrivs = "VM.Audit,Datastore.Audit,Sys.Audit,VM.Allocate,SDN.Use"

// layoutAgent is the agent program on the fake host during a layout
// migration: `probe` reports token.permissions as a real probe would,
// from the token file its agent.yaml names and the fake PVE: Pass when
// the token's secret is the one PVE holds and its user is granted /.
// probe-fail in CLAUDAM_FAKE_DIR makes it fail anyway.
const layoutAgent = `#!/usr/bin/perl
use strict; use warnings; use JSON::PP;
my $dir = $ENV{CLAUDAM_FAKE_DIR};
open(my $log, '>>', "$dir/calls") or die; print $log "agent @ARGV\n"; close $log;
my ($cmd, @a) = @ARGV;
exit 2 unless defined $cmd && $cmd eq 'probe';
my $root = '';
for (my $i = 0; $i < @a; $i++) { $root = $a[$i + 1] if $a[$i] eq '--root'; }
my $y = -e "$root/etc/claudam-agent/agent.yaml" ? "$root/etc/claudam-agent/agent.yaml" : "$root/etc/cc-agent/agent.yaml";
open(my $f, '<', $y) or die "agent.yaml: $!\n";
my $yaml = do { local $/; <$f> };
my ($node) = $yaml =~ /^node:\s*(\S+)/m;
my ($tf) = $yaml =~ /^\s*tokenFile:\s*(\S+)/m;
$tf //= ($y =~ m{/etc/claudam-agent/} ? '/etc/claudam-agent/pve-token' : '/etc/cc-agent/pve-token');
my $res = 'Fail';
if (!-e "$dir/probe-fail" && open(my $t, '<', "$root$tf")) {
	my $line = <$t>; chomp $line;
	my ($id, $secret) = split(/=/, $line, 2);
	open(my $p, '<', "$dir/pve.json") or die;
	my $s = JSON::PP->new->decode(do { local $/; <$p> });
	my ($user) = split(/!/, $id);
	if (defined $secret && ($s->{tokencfg}{$id} // '') eq $secret && exists $s->{users}{$user}
		&& grep { $_->{ugid} eq $user && $_->{path} eq '/' && exists $s->{roles}{ $_->{roleid} } } @{ $s->{acl} }) {
		$res = 'Pass';
	}
}
print JSON::PP->new->encode({ node => $node, pass => JSON::PP::true,
	checks => [ { id => 'token.permissions', required => JSON::PP::true, result => $res } ] }), "\n";
`

// legacyAgentYAML is agent.yaml as the enroller wrote it before the rename
// (internal/control/enroll before commit 8affee5).
func legacyAgentYAML(h pg.Host, pveFP string) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "# written by cc-control at enrollment; the agent never changes it\n")
	fmt.Fprintf(&b, "schema: 1\nnode: %s\nhostNumber: %d\npublicAddress: %s\nwanBridge: %s\n", h.Name, h.HostNumber, h.Address, h.WANBridge)
	fmt.Fprintf(&b, "listen: [%q, %q]\ncanaryPort: 9444\n", net.JoinHostPort(h.Address, "9443"), "127.0.0.1:9443")
	fmt.Fprintf(&b, "pve:\n  endpoint: https://127.0.0.1:8006\n  tokenFile: /etc/cc-agent/pve-token\n  certFingerprint: %q\n", pveFP)
	fmt.Fprintf(&b, "dataDir: /var/lib/cc-agent\nreleaseDir: /opt/cc-agent\n")
	return b.Bytes()
}

// fakePVE is the state of the fake pvesh (test/fakessh).
type fakePVE struct {
	Roles map[string]string `json:"roles"`
	Users map[string]struct {
		Comment string `json:"comment"`
		Tokens  map[string]struct {
			Privsep int `json:"privsep"`
		} `json:"tokens"`
	} `json:"users"`
	ACL []struct {
		Path      string `json:"path"`
		Type      string `json:"type"`
		UGID      string `json:"ugid"`
		RoleID    string `json:"roleid"`
		Propagate int    `json:"propagate"`
	} `json:"acl"`
	TokenCfg map[string]string `json:"tokencfg"`
}

// legacyState is how the fake agent behaves.
type legacyState struct {
	mu sync.Mutex
	// newDown: the new layout's agent never answers on 9443.
	newDown bool
	// storeOverride: the agent reports this store id.
	storeOverride string
}

// setupLegacy is a host enrolled before the rename: the old directories,
// program name, units and PVE identity, the old agent running, and the
// control plane's records of an enrolled agent of schema revision 4.
func setupLegacy(t *testing.T) (*env, *legacyState) {
	v := setup(t)
	ctx := context.Background()
	r := v.host.Root
	h := v.hostRow()
	write := func(path string, mode os.FileMode, data string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(r+path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(r+path, []byte(data), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(r+path, mode); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{"/etc/cc-agent/tls", "/var/lib/cc-agent/fw-tx", "/var/lib/cc-agent/upgrade", "/opt/cc-agent/releases/1.0.0", "/opt/cc-agent/releases/0.9.0"} {
		if err := os.MkdirAll(r+d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{"/opt/cc-agent", "/opt/cc-agent/releases", "/opt/cc-agent/releases/1.0.0", "/opt/cc-agent/releases/0.9.0"} {
		_ = os.Chmod(r+d, 0o755)
	}
	write("/etc/cc-agent/agent.yaml", 0o600, string(legacyAgentYAML(h, h.PVECertFP)))
	write("/etc/cc-agent/controller.json", 0o600, `{"controllerId":"c","epoch":1,"pins":["p"]}`+"\n")
	write("/etc/cc-agent/tls/agent.crt", 0o644, "cert\n")
	write("/etc/cc-agent/release.pub", 0o444, "pub\n")
	write("/etc/cc-agent/pve-token", 0o400, "cc-agent@pve!agent="+oldSecret+"\n")
	write("/var/lib/cc-agent/agent.db", 0o600, "store-1")
	write("/opt/cc-agent/releases/1.0.0/cc-agent", 0o755, layoutAgent)
	write("/opt/cc-agent/releases/1.0.0/cc-agent.sig", 0o644, "sig-1.0.0\n")
	write("/opt/cc-agent/releases/0.9.0/cc-agent", 0o755, "#!/bin/sh\nexit 2\n")
	write("/opt/cc-agent/releases/0.9.0/cc-agent.sig", 0o644, "sig-0.9.0\n")
	for _, l := range []string{"current", "last-confirmed"} {
		if err := os.Symlink(r+"/opt/cc-agent/releases/1.0.0", r+"/opt/cc-agent/"+l); err != nil {
			t.Fatal(err)
		}
	}
	// Left alone by the migration (04 §15.5 step 6).
	write("/etc/systemd/system/cc-smt-off.service", 0o644, "# managed by cc-agent\n[Unit]\n")
	write(authorizedKeys, 0o600, strings.TrimSpace(v.keys.SSHPublic)+" cc-control\n")
	installLegacyUnits(t, v.host)
	pve := map[string]any{
		"roles": map[string]string{"CCAgent": oldPrivs, "PVEAuditor": "Sys.Audit,VM.Audit"},
		"users": map[string]any{
			"cc-agent@pve": map[string]any{"comment": "cc agent", "tokens": map[string]any{"agent": map[string]any{"privsep": 0}}},
			"ops@pve":      map[string]any{"comment": "someone else", "tokens": map[string]any{}},
		},
		"acl": []map[string]any{
			{"path": "/", "type": "user", "ugid": "cc-agent@pve", "roleid": "CCAgent", "propagate": 1},
			{"path": "/pool/tenants", "type": "user", "ugid": "cc-agent@pve", "roleid": "PVEAuditor", "propagate": 0},
			{"path": "/vms", "type": "user", "ugid": "ops@pve", "roleid": "PVEAuditor", "propagate": 1},
		},
		"tokencfg": map[string]string{"cc-agent@pve!agent": oldSecret},
	}
	b, _ := json.Marshal(pve)
	if err := os.WriteFile(filepath.Join(v.host.Fake, "pve.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}

	if err := v.db.SetEnrollment(ctx, "pve01", PhaseConverging, StepDone, ""); err != nil {
		t.Fatal(err)
	}
	if err := v.db.SetAgentPin(ctx, "pve01", testPin, time.Now().Add(365*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := v.db.UpdateAgentInfo(ctx, "pve01", "1.0.0", MinLayoutRevision, "boot-1"); err != nil {
		t.Fatal(err)
	}
	if err := v.db.AdoptStoreID(ctx, "pve01", "store-1"); err != nil {
		t.Fatal(err)
	}
	st := &legacyState{}
	v.e.o.AgentInfo = func(ctx context.Context, h pg.Host, pin string) (agentclient.Info, error) {
		return v.fakeInfo(st, h, pin)
	}
	return v, st
}

// fakeInfo answers /v1/info as the agent the fake systemd runs would: from
// its layout's agent.yaml and the store under the agent.yaml's dataDir.
func (v *env) fakeInfo(st *legacyState, h pg.Host, pin string) (agentclient.Info, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if pin != testPin {
		return agentclient.Info{}, errors.New("certificate pin mismatch")
	}
	active, _ := v.host.Units()
	var l config.Paths
	switch {
	case slices.Contains(active, "claudam-agent.service") && !st.newDown:
		l = config.Paths{Root: v.host.Root}
	case slices.Contains(active, "cc-agent.service"):
		l = config.Paths{Root: v.host.Root, Legacy: true}
	default:
		return agentclient.Info{}, errors.New("connection refused")
	}
	y, err := config.LoadAgentYAML(l.AgentYAML())
	if err != nil {
		return agentclient.Info{}, err
	}
	store, err := os.ReadFile(l.Abs(y.DataDir + "/agent.db"))
	if err != nil {
		return agentclient.Info{}, err
	}
	id := string(store)
	if st.storeOverride != "" {
		id = st.storeOverride
	}
	return agentclient.Info{Version: "1.0.0", SchemaRevision: MinLayoutRevision, StoreID: id, Node: y.Node, HostNumber: y.HostNumber, Layout: l.Name()}, nil
}

func (v *env) pveState() fakePVE {
	v.t.Helper()
	var s fakePVE
	b, err := os.ReadFile(filepath.Join(v.host.Fake, "pve.json"))
	if err != nil {
		v.t.Fatal(err)
	}
	if err := json.Unmarshal(b, &s); err != nil {
		v.t.Fatal(err)
	}
	return s
}

// newSecret is the new token's secret as the fake PVE holds it.
func (v *env) newSecret() string {
	return v.pveState().TokenCfg["claudam-agent@pve!agent"]
}

// noSecretAnywhere checks that neither token secret left the host: not on
// a command line, in a log, an event, a host row or the audit log
// (04 §15.5, CLAUDE.md rule 6).
func (v *env) noSecretAnywhere() {
	v.t.Helper()
	secrets := []string{oldSecret}
	if s := v.newSecret(); s != "" {
		secrets = append(secrets, s)
	}
	for _, s := range secrets {
		if strings.Contains(v.logs.String(), s) {
			v.t.Fatal("token secret in the logs")
		}
		if strings.Contains(v.host.Commands(), s) {
			v.t.Fatal("token secret on a remote command line")
		}
		if strings.Contains(v.calls(), s) {
			v.t.Fatal("token secret in the arguments of a program on the host")
		}
		var n int
		err := v.db.Pool.QueryRow(context.Background(), `
			SELECT (SELECT count(*) FROM events WHERE message LIKE '%'||$1||'%' OR details::text LIKE '%'||$1||'%')
			     + (SELECT count(*) FROM hosts WHERE enroll_error LIKE '%'||$1||'%' OR enroll_step LIKE '%'||$1||'%')
			     + (SELECT count(*) FROM audit_log WHERE request_summary::text LIKE '%'||$1||'%')`, s).Scan(&n)
		if err != nil || n != 0 {
			v.t.Fatalf("token secret in the database: %d %v", n, err)
		}
	}
}

// normSnapshot is snapshot without the host's root in link targets.
func (v *env) normSnapshot() string {
	return strings.ReplaceAll(v.snapshot(), v.host.Root, "")
}

// withoutNewToken drops what step 2 leaves behind on purpose when the
// migration is rolled back (04 §15.5 "退回").
func withoutNewToken(snap string) string {
	var out []string
	for _, l := range strings.Split(snap, "\n") {
		if !strings.Contains(l, "/"+newTokenTmp+" ") {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

func (v *env) units() string {
	a, e := v.host.Units()
	return fmt.Sprintf("active %v enabled %v", a, e)
}

const legacyUnits = "active [cc-agent.service] enabled [cc-agent.service cc-fw-guard.service]"
const migratedUnits = "active [claudam-agent.service] enabled [claudam-agent.service claudam-fw-guard.service]"

// lastEvent returns the level and details of the latest event with code.
func (v *env) lastEvent(code string) (string, map[string]any) {
	v.t.Helper()
	var level string
	var details []byte
	if err := v.db.Pool.QueryRow(context.Background(), `SELECT level, details FROM events WHERE code = $1 ORDER BY id DESC LIMIT 1`, code).Scan(&level, &details); err != nil {
		v.t.Fatalf("%s: %v", code, err)
	}
	var d map[string]any
	_ = json.Unmarshal(details, &d)
	return level, d
}

// oldLayoutLeft lists what of the old layout, or of the migration's
// leftovers, is on the host.
func (v *env) oldLayoutLeft() []string {
	r := v.host.Root
	var left []string
	_ = filepath.WalkDir(r, func(p string, d os.DirEntry, err error) error {
		if err == nil && (strings.Contains(d.Name(), "cc-agent") || strings.Contains(d.Name(), "cc-fw-guard") ||
			strings.HasSuffix(d.Name(), ".claudam-tmp") || strings.Contains(d.Name(), "claudam-new") || d.Name() == "layout-migration") {
			left = append(left, strings.TrimPrefix(p, r))
		}
		return nil
	})
	return left
}

// checkMigrated checks the host in the new layout, as 04 §15.5 leaves it.
func (v *env) checkMigrated() {
	t := v.t
	t.Helper()
	r := v.host.Root
	h := v.hostRow()
	if got, want := v.host.Read("/etc/claudam-agent/agent.yaml"), string(AgentYAML(h, h.PVECertFP)); got != want {
		t.Fatalf("agent.yaml:\n%s\nwant (as a fresh enrollment writes it):\n%s", got, want)
	}
	if fi, err := os.Stat(r + "/etc/claudam-agent/agent.yaml"); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("agent.yaml mode: %v %v", fi, err)
	}
	tok := v.host.Read("/etc/claudam-agent/pve-token")
	if s := v.newSecret(); s == "" || tok != "claudam-agent@pve!agent="+s+"\n" {
		t.Fatal("pve-token does not hold the new token")
	}
	if fi, err := os.Stat(r + "/etc/claudam-agent/pve-token"); err != nil || fi.Mode().Perm() != 0o400 {
		t.Fatalf("pve-token mode: %v %v", fi, err)
	}
	if v.host.Read("/var/lib/claudam-agent/agent.db") != "store-1" {
		t.Fatal("store not carried over")
	}
	for _, ver := range []string{"1.0.0", "0.9.0"} {
		for _, s := range []string{"", ".sig"} {
			if _, err := os.Stat(r + "/opt/claudam-agent/releases/" + ver + "/claudam-agent" + s); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, l := range []string{"current", "last-confirmed"} {
		if tgt, err := os.Readlink(r + "/opt/claudam-agent/" + l); err != nil || tgt != r+"/opt/claudam-agent/releases/1.0.0" {
			t.Fatalf("%s -> %s %v", l, tgt, err)
		}
	}
	for _, f := range agentfiles.Files {
		want, _ := agentfiles.FS.ReadFile(f.Name)
		if v.host.Read(f.Path) != string(want) {
			t.Fatalf("%s not installed", f.Path)
		}
	}
	if left := v.oldLayoutLeft(); len(left) > 0 {
		t.Fatalf("old layout left: %v", left)
	}
	if v.host.Read("/etc/systemd/system/cc-smt-off.service") == "" {
		t.Fatal("cc-smt-off.service removed")
	}
	if u := v.units(); u != migratedUnits {
		t.Fatalf("units: %s", u)
	}
	s := v.pveState()
	if _, ok := s.Roles["CCAgent"]; ok {
		t.Fatal("old role kept")
	}
	if got := s.Roles["ClaudamAgent"]; got != "Datastore.Audit,SDN.Use,Sys.Audit,VM.Allocate,VM.Audit" {
		t.Fatalf("new role privileges %q", got)
	}
	if _, ok := s.Users["cc-agent@pve"]; ok {
		t.Fatal("old user kept")
	}
	if u, ok := s.Users["claudam-agent@pve"]; !ok || len(u.Tokens) != 1 || u.Tokens["agent"].Privsep != 0 {
		t.Fatalf("new user: %+v", u)
	}
	if _, ok := s.Users["ops@pve"]; !ok {
		t.Fatal("unrelated user removed")
	}
	if _, ok := s.TokenCfg["cc-agent@pve!agent"]; ok || len(s.TokenCfg) != 1 {
		t.Fatalf("token.cfg keeps %d secrets", len(s.TokenCfg))
	}
	var acl []string
	for _, a := range s.ACL {
		acl = append(acl, fmt.Sprintf("%s %s %s %d", a.Path, a.UGID, a.RoleID, a.Propagate))
	}
	slices.Sort(acl)
	if want := []string{"/ claudam-agent@pve ClaudamAgent 1", "/pool/tenants claudam-agent@pve PVEAuditor 0", "/vms ops@pve PVEAuditor 1"}; !slices.Equal(acl, want) {
		t.Fatalf("ACL %v", acl)
	}
	if h.EnrollStep != MigrateStepPrefix+StepDone || h.EnrollError != "" || h.Phase != PhaseConverging {
		t.Fatalf("host %+v", h)
	}
}

// checkLegacyRunning checks that a failed migration left the old layout
// as it was, apart from the new identity and its token file, with the old
// agent running.
func (v *env) checkLegacyRunning(before string) {
	v.t.Helper()
	if got := withoutNewToken(v.normSnapshot()); got != withoutNewToken(before) {
		v.t.Fatalf("host after the rollback:\n%s\nbefore:\n%s", got, before)
	}
	if u := v.units(); u != legacyUnits {
		v.t.Fatalf("units: %s", u)
	}
	s := v.pveState()
	if s.TokenCfg["cc-agent@pve!agent"] != oldSecret || s.Roles["CCAgent"] != oldPrivs {
		v.t.Fatal("old identity changed")
	}
}

// 04 §15.5: the migration moves everything to the new layout, checks the
// new agent and removes the old identity; run again it changes nothing.
func TestMigrateLayout(t *testing.T) {
	v, _ := setupLegacy(t)
	ctx := context.Background()
	if err := v.e.MigrateLayout(ctx, "pve01"); err != nil {
		t.Fatalf("%v (%s)", err, v.hostRow().EnrollError)
	}
	v.checkMigrated()
	level, d := v.lastEvent(resources.EvCPHostLayoutMigrated)
	want := []any{StepIdentity, StepStopAgent, StepMoveDirs, StepInstallUnits, StepRemoveOldUnits, StepStart, StepRemoveOldIdentity}
	if level != resources.LevelInfo || !slices.Equal(d["changed"].([]any), want) || d["agent"].(map[string]any)["layout"] != "claudam-agent" {
		t.Fatalf("event %s %v", level, d)
	}
	calls := v.calls()
	for _, c := range []string{"systemctl stop cc-agent.service", "systemctl disable cc-agent.service", "systemctl disable cc-fw-guard.service",
		"systemctl enable claudam-fw-guard.service", "systemctl enable claudam-agent.service", "systemctl start claudam-agent.service",
		"agent probe --no-egress", "pvesh delete /access/users/cc-agent@pve/token/agent", "pvesh delete /access/users/cc-agent@pve",
		"pvesh delete /access/roles/CCAgent"} {
		if !strings.Contains(calls, c) {
			t.Fatalf("no %q in calls:\n%s", c, calls)
		}
	}
	// The token goes before the user (07 §2.28).
	if strings.Index(calls, "pvesh delete /access/users/cc-agent@pve/token/agent") > strings.Index(calls, "pvesh delete /access/users/cc-agent@pve\n") {
		t.Fatal("old user deleted before its token")
	}
	v.noSecretAnywhere()

	snap, pve, units, callsBefore := v.normSnapshot(), v.pveState(), v.units(), v.calls()
	if err := v.e.MigrateLayout(ctx, "pve01"); err != nil {
		t.Fatalf("rerun: %v (%s)", err, v.hostRow().EnrollError)
	}
	if v.normSnapshot() != snap || v.units() != units || fmt.Sprint(v.pveState()) != fmt.Sprint(pve) {
		t.Fatal("the rerun changed the host")
	}
	if c := strings.TrimPrefix(v.calls(), callsBefore); strings.Contains(c, "pvesh create") || strings.Contains(c, "pvesh set") ||
		strings.Contains(c, "pvesh delete") || strings.Contains(c, "systemctl stop") || strings.Contains(c, "systemctl start") {
		t.Fatalf("rerun calls:\n%s", c)
	}
	if _, d := v.lastEvent(resources.EvCPHostLayoutMigrated); len(d["changed"].([]any)) != 0 {
		t.Fatalf("rerun event %v", d)
	}
	v.noSecretAnywhere()
}

// 04 §15.5 last paragraph: on a migrated host the old-layout refusals of
// 04 §15.1 no longer apply. The reinstall that renews the certificate, the
// re-enrollment and the enrollment's rerun all work again, in the new
// layout only, and keep the agent's store.
func TestMigratedHostEnrollsAgain(t *testing.T) {
	v, _ := setupLegacy(t)
	ctx := context.Background()
	r := v.host.Root

	// Before the migration: refused, as 04 §15.1 says.
	if err := v.e.Reinstall(ctx, "pve01", ReinstallOptions{RenewCertificate: true}); !errors.Is(err, ErrLegacyLayout) {
		t.Fatalf("renewCertificate before the migration: %v", err)
	}
	if err := v.e.MigrateLayout(ctx, "pve01"); err != nil {
		t.Fatalf("%v (%s)", err, v.hostRow().EnrollError)
	}
	v.checkMigrated()
	// What makes `claudam-agent init` refuse is gone (internal/agent/setup).
	if config.LegacyPresent(r) || config.Detect(r).Legacy {
		t.Fatal("the agent still sees the old layout")
	}

	// The reinstall that renews the certificate.
	certBefore := v.host.Read("/etc/claudam-agent/tls/agent.crt")
	callsBefore := v.calls()
	if err := v.e.Reinstall(ctx, "pve01", ReinstallOptions{RenewCertificate: true}); err != nil {
		t.Fatalf("renewCertificate after the migration: %v (%s)", err, v.hostRow().EnrollError)
	}
	cert := v.host.Read("/etc/claudam-agent/tls/agent.crt")
	if cert == certBefore {
		t.Fatal("certificate not renewed")
	}
	if err := pki.SignedBy([]byte(cert), v.keys.AgentCA.CertPEM, pki.ServerAuth, time.Now()); err != nil {
		t.Fatal(err)
	}
	if a, _ := v.db.GetAgent(ctx, "pve01"); a.CertPin == testPin {
		t.Fatal("pin not updated to the renewed certificate")
	}
	calls := strings.TrimPrefix(v.calls(), callsBefore)
	if !strings.Contains(calls, "systemctl stop claudam-agent.service") || !strings.Contains(calls, "systemctl restart claudam-agent.service") ||
		!strings.Contains(calls, "claudam-agent init") || strings.Contains(calls, "cc-agent") {
		t.Fatalf("reinstall calls:\n%s", calls)
	}
	if h := v.hostRow(); h.Phase != PhaseConverging || h.EnrollStep != "Reinstall/"+StepDone || h.EnrollError != "" {
		t.Fatalf("host after the reinstall %+v", h)
	}

	// The re-enrollment (09 §3.3), with the key, not the password.
	_ = os.WriteFile(r+"/etc/claudam-agent/controller.json", []byte(`{"controllerId":"ctl-old","epoch":7,"pins":["x"]}`), 0o600)
	certBefore, callsBefore = cert, v.calls()
	if err := v.e.Enroll(ctx, "pve01", nil, true); err != nil {
		t.Fatalf("re-enrollment after the migration: %v (%s)", err, v.hostRow().EnrollError)
	}
	if !strings.Contains(v.host.Read("/etc/claudam-agent/controller.json"), v.keys.Instance.ControllerID) {
		t.Fatal("controller.json not replaced")
	}
	if v.host.Read("/etc/claudam-agent/tls/agent.crt") == certBefore {
		t.Fatal("certificate not re-signed on re-enrollment")
	}
	if v.host.PasswordLogins() != 0 {
		t.Fatal("re-enrollment used the password")
	}
	if calls := strings.TrimPrefix(v.calls(), callsBefore); !strings.Contains(calls, "claudam-agent init") ||
		!strings.Contains(calls, "systemctl restart claudam-agent.service") || strings.Contains(calls, "cc-agent") {
		t.Fatalf("re-enrollment calls:\n%s", calls)
	}

	// The enrollment's rerun, password given (03 §4.3).
	callsBefore = v.calls()
	if err := v.e.Enroll(ctx, "pve01", []byte(testPassword), false); err != nil {
		t.Fatalf("enrollment after the migration: %v (%s)", err, v.hostRow().EnrollError)
	}
	if calls := strings.TrimPrefix(v.calls(), callsBefore); !strings.Contains(calls, "claudam-agent init") || strings.Contains(calls, "cc-agent") {
		t.Fatalf("enrollment calls:\n%s", calls)
	}
	h := v.hostRow()
	if h.Phase != PhaseConverging || h.EnrollStep != StepDone || h.EnrollError != "" {
		t.Fatalf("host after the enrollment %+v", h)
	}

	// The state the migration carried over is still there, and nothing of
	// the old layout came back.
	if v.host.Read("/var/lib/claudam-agent/agent.db") != "store-1" {
		t.Fatal("store lost")
	}
	if got, want := v.host.Read("/etc/claudam-agent/agent.yaml"), string(AgentYAML(h, h.PVECertFP)); got != want {
		t.Fatalf("agent.yaml:\n%s\nwant:\n%s", got, want)
	}
	if s := v.newSecret(); s == "" || v.host.Read("/etc/claudam-agent/pve-token") != "claudam-agent@pve!agent="+s+"\n" {
		t.Fatal("pve-token does not hold the new token")
	}
	for _, l := range []string{"current", "last-confirmed"} {
		if tgt, err := os.Readlink(r + "/opt/claudam-agent/" + l); err != nil || filepath.Base(tgt) != "1.0.0" {
			t.Fatalf("%s -> %s %v", l, tgt, err)
		}
	}
	if u := v.units(); u != migratedUnits {
		t.Fatalf("units: %s", u)
	}
	if left := v.oldLayoutLeft(); len(left) > 0 {
		t.Fatalf("old layout back: %v", left)
	}
	v.noSecretAnywhere()
}

// Every failure from step 3 on rolls back: the old layout is back and the
// old agent runs; the rerun then finishes the migration.
func TestMigrateLayoutRollsBack(t *testing.T) {
	for _, tc := range []struct {
		name string
		brk  func(v *env, st *legacyState)
		fix  func(v *env, st *legacyState)
		want string
	}{
		{"new agent does not answer", func(_ *env, st *legacyState) { st.newDown = true }, func(_ *env, st *legacyState) { st.newDown = false }, "not reachable"},
		{"other store", func(_ *env, st *legacyState) { st.storeOverride = "store-2" }, func(_ *env, st *legacyState) { st.storeOverride = "" }, "store"},
		{"probe fails", func(v *env, _ *legacyState) { _ = os.WriteFile(filepath.Join(v.host.Fake, "probe-fail"), nil, 0o644) },
			func(v *env, _ *legacyState) { _ = os.Remove(filepath.Join(v.host.Fake, "probe-fail")) }, "token.permissions"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v, st := setupLegacy(t)
			ctx := context.Background()
			before := v.normSnapshot()
			tc.brk(v, st)
			err := v.e.MigrateLayout(ctx, "pve01")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v", err)
			}
			h := v.hostRow()
			if h.EnrollStep != MigrateStepPrefix+StepStart || h.EnrollError == "" || h.Phase != PhaseConverging {
				t.Fatalf("host %+v", h)
			}
			level, d := v.lastEvent(resources.EvCPHostLayoutMigrationFailed)
			if level != resources.LevelWarning || d["step"] != StepStart || d["rolledBack"] != true || d["agentAnswers"] != true {
				t.Fatalf("event %s %v", level, d)
			}
			v.checkLegacyRunning(before)
			if c := v.calls(); !strings.Contains(c, "systemctl reset-failed cc-agent.service") {
				t.Fatalf("calls:\n%s", c)
			}
			if v.newSecret() == "" || !strings.Contains(v.host.Read("/etc/cc-agent/"+newTokenTmp), "claudam-agent@pve!agent=") {
				t.Fatal("the new identity is not kept for the rerun")
			}
			v.noSecretAnywhere()

			tc.fix(v, st)
			if err := v.e.MigrateLayout(ctx, "pve01"); err != nil {
				t.Fatalf("rerun: %v (%s)", err, v.hostRow().EnrollError)
			}
			v.checkMigrated()
			if n := strings.Count(v.calls(), "pvesh create /access/users/claudam-agent@pve/token/agent"); n != 1 {
				t.Fatalf("token created %d times", n)
			}
			v.noSecretAnywhere()
		})
	}
}

// migrateCommands counts the remote commands of a migration that succeeds
// and of one that fails at step 7 (rollback included).
func migrateCommands(t *testing.T) (ok, failed, beforeRollback int) {
	v, _ := setupLegacy(t)
	if err := v.e.MigrateLayout(context.Background(), "pve01"); err != nil {
		t.Fatal(err)
	}
	ok = len(strings.Split(v.host.Commands(), "\n"))
	w, st := setupLegacy(t)
	st.newDown = true
	if err := w.e.MigrateLayout(context.Background(), "pve01"); err == nil {
		t.Fatal("no failure")
	}
	cmds := strings.Split(w.host.Commands(), "\n")
	for i, c := range cmds {
		if strings.Contains(c, "u=no; l=no") { // canRollBack
			beforeRollback = i
			break
		}
	}
	if beforeRollback == 0 {
		t.Fatal("no rollback")
	}
	return ok, len(cmds), beforeRollback
}

// Interrupting the migration at every remote command and running it again
// finishes it (04 §15.5): in steps 1, 2 and 8 the agent that ran keeps
// running; in steps 3 to 7 the rollback brings the old layout back first.
func TestMigrateLayoutInterruptedAtEveryCommand(t *testing.T) {
	total, _, _ := migrateCommands(t)
	for i := 1; i <= total; i++ {
		t.Run(fmt.Sprintf("cmd%02d", i), func(t *testing.T) {
			t.Parallel()
			v, _ := setupLegacy(t)
			before := v.normSnapshot()
			n := 0
			v.host.DropOn(func(string) bool { n++; return n == i })
			ctx := context.Background()
			if err := v.e.MigrateLayout(ctx, "pve01"); err == nil {
				t.Fatalf("drop at command %d went unnoticed", i)
			}
			v.host.DropOn(nil)
			level, d := v.lastEvent(resources.EvCPHostLayoutMigrationFailed)
			step, _ := d["step"].(string)
			switch {
			case rollsBack[step]:
				if level != resources.LevelWarning || d["rolledBack"] != true || d["agentAnswers"] != true {
					t.Fatalf("event %s %v", level, d)
				}
				v.checkLegacyRunning(before)
			case step == StepRemoveOldIdentity:
				if level != resources.LevelWarning {
					t.Fatalf("event %s %v", level, d)
				}
				if u := v.units(); u != migratedUnits {
					t.Fatalf("units %s", u)
				}
			default:
				if level != resources.LevelWarning {
					t.Fatalf("event %s %v", level, d)
				}
				if got := withoutNewToken(v.normSnapshot()); got != withoutNewToken(before) {
					t.Fatalf("host changed at step %s", step)
				}
				if u := v.units(); u != legacyUnits {
					t.Fatalf("units %s", u)
				}
			}
			if err := v.e.MigrateLayout(ctx, "pve01"); err != nil {
				t.Fatalf("rerun after a drop in %s: %v (%s)", step, err, v.hostRow().EnrollError)
			}
			v.checkMigrated()
			v.noSecretAnywhere()
		})
	}
}

// A rollback interrupted half way leaves the host between the layouts,
// possibly without a running agent (Critical); the rerun finishes the
// migration.
func TestMigrateLayoutRollbackInterrupted(t *testing.T) {
	_, failed, start := migrateCommands(t)
	for i := start + 1; i <= failed; i++ {
		t.Run(fmt.Sprintf("cmd%02d", i), func(t *testing.T) {
			t.Parallel()
			v, st := setupLegacy(t)
			st.newDown = true
			n := 0
			v.host.DropOn(func(string) bool { n++; return n == i })
			ctx := context.Background()
			if err := v.e.MigrateLayout(ctx, "pve01"); err == nil {
				t.Fatal("no failure")
			}
			v.host.DropOn(nil)
			level, d := v.lastEvent(resources.EvCPHostLayoutMigrationFailed)
			if level != resources.LevelCritical || d["rolledBack"] != false || d["rollbackError"] == nil {
				t.Fatalf("event %s %v", level, d)
			}
			st.newDown = false
			if err := v.e.MigrateLayout(ctx, "pve01"); err != nil {
				t.Fatalf("rerun: %v (%s)", err, v.hostRow().EnrollError)
			}
			v.checkMigrated()
			v.noSecretAnywhere()
		})
	}
}

// Step 1 refuses without touching the host (04 §15.5).
func TestMigrateLayoutPreconditions(t *testing.T) {
	for _, tc := range []struct {
		name  string
		prep  func(v *env)
		want  string
		noSSH bool
	}{
		{"agent too old", func(v *env) {
			_ = v.db.UpdateAgentInfo(context.Background(), "pve01", "0.9.0", MinLayoutRevision-1, "boot-1")
		}, "schema revision", true},
		{"not enrolled", func(v *env) { _ = v.db.SetAgentPin(context.Background(), "pve01", "", time.Now()) }, "no enrolled agent", true},
		{"upgrade trial", func(v *env) {
			r := v.host.Root
			_ = os.Remove(r + "/opt/cc-agent/last-confirmed")
			_ = os.Symlink(r+"/opt/cc-agent/releases/0.9.0", r+"/opt/cc-agent/last-confirmed")
		}, "upgrade trial", false},
		{"firewall transaction", func(v *env) {
			_ = os.Symlink("tx-1", v.host.Root+"/var/lib/cc-agent/fw-tx/pending")
		}, "firewall transaction", false},
		{"upgrade unit", func(v *env) {
			_ = os.WriteFile(filepath.Join(v.host.Fake, "list-units"), []byte("cc-upgrade-abc.service loaded activating start apt\n"), 0o644)
		}, "upgrade unit", false},
		{"interfaces.new", func(v *env) {
			_ = os.MkdirAll(v.host.Root+"/etc/network", 0o755)
			_ = os.WriteFile(v.host.Root+"/etc/network/interfaces.new", nil, 0o644)
		}, "interfaces.new", false},
		{"no JSON::PP", func(v *env) {
			_ = os.WriteFile(filepath.Join(v.host.Bin, "perl"), []byte("#!/bin/sh\nexit 2\n"), 0o755)
		}, "JSON::PP", false},
		{"no pvesh", func(v *env) { _ = os.Remove(filepath.Join(v.host.Bin, "pvesh")) }, "pvesh", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v, _ := setupLegacy(t)
			tc.prep(v)
			snap, pve, units := v.normSnapshot(), fmt.Sprint(v.pveState()), v.units()
			err := v.e.MigrateLayout(context.Background(), "pve01")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v", err)
			}
			if tc.noSSH && v.host.Commands() != "" {
				t.Fatalf("commands: %s", v.host.Commands())
			}
			if v.normSnapshot() != snap || fmt.Sprint(v.pveState()) != pve || v.units() != units {
				t.Fatal("host touched")
			}
			if c := v.calls(); strings.Contains(c, "pvesh ") || strings.Contains(c, "systemctl stop") {
				t.Fatalf("calls:\n%s", c)
			}
			h := v.hostRow()
			if h.EnrollStep != MigrateStepPrefix+StepPreconditions || !strings.Contains(h.EnrollError, tc.want) {
				t.Fatalf("host %+v", h)
			}
			if level, d := v.lastEvent(resources.EvCPHostLayoutMigrationFailed); level != resources.LevelWarning || d["rolledBack"] != false {
				t.Fatalf("event %s %v", level, d)
			}
		})
	}
}

// Both an old and a new directory: the migration stops at step 4 and rolls
// back, so that someone looks at the host.
func TestMigrateLayoutStopsOnBothDirectories(t *testing.T) {
	v, _ := setupLegacy(t)
	if err := os.MkdirAll(v.host.Root+"/var/lib/claudam-agent", 0o700); err != nil {
		t.Fatal(err)
	}
	before := v.normSnapshot()
	err := v.e.MigrateLayout(context.Background(), "pve01")
	if err == nil || !strings.Contains(err.Error(), "both /var/lib/cc-agent and /var/lib/claudam-agent exist") {
		t.Fatalf("got %v", err)
	}
	v.checkLegacyRunning(before)
}

// One migration at a time, sharing the lock of enrollments and reinstalls.
func TestMigrateLayoutBusy(t *testing.T) {
	v, _ := setupLegacy(t)
	release, ok := v.e.Reserve("pve01")
	if !ok {
		t.Fatal("reserve")
	}
	if err := v.e.MigrateLayout(context.Background(), "pve01"); !errors.Is(err, ErrBusy) {
		t.Fatalf("got %v", err)
	}
	if err := v.e.StartMigrateLayout(context.Background(), "pve01"); !errors.Is(err, ErrBusy) {
		t.Fatalf("got %v", err)
	}
	release()
	if err := v.e.StartMigrateLayout(context.Background(), "pve01"); err != nil {
		t.Fatal(err)
	}
	if !v.e.Busy("pve01") {
		t.Fatal("not busy while running")
	}
	for i := 0; v.e.Busy("pve01"); i++ {
		if i > 600 {
			t.Fatal("still running")
		}
		time.Sleep(100 * time.Millisecond)
	}
	v.checkMigrated()
}

// The new identity's names are those `claudam-agent init` creates.
func TestMigrateIdentityNames(t *testing.T) {
	if newRoleID != agentsetup.RoleID || newUserID != agentsetup.UserID || tokenSub != agentsetup.TokenSub || newTokenID != agentsetup.TokenID {
		t.Fatal("identity names differ from internal/agent/setup")
	}
	if l := (config.Paths{}); l.PVEToken() != "/etc/claudam-agent/pve-token" || l.FwGuardUnit() != "claudam-fw-guard.service" {
		t.Fatal("paths")
	}
}

func TestRewriteAgentYAML(t *testing.T) {
	h := pg.Host{Name: "pve01", HostNumber: 3, Address: "203.0.113.121", WANBridge: "vmbr0"}
	const fp = "AB:CD"
	old := legacyAgentYAML(h, fp)
	got, changed, err := RewriteAgentYAML(old, "pve01")
	if err != nil || !changed || !bytes.Equal(got, AgentYAML(h, fp)) {
		t.Fatalf("%v %v:\n%s", changed, err, got)
	}
	again, changed, err := RewriteAgentYAML(got, "pve01")
	if err != nil || changed || !bytes.Equal(again, got) {
		t.Fatalf("second rewrite: %v %v", changed, err)
	}
	// Only the three lines and the header change; other bytes stay.
	odd := bytes.Replace(old, []byte("canaryPort: 9444\n"), []byte("canaryPort:   9444   \n# a note on /etc/cc-agent\n"), 1)
	odd = bytes.Replace(odd, []byte("dataDir: /var/lib/cc-agent\n"), []byte("dataDir:  /var/lib/cc-agent\r\n"), 1)
	got, changed, err = RewriteAgentYAML(odd, "pve01")
	want := bytes.Replace(bytes.Replace(bytes.Replace(odd, []byte("/etc/cc-agent/pve-token"), []byte("/etc/claudam-agent/pve-token"), 1),
		[]byte("dataDir:  /var/lib/cc-agent\r\n"), []byte("dataDir:  /var/lib/claudam-agent\r\n"), 1),
		[]byte("releaseDir: /opt/cc-agent"), []byte("releaseDir: /opt/claudam-agent"), 1)
	want = bytes.Replace(want, []byte("# written by cc-control"), []byte("# written by claudam-control"), 1)
	if err != nil || !changed || !bytes.Equal(got, want) {
		t.Fatalf("%v %v:\n%q\nwant\n%q", changed, err, got, want)
	}
	// Without the path lines the file fits both layouts as it is.
	bare := []byte("schema: 1\nnode: pve01\nhostNumber: 3\npublicAddress: 203.0.113.121\n")
	if got, changed, err := RewriteAgentYAML(bare, "pve01"); err != nil || changed || !bytes.Equal(got, bare) {
		t.Fatalf("bare: %v %v", changed, err)
	}
	for name, b := range map[string][]byte{
		"other node":         old,
		"old path elsewhere": bytes.Replace(old, []byte("wanBridge: vmbr0"), []byte("wanBridge: /opt/cc-agent/x"), 1),
		"unknown field":      append(bytes.Clone(old), []byte("extra: 1\n")...),
		"other tokenFile":    bytes.Replace(old, []byte("tokenFile: /etc/cc-agent/pve-token"), []byte("tokenFile: /etc/cc-agent/other"), 1),
	} {
		node := "pve01"
		if name == "other node" {
			node = "pve02"
		}
		if _, _, err := RewriteAgentYAML(b, node); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
}
