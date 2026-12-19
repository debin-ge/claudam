// Package config reads the agent's local identity (/etc/claudam-agent/agent.yaml)
// and controller registration (/etc/claudam-agent/controller.json), 04 §1.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"

	"claudam/internal/core"
)

// AgentYAML is agent.yaml. Invariant 2: identity comes only from here.
type AgentYAML struct {
	Schema        int      `yaml:"schema"`
	Node          string   `yaml:"node"`
	HostNumber    int      `yaml:"hostNumber"`
	PublicAddress string   `yaml:"publicAddress"`
	WANBridge     string   `yaml:"wanBridge"`
	Listen        []string `yaml:"listen"`
	CanaryPort    int      `yaml:"canaryPort"`
	PVE           struct {
		Endpoint        string `yaml:"endpoint"`
		TokenFile       string `yaml:"tokenFile"`
		CertFingerprint string `yaml:"certFingerprint"`
	} `yaml:"pve"`
	DataDir    string `yaml:"dataDir"`
	ReleaseDir string `yaml:"releaseDir"`
}

// LoadAgentYAML reads and checks agent.yaml.
func LoadAgentYAML(path string) (*AgentYAML, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var a AgentYAML
	dec := yaml.NewDecoder(bytesReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&a); err != nil {
		return nil, fmt.Errorf("agent.yaml: %w", err)
	}
	if a.Schema != 1 {
		return nil, fmt.Errorf("agent.yaml: unsupported schema %d", a.Schema)
	}
	if a.Node == "" || a.HostNumber < core.MinHostNumber || a.HostNumber > core.MaxHostNumber {
		return nil, errors.New("agent.yaml: node and hostNumber are required")
	}
	if _, err := netip.ParseAddr(a.PublicAddress); err != nil {
		return nil, fmt.Errorf("agent.yaml: publicAddress: %w", err)
	}
	if a.WANBridge == "" {
		a.WANBridge = "vmbr0"
	}
	if a.CanaryPort == 0 {
		a.CanaryPort = 9444
	}
	// The defaults follow the layout the file belongs to.
	lp := Paths{Legacy: strings.HasSuffix(filepath.Clean(path), LegacyAgentYAMLPath)}
	if a.DataDir == "" {
		a.DataDir = lp.DataDir()
	}
	if a.ReleaseDir == "" {
		a.ReleaseDir = lp.ReleaseDir()
	}
	if a.PVE.Endpoint == "" {
		a.PVE.Endpoint = "https://127.0.0.1:8006"
	}
	return &a, nil
}

// Controller is controller.json.
type Controller struct {
	ControllerID string   `json:"controllerId"`
	Epoch        int64    `json:"epoch"`
	Pins         []string `json:"pins"`
}

// ControllerFile guards controller.json; updates are atomic replacements.
type ControllerFile struct {
	mu   sync.RWMutex
	path string
	c    Controller
}

// LoadController reads controller.json.
func LoadController(path string) (*ControllerFile, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Controller
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("controller.json: %w", err)
	}
	if c.ControllerID == "" || len(c.Pins) == 0 || len(c.Pins) > 2 {
		return nil, errors.New("controller.json: controllerId and 1–2 pins are required")
	}
	return &ControllerFile{path: path, c: c}, nil
}

// Get returns a copy.
func (f *ControllerFile) Get() Controller {
	f.mu.RLock()
	defer f.mu.RUnlock()
	c := f.c
	c.Pins = slices.Clone(f.c.Pins)
	return c
}

// Pins returns the current client pins.
func (f *ControllerFile) Pins() []string { return f.Get().Pins }

// Update atomically replaces the file.
func (f *ControllerFile) Update(fn func(c *Controller) error) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.c
	c.Pins = slices.Clone(f.c.Pins)
	if err := fn(&c); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	if err := writeAtomic(f.path, b, 0o600); err != nil {
		return err
	}
	f.c = c
	return nil
}

// WriteController writes a new controller.json (enrollment, tests).
func WriteController(path string, c Controller) error {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(path, b, 0o600)
}

