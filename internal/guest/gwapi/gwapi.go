// Package gwapi is the contract between claudam-agent and claudam-gw, the command
// inside each gateway VM (04 §6): input and output shapes, exit codes and
// the configuration digest. Both sides import it, so the shapes are
// written once.
package gwapi

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"claudam/internal/core"
	"claudam/internal/resources"
)

// Schema is the only input/output schema version claudam-gw understands.
const Schema = 1

// RecipeVersion is the template recipe this claudam-gw belongs to (04 §8).
// LegacyRecipeVersion is the recipe before the rename to claudam (08 rule
// 3.5): its templates hold the same command as ccgw, at LegacyTool.
// ICMPRecipeVersion is the first recipe whose claudam-gw takes the icmp
// input; gateways cloned from it let the work VM ping out (08 rule 5.19).
// Recipe 2 templates stay in use and keep ping refused: their claudam-gw
// rejects the field. ServicesRecipeVersion is the first recipe whose
// claudam-gw takes the services input and whose connection table is large
// enough for it (08 rule 5.20); gateways of recipes 2 and 3 stay in use and
// cannot open service ports.
const (
	RecipeVersion         = 4
	ServicesRecipeVersion = 4
	ICMPRecipeVersion     = 3
	LegacyRecipeVersion   = 1
)

// ICMPEgress reports whether a gateway cloned from a template of recipe
// version v lets the work VM ping out (04 §6.1, 08 rule 5.19).
func ICMPEgress(v int) bool { return v >= ICMPRecipeVersion }

// ServicePorts reports whether a gateway cloned from a template of recipe
// version v can forward the tenant's open service ports (04 §6.1, 08 rule
// 5.20).
func ServicePorts(v int) bool { return v >= ServicesRecipeVersion }

// Where the gateway template installs the command (04 §6.1).
const (
	Tool       = "/usr/local/sbin/claudam-gw"
	LegacyTool = "/usr/local/sbin/ccgw"
)

// ToolPath is the command's path in a gateway cloned from a template of
// recipe version v.
func ToolPath(v int) string {
	if v == LegacyRecipeVersion {
		return LegacyTool
	}
	return Tool
}

// Exit codes (04 §6.2, §6.3, §6.6).
const (
	ExitOK          = 0
	ExitUsage       = 2
	ExitInvalid     = 10
	ExitSchema      = 11
	ExitPrecheck    = 20
	ExitNetwork     = 30
	ExitNftables    = 31
	ExitSingBox     = 32
	ExitInternal    = 40
	ExitNotFinished = -1 // not a claudam-gw exit: the guest command did not finish
)

// Ports inside the gateway (04 §6.1).
const (
	PortTCPRedirect = 7890
	PortUDPTproxy   = 7891
	PortDNS         = 5353
	PortSelf        = 1080
	// PortService takes every open service port, redirected by nftables.
	// It listens only when the input has services.
	PortService = core.GatewayServicePort
)

// Limits of the service ports of one gateway together (04 §6.1; the values
// come from measurement, 07 §2.35).
const (
	ServiceMaxConnections = 256
	ServiceNewPerSecond   = 500
)

// ApplyInput is what `claudam-gw apply` reads on stdin (04 §6.2).
type ApplyInput struct {
	Schema       int    `json:"schema"`
	Tenant       string `json:"tenant"`
	ConfigDigest string `json:"configDigest"`
	Egress       Egress `json:"egress"`
	Inner        Inner  `json:"inner"`
	Proxy        Proxy  `json:"proxy"`
	Relay        Relay  `json:"relay"`
	Limits       Limits `json:"limits"`
	DNS          DNS    `json:"dns"`
	// ICMP lets the work VM ping out directly, past the proxy (08 rule
	// 5.19). Absent, ping beyond the gateway is refused as before, and the
	// digest of an input without it is unchanged (02 §1.2).
	ICMP *ICMP `json:"icmp,omitempty"`
	// Services are the work VM's ports open to the outside (08 rule 5.20).
	// Absent when none is, and then the digest and the rendered files are
	// what they were before the field existed.
	Services *Services `json:"services,omitempty"`
}

// Services is the service part of 04 §6.2. The target is not in it: always
// inner.workAddress on the same port.
type Services struct {
	// AllowFrom is the only address that may connect: the host's own on the
	// egress network, which is egress.gateway.
	AllowFrom string `json:"allowFrom"`
	Ports     []int  `json:"ports"` // ascending, no duplicates
}

