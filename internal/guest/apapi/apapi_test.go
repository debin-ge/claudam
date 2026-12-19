package apapi

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"claudam/internal/core"
	"claudam/internal/resources/fixture"
)

var update = flag.Bool("update", false, "rewrite the golden digests under testdata/ (only when a digest change is intended and migrated)")

// testKey is an OpenSSH ed25519 private key made for this run only; test
// data never holds a private key (CLAUDE.md).
func testKey(t *testing.T) (string, ssh.PublicKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	blk, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	sp, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(blk)), sp
}

func authorized(t *testing.T) string {
	_, pub := testKey(t)
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(pub)))
}

func goldenApply() ApplyInput {
	return ApplyInput{Schema: Schema,
		Net:    Net{MAC: "BC:24:11:AA:BB:03", Address: "10.221.1.2/24", Gateway: "10.221.1.1"},
		Listen: Listen{Ports: "20001:20240"},
		Relay:  Relay{Subnet: "10.200.1.0/24", Port: 2222}}
}

// goldenAccount has no private keys: they take no part in the digest, and
// test data never holds one.
func goldenAccount() AccountPutInput {
	return AccountPutInput{Schema: Schema, Tenant: "aB3xQ9",
		AuthorizedKeys: []string{fixture.FixtureTenantLogin},
		Relay:          RelayAddr{Address: "10.200.1.17", Port: 2222},
		WorkHostKey:    fixture.FixtureWorkHostKey,
		Port:           20007,
		PlatformKey:    PrivateKey{SecretVersion: 1},
		HostKey:        PrivateKey{SecretVersion: 2}}
}

