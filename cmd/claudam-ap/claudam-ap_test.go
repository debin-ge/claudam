package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/crypto/ssh"

	"claudam/internal/core"
	"claudam/internal/guest/apapi"
)

// newKey is an OpenSSH ed25519 private key made for this run only.
func newKey(t *testing.T) (string, ssh.Signer) {
	t.Helper()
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
	return string(pem.EncodeToMemory(blk)), s
}

func authLine(s ssh.Signer) string {
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(s.PublicKey())))
}

// call runs one claudam-ap command and decodes its line of output into out.
func call(t *testing.T, f *fakeSys, in any, out any, args ...string) int {
	t.Helper()
	e, stdout := f.env()
	return callEnv(t, e, stdout, in, out, args...)
}

func callEnv(t *testing.T, e *env, stdout *bytes.Buffer, in any, out any, args ...string) int {
	t.Helper()
	var stdin []byte
	switch v := in.(type) {
	case nil:
	case string:
		stdin = []byte(v)
	default:
		b, err := apapi.MarshalInput(v)
		if err != nil {
			t.Fatal(err)
		}
		stdin = b
	}
	code := run(context.Background(), e, args, bytes.NewReader(stdin))
	if out != nil {
		lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
		if len(lines) != 1 {
			t.Fatalf("%v: want one line of output, got %q", args, stdout.String())
		}
		if err := json.Unmarshal([]byte(lines[0]), out); err != nil {
			t.Fatalf("%v: output %q: %v", args, lines[0], err)
		}
	}
	return code
}

func applyInput(t *testing.T, basePort int) apapi.ApplyInput {
	in, err := apapi.NewApplyInput(1, fakeMAC, basePort)
	if err != nil {
		t.Fatal(err)
	}
	return in
}

type account struct {
	in       apapi.AccountPutInput
	hostKey  ssh.Signer
	workHost ssh.Signer
}

func newAccount(t *testing.T, id string, slot int) account {
	plat, _ := newKey(t)
	host, hostSigner := newKey(t)
	_, work := newKey(t)
	_, tenant := newKey(t)
	in := apapi.AccountPutInput{Schema: apapi.Schema, Tenant: id,
		AuthorizedKeys: []string{authLine(tenant)},
		Relay:          apapi.RelayAddr{Address: "10.200.1." + strconv.Itoa(10+slot), Port: 2222},
		WorkHostKey:    authLine(work),
		Port:           core.AccessPort(core.AccessBasePortDefault, slot),
		PlatformKey:    apapi.PrivateKey{PrivateKey: plat, SecretVersion: 1},
		HostKey:        apapi.PrivateKey{PrivateKey: host, SecretVersion: 1}}
	return account{in: redigest(t, in), hostKey: hostSigner, workHost: work}
}

func redigest(t *testing.T, in apapi.AccountPutInput) apapi.AccountPutInput {
	d, err := apapi.AccountDigest(in)
	if err != nil {
		t.Fatal(err)
	}
	in.AccountDigest = d
	return in
}

func mustApply(t *testing.T, f *fakeSys) apapi.ApplyInput {
	t.Helper()
	in := applyInput(t, core.AccessBasePortDefault)
	var out apapi.ApplyOutput
	if code := call(t, f, in, &out, "apply"); code != 0 || !out.OK {
		t.Fatalf("apply: %d %+v", code, out)
	}
	return in
}

func mustPut(t *testing.T, f *fakeSys, in apapi.AccountPutInput) apapi.AccountPutOutput {
	t.Helper()
	var out apapi.AccountPutOutput
	if code := call(t, f, in, &out, "account", "put"); code != 0 || !out.OK {
		t.Fatalf("account put: %d %+v", code, out)
	}
	return out
}

func getStatus(t *testing.T, f *fakeSys) apapi.StatusOutput {
	t.Helper()
	var st apapi.StatusOutput
	if code := call(t, f, nil, &st, "status"); code != 0 {
		t.Fatalf("status: %d", code)
	}
	return st
}

func mode(t *testing.T, f *fakeSys, p string) os.FileMode {
	t.Helper()
	fi, err := os.Lstat(f.abs(p))
	if err != nil {
		t.Fatalf("%s: %v", p, err)
	}
	return fi.Mode().Perm()
}

// ---------- apply ----------

