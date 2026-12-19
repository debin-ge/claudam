// Package apapi is the contract between claudam-agent and claudam-ap, the command
// inside the platform access point (04 §14.8): input and output shapes,
// exit codes, the two digests and the agent's builders. Both sides import
// it, so the shapes are written once.
package apapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/crypto/ssh"

	"claudam/internal/core"
	"claudam/internal/resources"
)

// Schema is the only input/output schema version claudam-ap understands.
const Schema = 1

// RecipeVersion is the access point template recipe this claudam-ap belongs to
// (04 §14.9). LegacyRecipeVersion is the recipe before the rename to
// claudam (08 rule 3.5): its templates hold the same command as ccap, at
// LegacyBin.
const (
	RecipeVersion       = 2
	LegacyRecipeVersion = 1
)

// BinFor is the command's path in an access point cloned from a template
// of recipe version v.
func BinFor(v int) string {
	if v == LegacyRecipeVersion {
		return LegacyBin
	}
	return Bin
}

// Exit codes (04 §14.8; the shared ones as for claudam-gw, 04 §6.2).
const (
	ExitOK       = 0
	ExitRefused  = 1 // claudam-ap connect: command, or too many sessions
	ExitUsage    = 2
	ExitInvalid  = 10
	ExitSchema   = 11
	ExitPrecheck = 20
	ExitNetwork  = 30
	ExitNftables = 31
	ExitSSHD     = 32
	ExitInternal = 40
)

// Stages of a failed call.
const (
	StageValidate = "validate"
	StageRender   = "render"
	StagePrecheck = "precheck"
	StageNetwork  = "network"
	StageNftables = "nftables"
	StageSSHD     = "sshd"
	StageInternal = "internal"
)

// Parts an account put may rewrite (AccountPutOutput.Changed).
const (
	PartAccount     = "account"
	PartKeys        = "keys"
	PartKnown       = "known"
	PartRelay       = "relay"
	PartPlatformKey = "platformKey"
	PartHostKey     = "hostKey"
	PartSSHD        = "sshd"
)

// Relay check results (04 §14.8 claudam-ap check; 02 §10.2 relay.result).
const (
	CheckPass             = "Pass"
	CheckHostKeyMismatch  = "HostKeyMismatch"
	CheckRelayUnreachable = "RelayUnreachable"
)

// ---------- claudam-ap apply ----------

// ApplyInput is what `claudam-ap apply` reads on stdin. It holds no secret.
type ApplyInput struct {
	Schema       int    `json:"schema"`
	ConfigDigest string `json:"configDigest"`
	Net          Net    `json:"net"`
	Listen       Listen `json:"listen"`
	Relay        Relay  `json:"relay"`
}

type Net struct {
	MAC     string `json:"mac"`
	Address string `json:"address"`
	Gateway string `json:"gateway"`
}

// Listen.Ports is the whole external range, "lo:hi" (core.AccessPortSpan).
type Listen struct {
	Ports string `json:"ports"`
}

// Relay is where accounts may connect out to: the host's gwout subnet and
// the gateways' relay port.
type Relay struct {
	Subnet string `json:"subnet"`
	Port   int    `json:"port"`
}

// ApplyOutput is the one line `claudam-ap apply` prints.
type ApplyOutput struct {
	Schema       int               `json:"schema"`
	OK           bool              `json:"ok"`
	ConfigDigest string            `json:"configDigest,omitempty"`
	Changed      []string          `json:"changed,omitempty"`
	Services     map[string]string `json:"services,omitempty"`
	DurationMs   int64             `json:"durationMs,omitempty"`
	Stage        string            `json:"stage,omitempty"`
	Error        string            `json:"error,omitempty"`
}

// ---------- claudam-ap status ----------

// StatusOutput is what `claudam-ap status` prints.
type StatusOutput struct {
	Schema         int                     `json:"schema"`
	ConfigDigest   *string                 `json:"configDigest"`
	FilesIntact    bool                    `json:"filesIntact"`
	AppliedAt      string                  `json:"appliedAt,omitempty"`
	Services       map[string]string       `json:"services"`
	Listeners      map[string]bool         `json:"listeners"`
	Accounts       map[string]AccountState `json:"accounts"`
	Sessions       int                     `json:"sessions"`
	MemAvailableKB int64                   `json:"memAvailableKB"`
	UptimeSeconds  int64                   `json:"uptimeSeconds"`
	Versions       Versions                `json:"versions"`
}