// ICMP is the ping egress of 04 §6.1.
type ICMP struct {
	// HostAddress is the host's public address: ping to it stays refused,
	// like ping to private ranges.
	HostAddress string `json:"hostAddress"`
}

type Egress struct {
	MAC     string `json:"mac"`
	Address string `json:"address"`
	Gateway string `json:"gateway"`
}

type Inner struct {
	MAC         string `json:"mac"`
	Address     string `json:"address"`
	WorkAddress string `json:"workAddress"`
}

type Proxy struct {
	Address       string `json:"address"`
	Port          int    `json:"port"`
	UDP           *bool  `json:"udp"`
	Username      string `json:"username"`
	Password      string `json:"password"`
	SecretVersion int64  `json:"secretVersion"`
}

type Relay struct {
	Port      int    `json:"port"`
	AllowFrom string `json:"allowFrom"`
	Target    string `json:"target"`
}

type Limits struct {
	MaxConnections  int `json:"maxConnections"`
	NewTCPPerSecond int `json:"newTcpPerSecond"`
	NewUDPPerSecond int `json:"newUdpPerSecond"`
}

type DNS struct {
	DoH string `json:"doh"`
}

// ApplyOutput is the one line `claudam-gw apply` prints.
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

// Stages of a failed apply.
const (
	StageValidate = "validate"
	StageRender   = "render"
	StagePrecheck = "precheck"
	StageNetwork  = "network"
	StageNftables = "nftables"
	StageSingBox  = "sing-box"
	StageInternal = "internal"
)

// StatusOutput is what `claudam-gw status` prints (04 §6.3).
type StatusOutput struct {
	Schema         int               `json:"schema"`
	ConfigDigest   *string           `json:"configDigest"`
	SecretVersion  int64             `json:"secretVersion"`
	FilesIntact    bool              `json:"filesIntact"`
	AppliedAt      string            `json:"appliedAt,omitempty"`
	Services       map[string]string `json:"services"`
	Listeners      map[string]bool   `json:"listeners"`
	Conntrack      Conntrack         `json:"conntrack"`
	MemAvailableKB int64             `json:"memAvailableKB"`
	UptimeSeconds  int64             `json:"uptimeSeconds"`
	Versions       Versions          `json:"versions"`
}

type Conntrack struct {
	Count int64 `json:"count"`
	Max   int64 `json:"max"`
}

type Versions struct {
	GW      string `json:"claudam-gw"`
	Recipe  int    `json:"recipe"`
	SingBox string `json:"singBox"`
	Alpine  string `json:"alpine"`
}

// RestartOutput is what `claudam-gw restart-services` prints (04 §6.6).
type RestartOutput struct {
	Schema   int               `json:"schema"`
	OK       bool              `json:"ok"`
	Services map[string]string `json:"services"`
	Error    string            `json:"error,omitempty"`
}

// Selfcheck verdicts (04 §6.5; 01 §8.3).
const (
	VerdictPass             = "Pass"
	VerdictLocalFault       = "LocalFault"
	VerdictProxyUnreachable = "ProxyUnreachable"
	VerdictProxyAuthFailed  = "ProxyAuthFailed"
	VerdictProxyNoUDP       = "ProxyNoUDP"
	VerdictProxyDNSFailed   = "ProxyDNSFailed"
	VerdictInconclusive     = "Inconclusive"
	// Final verdicts only the agent gives.
	VerdictHostNetworkFault = "HostNetworkFault"
	VerdictEgressDuplicate  = "EgressDuplicate"
)

// Selfcheck details.
const (
	DetailServiceDown          = "ServiceDown"
	DetailNoGateway            = "NoGateway"
	DetailDirectNotBlocked     = "DirectNotBlocked"
	DetailConnectFailed        = "ConnectFailed"
	DetailUpstreamFailed       = "UpstreamFailed"
	DetailRefused              = "Refused"
	DetailRelayAddressMismatch = "RelayAddressMismatch"
	DetailNoReply              = "NoReply"
)

// SelfcheckOutput is what `claudam-gw selfcheck` prints (04 §6.5).
type SelfcheckOutput struct {
	Schema     int     `json:"schema"`
	Verdict    string  `json:"verdict"`
	Rounds     int     `json:"rounds"`
	EgressIP   string  `json:"egressIP,omitempty"`
	Checks     Checks  `json:"checks"`
	Detail     *string `json:"detail"`
	DurationMs int64   `json:"durationMs"`
}