func TestApplyFresh(t *testing.T) {
	f := newFake(t)
	in := applyInput(t, core.AccessBasePortDefault)
	var out apapi.ApplyOutput
	if code := call(t, f, in, &out, "apply"); code != 0 || !out.OK {
		t.Fatalf("%d %+v", code, out)
	}
	if !slices.Equal(out.Changed, []string{"network", "nftables", "sshd"}) || out.ConfigDigest != in.ConfigDigest {
		t.Fatalf("%+v", out)
	}
	ifs := f.read(FileInterfaces)
	for _, s := range []string{"auto eth0\n", "address 10.221.1.2/24\n", "gateway 10.221.1.1\n"} {
		if !strings.Contains(ifs, s) {
			t.Errorf("interfaces lacks %q:\n%s", s, ifs)
		}
	}
	nft := f.read(FileNftables)
	for _, s := range []string{`define NET_IF = "eth0"`, "define LISTEN = 20001-20240", "define RELAY_NET = 10.200.1.0/24",
		"define RELAY_PORT = 2222", "policy drop;", "meter ap_new { tcp dport limit rate over 10/second burst 20 packets } drop",
		"set ap_conns {\n\t\ttype inet_service; flags dynamic; size 240;\n\t}",
		"iifname $NET_IF tcp dport $LISTEN ct state new add @ap_conns { tcp dport ct count over 16 } reject with tcp reset\n\t\tiifname $NET_IF tcp dport $LISTEN accept",
		"iifname $NET_IF tcp dport $LISTEN accept", "oifname $NET_IF ip daddr $RELAY_NET tcp dport $RELAY_PORT accept"} {
		if !strings.Contains(nft, s) {
			t.Errorf("nftables lacks %q:\n%s", s, nft)
		}
	}
	common := f.read(FileCommon)
	for _, s := range []string{"AuthenticationMethods publickey\n", "AuthorizedKeysFile /etc/claudam-ap/keys/%u\n", "AllowGroups claudamtenant\n",
		"ForceCommand /usr/local/sbin/claudam-ap connect\n", "DisableForwarding yes\n", "PrintMotd no\n", "MaxAuthTries 3\n",
		"UnusedConnectionTimeout 60\n"} {
		if !strings.Contains(common, s) {
			t.Errorf("common.conf lacks %q", s)
		}
	}
	for _, s := range []string{"HostKey", "ListenAddress", "Subsystem"} {
		if strings.Contains(common, s) {
			t.Errorf("common.conf has %s", s)
		}
	}
	var rec appliedRecord
	if err := json.Unmarshal([]byte(f.read(FileApplied)), &rec); err != nil || rec.Address != "10.221.1.2" || rec.PortLo != 20001 || rec.PortHi != 20240 {
		t.Fatalf("applied record %+v %v", rec, err)
	}
	if mode(t, f, FileApplied) != 0o600 {
		t.Error("applied.json is not 0600")
	}
	// Checked before replacing; restarted in order; no sshd started.
	want := []string{"nft -c -f", SSHDBin + " -t -f", "rc-service networking restart", "rc-service nftables restart"}
	for _, w := range want {
		if len(f.callsMatching(w)) != 1 {
			t.Errorf("want one %q, calls %v", w, f.calls)
		}
	}
	if len(f.callsMatching("rc-service sshd")) != 0 {
		t.Error("apply started an sshd")
	}
	// No temporary file or throwaway key is left behind.
	if ents, _ := os.ReadDir(f.abs(DirCheck)); len(ents) != 0 {
		t.Errorf("check directory not empty: %v", ents)
	}
	for _, m := range managed {
		if exists(f.abs(m.path) + ".claudam-ap-new") {
			t.Errorf("%s.claudam-ap-new left behind", m.path)
		}
	}
	st := getStatus(t, f)
	if st.ConfigDigest == nil || *st.ConfigDigest != in.ConfigDigest || !st.FilesIntact {
		t.Fatalf("status %+v", st)
	}

	// The same input again changes nothing and restarts nothing.
	f.resetCalls()
	out = apapi.ApplyOutput{}
	if code := call(t, f, in, &out, "apply"); code != 0 || !out.OK || len(out.Changed) != 0 {
		t.Fatalf("second apply: %d %+v", code, out)
	}
	if len(f.callsMatching("rc-service networking restart"))+len(f.callsMatching("rc-service nftables restart")) != 0 {
		t.Fatal("an unchanged apply restarted a service")
	}
}

func TestStatusNeverApplied(t *testing.T) {
	f := newFake(t)
	e, out := f.env()
	if code := run(context.Background(), e, []string{"status"}, nil); code != 0 {
		t.Fatal(code)
	}
	if !strings.Contains(out.String(), `"configDigest":null`) {
		t.Fatalf("configDigest is not null: %s", out)
	}
	st := getStatus(t, f)
	if st.FilesIntact || len(st.Accounts) != 0 || st.Versions.OpenSSH != "10.2_p1-r0" || st.Versions.Alpine != "3.24.1" ||
		st.Versions.Recipe != apapi.RecipeVersion || st.MemAvailableKB != 1730000 || st.UptimeSeconds != 86400 {
		t.Fatalf("%+v", st)
	}
	if st.Services["nftables"] != "started" || st.Services["chronyd"] != "started" {
		t.Fatalf("services %v", st.Services)
	}
}

func TestApplyRefusesBadInput(t *testing.T) {
	f := newFake(t)
	good := applyInput(t, core.AccessBasePortDefault)
	b, _ := json.Marshal(good)
	cases := map[string]struct {
		in   string
		code int
	}{
		"schema 2":      {strings.Replace(string(b), `"schema":1`, `"schema":2`, 1), apapi.ExitSchema},
		"no schema":     {`{"configDigest":"x"}`, apapi.ExitInvalid},
		"unknown field": {strings.Replace(string(b), `"schema":1`, `"schema":1,"extra":true`, 1), apapi.ExitInvalid},
		"trailing":      {string(b) + `{}`, apapi.ExitInvalid},
		"other MAC":     {strings.Replace(string(b), fakeMAC, "BC:24:11:AA:BB:04", 1), apapi.ExitInvalid},
		"bad ports":     {strings.Replace(string(b), "20001:20240", "20001:20241", 1), apapi.ExitInvalid},
		"not JSON":      {`{"schema":1,` + "\x00", apapi.ExitInvalid},
	}
	for name, c := range cases {
		var out apapi.ApplyOutput
		if code := call(t, f, c.in, &out, "apply"); code != c.code || out.OK || out.Stage != apapi.StageValidate {
			t.Errorf("%s: %d %+v", name, code, out)
		}
	}
	if exists(f.abs(FileInterfaces)) || exists(f.abs(FileApplied)) {
		t.Fatal("a refused input wrote files")
	}
	if code := call(t, f, nil, nil, "apply", "extra"); code != apapi.ExitUsage {
		t.Fatalf("usage: %d", code)
	}
}

func TestApplyPrecheckFailsWithoutChanges(t *testing.T) {
	for _, which := range []string{"nft", "sshd"} {
		f := newFake(t)
		f.nftFail, f.sshdTFail = which == "nft", which == "sshd"
		var out apapi.ApplyOutput
		if code := call(t, f, applyInput(t, core.AccessBasePortDefault), &out, "apply"); code != apapi.ExitPrecheck || out.Stage != apapi.StagePrecheck {
			t.Fatalf("%s: %d %+v", which, code, out)
		}
		if exists(f.abs(FileInterfaces)) || exists(f.abs(FileNftables)) || exists(f.abs(FileApplied)) || len(f.callsMatching("rc-service")) != 0 {
			t.Fatalf("%s: a failed check changed something", which)
		}
	}
}

func TestApplyRollsBackWhenAServiceFails(t *testing.T) {
	f := newFake(t)
	first := mustApply(t, f)
	oldNft := f.read(FileNftables)
	f.failStart["nftables"] = true
	var out apapi.ApplyOutput
	code := call(t, f, applyInput(t, 20100), &out, "apply")
	if code != apapi.ExitNftables || out.Stage != apapi.StageNftables || !strings.Contains(out.Error, "restored") {
		t.Fatalf("%d %+v", code, out)
	}
	if f.read(FileNftables) != oldNft {
		t.Fatal("the previous rules were not restored")
	}
	if st := getStatus(t, f); *st.ConfigDigest != first.ConfigDigest || !st.FilesIntact {
		t.Fatalf("status after a failed apply: %+v", st)
	}
}

