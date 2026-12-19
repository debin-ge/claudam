package resources_test

import (
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/pem"
	"slices"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"claudam/internal/core"
	"claudam/internal/resources"
	"claudam/internal/resources/fixture"
)

func parseAP(t *testing.T, s resources.AccessPointSpec) error {
	t.Helper()
	_, err := resources.ParseEnvelope(fixture.EnvelopeBytes(fixture.Envelope(resources.KindAccessPoint, fixture.AccessPointName, 1, s)))
	return err
}

func detail(err error, key string) any {
	if e, ok := resources.AsError(err); ok {
		return e.Details[key]
	}
	return nil
}

func TestAccessPointFixturesParse(t *testing.T) {
	if err := parseAP(t, fixture.AccessPointSpec()); err != nil {
		t.Fatal(err)
	}
	if _, err := resources.ParseEnvelope(fixture.EnvelopeBytes(
		fixture.Envelope(resources.KindTemplate, fixture.AccessTemplateName, 1, fixture.AccessTemplateSpec()))); err != nil {
		t.Fatal(err)
	}
	// An access point without accounts is the first version the control
	// plane sends (03 §4.8).
	s := fixture.AccessPointSpec()
	s.Accounts = []resources.AccessAccount{}
	if err := parseAP(t, s); err != nil {
		t.Fatal(err)
	}
}