// AccountState: Digest and HostKeyFingerprint are empty when the account
// has traces on the access point but no record or files that are not
// intact; the agent then rewrites or removes it (04 §14.7).
type AccountState struct {
	Digest             string `json:"digest"`
	HostKeyFingerprint string `json:"hostKeyFingerprint"`
}

type Versions struct {
	AP      string `json:"claudam-ap"`
	Recipe  int    `json:"recipe"`
	OpenSSH string `json:"openssh"`
	Alpine  string `json:"alpine"`
}

// ---------- claudam-ap account put / delete, check ----------

// AccountPutInput is what `claudam-ap account put` reads on stdin. The two
// private keys travel only here, never on a command line.
type AccountPutInput struct {
	Schema         int        `json:"schema"`
	Tenant         string     `json:"tenant"`
	AccountDigest  string     `json:"accountDigest"`
	AuthorizedKeys []string   `json:"authorizedKeys"`
	Relay          RelayAddr  `json:"relay"`
	WorkHostKey    string     `json:"workHostKey"`
	Port           int        `json:"port"`
	PlatformKey    PrivateKey `json:"platformKey"`
	HostKey        PrivateKey `json:"hostKey"`
}

type RelayAddr struct {
	Address string `json:"address"`
	Port    int    `json:"port"`
}

type PrivateKey struct {
	PrivateKey    string `json:"privateKey"`
	SecretVersion int64  `json:"secretVersion"`
}

// GoString keeps the keys out of %#v.
func (k PrivateKey) GoString() string {
	return fmt.Sprintf("apapi.PrivateKey{SecretVersion:%d}", k.SecretVersion)
}

// String keeps the keys out of %v.
func (k PrivateKey) String() string { return fmt.Sprintf("{version %d}", k.SecretVersion) }

// AccountPutOutput is what `claudam-ap account put` prints.
type AccountPutOutput struct {
	Schema             int      `json:"schema"`
	OK                 bool     `json:"ok"`
	Tenant             string   `json:"tenant,omitempty"`
	AccountDigest      string   `json:"accountDigest,omitempty"`
	Changed            []string `json:"changed,omitempty"`
	HostKeyFingerprint string   `json:"hostKeyFingerprint,omitempty"`
	DurationMs         int64    `json:"durationMs,omitempty"`
	Stage              string   `json:"stage,omitempty"`
	Error              string   `json:"error,omitempty"`
}

// TenantInput is the input of `claudam-ap account delete` and `claudam-ap check`.
type TenantInput struct {
	Schema int    `json:"schema"`
	Tenant string `json:"tenant"`
}

// AccountDeleteOutput is what `claudam-ap account delete` prints.
type AccountDeleteOutput struct {
	Schema     int    `json:"schema"`
	OK         bool   `json:"ok"`
	Tenant     string `json:"tenant,omitempty"`
	Existed    bool   `json:"existed"`
	DurationMs int64  `json:"durationMs,omitempty"`
	Stage      string `json:"stage,omitempty"`
	Error      string `json:"error,omitempty"`
}

// CheckOutput is what `claudam-ap check` prints. HostKeyFingerprint is the key
// the relay presented, empty when none was read.
type CheckOutput struct {
	Schema             int    `json:"schema"`
	Tenant             string `json:"tenant,omitempty"`
	Result             string `json:"result,omitempty"`
	HostKeyFingerprint string `json:"hostKeyFingerprint,omitempty"`
	DurationMs         int64  `json:"durationMs,omitempty"`
	Error              string `json:"error,omitempty"`
}

// RestartInput is what `claudam-ap restart-services` reads on stdin (04 §14.8):
// the groups the agent wants looked after. An empty stdin (an older
// agent) looks after every group with an intact record.
type RestartInput struct {
	Schema  int      `json:"schema"`
	Tenants []string `json:"tenants"`
}