func TestApplyRestartsGroupsWhenCommonChanges(t *testing.T) {
	f := newFake(t)
	in := mustApply(t, f)
	a := newAccount(t, testTenant, 7)
	mustPut(t, f, a.in)
	f.write(FileCommon, f.read(FileCommon)+"PermitTTY no\n", 0o644)
	if st := getStatus(t, f); st.FilesIntact {
		t.Fatal("an edited common.conf counts as intact")
	}
	f.resetCalls()
	var out apapi.ApplyOutput
	if code := call(t, f, in, &out, "apply"); code != 0 || !slices.Equal(out.Changed, []string{"sshd"}) {
		t.Fatalf("%d %+v", code, out)
	}
	if len(f.callsMatching("rc-service sshd."+testTenant+" restart")) != 1 || len(f.callsMatching("rc-service nftables restart")) != 0 {
		t.Fatalf("calls %v", f.calls)
	}
	if st := getStatus(t, f); !st.FilesIntact || !st.Listeners["10.221.1.2:20007"] {
		t.Fatalf("%+v", st)
	}
}

// ---------- account put ----------

func TestAccountPutNew(t *testing.T) {
	f := newFake(t)
	mustApply(t, f)
	a := newAccount(t, testTenant, 7)
	out := mustPut(t, f, a.in)
	if !slices.Equal(out.Changed, []string{"account", "keys", "known", "relay", "platformKey", "hostKey", "sshd"}) {
		t.Fatalf("changed %v", out.Changed)
	}
	if out.HostKeyFingerprint != ssh.FingerprintSHA256(a.hostKey.PublicKey()) || out.AccountDigest != a.in.AccountDigest {
		t.Fatalf("%+v", out)
	}
	fs := filesOf(testTenant)
	u := readPasswd(&env{root: f.root})[testTenant]
	if u.gid != tenantGID || u.home != "/home/"+testTenant || u.shell != "/bin/sh" {
		t.Fatalf("account %+v", u)
	}
	if pw, _ := shadowField(&env{root: f.root}, testTenant); pw != "*" {
		t.Fatalf("password field %q", pw)
	}
	for p, m := range map[string]os.FileMode{fs.keys: 0o644, fs.known: 0o644, fs.relay: 0o644, fs.hostKey: 0o600,
		fs.conf: 0o644, fs.confD: 0o644, fs.platform: 0o400, fs.home: 0o700, fs.record: 0o600} {
		if got := mode(t, f, p); got != m {
			t.Errorf("%s: mode %o, want %o", p, got, m)
		}
	}
	for _, p := range []string{fs.platform, fs.home} {
		if uid, gid, _ := f.owner(f.abs(p)); uid != u.uid || gid != tenantGID {
			t.Errorf("%s is owned by %d:%d", p, uid, gid)
		}
	}
	if uid, _, _ := f.owner(f.abs(fs.hostKey)); uid != 0 {
		t.Error("the host key is not root's")
	}
	conf := f.read(fs.conf)
	for _, s := range []string{"Include /etc/claudam-ap/sshd/common.conf\n", "ListenAddress 10.221.1.2:20007\n", "HostKey /etc/claudam-ap/hostkeys/aB3xQ9\n",
		"AllowUsers aB3xQ9\n", "PidFile /run/sshd.aB3xQ9.pid\n", "MaxStartups 4:50:10\n"} {
		if !strings.Contains(conf, s) {
			t.Errorf("group config lacks %q", s)
		}
	}
	if got := f.read(fs.confD); got != "cfgfile=\"/etc/claudam-ap/sshd/aB3xQ9.conf\"\nsshd_disable_keygen=\"yes\"\nrc_need=\"networking\"\n" {
		t.Errorf("conf.d %q", got)
	}
	if l, _ := os.Readlink(f.abs(fs.initD)); l != "sshd" {
		t.Errorf("init.d link %q", l)
	}
	if !exists(f.abs(fs.runlevel)) {
		t.Error("not in the default runlevel")
	}
	if f.read(fs.known) != "claudam-work "+authLine(a.workHost)+"\n" || f.read(fs.relay) != "10.200.1.17 2222\n" ||
		f.read(fs.keys) != a.in.AuthorizedKeys[0]+"\n" || f.read(fs.hostKey) != a.in.HostKey.PrivateKey ||
		f.read(fs.platform) != a.in.PlatformKey.PrivateKey {
		t.Error("file content differs from the input")
	}
	st := getStatus(t, f)
	acc := st.Accounts[testTenant]
	if acc.Digest != a.in.AccountDigest || acc.HostKeyFingerprint != out.HostKeyFingerprint {
		t.Fatalf("status account %+v", acc)
	}
	if !st.Listeners["10.221.1.2:20007"] || st.Services["sshd."+testTenant] != "started" {
		t.Fatalf("status %+v", st)
	}

	// Again: nothing to do, nothing restarted.
	f.resetCalls()
	out = mustPut(t, f, a.in)
	if len(out.Changed) != 0 || len(f.callsMatching("rc-service sshd."+testTenant+" restart")) != 0 || len(f.callsMatching("adduser")) != 0 {
		t.Fatalf("second put: %+v, calls %v", out, f.calls)
	}
}

// Under the Guest Agent claudam-ap inherits qemu-ga's umask 077 (07 §6.5): the
// directories sshd and claudam-ap connect read as the tenant account stay 0755,
// the private ones 0700 (04 §14.8).
func TestDirectoriesIgnoreUmask(t *testing.T) {
	f := newFake(t)
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	mustApply(t, f)
	mustPut(t, f, newAccount(t, testTenant, 7).in)
	for p, want := range map[string]os.FileMode{"/etc/claudam-ap": 0o755, DirSSHD: 0o755, DirKeys: 0o755, DirKnown: 0o755, DirRelay: 0o755,
		DirCheck: 0o700, DirBackup: 0o700} {
		if got := mode(t, f, p); got != want {
			t.Errorf("%s is %04o, want %04o", p, got, want)
		}
	}
	fs := filesOf(testTenant)
	for p, want := range map[string]os.FileMode{fs.keys: 0o644, fs.known: 0o644, fs.relay: 0o644, fs.hostKey: 0o600} {
		if got := mode(t, f, p); got != want {
			t.Errorf("%s is %04o, want %04o", p, got, want)
		}
	}
}

