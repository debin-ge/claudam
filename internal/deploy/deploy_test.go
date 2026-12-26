package deploy

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"claudam/internal/control/backup"
	"claudam/internal/control/keys"
	"claudam/internal/pki"
)

func TestParseConfig(t *testing.T) {
	good := `# deploy.env
export HOST=203.0.113.121
SSH_PORT="2222"
SSH_HOST_KEY='SHA256:` + strings.Repeat("a", 43) + `'
DOMAIN=Claudam.Example
REPO=account/claudam
NODE=pve01
`
	c, err := ParseConfig(strings.NewReader(good))
	if err != nil {
		t.Fatal(err)
	}
	want := Config{Host: "203.0.113.121", SSHPort: 2222, SSHKey: filepath.FromSlash("deploy/keys/ssh/id_ed25519"),
		SSHHostKey: "SHA256:" + strings.Repeat("a", 43), Domain: "claudam.example", AdminDomain: "claudam.example", Repo: "account/claudam", Node: "pve01",
		Keys: filepath.FromSlash("deploy/keys")}
	if c != want {
		t.Fatalf("got %+v\nwant %+v", c, want)
	}
	want.AdminDomain = "admin.claudam.example"
	if c, err = ParseConfig(strings.NewReader(good + "ADMIN_DOMAIN=Admin.Claudam.Example\n")); err != nil || c != want {
		t.Fatalf("with ADMIN_DOMAIN: %+v, %v", c, err)
	}
	want.AdminDomain, want.UserContact = "claudam.example", "help@claudam.example"
	if c, err = ParseConfig(strings.NewReader(good + "USER_CONTACT=help@claudam.example\n")); err != nil || c != want {
		t.Fatalf("with USER_CONTACT: %+v, %v", c, err)
	}
	for name, mutate := range map[string]func(string) string{
		"no address":       func(s string) string { return s + "USER_CONTACT=help\n" },
		"address and name": func(s string) string { return s + "USER_CONTACT=Help <help@claudam.example>\n" },
		"address to quote": func(s string) string { return s + "USER_CONTACT=he$lp@claudam.example\n" },
		"admin domain":     func(s string) string { return s + "ADMIN_DOMAIN=admin_claudam\n" },
		"a tenant's name":  func(s string) string { return s + "ADMIN_DOMAIN=ab3xq93456.claudam.example\n" },
		"unknown key":      func(s string) string { return s + "HOSTS=x\n" },
		"not KEY=VALUE":    func(s string) string { return s + "HOST\n" },
		"a name for HOST":  func(s string) string { return strings.Replace(s, "203.0.113.121", "pve01.claudam.example", 1) },
		"IPv6 HOST":        func(s string) string { return strings.Replace(s, "203.0.113.121", "2001:db8::1", 1) },
		"host key format":  func(s string) string { return strings.Replace(s, "SHA256:", "MD5:", 1) },
		"port":             func(s string) string { return strings.Replace(s, `"2222"`, "70000", 1) },
		"domain":           func(s string) string { return strings.Replace(s, "Claudam.Example", "claudam_example", 1) },
		"repo":             func(s string) string { return strings.Replace(s, "account/claudam", "claudam", 1) },
		"node with quotes": func(s string) string { return strings.Replace(s, "NODE=pve01", "NODE=pve01'x", 1) },
	} {
		if _, err := ParseConfig(strings.NewReader(mutate(good))); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestValidVersion(t *testing.T) {
	for _, v := range []string{"a51b81b", "0.5.0", "hostlab1", "v1.2.3+build"} {
		if err := ValidVersion(v); err != nil {
			t.Errorf("%s: %v", v, err)
		}
	}
	for _, v := range []string{"", "-x", "a b", "a/b", "a;b", "a'b", strings.Repeat("a", 65)} {
		if ValidVersion(v) == nil {
			t.Errorf("%q accepted", v)
		}
	}
}

// TestScriptVariables runs a script's text in sh: a value with quotes and
// shell syntax arrives unchanged and runs nothing.
func TestScriptVariables(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	v := `it's $(touch /tmp/x) "q" ; \ ` + "`id`"
	s := script{vars: [][2]string{{"v", v}}, body: `printf '%s' "$v"`}
	out, err := exec.Command("sh", "-c", s.text()).Output()
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != v {
		t.Fatalf("got %q", out)
	}
}

func TestJudgeResolve(t *testing.T) {
	for _, c := range []struct {
		out string
		ok  bool
	}{
		{"A=203.0.113.121\n", true},
		{"A=203.0.113.121\nA=203.0.113.121\n", true},
		{"A=203.0.113.121\nAAAA=2001:db8::1\n", false},
		{"A=203.0.113.121\nA=198.51.100.1\n", false},
		{"A=198.18.0.7\n", false},
		{"AAAA=2001:db8::1\n", false},
		{"error=Name or service not known\n", false},
		{"", false},
	} {
		if ok, detail := judgeResolve(c.out, "203.0.113.121"); ok != c.ok {
			t.Errorf("%q: %v (%s)", c.out, ok, detail)
		}
	}
}

func TestBusyPorts(t *testing.T) {
	listen := "127.0.0.1:9443 203.0.113.121:9443 0.0.0.0:22 [::]:443 127.0.0.1:17080 *:8006"
	got := busyPorts(listen, "7080", "443")
	if len(got) != 1 || got[0] != "[::]:443" {
		t.Fatalf("got %q", got)
	}
}

func TestErrorLines(t *testing.T) {
	in := "psql:/var/lib/claudam/restore/db.sql:12: ERROR:  function hostlab() does not exist\nLINE 1: SELECT 'a secret row'\n" +
		"psql: ERROR: " + strings.Repeat("x", 300)
	got := errorLines(in)
	if strings.Contains(got, "secret row") || !strings.HasPrefix(got, "ERROR:  function") {
		t.Fatalf("got %q", got)
	}
	if l := strings.Split(got, "\n")[1]; len(l) > 170 {
		t.Errorf("not cut: %d", len(l))
	}
	if errorLines("COPY 12\nsomething") == "something" {
		t.Error("non-error lines kept")
	}
}

func keyFiles(t *testing.T) (string, []keyFile) {
	t.Helper()
	dir := t.TempDir()
	if _, _, err := keys.Ensure(dir, time.Now()); err != nil {
		t.Fatal(err)
	}
	files, err := readKeyDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	return dir, files
}

func TestReadKeyDir(t *testing.T) {
	dir, files := keyFiles(t)
	if len(files) != len(keys.All) {
		t.Fatalf("%d files", len(files))
	}
	if tok, err := tokenOf(files); err != nil || len(tok) < 32 {
		t.Fatal("no token")
	}
	if err := os.Remove(filepath.Join(dir, keys.MasterKey)); err != nil {
		t.Fatal(err)
	}
	if _, err := readKeyDir(dir); err == nil || !strings.Contains(err.Error(), keys.MasterKey) {
		t.Fatalf("incomplete directory: %v", err)
	}
}

func TestTarKeys(t *testing.T) {
	_, files := keyFiles(t)
	b, err := tarKeys(files)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(bytes.NewReader(b))
	seen := map[string]int64{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(h.Name, "./") || strings.Contains(h.Name, "..") {
			t.Errorf("name %q", h.Name)
		}
		if h.Typeflag == tar.TypeDir && h.Mode != 0o700 {
			t.Errorf("%s: mode %o", h.Name, h.Mode)
		}
		seen[h.Name] = h.Mode
	}
	for _, f := range files {
		if m, ok := seen["./"+f.name]; !ok || m != int64(f.mode) {
			t.Errorf("%s: %o, %v", f.name, m, ok)
		}
	}
	if _, ok := seen["./ssh/"]; !ok {
		t.Error("no ssh/ directory")
	}
}

func TestChangedKeys(t *testing.T) {
	_, files := keyFiles(t)
	want := listing(files)
	if same, changed := changedKeys(want, want); !same || len(changed) != 0 {
		t.Fatalf("identical: %v %q", same, changed)
	}
	// claudam-control changed instance.json (a takeover) and admin.token
	// (rotate-admin-token) on the host: the same directory.
	host := make([]keyFile, len(files))
	copy(host, files)
	for i, f := range host {
		switch f.name {
		case keys.InstanceFile, keys.AdminToken:
			host[i].data = append(bytes.Clone(f.data), 'x')
		}
	}
	same, changed := changedKeys(listing(host), want)
	if !same || strings.Join(changed, " ") != "admin.token instance.json" {
		t.Fatalf("changed files: %v %q", same, changed)
	}
	// Another master key, or a missing CA: another directory.
	for _, name := range []string{keys.MasterKey, keys.AgentCACert} {
		other := make([]keyFile, 0, len(files))
		for _, f := range files {
			if f.name == name && name == keys.AgentCACert {
				continue
			}
			if f.name == name {
				f.data = append(bytes.Clone(f.data), 'x')
			}
			other = append(other, f)
		}
		if same, _ := changedKeys(listing(other), want); same {
			t.Errorf("%s differs: taken for the same directory", name)
		}
	}
	if same, _ := changedKeys("", want); same {
		t.Error("an empty listing is the same directory")
	}
}

func TestAgentChain(t *testing.T) {
	now := time.Now()
	ca, err := pki.NewCA("agents", time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	other, err := pki.NewCA("other", time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := pki.IssueLeaf(ca, keys.AgentLeafSpec("pve01", "203.0.113.121"), now)
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := pki.IssueLeaf(other, keys.AgentLeafSpec("pve01", "203.0.113.121"), now)
	if err != nil {
		t.Fatal(err)
	}
	out := "== 127.0.0.1\n" + string(leaf.CertPEM) + "== 203.0.113.121\n" + string(foreign.CertPEM) + "== 192.0.2.1\n"
	chains := splitChains(out)
	if len(chains) != 3 || len(chains["127.0.0.1"]) != 1 || len(chains["192.0.2.1"]) != 0 {
		t.Fatalf("chains: %v", chains)
	}
	pool, err := pkiPool(ca.CertPEM)
	if err != nil {
		t.Fatal(err)
	}
	if ok, d := judgeAgentChain(chains["127.0.0.1"], pool, nil); !ok {
		t.Errorf("own CA: %s", d)
	}
	if ok, _ := judgeAgentChain(chains["203.0.113.121"], pool, nil); ok {
		t.Error("another CA passed")
	}
	if ok, _ := judgeAgentChain(nil, pool, nil); ok {
		t.Error("no certificate passed")
	}
	if ok, _ := judgeAgentChain(chains["203.0.113.121"], nil, errors.New("no ca-agents.crt")); !ok {
		t.Error("without a local CA a certificate shown passes (and says it was not checked)")
	}
}

// TestDialSSHPinsHostKey: an SSH server with another host key than the
// pinned one is refused before authentication.
func TestDialSSHPinsHostKey(t *testing.T) {
	_, hostPriv, _ := ed25519.GenerateKey(rand.Reader)
	hostSigner, err := ssh.NewSignerFromKey(hostPriv)
	if err != nil {
		t.Fatal(err)
	}
	_, clientPriv, _ := ed25519.GenerateKey(rand.Reader)
	pemBlock, err := ssh.MarshalPrivateKey(clientPriv, "")
	if err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(t.TempDir(), "id_ed25519")
	var buf bytes.Buffer
	if err := writePEM(&buf, pemBlock); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	clientPub, _ := ssh.NewPublicKey(clientPriv.Public())

	var mu sync.Mutex
	authAttempts := 0
	cfg := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
		mu.Lock()
		authAttempts++
		mu.Unlock()
		if bytes.Equal(k.Marshal(), clientPub.Marshal()) {
			return &ssh.Permissions{}, nil
		}
		return nil, errors.New("no")
	}}
	cfg.AddHostKey(hostSigner)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				_, chans, reqs, err := ssh.NewServerConn(c, cfg)
				if err != nil {
					_ = c.Close()
					return
				}
				go ssh.DiscardRequests(reqs)
				for ch := range chans {
					_ = ch.Reject(ssh.Prohibited, "test")
				}
			}()
		}
	}()
	ctx := context.Background()
	wrong := "SHA256:" + strings.Repeat("A", 43)
	_, err = DialSSH(ctx, l.Addr().String(), keyFile, wrong)
	var hk *HostKeyError
	if !errors.As(err, &hk) || hk.Seen != ssh.FingerprintSHA256(hostSigner.PublicKey()) {
		t.Fatalf("wrong host key: %v", err)
	}
	mu.Lock()
	if authAttempts != 0 {
		t.Error("the client authenticated to a host it did not trust")
	}
	mu.Unlock()
	r, err := DialSSH(ctx, l.Addr().String(), keyFile, ssh.FingerprintSHA256(hostSigner.PublicKey()))
	if err != nil {
		t.Fatalf("pinned host key: %v", err)
	}
	_ = r.Close()
}