// Checks are the results of the last round.
type Checks struct {
	GatewayReach   Check       `json:"gatewayReach"`
	Services       Check       `json:"services"`
	DirectBlocked  Check       `json:"directBlocked"`
	ProxyHandshake Check       `json:"proxyHandshake"`
	TCP            TargetCheck `json:"tcp"`
	EgressIP       TargetCheck `json:"egressIP"`
	UDPRelay       UDPCheck    `json:"udpRelay"`
	DNS            DNSCheck    `json:"dns"`
}

type Check struct {
	OK    bool   `json:"ok"`
	Ms    int64  `json:"ms,omitempty"`
	Error string `json:"error,omitempty"`
}

type Target struct {
	Target string `json:"target"`
	OK     bool   `json:"ok"`
	Ms     int64  `json:"ms,omitempty"`
	IP     string `json:"ip,omitempty"`
	Error  string `json:"error,omitempty"`
}

type TargetCheck struct {
	OK      bool     `json:"ok"`
	Targets []Target `json:"targets"`
}

type UDPCheck struct {
	OK           bool     `json:"ok"`
	RelayAddress string   `json:"relayAddress,omitempty"`
	Error        string   `json:"error,omitempty"`
	Targets      []Target `json:"targets"`
}

type DNSTarget struct {
	Name    string   `json:"name"`
	OK      bool     `json:"ok"`
	Answers []string `json:"answers"`
	Error   string   `json:"error,omitempty"`
}

type DNSCheck struct {
	OK        bool        `json:"ok"`
	AAAAEmpty bool        `json:"aaaaEmpty"`
	Targets   []DNSTarget `json:"targets"`
}

// ConfigDigest is 04 §6.4: the canonical JSON of the input without
// configDigest, proxy.username and proxy.password. It keeps
// proxy.secretVersion and carries nothing derived from a password. The
// agent stores it, so its value must not change between versions
// (testdata/config-digest.json).
func ConfigDigest(in ApplyInput) (string, error) {
	b, err := json.Marshal(in)
	if err != nil {
		return "", err
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return "", err
	}
	delete(m, "configDigest")
	if p, ok := m["proxy"].(map[string]any); ok {
		delete(p, "username")
		delete(p, "password")
	}
	c, err := resources.Canonicalize(m)
	if err != nil {
		return "", err
	}
	return resources.Digest(c), nil
}

// MarshalInput is the stdin of `claudam-gw apply`: JSON with every character
// past ASCII written as a \u escape. The input travels in PVE's
// input-data, which only carries ASCII intact (04 §6, 07 §2.1); proxy
// credentials may hold any characters. claudam-gw decodes the escapes back to the
// same string, and ConfigDigest works on the decoded content, so ASCII-only
// inputs encode exactly as json.Marshal does.
func MarshalInput(in ApplyInput) ([]byte, error) {
	b, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	return asciiJSON(b), nil
}

// asciiJSON escapes the non-ASCII characters of valid JSON. Outside
// strings JSON is ASCII, so escaping every such rune is safe.
func asciiJSON(b []byte) []byte {
	out := make([]byte, 0, len(b))
	for _, r := range string(b) {
		switch {
		case r < utf8.RuneSelf:
			out = append(out, byte(r))
		case r > 0xFFFF:
			r1, r2 := utf16.EncodeRune(r)
			out = fmt.Appendf(out, "\\u%04x\\u%04x", r1, r2)
		default:
			out = fmt.Appendf(out, "\\u%04x", r)
		}
	}
	return out
}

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