func TestAccountPutChanges(t *testing.T) {
	f := newFake(t)
	mustApply(t, f)
	a := newAccount(t, testTenant, 7)
	mustPut(t, f, a.in)

	// A new tenant key: no restart (AuthorizedKeysFile is read per login).
	_, k := newKey(t)
	in := a.in
	in.AuthorizedKeys = []string{authLine(k)}
	in = redigest(t, in)
	f.resetCalls()
	out := mustPut(t, f, in)
	if !slices.Equal(out.Changed, []string{"keys"}) || len(f.callsMatching("rc-service sshd."+testTenant+" restart")) != 0 {
		t.Fatalf("key change: %+v %v", out, f.callsMatching("rc-service"))
	}

	// A new host key: the group's sshd restarts; the fingerprint follows.
	host, hs := newKey(t)
	in.HostKey = apapi.PrivateKey{PrivateKey: host, SecretVersion: 2}
	in = redigest(t, in)
	f.resetCalls()
	out = mustPut(t, f, in)
	if !slices.Equal(out.Changed, []string{"hostKey", "sshd"}) || len(f.callsMatching("rc-service sshd."+testTenant+" restart")) != 1 {
		t.Fatalf("host key change: %+v", out)
	}
	if st := getStatus(t, f); st.Accounts[testTenant].HostKeyFingerprint != ssh.FingerprintSHA256(hs.PublicKey()) {
		t.Fatal("status reports the old host key")
	}

	// A new port: the group's sshd moves.
	in.Port = core.AccessPort(core.AccessBasePortDefault, 9)
	in = redigest(t, in)
	out = mustPut(t, f, in)
	if !slices.Equal(out.Changed, []string{"sshd"}) {
		t.Fatalf("port change: %+v", out)
	}
	st := getStatus(t, f)
	if !st.Listeners["10.221.1.2:20009"] || len(st.Listeners) != 1 {
		t.Fatalf("listeners %v", st.Listeners)
	}

	// A damaged file is rewritten even when the digest is the same.
	f.write(filesOf(testTenant).relay, "10.200.1.99 2222\n", 0o644)
	if st := getStatus(t, f); st.Accounts[testTenant].Digest != "" {
		t.Fatal("a damaged account still reports its digest")
	}
	out = mustPut(t, f, in)
	if !slices.Equal(out.Changed, []string{"relay"}) {
		t.Fatalf("repair: %+v", out)
	}
}

func TestAccountPutPreconditions(t *testing.T) {
	a := newAccount(t, testTenant, 7)

	f := newFake(t)
	var out apapi.AccountPutOutput
	if code := call(t, f, a.in, &out, "account", "put"); code != apapi.ExitPrecheck || !strings.Contains(out.Error, "apply") {
		t.Fatalf("before apply: %d %+v", code, out)
	}

	f = newFake(t)
	if code := call(t, f, applyInput(t, 20100), nil, "apply"); code != 0 {
		t.Fatal(code)
	}
	if code := call(t, f, a.in, &out, "account", "put"); code != apapi.ExitPrecheck || !strings.Contains(out.Error, "outside") {
		t.Fatalf("port outside the range: %d %+v", code, out)
	}

	f = newFake(t)
	mustApply(t, f)
	mustPut(t, f, a.in)
	b := newAccount(t, "Zk7mP2", 7) // the same slot: the old group must go first
	if code := call(t, f, b.in, &out, "account", "put"); code != apapi.ExitPrecheck || !strings.Contains(out.Error, "held by account aB3xQ9") {
		t.Fatalf("port held: %d %+v", code, out)
	}

	// A system account of the same name outside claudamtenant is never touched.
	f = newFake(t)
	mustApply(t, f)
	f.write("/etc/passwd", f.read("/etc/passwd")+"aB3xQ9:x:1000:100::/srv/x:/bin/sh\n", 0o644)
	before := f.read("/etc/passwd") + f.read("/etc/shadow")
	if code := call(t, f, a.in, &out, "account", "put"); code != apapi.ExitPrecheck || !strings.Contains(out.Error, "outside claudamtenant") {
		t.Fatalf("foreign account: %d %+v", code, out)
	}
	if f.read("/etc/passwd")+f.read("/etc/shadow") != before {
		t.Fatal("a foreign account was changed")
	}

	// sshd -t refuses: nothing is created.
	f = newFake(t)
	mustApply(t, f)
	f.sshdTFail = true
	if code := call(t, f, a.in, &out, "account", "put"); code != apapi.ExitPrecheck || out.Stage != apapi.StagePrecheck {
		t.Fatalf("sshd -t: %d %+v", code, out)
	}
	if len(f.callsMatching("adduser")) != 0 || exists(f.abs(filesOf(testTenant).hostKey)) {
		t.Fatal("a refused configuration created something")
	}
	if ents, _ := os.ReadDir(f.abs(DirCheck)); len(ents) != 0 {
		t.Fatal("the key used for the check was left behind")
	}
}

func TestAccountPutNewGroupFails(t *testing.T) {
	f := newFake(t)
	mustApply(t, f)
	a := newAccount(t, testTenant, 7)
	f.failStart["sshd."+testTenant] = true
	var out apapi.AccountPutOutput
	if code := call(t, f, a.in, &out, "account", "put"); code != apapi.ExitSSHD || out.OK || out.Stage != apapi.StageSSHD {
		t.Fatalf("%d %+v", code, out)
	}
	fs := filesOf(testTenant)
	if exists(f.abs(fs.record)) || exists(f.abs(fs.runlevel)) {
		t.Fatal("a failed new group left a record or a boot entry")
	}
	if f.state["sshd."+testTenant] != "stopped" {
		t.Fatalf("state %q", f.state["sshd."+testTenant])
	}
	// The traces are listed with an empty digest so the agent retries or
	// removes them.
	if acc, ok := getStatus(t, f).Accounts[testTenant]; !ok || acc.Digest != "" {
		t.Fatalf("status: %+v %v", acc, ok)
	}
	delete(f.failStart, "sshd."+testTenant)
	mustPut(t, f, a.in)
	if getStatus(t, f).Accounts[testTenant].Digest != a.in.AccountDigest {
		t.Fatal("the retry did not complete the account")
	}
}