func writeAtomic(path string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Paths are the agent's file locations; Root prefixes all of them so tests
// can run unprivileged.
//
// Legacy selects the layout from before the rename to claudam (08 rule
// 3.5): /etc/cc-agent and friends, the cc- units and the scripts that use
// them. An agent upgraded on a host whose layout was not migrated yet runs
// with it until the control plane migrates the layout (04 §15.2); the agent
// tells the layouts apart by the agent.yaml it was started with.
type Paths struct {
	Root   string
	Legacy bool
}

// Agent.yaml locations of the two layouts.
const (
	AgentYAMLPath       = "/etc/claudam-agent/agent.yaml"
	LegacyAgentYAMLPath = "/etc/cc-agent/agent.yaml"
)

// ForConfig returns the paths of the layout cfg (an agent.yaml path relative
// to root) belongs to.
func ForConfig(root, cfg string) Paths {
	return Paths{Root: root, Legacy: filepath.Clean(cfg) == LegacyAgentYAMLPath}
}

// Detect returns the layout present under root: the legacy one when its
// agent.yaml exists and the new one's does not. Commands started by hand
// (probe) use it; the service is told by --config.
func Detect(root string) Paths {
	p := Paths{Root: root}
	if _, err := os.Stat(p.AgentYAML()); err == nil {
		return p
	}
	if _, err := os.Stat(p.Other().AgentYAML()); err == nil {
		return p.Other()
	}
	return p
}

// LegacyPresent reports whether anything of the legacy layout's
// configuration is left under root.
func LegacyPresent(root string) bool {
	_, err := os.Stat(Paths{Root: root, Legacy: true}.EtcDir())
	return err == nil
}

// Name is the agent's name in this layout: the directories, the program
// and the units are named after it.
func (p Paths) Name() string {
	if p.Legacy {
		return "cc-agent"
	}
	return "claudam-agent"
}

// prefix starts the other names of this layout ("cc-", "claudam-").
func (p Paths) prefix() string {
	if p.Legacy {
		return "cc-"
	}
	return "claudam-"
}

func (p Paths) j(s string) string { return filepath.Join(p.Root, s) }

func (p Paths) etc(s string) string { return p.j("/etc/" + p.Name() + s) }
func (p Paths) lib(s string) string { return p.j("/var/lib/" + p.Name() + s) }
func (p Paths) opt(s string) string { return p.j("/opt/" + p.Name() + s) }

func (p Paths) EtcDir() string         { return p.etc("") }
func (p Paths) AgentYAML() string      { return p.etc("/agent.yaml") }
func (p Paths) ControllerJSON() string { return p.etc("/controller.json") }
func (p Paths) TLSKey() string         { return p.etc("/tls/agent.key") }
func (p Paths) TLSCert() string        { return p.etc("/tls/agent.crt") }
func (p Paths) TLSKeyNext() string     { return p.etc("/tls/agent.key.next") }
func (p Paths) ControlCA() string      { return p.etc("/tls/control-ca.crt") }
func (p Paths) AgentCA() string        { return p.etc("/tls/agent-ca.crt") }
func (p Paths) DataKey() string        { return p.etc("/data.key") }
func (p Paths) PVEToken() string       { return p.etc("/pve-token") }
func (p Paths) ReleasePub() string     { return p.etc("/release.pub") }
func (p Paths) Pause() string          { return p.etc("/pause") }
func (p Paths) DataDir() string        { return p.lib("") }
func (p Paths) DB() string             { return p.lib("/agent.db") }
func (p Paths) Artifacts() string      { return p.lib("/artifacts") }
func (p Paths) FwTx() string           { return p.lib("/fw-tx") }
func (p Paths) Upgrade() string        { return p.lib("/upgrade") }
func (p Paths) HostBackup() string     { return p.lib("/host-backup") }
func (p Paths) Tmp() string            { return p.lib("/tmp") }
func (p Paths) ReleaseDir() string     { return p.opt("") }
func (p Paths) Releases() string       { return p.opt("/releases") }
func (p Paths) Current() string        { return p.opt("/current") }
func (p Paths) LastConfirmed() string  { return p.opt("/last-confirmed") }
func (p Paths) Abs(s string) string    { return p.j(s) }

// Program is the agent program's file name in a release directory; its
// signature sits next to it with .sig appended.
func (p Paths) Program() string { return p.Name() }

// LibDir holds the two rollback scripts (04 §1); FwRollbackScript is the
// firewall one, as an absolute path on the host (no Root).
func (p Paths) LibDir() string           { return p.j("/usr/local/lib/" + p.Name()) }
func (p Paths) FwRollbackScript() string { return "/usr/local/lib/" + p.Name() + "/fw-rollback.sh" }

// Units of this layout (04 §2).
func (p Paths) AgentUnit() string        { return p.Name() }
func (p Paths) RollbackUnit() string     { return p.Name() + "-rollback.service" }
func (p Paths) TrialUnit() string        { return p.Name() + "-trial" }
func (p Paths) FwGuardUnit() string      { return p.prefix() + "fw-guard.service" }
func (p Paths) FwRollbackPrefix() string { return p.prefix() + "fw-rollback-" }
func (p Paths) UpgradePrefix() string    { return p.prefix() + "upgrade-" }

// Host files the HostConfig steps write (04 §4.3), and the first line that
// marks them as the agent's.
func (p Paths) ManagedHeader() string { return "# managed by " + p.Name() }
func (p Paths) SSHDropIn() string {
	return "/etc/ssh/sshd_config.d/00-" + strings.TrimSuffix(p.prefix(), "-") + "-hardening.conf"
}
func (p Paths) SysctlFile() string {
	return "/etc/sysctl.d/90-" + strings.TrimSuffix(p.prefix(), "-") + ".conf"
}
func (p Paths) SMTUnit() string     { return p.prefix() + "smt-off.service" }
func (p Paths) SMTUnitFile() string { return "/etc/systemd/system/" + p.SMTUnit() }
func (p Paths) TmpSuffix() string   { return "." + p.prefix() + "tmp" }
func (p Paths) NewSuffix() string   { return "." + p.prefix() + "new" }

// Other is the same root in the other layout.
func (p Paths) Other() Paths { return Paths{Root: p.Root, Legacy: !p.Legacy} }