// Validate checks an apply input strictly (04 §6.2).
func Validate(in *ApplyInput) error {
	if in.Schema != Schema {
		return ferr("schema", "unsupported")
	}
	if !core.ValidTenantID(in.Tenant) {
		return ferr("tenant", "not a tenant id")
	}
	if !digestRe.MatchString(in.ConfigDigest) {
		return ferr("configDigest", "must be sha256:<64 hex>")
	}
	if !macRe.MatchString(in.Egress.MAC) {
		return ferr("egress.mac", "not a MAC address")
	}
	if !macRe.MatchString(in.Inner.MAC) {
		return ferr("inner.mac", "not a MAC address")
	}
	if strings.EqualFold(in.Egress.MAC, in.Inner.MAC) {
		return ferr("inner.mac", "same as egress.mac")
	}
	eg, err := prefix4(in.Egress.Address)
	if err != nil {
		return ferr("egress.address", "%v", err)
	}
	gw, err := addr4(in.Egress.Gateway)
	if err != nil || !eg.Contains(gw) || gw == eg.Addr() {
		return ferr("egress.gateway", "must be an IPv4 address in egress.address's subnet")
	}
	inner, err := prefix4(in.Inner.Address)
	if err != nil {
		return ferr("inner.address", "%v", err)
	}
	if inner.Overlaps(eg.Masked()) {
		return ferr("inner.address", "overlaps egress.address")
	}
	work, err := addr4(in.Inner.WorkAddress)
	if err != nil || !inner.Contains(work) || work == inner.Addr() {
		return ferr("inner.workAddress", "must be another IPv4 address in inner.address's subnet")
	}
	pa, err := addr4(in.Proxy.Address)
	if err != nil || !pa.IsGlobalUnicast() || pa.IsPrivate() {
		return ferr("proxy.address", "must be a public IPv4 address")
	}
	if in.Proxy.Port < 1 || in.Proxy.Port > 65535 {
		return ferr("proxy.port", "out of range")
	}
	if in.Proxy.UDP == nil {
		return ferr("proxy.udp", "missing")
	}
	// SOCKS5 username/password are at most 255 bytes each (RFC 1929).
	if n := len(in.Proxy.Username); n < 1 || n > 255 {
		return ferr("proxy.username", "length must be 1 to 255")
	}
	if n := len(in.Proxy.Password); n < 1 || n > 255 {
		return ferr("proxy.password", "length must be 1 to 255")
	}
	if in.Proxy.SecretVersion < 1 {
		return ferr("proxy.secretVersion", "must be positive")
	}
	switch in.Relay.Port {
	case PortTCPRedirect, PortUDPTproxy, PortDNS, PortSelf, 53:
		return ferr("relay.port", "collides with a gateway port")
	}
	if in.Relay.Port < 1 || in.Relay.Port > 65535 {
		return ferr("relay.port", "out of range")
	}
	if _, err := addr4(in.Relay.AllowFrom); err != nil {
		return ferr("relay.allowFrom", "not an IPv4 address")
	}
	host, port, ok := strings.Cut(in.Relay.Target, ":")
	if pn, err := strconv.Atoi(port); !ok || err != nil || pn < 1 || pn > 65535 {
		return ferr("relay.target", "must be <IPv4>:<port>")
	}
	if t, err := addr4(host); err != nil || t != work {
		return ferr("relay.target", "must point at inner.workAddress")
	}
	if l := in.Limits; l.MaxConnections < 1 || l.MaxConnections > 65536 {
		return ferr("limits.maxConnections", "must be 1 to 65536")
	}
	if l := in.Limits; l.NewTCPPerSecond < 1 || l.NewTCPPerSecond > 100000 {
		return ferr("limits.newTcpPerSecond", "must be 1 to 100000")
	}
	if l := in.Limits; l.NewUDPPerSecond < 1 || l.NewUDPPerSecond > 100000 {
		return ferr("limits.newUdpPerSecond", "must be 1 to 100000")
	}
	if a, err := addr4(in.DNS.DoH); err != nil || !a.IsGlobalUnicast() || a.IsPrivate() {
		return ferr("dns.doh", "must be a public IPv4 address")
	}
	if in.ICMP != nil {
		if _, err := addr4(in.ICMP.HostAddress); err != nil {
			return ferr("icmp.hostAddress", "not an IPv4 address")
		}
	}
	if s := in.Services; s != nil {
		if a, err := addr4(s.AllowFrom); err != nil || a != gw {
			return ferr("services.allowFrom", "must be egress.gateway")
		}
		if len(s.Ports) == 0 {
			return ferr("services.ports", "empty; leave services out when no port is open")
		}
		if i, why := core.CheckServicePorts(s.Ports); why != "" {
			return ferr(fmt.Sprintf("services.ports[%d]", i), "%s", why)
		}
		if !slices.IsSorted(s.Ports) {
			return ferr("services.ports", "must be in ascending order")
		}
		if slices.Contains(s.Ports, in.Relay.Port) {
			return ferr("services.ports", "collides with relay.port")
		}
	}
	return nil
}

func addr4(s string) (netip.Addr, error) {
	a, err := netip.ParseAddr(s)
	if err != nil || !a.Is4() {
		return netip.Addr{}, fmt.Errorf("not an IPv4 address")
	}
	return a, nil
}

func prefix4(s string) (netip.Prefix, error) {
	p, err := netip.ParsePrefix(s)
	if err != nil || !p.Addr().Is4() || p.Bits() < 8 || p.Bits() > 30 {
		return netip.Prefix{}, fmt.Errorf("must be an IPv4 address with a /8 to /30 prefix")
	}
	return p, nil
}