func TestAccountPutExistingGroupRollsBack(t *testing.T) {
	f := newFake(t)
	mustApply(t, f)
	a := newAccount(t, testTenant, 7)
	mustPut(t, f, a.in)
	oldConf := f.read(filesOf(testTenant).conf)
	in := a.in
	in.Port = core.AccessPort(core.AccessBasePortDefault, 8)
	in = redigest(t, in)
	f.noListen["sshd."+testTenant] = true
	var out apapi.AccountPutOutput
	if code := call(t, f, in, &out, "account", "put"); code != apapi.ExitSSHD || !strings.Contains(out.Error, "restored") {
		t.Fatalf("%d %+v", code, out)
	}
	if f.read(filesOf(testTenant).conf) != oldConf {
		t.Fatal("the previous configuration was not restored")
	}
	delete(f.noListen, "sshd."+testTenant)
	_, _, _ = f.run(context.Background(), "rc-service", "sshd."+testTenant, "restart")
	st := getStatus(t, f)
	if st.Accounts[testTenant].Digest != a.in.AccountDigest || !st.Listeners["10.221.1.2:20007"] {
		t.Fatalf("after rollback: %+v", st)
	}
}

// ---------- account delete ----------

func TestAccountDelete(t *testing.T) {
	f := newFake(t)
	mustApply(t, f)
	a := newAccount(t, testTenant, 7)
	mustPut(t, f, a.in)
	b := newAccount(t, "Zk7mP2", 8)
	mustPut(t, f, b.in)
	uid := readPasswd(&env{root: f.root})[testTenant].uid
	s1 := f.addProc(uid, "ssh")
	s2 := f.addProc(uid, "sshd-session")
	other := f.addProc(readPasswd(&env{root: f.root})["Zk7mP2"].uid, "ssh")
	if st := getStatus(t, f); st.Sessions != 2 {
		t.Fatalf("sessions %d", st.Sessions)
	}

	var out apapi.AccountDeleteOutput
	if code := call(t, f, apapi.TenantInput{Schema: 1, Tenant: testTenant}, &out, "account", "delete"); code != 0 || !out.OK || !out.Existed {
		t.Fatalf("%d %+v", code, out)
	}
	// Access is cut before the account goes: stop, boot entry, processes.
	calls := f.callsMatching("")
	stop := slices.Index(calls, "rc-service sshd."+testTenant+" stop")
	del := slices.Index(calls, "deluser "+testTenant)
	if stop < 0 || del < 0 || stop > del {
		t.Fatalf("order: %v", calls)
	}
	if !slices.Contains(f.killed, s1) || !slices.Contains(f.killed, s2) || slices.Contains(f.killed, other) {
		t.Fatalf("killed %v (want %d %d, not %d)", f.killed, s1, s2, other)
	}
	fs := filesOf(testTenant)
	for _, p := range []string{fs.record, fs.conf, fs.confD, fs.initD, fs.runlevel, fs.hostKey, fs.keys, fs.known, fs.relay, fs.home} {
		if exists(f.abs(p)) {
			t.Errorf("%s is left", p)
		}
	}
	if _, ok := readPasswd(&env{root: f.root})[testTenant]; ok {
		t.Error("the system account is left")
	}
	st := getStatus(t, f)
	if _, ok := st.Accounts[testTenant]; ok || st.Accounts["Zk7mP2"].Digest != b.in.AccountDigest || !st.Listeners["10.221.1.2:20008"] {
		t.Fatalf("status %+v", st)
	}
	if st.Listeners["10.221.1.2:20007"] {
		t.Fatal("the deleted group still listens")
	}

	// Deleting again is a success that existed nothing.
	out = apapi.AccountDeleteOutput{}
	if code := call(t, f, apapi.TenantInput{Schema: 1, Tenant: testTenant}, &out, "account", "delete"); code != 0 || !out.OK || out.Existed {
		t.Fatalf("again: %d %+v", code, out)
	}
}

func TestAccountDeleteHalfDone(t *testing.T) {
	f := newFake(t)
	mustApply(t, f)
	a := newAccount(t, testTenant, 7)
	mustPut(t, f, a.in)
	// A delete killed part-way: some files are gone, the record (removed
	// last) is still there.
	fs := filesOf(testTenant)
	_, _, _ = f.run(context.Background(), "rc-service", "sshd."+testTenant, "stop")
	_ = os.Remove(f.abs(fs.conf))
	_ = os.Remove(f.abs(fs.hostKey))
	if acc, ok := getStatus(t, f).Accounts[testTenant]; !ok || acc.Digest != "" {
		t.Fatalf("a half-deleted account: %+v %v", acc, ok)
	}
	var out apapi.AccountDeleteOutput
	if code := call(t, f, apapi.TenantInput{Schema: 1, Tenant: testTenant}, &out, "account", "delete"); code != 0 || !out.Existed {
		t.Fatalf("%d %+v", code, out)
	}
	if _, ok := getStatus(t, f).Accounts[testTenant]; ok {
		t.Fatal("still listed")
	}

	// Only a system account in claudamtenant is left: still listed, removable.
	_, _, _ = f.run(context.Background(), "adduser", "-D", "-G", "claudamtenant", "-s", "/bin/sh", "-h", "/home/"+testTenant, testTenant)
	if _, ok := getStatus(t, f).Accounts[testTenant]; !ok {
		t.Fatal("a bare claudamtenant account is not listed")
	}
	if code := call(t, f, apapi.TenantInput{Schema: 1, Tenant: testTenant}, &out, "account", "delete"); code != 0 || !out.Existed {
		t.Fatalf("%d %+v", code, out)
	}
}

// A zombie of the account (its parent was killed too, so it went to PID 1;
// busybox init reaps only once a second) is not a process left: the
// delete succeeds and the session count leaves it out (R13 step 5, 07 §6.5).
func TestAccountDeleteZombies(t *testing.T) {
	f := newFake(t)
	mustApply(t, f)
	a := newAccount(t, testTenant, 7)
	mustPut(t, f, a.in)
	uid := readPasswd(&env{root: f.root})[testTenant].uid
	live := f.addProc(uid, "ssh")
	zombie := f.addZombie(uid, "ssh")
	if st := getStatus(t, f); st.Sessions != 1 {
		t.Fatalf("a zombie counted as a session: %d", st.Sessions)
	}
	var out apapi.AccountDeleteOutput
	if code := call(t, f, apapi.TenantInput{Schema: 1, Tenant: testTenant}, &out, "account", "delete"); code != 0 || !out.OK {
		t.Fatalf("%d %+v", code, out)
	}
	if !slices.Contains(f.killed, live) || slices.Contains(f.killed, zombie) {
		t.Fatalf("killed %v (want %d, not the zombie %d)", f.killed, live, zombie)
	}
	if _, ok := getStatus(t, f).Accounts[testTenant]; ok {
		t.Fatal("still listed")
	}
}