func TestAccessPointValidation(t *testing.T) {
	other := fixture.AccessAccount()
	other.Tenant = "Zz9yX8"
	other.PlatformKey.Name, other.HostKey.Name = "platkey-Zz9yX8", "aphost-Zz9yX8"
	cases := []struct {
		name  string
		f     func(s *resources.AccessPointSpec)
		code  string
		field string
	}{
		{"state", func(s *resources.AccessPointSpec) { s.State = "Gone" }, resources.CodeSchemaInvalidValue, "spec.state"},
		{"vmid not platform", func(s *resources.AccessPointSpec) { s.VMID = 12007 }, resources.CodeSchemaInvalidValue, "spec.vmid"},
		{"vmid host 0", func(s *resources.AccessPointSpec) { s.VMID = 100 }, resources.CodeSchemaInvalidValue, "spec.vmid"},
		{"incarnation", func(s *resources.AccessPointSpec) { s.Incarnation = 0 }, resources.CodeSchemaInvalidValue, "spec.incarnation"},
		{"template gw", func(s *resources.AccessPointSpec) { s.Template = "gw-2026.12.1" }, resources.CodeSchemaInvalidValue, "spec.template"},
		{"storage", func(s *resources.AccessPointSpec) { s.Storage = "data2" }, resources.CodeSchemaInvalidValue, "spec.storage"},
		{"sizes", func(s *resources.AccessPointSpec) { s.Sizes.Cores = 0 }, resources.CodeSchemaInvalidValue, "spec.sizes.cores"},
		{"address other host", func(s *resources.AccessPointSpec) { s.Address = "10.221.2.2/24" }, resources.CodeSchemaInvalidValue, "spec.address"},
		{"address prefix", func(s *resources.AccessPointSpec) { s.Address = "10.221.1.2/32" }, resources.CodeSchemaInvalidValue, "spec.address"},
		{"base port low", func(s *resources.AccessPointSpec) { s.Exposure.BasePort = 1000 }, resources.CodeInvariantViolation, "spec.exposure.basePort"},
		{"base port high", func(s *resources.AccessPointSpec) { s.Exposure.BasePort = 32600 }, resources.CodeInvariantViolation, "spec.exposure.basePort"},
		{"base port over 8006", func(s *resources.AccessPointSpec) { s.Exposure.BasePort = 7900 }, resources.CodeInvariantViolation, "spec.exposure.basePort"},
		{"base port over 2222", func(s *resources.AccessPointSpec) { s.Exposure.BasePort = 2100 }, resources.CodeInvariantViolation, "spec.exposure.basePort"},
		{"tenant id", func(s *resources.AccessPointSpec) { s.Accounts[0].Tenant = "aB3xQ0" }, resources.CodeSchemaInvalidValue, "spec.accounts[0].tenant"},
		{"unsorted", func(s *resources.AccessPointSpec) { s.Accounts = []resources.AccessAccount{fixture.AccessAccount(), other} }, resources.CodeSchemaInvalidValue, "spec.accounts"},
		{"two accounts one group", func(s *resources.AccessPointSpec) { s.Accounts = append(s.Accounts, fixture.AccessAccount()) }, resources.CodeInvariantViolation, "spec.accounts[1].tenant"},
		{"work incarnation", func(s *resources.AccessPointSpec) { s.Accounts[0].WorkIncarnation = 0 }, resources.CodeSchemaInvalidValue, "spec.accounts[0].workIncarnation"},
		{"work host key comment", func(s *resources.AccessPointSpec) { s.Accounts[0].WorkHostKey += " root@work" }, resources.CodeSchemaInvalidValue, "spec.accounts[0].workHostKey"},
		{"work host key ecdsa", func(s *resources.AccessPointSpec) { s.Accounts[0].WorkHostKey = ecdsaLine(t, elliptic.P256()) }, resources.CodeSchemaInvalidValue, "spec.accounts[0].workHostKey"},
		{"no authorized key", func(s *resources.AccessPointSpec) { s.Accounts[0].AuthorizedKeys = []string{} }, resources.CodeSchemaInvalidValue, "spec.accounts[0].authorizedKeys"},
		{"two authorized keys", func(s *resources.AccessPointSpec) {
			s.Accounts[0].AuthorizedKeys = []string{fixture.FixtureTenantLogin, fixture.FixtureWorkHostKey}
		}, resources.CodeSchemaInvalidValue, "spec.accounts[0].authorizedKeys"},
		{"authorized key options", func(s *resources.AccessPointSpec) {
			s.Accounts[0].AuthorizedKeys = []string{`command="sh" ` + fixture.FixtureTenantLogin}
		}, resources.CodeSchemaInvalidValue, "spec.accounts[0].authorizedKeys[0]"},
		{"platform key of another group", func(s *resources.AccessPointSpec) { s.Accounts[0].PlatformKey.Name = "platkey-Zz9yX8" }, resources.CodeInvariantViolation, "spec.accounts[0].platformKey"},
		{"host key of another group", func(s *resources.AccessPointSpec) { s.Accounts[0].HostKey.Name = "aphost-Zz9yX8" }, resources.CodeInvariantViolation, "spec.accounts[0].hostKey"},
		{"host key wrong kind", func(s *resources.AccessPointSpec) { s.Accounts[0].HostKey.Name = "platkey-aB3xQ9" }, resources.CodeInvariantViolation, "spec.accounts[0].hostKey"},
		{"platform key version", func(s *resources.AccessPointSpec) { s.Accounts[0].PlatformKey.Version = 0 }, resources.CodeSchemaInvalidValue, "spec.accounts[0].platformKey.version"},
		{"too many accounts", func(s *resources.AccessPointSpec) {
			s.Accounts = nil
			for i := 0; i <= core.MaxSlot; i++ {
				a := fixture.AccessAccount()
				a.Tenant = "aB3x" + string(core.IDAlphabet[i/56]) + string(core.IDAlphabet[i%56])
				a.PlatformKey.Name, a.HostKey.Name = core.PlatformKeySecretName(a.Tenant), core.AccessHostKeySecretName(a.Tenant)
				s.Accounts = append(s.Accounts, a)
			}
			slices.SortFunc(s.Accounts, func(a, b resources.AccessAccount) int { return strings.Compare(a.Tenant, b.Tenant) })
		}, resources.CodeSchemaInvalidValue, "spec.accounts"},
	}
	for _, c := range cases {
		s := fixture.AccessPointSpec()
		c.f(&s)
		err := parseAP(t, s)
		if resources.CodeOf(err) != c.code || detail(err, "field") != c.field {
			t.Errorf("%s: got %v (field %v), want %s at %s", c.name, err, detail(err, "field"), c.code, c.field)
		}
		if c.code == resources.CodeInvariantViolation && detail(err, "invariant") != 14 {
			t.Errorf("%s: invariant %v, want 14", c.name, detail(err, "invariant"))
		}
	}
	// Two accounts of two groups in byte order ("Z" < "a") are fine.
	s := fixture.AccessPointSpec()
	s.Accounts = []resources.AccessAccount{other, fixture.AccessAccount()}
	if err := parseAP(t, s); err != nil {
		t.Fatal(err)
	}
}