// fakeRemote answers the deployer's scripts by what they contain.
type fakeRemote struct {
	mu      sync.Mutex
	scripts []string
	stdins  [][]byte
	answer  func(script string, stdin []byte) (string, int)
}

func (f *fakeRemote) Run(_ context.Context, script string, stdin io.Reader, stdout, _ io.Writer) error {
	if strings.Contains(script, "flock -n /run/claudam-deploy.lock") {
		fmt.Fprintln(stdout, "locked")
		if stdin != nil {
			_, _ = io.Copy(io.Discard, stdin)
		}
		return nil
	}
	var in []byte
	if stdin != nil {
		in, _ = io.ReadAll(stdin)
	}
	f.mu.Lock()
	f.scripts = append(f.scripts, script)
	f.stdins = append(f.stdins, in)
	f.mu.Unlock()
	out, code := f.answer(script, in)
	_, _ = io.WriteString(stdout, out)
	if code != 0 {
		return &ExitError{Code: code}
	}
	return nil
}

func (f *fakeRemote) DialContext(context.Context, string, string) (net.Conn, error) {
	return nil, errors.New("no forward in this test")
}

func (f *fakeRemote) Close() error { return nil }

const factsOut = "node=pve01\ncodename=trixie\narch=amd64\nopt=absent\ncurrent=\npg=\npgdata=\nlisten=0.0.0.0:22 \navail=99999999999\nntp=yes\n"