// A delete that fails part-way (a process that will not end) has already
// removed the group's keys and stopped its sshd; restart-services does not
// start that sshd again, asked for the group or not (04 §14.6, §14.8).
func TestAccountDeleteFailsKeysFirst(t *testing.T) {
	f := newFake(t)
	mustApply(t, f)
	a := newAccount(t, testTenant, 7)
	mustPut(t, f, a.in)
	b := newAccount(t, "Zk7mP2", 8)
	mustPut(t, f, b.in)
	uid := readPasswd(&env{root: f.root})[testTenant].uid
	stuck := f.addProc(uid, "ssh")
	f.immortal[stuck] = true
	f.resetCalls()
	var out apapi.AccountDeleteOutput
	if code := call(t, f, apapi.TenantInput{Schema: 1, Tenant: testTenant}, &out, "account", "delete"); code != apapi.ExitInternal || out.OK {
		t.Fatalf("%d %+v", code, out)
	}
	fs := filesOf(testTenant)
	if exists(f.abs(fs.keys)) {
		t.Fatal("the group's keys are left after a failed delete")
	}
	if !exists(f.abs(fs.record)) {
		t.Fatal("the record went before the rest")
	}
	calls := f.callsMatching("rc-service sshd." + testTenant)
	if !slices.Contains(calls, "rc-service sshd."+testTenant+" stop") {
		t.Fatalf("sshd not stopped: %v", calls)
	}
	st := getStatus(t, f)
	if acc, ok := st.Accounts[testTenant]; !ok || acc.Digest != "" {
		t.Fatalf("a half-deleted account: %+v %v", acc, ok)
	}

	for _, in := range []any{nil, apapi.RestartInput{Schema: 1, Tenants: []string{testTenant, "Zk7mP2"}}} {
		f.resetCalls()
		var r apapi.RestartOutput
		if code := call(t, f, in, &r, "restart-services"); code != 0 || !r.OK {
			t.Fatalf("%v: %d %+v", in, code, r)
		}
		for _, c := range f.callsMatching("rc-service sshd." + testTenant) {
			if !strings.HasSuffix(c, " status") {
				t.Fatalf("%v: the half-deleted group's sshd was touched: %v", in, c)
			}
		}
		if _, ok := r.Services["sshd."+testTenant]; ok {
			t.Fatalf("%v: services %v", in, r.Services)
		}
	}
	if getStatus(t, f).Listeners["10.221.1.2:20007"] {
		t.Fatal("the half-deleted group listens again")
	}
}

func TestAccountDeleteLeavesForeignAccounts(t *testing.T) {
	f := newFake(t)
	f.write("/etc/passwd", f.read("/etc/passwd")+"aB3xQ9:x:1000:100::/home/aB3xQ9:/bin/sh\n", 0o644)
	f.write("/home/aB3xQ9/data", "x", 0o644)
	pid := f.addProc(1000, "ssh")
	f.write("/etc/claudam-ap/sshd/notatenant.conf", "x", 0o644)
	if _, ok := getStatus(t, f).Accounts[testTenant]; ok {
		t.Fatal("a foreign account is listed")
	}
	if n := len(getStatus(t, f).Accounts); n != 0 {
		t.Fatalf("names that are not tenant ids are listed: %d", n)
	}
	var out apapi.AccountDeleteOutput
	if code := call(t, f, apapi.TenantInput{Schema: 1, Tenant: testTenant}, &out, "account", "delete"); code != 0 || out.Existed {
		t.Fatalf("%d %+v", code, out)
	}
	if len(f.callsMatching("deluser")) != 0 || !exists(f.abs("/home/aB3xQ9/data")) || slices.Contains(f.killed, pid) {
		t.Fatal("a foreign account was touched")
	}
	if code := call(t, f, apapi.TenantInput{Schema: 1, Tenant: "../../x"}, &out, "account", "delete"); code != apapi.ExitInvalid {
		t.Fatalf("a path as tenant: %d", code)
	}
}

// ---------- restart-services ----------

func TestRestartServices(t *testing.T) {
	f := newFake(t)
	mustApply(t, f)
	a := newAccount(t, testTenant, 7)
	mustPut(t, f, a.in)
	b := newAccount(t, "Zk7mP2", 8)
	mustPut(t, f, b.in)
	// One group's sshd dies.
	pid := pidFromFile(f.abs(filesOf(testTenant).pid))
	_ = f.kill(pid)
	st := getStatus(t, f)
	if st.Services["sshd."+testTenant] != "crashed" || st.Listeners["10.221.1.2:20007"] {
		t.Fatalf("%+v", st)
	}
	f.resetCalls()
	var out apapi.RestartOutput
	if code := call(t, f, nil, &out, "restart-services"); code != 0 || !out.OK {
		t.Fatalf("%d %+v", code, out)
	}
	var restarts []string
	for _, c := range f.callsMatching("rc-service") {
		if strings.HasSuffix(c, " restart") {
			restarts = append(restarts, c)
		}
	}
	if !slices.Equal(restarts, []string{"rc-service sshd." + testTenant + " restart"}) {
		t.Fatalf("calls %v", f.calls)
	}
	if !getStatus(t, f).Listeners["10.221.1.2:20007"] {
		t.Fatal("not listening again")
	}

	_ = f.kill(pidFromFile(f.abs(filesOf(testTenant).pid)))
	f.failStart["sshd."+testTenant] = true
	out = apapi.RestartOutput{}
	if code := call(t, f, nil, &out, "restart-services"); code != apapi.ExitSSHD || out.OK || out.Error == "" {
		t.Fatalf("%d %+v", code, out)
	}
	f.state["nftables"] = "stopped"
	f.failStart["nftables"] = true
	if code := call(t, f, nil, &out, "restart-services"); code != apapi.ExitNftables {
		t.Fatalf("nftables: %d %+v", code, out)
	}
}