func TestAccessPointNames(t *testing.T) {
	for _, c := range []struct {
		kind, name string
		ok         bool
	}{
		{resources.KindAccessPoint, "ap-1", true},
		{resources.KindAccessPoint, "ap-0", false},
		{resources.KindAccessPoint, "ap-2026.12.1", false},
		{resources.KindAccessPoint, "pve01", false},
		{resources.KindTemplate, "ap-2026.12.1", true},
		{resources.KindTemplate, "ap-1", false},
	} {
		if err := resources.ValidateName(c.kind, c.name); (err == nil) != c.ok {
			t.Errorf("%s %s: %v", c.kind, c.name, err)
		}
	}
}

func TestAccessTemplateRole(t *testing.T) {
	ok := func(name string, s resources.TemplateSpec) error {
		_, err := resources.ParseEnvelope(fixture.EnvelopeBytes(fixture.Envelope(resources.KindTemplate, name, 1, s)))
		return err
	}
	if err := ok("work-2026.12.1", fixture.AccessTemplateSpec()); detail(err, "field") != "spec.role" {
		t.Fatalf("Access role under a work- name: %v", err)
	}
	if err := ok("ap-2026.12.1", fixture.WorkTemplateSpec()); detail(err, "field") != "spec.role" {
		t.Fatalf("Work role under an ap- name: %v", err)
	}
	s := fixture.AccessTemplateSpec()
	s.Recipe.SingBox = fixture.GatewayTemplateSpec().Recipe.SingBox
	if err := ok("ap-2026.12.1", s); detail(err, "field") != "spec.recipe.singBox" {
		t.Fatalf("singBox on an access template: %v", err)
	}
}

// ---------- public key lines ----------

func wire(parts ...[]byte) []byte {
	var b []byte
	for _, p := range parts {
		b = binary.BigEndian.AppendUint32(b, uint32(len(p)))
		b = append(b, p...)
	}
	return b
}

func line(typ string, blob []byte) string {
	return typ + " " + base64.StdEncoding.EncodeToString(blob)
}