func newFake(t *testing.T, answer func(string, []byte) (string, int)) (*Deployer, *fakeRemote, *bytes.Buffer) {
	t.Helper()
	f := &fakeRemote{answer: func(s string, in []byte) (string, int) {
		if strings.Contains(s, `echo "node=$(hostname)"`) {
			return factsOut, 0
		}
		return answer(s, in)
	}}
	var out bytes.Buffer
	d := &Deployer{Cfg: Config{Host: "203.0.113.121", SSHPort: 22, Node: "pve01", Domain: "claudam.example", AdminDomain: "claudam.example",
		Repo: "account/claudam", Keys: t.TempDir()}, Remote: f, Out: &out}
	return d, f, &out
}

func TestBeginChecksNode(t *testing.T) {
	d, _, _ := newFake(t, func(string, []byte) (string, int) { return "", 0 })
	d.Cfg.Node = "pve02"
	err := d.Begin(context.Background())
	d.End()
	if err == nil || !strings.Contains(err.Error(), "wrong machine?") {
		t.Fatalf("got %v", err)
	}
}

func TestUpgradeNeedsInstall(t *testing.T) {
	d, f, _ := newFake(t, func(string, []byte) (string, int) { return "", 0 })
	if err := d.Begin(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer d.End()
	if err := d.Upgrade(context.Background(), "a51b81b"); err == nil || !strings.Contains(err.Error(), "nothing is installed") {
		t.Fatalf("got %v", err)
	}
	if len(f.scripts) != 1 {
		t.Errorf("%d scripts ran after the facts", len(f.scripts)-1)
	}
}

// TestImportDB: the dump goes on standard input only, never into the
// script or the output; a database of another controller is not imported
// over; this controller's is not imported twice.
func TestImportDB(t *testing.T) {
	dump := []byte("-- dump\nINSERT INTO secrets VALUES ('a-secret-row');\n")
	o := &backup.Opened{Manifest: backup.Manifest{ControllerID: "ctl-1", DBSHA256: "abc123"}, DB: dump}
	for _, c := range []struct {
		state   string
		wantErr string
		imports bool
	}{
		{"empty", "", true},
		{"instance ctl-1", "", false},
		{"instance ctl-2", "not this backup's", false},
		{"other", "not this backup's", false},
	} {
		d, f, out := newFake(t, func(s string, _ []byte) (string, int) {
			if strings.Contains(s, "pg_tables WHERE schemaname") {
				return c.state + "\n", 0
			}
			return "+ imported\n", 0
		})
		err := d.importDB(context.Background(), 7, 9, o)
		if c.wantErr == "" && err != nil || c.wantErr != "" && (err == nil || !strings.Contains(err.Error(), c.wantErr)) {
			t.Errorf("%s: %v", c.state, err)
		}
		imported := false
		for i, s := range f.scripts {
			if strings.Contains(s, "--single-transaction") {
				imported = true
				if !bytes.Equal(f.stdins[i], dump) || !strings.Contains(s, "sum='abc123'") {
					t.Errorf("%s: the import did not get the dump on standard input", c.state)
				}
			}
			if strings.Contains(s, "a-secret-row") {
				t.Errorf("%s: the dump is in a script", c.state)
			}
		}
		if imported != c.imports {
			t.Errorf("%s: imported %v", c.state, imported)
		}
		if strings.Contains(out.String(), "a-secret-row") {
			t.Errorf("%s: the dump is in the output", c.state)
		}
	}
}

// TestPlaceKeysStdinOnly: the key directory reaches the host only as the
// standard input of scriptKeysPut; no script and no output carries a key.
func TestPlaceKeysStdinOnly(t *testing.T) {
	dir, files := keyFiles(t)
	want := listing(files)
	d, f, out := newFake(t, func(s string, in []byte) (string, int) {
		switch {
		case strings.Contains(s, "find \"$k\" ! -user claudam-control"):
			return "absent\n", 0
		case strings.Contains(s, "tar -x -C \"$n\""):
			if len(in) == 0 {
				return "", 1
			}
			return want + "\n", 0
		}
		return "+ /var/lib/claudam/keys\n", 0
	})
	changed, err := d.placeKeys(context.Background(), 6, 7, files)
	if err != nil || changed != nil {
		t.Fatal(err, changed)
	}
	for _, name := range []string{keys.MasterKey, keys.SSHKey, keys.AdminToken, keys.ClientKey} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		secret := strings.TrimSpace(string(b))
		if lines := strings.Split(secret, "\n"); len(lines) > 2 {
			secret = lines[1]
		}
		for _, s := range f.scripts {
			if strings.Contains(s, secret) {
				t.Errorf("%s in a script", name)
			}
		}
		if strings.Contains(out.String(), secret) {
			t.Errorf("%s in the output", name)
		}
	}
}