// With the groups on stdin only those are looked after (04 §14.8); a bad
// list is refused before anything is restarted.
func TestRestartServicesOnlyListed(t *testing.T) {
	f := newFake(t)
	mustApply(t, f)
	a := newAccount(t, testTenant, 7)
	mustPut(t, f, a.in)
	b := newAccount(t, "Zk7mP2", 8)
	mustPut(t, f, b.in)
	_ = f.kill(pidFromFile(f.abs(filesOf(testTenant).pid)))
	_ = f.kill(pidFromFile(f.abs(filesOf("Zk7mP2").pid)))
	for _, bad := range []struct {
		in   any
		code int
	}{
		{`{"schema":1}`, apapi.ExitInvalid},
		{apapi.RestartInput{Schema: 1, Tenants: []string{"../../x"}}, apapi.ExitInvalid},
		{apapi.RestartInput{Schema: 1, Tenants: []string{"Zk7mP2", "Zk7mP2"}}, apapi.ExitInvalid},
		{`{"schema":2,"tenants":[]}`, apapi.ExitSchema},
		{`{"schema":1,"tenants":[],"x":1}`, apapi.ExitInvalid},
	} {
		f.resetCalls()
		var out apapi.RestartOutput
		if code := call(t, f, bad.in, &out, "restart-services"); code != bad.code || out.OK {
			t.Fatalf("%v: %d %+v", bad.in, code, out)
		}
		for _, c := range f.callsMatching("rc-service") {
			if strings.HasSuffix(c, " restart") {
				t.Fatalf("%v: restarted %v", bad.in, c)
			}
		}
	}
	f.resetCalls()
	var out apapi.RestartOutput
	if code := call(t, f, apapi.RestartInput{Schema: 1, Tenants: []string{"Zk7mP2", "Hq4wR7"}}, &out, "restart-services"); code != 0 || !out.OK {
		t.Fatalf("%d %+v", code, out)
	}
	var restarts []string
	for _, c := range f.callsMatching("rc-service") {
		if strings.HasSuffix(c, " restart") {
			restarts = append(restarts, c)
		}
	}
	if !slices.Equal(restarts, []string{"rc-service sshd.Zk7mP2 restart"}) {
		t.Fatalf("restarts %v", restarts)
	}
	st := getStatus(t, f)
	if !st.Listeners["10.221.1.2:20008"] || st.Listeners["10.221.1.2:20007"] {
		t.Fatalf("listeners %v", st.Listeners)
	}
	if _, ok := out.Services["sshd."+testTenant]; ok {
		t.Fatalf("services %v", out.Services)
	}
}

// A port counts as listening only when the group's own sshd holds it:
// another program on the same port does not (04 §14.8).
func TestListenerMustBeTheGroupsOwn(t *testing.T) {
	f := newFake(t)
	mustApply(t, f)
	a := newAccount(t, testTenant, 7)
	mustPut(t, f, a.in)
	f.noListen["sshd."+testTenant] = true
	_, _, _ = f.run(context.Background(), "rc-service", "sshd."+testTenant, "restart")
	f.listenAs("nc", "10.221.1.2:20007")
	st := getStatus(t, f)
	if st.Services["sshd."+testTenant] != "started" || st.Listeners["10.221.1.2:20007"] {
		t.Fatalf("%+v", st)
	}
	// restart-services sees it as not up and tries again.
	var out apapi.RestartOutput
	if code := call(t, f, nil, &out, "restart-services"); code != apapi.ExitSSHD || out.OK {
		t.Fatalf("%d %+v", code, out)
	}
}

// ---------- check ----------

// relayServer is an SSH server standing in for the relay: it only shows
// its host key.
func relayServer(t *testing.T, host ssh.Signer, silent bool) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	cfg := &ssh.ServerConfig{NoClientAuth: true}
	cfg.AddHostKey(host)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				if silent {
					buf := make([]byte, 1)
					_, _ = c.Read(buf)
					return
				}
				_, _, _, _ = ssh.NewServerConn(c, cfg)
			}()
		}
	}()
	return ln.Addr().String()
}

func TestCheck(t *testing.T) {
	f := newFake(t)
	mustApply(t, f)
	a := newAccount(t, testTenant, 7)
	mustPut(t, f, a.in)
	_, wrong := newKey(t)
	check := func(target string) (apapi.CheckOutput, int, string) {
		e, stdout := f.env()
		var dialed string
		e.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
			dialed = addr
			if target == "" {
				return nil, &net.OpError{Op: "dial", Net: "tcp", Err: os.ErrDeadlineExceeded}
			}
			var d net.Dialer
			return d.DialContext(ctx, network, target)
		}
		e.checkTimeout = 500 * 1e6
		var out apapi.CheckOutput
		code := callEnv(t, e, stdout, apapi.TenantInput{Schema: 1, Tenant: testTenant}, &out, "check")
		return out, code, dialed
	}

	out, code, dialed := check(relayServer(t, a.workHost, false))
	if code != 0 || out.Result != apapi.CheckPass || out.HostKeyFingerprint != ssh.FingerprintSHA256(a.workHost.PublicKey()) || dialed != "10.200.1.17:2222" {
		t.Fatalf("pass: %d %+v %s", code, out, dialed)
	}
	out, code, _ = check(relayServer(t, wrong, false))
	if code != 0 || out.Result != apapi.CheckHostKeyMismatch || out.HostKeyFingerprint != ssh.FingerprintSHA256(wrong.PublicKey()) {
		t.Fatalf("mismatch: %d %+v", code, out)
	}
	out, code, _ = check("")
	if code != 0 || out.Result != apapi.CheckRelayUnreachable || out.HostKeyFingerprint != "" || out.Error == "" {
		t.Fatalf("unreachable: %d %+v", code, out)
	}
	out, code, _ = check(relayServer(t, a.workHost, true))
	if code != 0 || out.Result != apapi.CheckRelayUnreachable {
		t.Fatalf("silent: %d %+v", code, out)
	}

	var none apapi.CheckOutput
	if code := call(t, f, apapi.TenantInput{Schema: 1, Tenant: "Zk7mP2"}, &none, "check"); code != apapi.ExitInvalid || none.Error == "" {
		t.Fatalf("no such account: %d %+v", code, none)
	}
}

// ---------- connect ----------