func ecdsaLine(t *testing.T, c elliptic.Curve) string {
	t.Helper()
	k, err := ecdsa.GenerateKey(c, rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := ssh.NewPublicKey(&k.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSuffix(string(ssh.MarshalAuthorizedKey(pub)), "\n")
}

func p256Point(t *testing.T) []byte {
	t.Helper()
	k, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k.PublicKey().Bytes()
}

func TestCheckPublicKeyLine(t *testing.T) {
	edPub, _, _ := ed25519.GenerateKey(rand.Reader)
	sshEd, _ := ssh.NewPublicKey(edPub)
	ed := strings.TrimSuffix(string(ssh.MarshalAuthorizedKey(sshEd)), "\n")
	point := p256Point(t)
	skEd := line(resources.KeyTypeSKEd25519, wire([]byte(resources.KeyTypeSKEd25519), edPub, []byte("ssh:")))
	skEC := line(resources.KeyTypeSKECDSA, wire([]byte(resources.KeyTypeSKECDSA), []byte("nistp256"), point, []byte("ssh:")))
	for _, l := range []string{
		ed, fixture.FixtureTenantLogin, fixture.FixtureWorkHostKey,
		ecdsaLine(t, elliptic.P256()), ecdsaLine(t, elliptic.P384()), ecdsaLine(t, elliptic.P521()),
		skEd, skEC,
	} {
		if err := resources.CheckPublicKeyLine(l, resources.AuthorizedKeyTypes); err != nil {
			t.Errorf("%.40s…: %v", l, err)
		}
	}
	// Both sk forms are what x/crypto/ssh itself reads.
	for _, l := range []string{skEd, skEC} {
		if _, _, _, _, err := ssh.ParseAuthorizedKey([]byte(l)); err != nil {
			t.Errorf("x/crypto/ssh rejects %.40s…: %v", l, err)
		}
	}

	offCurve := append([]byte(nil), point...)
	offCurve[len(offCurve)-1] ^= 1
	compressed := append([]byte{0x02 | point[64]&1}, point[1:33]...)
	edBlob := wire([]byte("ssh-ed25519"), edPub)
	bad := map[string]string{
		"rsa":              "ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAAAgQC7",
		"dss":              line("ssh-dss", wire([]byte("ssh-dss"), make([]byte, 20))),
		"comment":          ed + " me@laptop",
		"options":          `no-pty ` + ed,
		"leading space":    " " + ed,
		"trailing space":   ed + " ",
		"tab":              strings.Replace(ed, " ", "\t", 1),
		"newline":          ed + "\n",
		"second line":      ed + "\n" + ed,
		"non-ascii":        ed + "é",
		"bad base64":       "ssh-ed25519 AAAA!!!!",
		"unpadded":         strings.TrimRight(line("ssh-ed25519", append(edBlob, 0)), "="),
		"type mismatch":    line("ssh-ed25519", wire([]byte("ecdsa-sha2-nistp256"), []byte("nistp256"), point)),
		"declared ecdsa":   line("ecdsa-sha2-nistp256", edBlob),
		"short ed25519":    line("ssh-ed25519", wire([]byte("ssh-ed25519"), edPub[:31])),
		"trailing byte":    line("ssh-ed25519", append(edBlob, 0)),
		"wrong curve name": line("ecdsa-sha2-nistp256", wire([]byte("ecdsa-sha2-nistp256"), []byte("nistp384"), point)),
		"off curve":        line("ecdsa-sha2-nistp256", wire([]byte("ecdsa-sha2-nistp256"), []byte("nistp256"), offCurve)),
		"compressed point": line("ecdsa-sha2-nistp256", wire([]byte("ecdsa-sha2-nistp256"), []byte("nistp256"), compressed)),
		"sk no app":        line(resources.KeyTypeSKEd25519, wire([]byte(resources.KeyTypeSKEd25519), edPub)),
		"sk empty app":     line(resources.KeyTypeSKEd25519, wire([]byte(resources.KeyTypeSKEd25519), edPub, nil)),
		"too long":         line(resources.KeyTypeSKEd25519, wire([]byte(resources.KeyTypeSKEd25519), edPub, []byte("ssh:"+strings.Repeat("x", 400)))),
		"empty":            "",
	}
	for name, l := range bad {
		if err := resources.CheckPublicKeyLine(l, resources.AuthorizedKeyTypes); err == nil {
			t.Errorf("%s accepted", name)
		} else if strings.Contains(err.Error(), "AAAA") {
			t.Errorf("%s: error quotes the key: %v", name, err)
		}
	}
	// Only the listed types count.
	if err := resources.CheckPublicKeyLine(ecdsaLine(t, elliptic.P256()), []string{resources.KeyTypeEd25519}); err == nil {
		t.Fatal("ecdsa accepted where only ed25519 is allowed")
	}
}

// ---------- SSHPrivateKey ----------

// newPrivateKeyPEM generates a key at test time: no private key is ever
// committed (CLAUDE.md, secrets).
func newPrivateKeyPEM(t *testing.T, key any, passphrase string) string {
	t.Helper()
	var b *pem.Block
	var err error
	if passphrase == "" {
		b, err = ssh.MarshalPrivateKey(key, "claudam test")
	} else {
		b, err = ssh.MarshalPrivateKeyWithPassphrase(key, "claudam test", []byte(passphrase))
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(b))
}

func TestCheckSSHPrivateKey(t *testing.T) {
	_, ed, _ := ed25519.GenerateKey(rand.Reader)
	good := newPrivateKeyPEM(t, ed, "")
	if err := resources.CheckSSHPrivateKey(good); err != nil {
		t.Fatal(err)
	}
	if err := resources.CheckSSHPrivateKey(strings.TrimSuffix(good, "\n")); err != nil {
		t.Fatalf("without final newline: %v", err)
	}
	ec, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	lines := strings.Split(strings.TrimSuffix(good, "\n"), "\n")
	bad := map[string]string{
		"encrypted": newPrivateKeyPEM(t, ed, "not-a-real-passphrase"),
		"ecdsa":     newPrivateKeyPEM(t, ec, ""),
		"pkcs8":     "-----BEGIN PRIVATE KEY-----\nMC4CAQAwBQYDK2VwBCIEIA==\n-----END PRIVATE KEY-----\n",
		"crlf":      strings.ReplaceAll(good, "\n", "\r\n"),
		"truncated": strings.Join(append(lines[:len(lines)-2], lines[len(lines)-1]), "\n"),
		"no footer": strings.Join(lines[:len(lines)-1], "\n"),
		"empty":     "",
		"too big":   good + strings.Repeat("A", resources.SecretMaxBytes),
	}
	for name, k := range bad {
		err := resources.CheckSSHPrivateKey(k)
		if err == nil {
			t.Errorf("%s accepted", name)
			continue
		}
		// The message is fixed: nothing of the key reaches errors or logs.
		if strings.Contains(err.Error(), "OPENSSH") || len(err.Error()) > 80 {
			t.Errorf("%s: error says too much: %q", name, err)
		}
	}
}

// ---------- tables ----------

func TestAccessPointRedoScope(t *testing.T) {
	base, _ := resources.EncodeSpec(fixture.AccessPointSpec())
	old, _ := resources.StepDigests(resources.KindAccessPoint, base)
	cases := []struct {
		name string
		f    func(s *resources.AccessPointSpec)
		want []string
	}{
		{"incarnation", func(s *resources.AccessPointSpec) { s.Incarnation = 2 },
			[]string{"AccessPointConfigured", "AccessPointCreated", "AccessPointFirewalled"}},
		{"base port", func(s *resources.AccessPointSpec) { s.Exposure.BasePort = 21000 },
			[]string{"AccessPointConfigured", "AccessPointFirewalled", "AccessPointForwarded"}},
		{"accounts", func(s *resources.AccessPointSpec) { s.Accounts = []resources.AccessAccount{} }, nil},
		{"account key", func(s *resources.AccessPointSpec) { s.Accounts[0].HostKey.Version = 2 }, nil},
		{"template", func(s *resources.AccessPointSpec) { s.Template = "ap-2026.12.2" }, nil},
		{"sizes", func(s *resources.AccessPointSpec) { s.Sizes.MemoryMiB = 4096 }, nil},
	}
	for _, c := range cases {
		s := fixture.AccessPointSpec()
		c.f(&s)
		nb, _ := resources.EncodeSpec(s)
		redo, err := resources.StepsToRedo(resources.KindAccessPoint, old, nb)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for k := range redo {
			got = append(got, k)
		}
		slices.Sort(got)
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: redo %v, want %v", c.name, got, c.want)
		}
	}
}

func TestAccessPointMutability(t *testing.T) {
	base, _ := resources.EncodeSpec(fixture.AccessPointSpec())
	cases := []struct {
		name string
		f    func(s *resources.AccessPointSpec)
		ok   bool
	}{
		{"vmid", func(s *resources.AccessPointSpec) { s.VMID = 20100 }, false},
		{"address", func(s *resources.AccessPointSpec) { s.Address = "10.221.2.2/24" }, false},
		{"storage", func(s *resources.AccessPointSpec) { s.Storage = "data2" }, false},
		{"incarnation down", func(s *resources.AccessPointSpec) { s.Incarnation = 0 }, false},
		{"incarnation up", func(s *resources.AccessPointSpec) { s.Incarnation = 2 }, true},
		{"template", func(s *resources.AccessPointSpec) { s.Template = "ap-2026.12.2" }, true},
		{"sizes", func(s *resources.AccessPointSpec) { s.Sizes.Cores = 4 }, true},
		{"base port", func(s *resources.AccessPointSpec) { s.Exposure.BasePort = 21000 }, true},
		{"accounts", func(s *resources.AccessPointSpec) { s.Accounts = nil }, true},
		{"absent", func(s *resources.AccessPointSpec) { s.State = "Absent" }, true},
	}
	for _, c := range cases {
		s := fixture.AccessPointSpec()
		c.f(&s)
		nb, _ := resources.EncodeSpec(s)
		err := resources.CheckMutability(resources.KindAccessPoint, base, nb)
		if (err == nil) != c.ok {
			t.Errorf("%s: err=%v want ok=%v", c.name, err, c.ok)
		}
		if err != nil && resources.CodeOf(err) != resources.CodeImmutableFieldChanged {
			t.Errorf("%s: code %s", c.name, resources.CodeOf(err))
		}
	}
	s := fixture.AccessPointSpec()
	s.State = "Absent"
	ab, _ := resources.EncodeSpec(s)
	if err := resources.CheckMutability(resources.KindAccessPoint, ab, base); err == nil {
		t.Fatal("Absent -> Present accepted")
	}
}

// TestAccessPointPhase is the phase rule of 02 §10.4 as a table.
func TestAccessPointPhase(t *testing.T) {
	type in = resources.AccessPointPhaseInput
	cases := []struct {
		in   in
		want string
	}{
		{in{Absent: true, DeleteDone: true, Blocked: true}, "Deleted"},
		{in{Absent: true, Blocked: true, Failed: true}, "Blocked"},
		{in{Absent: true, Failed: true}, "Failed"},
		{in{Absent: true, StepsIncomplete: true, PrereqMissing: true, EverReady: true}, "Deleting"},
		{in{Blocked: true, Failed: true, StepsIncomplete: true}, "Blocked"},
		{in{Failed: true, StepsIncomplete: true, PrereqMissing: true}, "Failed"},
		{in{StepsIncomplete: true, PrereqMissing: true}, "Pending"},
		{in{StepsIncomplete: true}, "Provisioning"},
		// Unlike a Tenant, a missing prerequisite after the first Ready is
		// Updating, not Pending.
		{in{StepsIncomplete: true, PrereqMissing: true, EverReady: true}, "Updating"},
		{in{StepsIncomplete: true, EverReady: true}, "Updating"},
		{in{HealthFalse: true, EverReady: true}, "Degraded"},
		{in{EverReady: true}, "Ready"},
	}
	for i, c := range cases {
		if got := resources.AccessPointPhase(c.in); got != c.want {
			t.Errorf("case %d %+v: %s, want %s", i, c.in, got, c.want)
		}
	}
}

// TestAccessPointConditions maps the tables to 02 §10.3 and §10.4.
func TestAccessPointConditions(t *testing.T) {
	var steps, health []string
	for _, d := range resources.ConditionsFor(resources.KindAccessPoint) {
		if d.Class == resources.ClassStep {
			steps = append(steps, d.Type)
		} else {
			health = append(health, d.Type)
		}
	}
	wantSteps := []string{"AccessPointCreated", "AccessPointFirewalled", "AccessPointConfigured", "AccessPointForwarded"}
	if !slices.Equal(steps, wantSteps) {
		t.Fatalf("step conditions %v", steps)
	}
	if !slices.Equal(health, []string{"AccessPointRunning", "AccessPointHealthy", "PortForwardInSync", "SSHReachable", "AccountsInSync", "ConfigInSync"}) {
		t.Fatalf("health conditions %v", health)
	}
	var tableSteps []string
	for _, s := range resources.StepTable(resources.KindAccessPoint) {
		tableSteps = append(tableSteps, s.Step)
	}
	if !slices.Equal(tableSteps, wantSteps) {
		t.Fatalf("step table %v", tableSteps)
	}
	k := resources.KindAccessPoint
	for _, c := range []struct {
		typ, status, reason string
		ok                  bool
	}{
		{"AccessPointForwarded", "False", "ForwardingDisabled", true},
		{"AccessPointForwarded", "False", "RetryBudgetExhausted", true},
		{"AccessPointCreated", "False", "OwnershipConflict", true},
		{"AccessPointConfigured", "False", "WaitingForSecret", false}, // keys go with accounts (08 rule 5.14)
		{"SSHReachable", "False", "HostKeyMismatch", true},
		{"SSHReachable", "False", "RetryBudgetExhausted", false},
		{"ConfigInSync", "False", "DiskLimitsDiffer", false}, // Tenant-only
		{"AccountsInSync", "True", "Healthy", true},
		{"AccessPointCreated", "True", "Done", true},
	} {
		if got := resources.ReasonAllowed(k, c.typ, c.status, c.reason); got != c.ok {
			t.Errorf("%s %s %s: %v", c.typ, c.status, c.reason, got)
		}
	}
	for _, code := range []string{"ACCESS_POINT_READY", "ACCESS_FORWARD_RESTORED", "ACCESS_RELAY_CHECK_FAILED", "CP_ACCESS_UNREACHABLE"} {
		if _, ok := resources.EventLevels[code]; !ok {
			t.Errorf("event %s has no level", code)
		}
	}
}