// RestartOutput is what `claudam-ap restart-services` prints.
type RestartOutput struct {
	Schema   int               `json:"schema"`
	OK       bool              `json:"ok"`
	Services map[string]string `json:"services"`
	Error    string            `json:"error,omitempty"`
}

// ---------- digests ----------

// canonicalWithout is the canonical JSON of v with the dotted paths
// removed.
func canonicalWithout(v any, drop ...string) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	var m map[string]any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil {
		return "", err
	}
	for _, p := range drop {
		cur := m
		parts := strings.Split(p, ".")
		for _, k := range parts[:len(parts)-1] {
			next, ok := cur[k].(map[string]any)
			if !ok {
				cur = nil
				break
			}
			cur = next
		}
		if cur != nil {
			delete(cur, parts[len(parts)-1])
		}
	}
	c, err := resources.Canonicalize(m)
	if err != nil {
		return "", err
	}
	return resources.Digest(c), nil
}

// ConfigDigest is the canonical JSON of the apply input without
// configDigest (04 §14.8). The agent stores and compares it, so its value
// must not change between versions (testdata/config-digest.json).
func ConfigDigest(in ApplyInput) (string, error) { return canonicalWithout(in, "configDigest") }

// AccountDigest is the canonical JSON of the account input without
// accountDigest and the two private keys; it keeps both secretVersions and
// the port (04 §14.8). Stored by both sides: it must not change between
// versions (testdata/account-digest.json).
func AccountDigest(in AccountPutInput) (string, error) {
	return canonicalWithout(in, "accountDigest", "platformKey.privateKey", "hostKey.privateKey")
}

// MarshalInput is the stdin of a claudam-ap call. Inputs travel in PVE's
// input-data, which only carries ASCII intact (04 §6, 07 §2.1); every
// field of a valid input is ASCII, so anything else is refused here
// rather than sent.
func MarshalInput(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	for _, c := range b {
		if c >= 0x80 {
			return nil, errors.New("claudam-ap input is not ASCII")
		}
	}
	return b, nil
}

// ---------- validation ----------

var (
	digestRe = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	macRe    = regexp.MustCompile(`^[0-9A-Fa-f]{2}(:[0-9A-Fa-f]{2}){5}$`)
)

// FieldError names the field an input is refused for. Its message never
// carries a value from the input.
type FieldError struct {
	Field string
	Msg   string
}

func (e *FieldError) Error() string { return e.Field + ": " + e.Msg }

func ferr(field, format string, a ...any) error {
	return &FieldError{Field: field, Msg: fmt.Sprintf(format, a...)}
}

// ParsePorts reads "lo:hi" and returns the basePort it stands for; the
// range must be a whole access point range (core.CheckAccessBasePort).
func ParsePorts(s string) (int, error) {
	los, his, ok := strings.Cut(s, ":")
	lo, err1 := strconv.Atoi(los)
	hi, err2 := strconv.Atoi(his)
	if !ok || err1 != nil || err2 != nil || strconv.Itoa(lo) != los || strconv.Itoa(hi) != his {
		return 0, errors.New("must be <lo>:<hi>")
	}
	base := lo - core.MinSlot
	if err := core.CheckAccessBasePort(base); err != nil {
		return 0, err
	}
	if core.AccessPortSpan(base) != s {
		return 0, fmt.Errorf("must span %d ports", core.MaxSlot)
	}
	return base, nil
}

// ValidateApply checks an apply input strictly.
func ValidateApply(in *ApplyInput) error {
	if in.Schema != Schema {
		return ferr("schema", "unsupported")
	}
	if !digestRe.MatchString(in.ConfigDigest) {
		return ferr("configDigest", "must be sha256:<64 hex>")
	}
	if !macRe.MatchString(in.Net.MAC) {
		return ferr("net.mac", "not a MAC address")
	}
	p, err := prefix4(in.Net.Address)
	if err != nil {
		return ferr("net.address", "%v", err)
	}
	gw, err := addr4(in.Net.Gateway)
	if err != nil || !p.Contains(gw) || gw == p.Addr() {
		return ferr("net.gateway", "must be another IPv4 address in net.address's subnet")
	}
	if _, err := ParsePorts(in.Listen.Ports); err != nil {
		return ferr("listen.ports", "%v", err)
	}
	rs, err := prefix4(in.Relay.Subnet)
	if err != nil || rs.Masked() != rs {
		return ferr("relay.subnet", "must be an IPv4 network")
	}
	if rs.Overlaps(p.Masked()) {
		return ferr("relay.subnet", "overlaps net.address")
	}
	if in.Relay.Port < 1 || in.Relay.Port > 65535 {
		return ferr("relay.port", "out of range")
	}
	return nil
}