func TestConnect(t *testing.T) {
	f := newFake(t)
	mustApply(t, f)
	a := newAccount(t, testTenant, 7)
	mustPut(t, f, a.in)
	uid := readPasswd(&env{root: f.root})[testTenant].uid

	type result struct {
		code       int
		argv, envv []string
		stderr     string
	}
	connectWith := func(uid int, vars map[string]string) result {
		e, _ := f.env()
		var r result
		e.getuid = func() int { return uid }
		e.lookupEnv = func(k string) (string, bool) { v, ok := vars[k]; return v, ok }
		e.exec = func(argv0 string, argv, envv []string) error {
			if argv0 != SSHBin {
				t.Errorf("exec %s", argv0)
			}
			r.argv, r.envv = argv, envv
			return os.ErrPermission
		}
		var stderr bytes.Buffer
		e.stderr = &stderr
		r.code = run(context.Background(), e, []string{"connect"}, nil)
		r.stderr = stderr.String()
		return r
	}

	r := connectWith(uid, map[string]string{"SSH_TTY": "/dev/pts/0", "TERM": "xterm-256color", "SSH_CLIENT": "203.0.113.9 51234 20007"})
	want := []string{"ssh", "-F", "/dev/null", "-e", "none", "-i", "/home/aB3xQ9/platform", "-o", "IdentitiesOnly=yes", "-o", "BatchMode=yes",
		"-o", "StrictHostKeyChecking=yes", "-o", "UserKnownHostsFile=/etc/claudam-ap/known/aB3xQ9", "-o", "GlobalKnownHostsFile=/dev/null",
		"-o", "HostKeyAlias=claudam-work", "-o", "HostKeyAlgorithms=ssh-ed25519", "-o", "ClearAllForwardings=yes", "-o", "ForwardAgent=no",
		"-o", "ForwardX11=no", "-o", "PermitLocalCommand=no", "-o", "ConnectTimeout=10", "-o", "ServerAliveInterval=30",
		"-q", "-p", "2222", "-tt", "root@10.200.1.17"}
	if !slices.Equal(r.argv, want) {
		t.Fatalf("argv:\n%q\nwant\n%q", r.argv, want)
	}
	if !slices.Contains(r.envv, "TERM=xterm-256color") || !slices.Contains(r.envv, "HOME=/home/aB3xQ9") || len(r.envv) != 5 {
		t.Fatalf("env %q", r.envv)
	}
	if len(f.logs) != 1 || f.logs[0] != "login tenant=aB3xQ9 from=203.0.113.9 port 51234 relay=10.200.1.17:2222 tty=true" {
		t.Fatalf("log %q", f.logs)
	}

	// No terminal: -T.
	r = connectWith(uid, map[string]string{})
	if r.argv[len(r.argv)-2] != "-T" {
		t.Fatalf("no tty: %q", r.argv)
	}
	// A command, even an empty one, is refused.
	r = connectWith(uid, map[string]string{"SSH_ORIGINAL_COMMAND": ""})
	if r.code != 1 || r.argv != nil || !strings.Contains(r.stderr, msgInteractiveOnly) {
		t.Fatalf("empty command: %+v", r)
	}
	// Four sessions are the most.
	for range MaxSessions {
		f.addProc(uid, "ssh")
	}
	r = connectWith(uid, map[string]string{})
	if r.code != 1 || r.argv != nil {
		t.Fatalf("fifth session: %+v", r)
	}
	// Root and accounts outside claudamtenant are refused.
	for _, u := range []int{0, 22} {
		if r := connectWith(u, map[string]string{}); r.code != 1 || r.argv != nil {
			t.Fatalf("uid %d: %+v", u, r)
		}
	}
	// A hostile terminal type is not passed on.
	r = connectWith(readPasswd(&env{root: f.root})[testTenant].uid, map[string]string{"TERM": "x\nLD_PRELOAD=/tmp/x"})
	if slices.ContainsFunc(r.envv, func(s string) bool { return strings.HasPrefix(s, "TERM=") }) {
		t.Fatal("a bad TERM got through")
	}
}

// ---------- secrets ----------

// No output, in any outcome, carries a private key (CLAUDE.md rule 6).
func TestNoPrivateKeyInOutput(t *testing.T) {
	a := newAccount(t, testTenant, 7)
	keyBodies := func(pemText string) []string {
		var out []string
		for _, l := range strings.Split(pemText, "\n") {
			if len(l) > 20 && !strings.HasPrefix(l, "-----") {
				out = append(out, l[:20])
			}
		}
		return out
	}
	secrets := append(keyBodies(a.in.PlatformKey.PrivateKey), keyBodies(a.in.HostKey.PrivateKey)...)
	raw, _ := apapi.MarshalInput(a.in)
	broken := strings.Replace(string(raw), `"privateKey":"-----BEGIN`, `"privateKey":-----BEGIN`, 1)
	wrongType := strings.Replace(string(raw), `"port":20007`, `"port":"`+strings.Split(a.in.HostKey.PrivateKey, "\n")[1]+`"`, 1)

	for name, setup := range map[string]func(*fakeSys) any{
		"ok":         func(f *fakeSys) any { mustApply(t, f); return a.in },
		"no apply":   func(f *fakeSys) any { return a.in },
		"sshd -t":    func(f *fakeSys) any { mustApply(t, f); f.sshdTFail = true; return a.in },
		"sshd fails": func(f *fakeSys) any { mustApply(t, f); f.failStart["sshd."+testTenant] = true; return a.in },
		"syntax":     func(f *fakeSys) any { mustApply(t, f); return broken },
		"type":       func(f *fakeSys) any { mustApply(t, f); return wrongType },
		"same keys": func(f *fakeSys) any {
			mustApply(t, f)
			in := a.in
			in.HostKey.PrivateKey = in.PlatformKey.PrivateKey
			return in
		},
	} {
		f := newFake(t)
		in := setup(f)
		e, stdout := f.env()
		var errBuf bytes.Buffer
		e.stderr = &errBuf
		var stdin []byte
		if s, ok := in.(string); ok {
			stdin = []byte(s)
		} else {
			stdin, _ = apapi.MarshalInput(in)
		}
		run(context.Background(), e, []string{"account", "put"}, bytes.NewReader(stdin))
		run(context.Background(), e, []string{"status"}, nil)
		all := stdout.String() + errBuf.String() + strings.Join(f.calls, "\n")
		for _, s := range secrets {
			if strings.Contains(all, s) {
				t.Errorf("%s: output carries a private key", name)
			}
		}
		if strings.Contains(all, "PRIVATE KEY") {
			t.Errorf("%s: output mentions a PEM block", name)
		}
	}
}