func TestReadOnly(t *testing.T) {
	for raw, want := range map[string]string{`null`: "", `"restored from a backup"`: "restored from a backup", `true`: "read-only", `false`: ""} {
		if got := (controller{ReadOnly: []byte(raw)}).readOnly(); got != want {
			t.Errorf("%s: %q", raw, got)
		}
	}
}

func TestUnitStatus(t *testing.T) {
	for _, c := range []struct {
		u    unitStatus
		base int
		gave bool
	}{
		{unitStatus{active: "active", sub: "running"}, 0, false},
		{unitStatus{active: "activating", sub: "start"}, 0, false},
		{unitStatus{active: "activating", sub: "auto-restart"}, 0, true},
		{unitStatus{active: "active", sub: "running", restarts: 1}, 0, true},
		{unitStatus{active: "failed", sub: "failed"}, 0, true},
		// A rerun finds the service running with restarts from before.
		{unitStatus{active: "active", sub: "running", restarts: 3}, 3, false},
		{unitStatus{active: "active", sub: "running", restarts: 4}, 3, true},
		// The count was not read: restarts alone say nothing.
		{unitStatus{active: "active", sub: "running", restarts: 2}, -1, false},
		{unitStatus{active: "failed", sub: "failed", restarts: 2}, -1, true},
	} {
		if c.u.gaveUp(c.base) != c.gave {
			t.Errorf("%v (base %d): %v", c.u, c.base, !c.gave)
		}
	}
	u := unitStatus{lastError: "open database: database schema version 14 is newer than this program (13)"}
	if !u.schemaNewer() {
		t.Error("schema refusal not seen")
	}
}