// ValidateAccountPut checks an account input strictly. Errors never quote
// a key.
func ValidateAccountPut(in *AccountPutInput) error {
	if in.Schema != Schema {
		return ferr("schema", "unsupported")
	}
	if !core.ValidTenantID(in.Tenant) {
		return ferr("tenant", "not a tenant id")
	}
	if !digestRe.MatchString(in.AccountDigest) {
		return ferr("accountDigest", "must be sha256:<64 hex>")
	}
	if len(in.AuthorizedKeys) != 1 {
		return ferr("authorizedKeys", "must have exactly one entry")
	}
	for i, k := range in.AuthorizedKeys {
		if err := resources.CheckPublicKeyLine(k, resources.AuthorizedKeyTypes); err != nil {
			return ferr(fmt.Sprintf("authorizedKeys[%d]", i), "%v", err)
		}
	}
	if _, err := addr4(in.Relay.Address); err != nil {
		return ferr("relay.address", "not an IPv4 address")
	}
	if in.Relay.Port < 1 || in.Relay.Port > 65535 {
		return ferr("relay.port", "out of range")
	}
	if err := resources.CheckPublicKeyLine(in.WorkHostKey, []string{resources.KeyTypeEd25519}); err != nil {
		return ferr("workHostKey", "%v", err)
	}
	if in.Port < core.AccessPortMin || in.Port > core.AccessPortMax || core.IsAccessReservedPort(in.Port) {
		return ferr("port", "out of range")
	}
	for _, k := range []struct {
		f string
		k PrivateKey
	}{{"platformKey", in.PlatformKey}, {"hostKey", in.HostKey}} {
		if err := resources.CheckSSHPrivateKey(k.k.PrivateKey); err != nil {
			return ferr(k.f+".privateKey", "%v", err)
		}
		if k.k.SecretVersion < 1 {
			return ferr(k.f+".secretVersion", "must be positive")
		}
	}
	if in.PlatformKey.PrivateKey == in.HostKey.PrivateKey {
		return ferr("hostKey.privateKey", "must not be the platform key")
	}
	return nil
}

// ValidateTenantInput checks the input of account delete and check.
func ValidateTenantInput(in *TenantInput) error {
	if in.Schema != Schema {
		return ferr("schema", "unsupported")
	}
	if !core.ValidTenantID(in.Tenant) {
		return ferr("tenant", "not a tenant id")
	}
	return nil
}

// ValidateRestartInput checks the input of restart-services: at most one
// group per slot, no repeats, every one a tenant id.
func ValidateRestartInput(in *RestartInput) error {
	if in.Schema != Schema {
		return ferr("schema", "unsupported")
	}
	if in.Tenants == nil {
		return ferr("tenants", "missing")
	}
	if len(in.Tenants) > core.MaxSlot {
		return ferr("tenants", "more than %d", core.MaxSlot)
	}
	seen := map[string]bool{}
	for i, id := range in.Tenants {
		if !core.ValidTenantID(id) {
			return ferr(fmt.Sprintf("tenants[%d]", i), "not a tenant id")
		}
		if seen[id] {
			return ferr(fmt.Sprintf("tenants[%d]", i), "repeated")
		}
		seen[id] = true
	}
	return nil
}

func addr4(s string) (netip.Addr, error) {
	a, err := netip.ParseAddr(s)
	if err != nil || !a.Is4() {
		return netip.Addr{}, errors.New("not an IPv4 address")
	}
	return a, nil
}