// golden checks a fixed input against its stored digest (CLAUDE.md: the
// agent stores these digests, so they must not change between versions).
func golden[T any](t *testing.T, path string, in T, digest func(T) (string, error)) string {
	t.Helper()
	d, err := digest(in)
	if err != nil {
		t.Fatal(err)
	}
	type file struct {
		Input  T      `json:"input"`
		Digest string `json:"digest"`
	}
	if *update {
		b, _ := json.MarshalIndent(file{in, d}, "", "  ")
		if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var g file
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	if got, _ := digest(g.Input); got != g.Digest || d != g.Digest {
		t.Fatalf("%s: digest changed: stored %s, now %s / %s", path, g.Digest, got, d)
	}
	return d
}

func TestConfigDigestGolden(t *testing.T) {
	in := goldenApply()
	d := golden(t, "testdata/config-digest.json", in, ConfigDigest)
	in.ConfigDigest = "sha256:anything"
	if got, _ := ConfigDigest(in); got != d {
		t.Fatal("configDigest took part in its own digest")
	}
	in.Listen.Ports = "20101:20340"
	if got, _ := ConfigDigest(in); got == d {
		t.Fatal("listen.ports does not take part")
	}
}

func TestAccountDigestGolden(t *testing.T) {
	in := goldenAccount()
	d := golden(t, "testdata/account-digest.json", in, AccountDigest)

	// The private keys and accountDigest take no part.
	withKeys := in
	withKeys.PlatformKey.PrivateKey, _ = testKey(t)
	withKeys.HostKey.PrivateKey, _ = testKey(t)
	withKeys.AccountDigest = "sha256:anything"
	if got, _ := AccountDigest(withKeys); got != d {
		t.Fatal("a private key or accountDigest changed the digest")
	}
	// Everything else does, the secret versions and the port included.
	for name, mut := range map[string]func(*AccountPutInput){
		"platformKey.secretVersion": func(a *AccountPutInput) { a.PlatformKey.SecretVersion++ },
		"hostKey.secretVersion":     func(a *AccountPutInput) { a.HostKey.SecretVersion++ },
		"port":                      func(a *AccountPutInput) { a.Port++ },
		"relay.address":             func(a *AccountPutInput) { a.Relay.Address = "10.200.1.18" },
		"relay.port":                func(a *AccountPutInput) { a.Relay.Port = 2223 },
		"authorizedKeys":            func(a *AccountPutInput) { a.AuthorizedKeys = []string{authorized(t)} },
		"workHostKey":               func(a *AccountPutInput) { a.WorkHostKey = authorized(t) },
		"tenant":                    func(a *AccountPutInput) { a.Tenant = "Zk7mP2" },
	} {
		c := in
		c.AuthorizedKeys = append([]string(nil), in.AuthorizedKeys...)
		mut(&c)
		if got, _ := AccountDigest(c); got == d {
			t.Errorf("%s does not take part", name)
		}
	}
}

func validAccount(t *testing.T) AccountPutInput {
	in := goldenAccount()
	in.PlatformKey.PrivateKey, _ = testKey(t)
	in.HostKey.PrivateKey, _ = testKey(t)
	in.AccountDigest, _ = AccountDigest(in)
	return in
}

func TestValidateApply(t *testing.T) {
	ok := goldenApply()
	ok.ConfigDigest, _ = ConfigDigest(ok)
	if err := ValidateApply(&ok); err != nil {
		t.Fatal(err)
	}
	for field, mut := range map[string]func(*ApplyInput){
		"schema":        func(a *ApplyInput) { a.Schema = 2 },
		"configDigest":  func(a *ApplyInput) { a.ConfigDigest = "sha256:x" },
		"net.mac":       func(a *ApplyInput) { a.Net.MAC = "BC:24:11:AA:BB" },
		"net.address":   func(a *ApplyInput) { a.Net.Address = "10.221.1.2" },
		"net.gateway":   func(a *ApplyInput) { a.Net.Gateway = "10.221.2.1" },
		"listen.ports":  func(a *ApplyInput) { a.Listen.Ports = "20001:20239" },
		"relay.subnet":  func(a *ApplyInput) { a.Relay.Subnet = "10.200.1.5/24" },
		"relay.port":    func(a *ApplyInput) { a.Relay.Port = 0 },
		"listen.ports ": func(a *ApplyInput) { a.Listen.Ports = "2001:2240" }, // contains 2222
	} {
		c := ok
		mut(&c)
		err := ValidateApply(&c)
		var fe *FieldError
		if !errors.As(err, &fe) || fe.Field != strings.TrimSpace(field) {
			t.Errorf("%s: got %v", field, err)
		}
	}
}

func TestValidateAccountPut(t *testing.T) {
	ok := validAccount(t)
	if err := ValidateAccountPut(&ok); err != nil {
		t.Fatal(err)
	}
	rsa := "ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAAAgQC7"
	for field, mut := range map[string]func(*AccountPutInput){
		"schema":                    func(a *AccountPutInput) { a.Schema = 0 },
		"tenant":                    func(a *AccountPutInput) { a.Tenant = "root" },
		"accountDigest":             func(a *AccountPutInput) { a.AccountDigest = "" },
		"authorizedKeys":            func(a *AccountPutInput) { a.AuthorizedKeys = nil },
		"authorizedKeys[0]":         func(a *AccountPutInput) { a.AuthorizedKeys = []string{rsa} },
		"relay.address":             func(a *AccountPutInput) { a.Relay.Address = "10.200.1.17:2222" },
		"relay.port":                func(a *AccountPutInput) { a.Relay.Port = 70000 },
		"workHostKey":               func(a *AccountPutInput) { a.WorkHostKey = "" },
		"port":                      func(a *AccountPutInput) { a.Port = 2222 },
		"platformKey.privateKey":    func(a *AccountPutInput) { a.PlatformKey.PrivateKey = "-----BEGIN" },
		"hostKey.secretVersion":     func(a *AccountPutInput) { a.HostKey.SecretVersion = 0 },
		"hostKey.privateKey":        func(a *AccountPutInput) { a.HostKey.PrivateKey = a.PlatformKey.PrivateKey },
		"platformKey.secretVersion": func(a *AccountPutInput) { a.PlatformKey.SecretVersion = -1 },
	} {
		c := ok
		mut(&c)
		err := ValidateAccountPut(&c)
		var fe *FieldError
		if !errors.As(err, &fe) || fe.Field != field {
			t.Errorf("%s: got %v", field, err)
			continue
		}
		// No error ever quotes a key.
		for _, k := range []string{ok.PlatformKey.PrivateKey, ok.HostKey.PrivateKey, "BEGIN"} {
			if strings.Contains(err.Error(), k) {
				t.Errorf("%s: the error quotes a key", field)
			}
		}
	}
}

func TestValidateTenantInput(t *testing.T) {
	if err := ValidateTenantInput(&TenantInput{Schema: 1, Tenant: "aB3xQ9"}); err != nil {
		t.Fatal(err)
	}
	if err := ValidateTenantInput(&TenantInput{Schema: 1, Tenant: "../etc"}); err == nil {
		t.Fatal("a path got through as a tenant id")
	}
	if err := ValidateTenantInput(&TenantInput{Schema: 2, Tenant: "aB3xQ9"}); err == nil {
		t.Fatal("schema 2 got through")
	}
}

func TestValidateRestartInput(t *testing.T) {
	ok := []RestartInput{{Schema: 1, Tenants: []string{}}, {Schema: 1, Tenants: []string{"Hq4wR7", "Zk7mP2"}}}
	for _, in := range ok {
		if err := ValidateRestartInput(&in); err != nil {
			t.Fatalf("%v: %v", in, err)
		}
	}
	// 240 distinct valid ids pass; one more is refused for the count alone.
	many := make([]string, 0, 241)
	for i := range 241 {
		many = append(many, fmt.Sprintf("aB3x%c%c", core.IDAlphabet[i/len(core.IDAlphabet)], core.IDAlphabet[i%len(core.IDAlphabet)]))
	}
	full := RestartInput{Schema: 1, Tenants: many[:240]}
	if err := ValidateRestartInput(&full); err != nil {
		t.Fatalf("240 groups: %v", err)
	}
	bad := []RestartInput{{Schema: 2, Tenants: []string{}}, {Schema: 1}, {Schema: 1, Tenants: []string{"../etc"}},
		{Schema: 1, Tenants: []string{"Zk7mP2", "Zk7mP2"}}, {Schema: 1, Tenants: many}}
	for _, in := range bad {
		if err := ValidateRestartInput(&in); err == nil {
			t.Fatalf("accepted: schema %d, %d tenants", in.Schema, len(in.Tenants))
		}
	}
}

func TestPrivateKeyNotPrinted(t *testing.T) {
	in := validAccount(t)
	for _, s := range []string{fmt.Sprint(in), fmt.Sprintf("%v", in), fmt.Sprintf("%+v", in), fmt.Sprintf("%#v", in)} {
		if strings.Contains(s, "PRIVATE KEY") {
			t.Fatalf("a private key is printed: %.80s", s)
		}
	}
}

func TestMarshalInputASCII(t *testing.T) {
	in := validAccount(t)
	b, err := MarshalInput(in)
	if err != nil {
		t.Fatal(err)
	}
	var back AccountPutInput
	if err := json.Unmarshal(b, &back); err != nil || back.HostKey.PrivateKey != in.HostKey.PrivateKey {
		t.Fatalf("round trip: %v", err)
	}
	in.WorkHostKey = "ssh-ed25519 é"
	if _, err := MarshalInput(in); err == nil {
		t.Fatal("non-ASCII input was not refused")
	}
}

func TestHostKeyFingerprint(t *testing.T) {
	pemKey, pub := testKey(t)
	fp, err := HostKeyFingerprint(pemKey)
	if err != nil || fp != ssh.FingerprintSHA256(pub) {
		t.Fatalf("%s %v", fp, err)
	}
	broken := strings.Replace(pemKey, "b3BlbnNzaC1rZXktdjE", "b3BlbnNzaC1rZXktdjF", 1)
	_, err = HostKeyFingerprint(broken)
	if err == nil || strings.Contains(err.Error(), "b3Blb") {
		t.Fatalf("broken key: %v", err)
	}
}

func TestParsePorts(t *testing.T) {
	if b, err := ParsePorts("20001:20240"); err != nil || b != 20000 {
		t.Fatalf("%d %v", b, err)
	}
	for _, s := range []string{"20001-20240", "20001:20241", "020001:20240", "1:240", "32528:32767", "32529:32768", ""} {
		if _, err := ParsePorts(s); err == nil && s != "32528:32767" {
			t.Errorf("%q accepted", s)
		} else if err != nil && s == "32528:32767" {
			t.Errorf("%q refused: %v", s, err)
		}
	}
}

func TestBuilders(t *testing.T) {
	in, err := NewApplyInput(1, "BC:24:11:AA:BB:03", core.AccessBasePortDefault)
	if err != nil {
		t.Fatal(err)
	}
	g := goldenApply()
	g.ConfigDigest = in.ConfigDigest
	if in != g {
		t.Fatalf("NewApplyInput: %+v", in)
	}
	if d, _ := ConfigDigest(goldenApply()); d != in.ConfigDigest {
		t.Fatal("NewApplyInput's digest differs from ConfigDigest")
	}

	tenant := fixture.TenantSpec()
	acc := fixture.AccessAccount()
	plat, _ := testKey(t)
	host, _ := testKey(t)
	put, err := NewAccountPut(core.AccessBasePortDefault, acc, &tenant, plat, host)
	if err != nil {
		t.Fatal(err)
	}
	if put.Port != core.AccessPort(core.AccessBasePortDefault, tenant.Slot) {
		t.Fatalf("port %d", put.Port)
	}
	if put.Relay.Address+"/24" != tenant.Gateway.EgressAddress || put.Relay.Port != tenant.Gateway.Relay.Port {
		t.Fatalf("relay %+v", put.Relay)
	}
	if put.PlatformKey.SecretVersion != acc.PlatformKey.Version || put.HostKey.SecretVersion != acc.HostKey.Version {
		t.Fatal("secret versions not carried")
	}
	if d, _ := AccountDigest(put); d != put.AccountDigest {
		t.Fatal("NewAccountPut's digest differs from AccountDigest")
	}
	// The agent compares digests before it reads the keys.
	if d, err := AccountDigestFor(core.AccessBasePortDefault, acc, &tenant); err != nil || d != put.AccountDigest {
		t.Fatalf("AccountDigestFor %s %v, want %s", d, err, put.AccountDigest)
	}
	if d, _ := AccountDigestFor(core.AccessBasePortDefault+1, acc, &tenant); d == put.AccountDigest {
		t.Fatal("the port is not in the digest")
	}
	if _, err := NewAccountPut(core.AccessBasePortDefault, acc, nil, plat, host); err == nil {
		t.Fatal("an account without a Tenant declaration was built")
	}
	if _, err := NewAccountPut(core.AccessBasePortDefault, acc, &tenant, plat, plat); err == nil {
		t.Fatal("the same key as platform and host key was accepted")
	}
}