func pkiPool(caPEM []byte) (*x509.CertPool, error) {
	p := x509.NewCertPool()
	if !p.AppendCertsFromPEM(caPEM) {
		return nil, errors.New("no certificate")
	}
	return p, nil
}

func writePEM(w io.Writer, b *pem.Block) error { return pem.Encode(w, b) }

// TestListingMatchesHost: the host's listing of a key directory (the tail
// of scriptKeysPut, run here with GNU find) equals listing() of the same
// files.
func TestListingMatchesHost(t *testing.T) {
	find := ""
	for _, f := range []string{"find", "gfind"} {
		if out, err := exec.Command(f, "--version").Output(); err == nil && strings.Contains(string(out), "GNU") {
			find = f
		}
	}
	if find == "" {
		t.Skip("no GNU find here (the host has it)")
	}
	dir, files := keyFiles(t)
	_, tail, ok := strings.Cut(scriptKeysPut, `cd "$n"`+"\n")
	if !ok {
		t.Fatal("scriptKeysPut changed shape")
	}
	tail = strings.ReplaceAll(tail, "find ", find+" ")
	cmd := exec.Command("sh", "-c", "export LC_ALL=C; cd \"$1\" && "+tail, "sh", dir)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.TrimSpace(string(out)), listing(files); got != want {
		t.Fatalf("host:\n%s\nlocal:\n%s", got, want)
	}
}