func prefix4(s string) (netip.Prefix, error) {
	p, err := netip.ParsePrefix(s)
	if err != nil || !p.Addr().Is4() || p.Bits() < 8 || p.Bits() > 30 {
		return netip.Prefix{}, errors.New("must be an IPv4 address with a /8 to /30 prefix")
	}
	return p, nil
}

// ---------- host key fingerprints ----------

var errHostKey = errors.New("not a usable host private key")

// HostKeyFingerprint is the SHA256 fingerprint of the public half of an
// OpenSSH private key, as `claudam-ap status` reports it for each account. The
// error never describes the key.
func HostKeyFingerprint(privateKeyPEM string) (string, error) {
	signer, err := ssh.ParsePrivateKey([]byte(privateKeyPEM))
	if err != nil {
		return "", errHostKey
	}
	return ssh.FingerprintSHA256(signer.PublicKey()), nil
}

// ---------- the agent's builders ----------

// NewApplyInput builds the apply input of a host's access point; mac is
// net0's MAC from the VM configuration (04 §14.8).
func NewApplyInput(host int, mac string, basePort int) (ApplyInput, error) {
	in := ApplyInput{Schema: Schema,
		Net:    Net{MAC: mac, Address: core.AccessPointAddress(host), Gateway: core.PlatGateway(host)},
		Listen: Listen{Ports: core.AccessPortSpan(basePort)},
		Relay:  Relay{Subnet: core.GwoutSubnet(host), Port: core.RelayPort}}
	d, err := ConfigDigest(in)
	if err != nil {
		return ApplyInput{}, err
	}
	in.ConfigDigest = d
	if err := ValidateApply(&in); err != nil {
		return ApplyInput{}, err
	}
	return in, nil
}

// NewAccountPut builds one group's account input. The relay address, relay
// port and the port come from the group's own Tenant declaration, never
// from the access point's (invariant 14); the keys are the two secrets the
// account refers to.
func NewAccountPut(basePort int, acc resources.AccessAccount, tenant *resources.TenantSpec, platformKeyPEM, hostKeyPEM string) (AccountPutInput, error) {
	in, err := accountInput(basePort, acc, tenant)
	if err != nil {
		return AccountPutInput{}, err
	}
	in.PlatformKey.PrivateKey, in.HostKey.PrivateKey = platformKeyPEM, hostKeyPEM
	if err := ValidateAccountPut(&in); err != nil {
		return AccountPutInput{}, err
	}
	return in, nil
}

// AccountDigestFor is the accountDigest NewAccountPut would give, without
// the keys (the digest never contains them): the agent compares it with
// `claudam-ap status` before deciding to read the secrets and write.
func AccountDigestFor(basePort int, acc resources.AccessAccount, tenant *resources.TenantSpec) (string, error) {
	in, err := accountInput(basePort, acc, tenant)
	return in.AccountDigest, err
}

// accountInput is the account input without the private keys, its digest
// filled in.
func accountInput(basePort int, acc resources.AccessAccount, tenant *resources.TenantSpec) (AccountPutInput, error) {
	if tenant == nil || tenant.Slot < core.MinSlot || tenant.Slot > core.MaxSlot {
		return AccountPutInput{}, errors.New("account without a usable Tenant declaration")
	}
	egress, err := netip.ParsePrefix(tenant.Gateway.EgressAddress)
	if err != nil {
		return AccountPutInput{}, errors.New("tenant egress address is not a prefix")
	}
	in := AccountPutInput{Schema: Schema, Tenant: acc.Tenant,
		AuthorizedKeys: append([]string(nil), acc.AuthorizedKeys...),
		Relay:          RelayAddr{Address: egress.Addr().String(), Port: tenant.Gateway.Relay.Port},
		WorkHostKey:    acc.WorkHostKey,
		Port:           core.AccessPort(basePort, tenant.Slot),
		PlatformKey:    PrivateKey{SecretVersion: acc.PlatformKey.Version},
		HostKey:        PrivateKey{SecretVersion: acc.HostKey.Version}}
	d, err := AccountDigest(in)
	if err != nil {
		return AccountPutInput{}, err
	}
	in.AccountDigest = d
	return in, nil
}
