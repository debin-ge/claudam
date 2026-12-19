// Package keys manages the control plane's key directory (03 §5): generated
// in full on first start when the directory is empty, otherwise every file
// must be present.
package keys

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	gosync "sync"
	"time"

	"filippo.io/age"
	"golang.org/x/crypto/ssh"

	"claudam/internal/agent/vault"
	"claudam/internal/pki"
)

// File names inside the key directory.
const (
	// TODO(owner): rotating the master key (re-encrypting under a new
	// key_id) is not designed yet; see TODO-owner.md M7.
	MasterKey     = "master.key"
	AgentCAKey    = "ca-agents.key"
	AgentCACert   = "ca-agents.crt"
	ControlCAKey  = "ca-control.key"
	ControlCACert = "ca-control.crt"
	ClientKey     = "client.key"
	ClientCert    = "client.crt"
	// PrevClientKey and PrevClientCert hold the replaced client pair while
	// a rotation is not finished on every host (03 §3.6); optional.
	PrevClientKey  = "client-prev.key"
	PrevClientCert = "client-prev.crt"
	SSHKey         = "ssh/id_ed25519"
	ReleaseSignKey = "release-signing.key"
	AdminToken     = "admin.token"
	InstanceFile   = "instance.json"
	BackupPub      = "backup.pub"
)

// All lists every required file.
var All = []string{MasterKey, AgentCAKey, AgentCACert, ControlCAKey, ControlCACert, ClientKey, ClientCert,
	SSHKey, ReleaseSignKey, AdminToken, InstanceFile, BackupPub}

const (
	caValidity   = 10 * 365 * 24 * time.Hour // 01 §11.3
	leafValidity = 2 * 365 * 24 * time.Hour
)

// Instance is instance.json.
type Instance struct {
	ControllerID string `json:"controllerId"`
	Epoch        int64  `json:"epoch"`
}

// Dir is a loaded key directory.
type Dir struct {
	Path       string
	Master     *vault.Vault
	AgentCA    pki.KeyPair
	ControlCA  pki.KeyPair
	Client     pki.KeyPair
	SSHSigner  ssh.Signer
	SSHPublic  string // authorized_keys line
	ReleaseKey ed25519.PrivateKey
	Token      string
	// Instance is read through Inst once the control plane runs: a
	// takeover changes it under mu.
	Instance Instance
	Backup   age.Recipient

	mu         gosync.RWMutex
	prevClient *pki.KeyPair
}

// ClientPair returns the current client certificate and key.
func (d *Dir) ClientPair() pki.KeyPair {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.Client
}

// PrevClientPair returns the replaced client pair while a rotation is not
// finished, or nil.
func (d *Dir) PrevClientPair() *pki.KeyPair {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.prevClient == nil {
		return nil
	}
	p := *d.prevClient
	return &p
}

// RotateClient makes next the client pair and keeps the current one as
// client-prev.* (03 §3.6): the copy of the old pair is written first.
func (d *Dir) RotateClient(next pki.KeyPair) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !pki.KeyMatches(next.CertPEM, next.KeyPEM) {
		return errors.New("new client certificate does not match its key")
	}
	for _, f := range []struct {
		name string
		data []byte
		mode os.FileMode
	}{
		{PrevClientKey, d.Client.KeyPEM, 0o400}, {PrevClientCert, d.Client.CertPEM, 0o444},
		{ClientKey, next.KeyPEM, 0o400}, {ClientCert, next.CertPEM, 0o444},
	} {
		p := filepath.Join(d.Path, f.name)
		_ = os.Chmod(p, 0o600)
		if err := pki.WriteFileAtomic(p, f.data, f.mode); err != nil {
			return err
		}
	}
	prev := d.Client
	d.prevClient, d.Client = &prev, next
	return nil
}

// DropPrevClient removes client-prev.* once every host accepts only the
// current pair.
func (d *Dir) DropPrevClient() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, f := range []string{PrevClientKey, PrevClientCert} {
		if err := os.Remove(filepath.Join(d.Path, f)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	d.prevClient = nil
	return nil
}

// PrevClientPin is the pin of the replaced pair, or "".
func (d *Dir) PrevClientPin() string {
	p := d.PrevClientPair()
	if p == nil {
		return ""
	}
	pin, _ := pki.PinPEM(p.CertPEM)
	return pin
}

// Inst returns the current instance identity.
func (d *Dir) Inst() Instance {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.Instance
}

// ErrIncomplete means the directory is neither empty nor complete.
var ErrIncomplete = errors.New("key directory is incomplete")

// Generated is returned by Ensure when files were created; Recovery is the
// backup recovery identity, to be shown once and not stored here.
type Generated struct {
	Recovery string
}

// Ensure loads dir, generating it first if it is empty. A non-empty
// directory with missing files is refused.
func Ensure(dir string, now time.Time) (*Dir, *Generated, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, nil, err
	}
	var missing, present []string
	for _, f := range All {
		if _, err := os.Stat(filepath.Join(dir, f)); err == nil {
			present = append(present, f)
		} else {
			missing = append(missing, f)
		}
	}
	var gen *Generated
	switch {
	case len(missing) == 0:
	case len(present) == 0 && isEmpty(dir):
		rec, err := generate(dir, now)
		if err != nil {
			return nil, nil, err
		}
		gen = &Generated{Recovery: rec}
	default:
		return nil, nil, fmt.Errorf("%w: missing %s", ErrIncomplete, strings.Join(missing, ", "))
	}
	d, err := Load(dir)
	return d, gen, err
}

func isEmpty(dir string) bool {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range ents {
		if !strings.HasPrefix(e.Name(), ".") {
			return false
		}
	}
	return true
}

func generate(dir string, now time.Time) (recovery string, err error) {
	write := func(name string, data []byte, mode os.FileMode) {
		if err != nil {
			return
		}
		p := filepath.Join(dir, name)
		if err = os.MkdirAll(filepath.Dir(p), 0o700); err == nil {
			err = pki.WriteFileAtomic(p, data, mode)
		}
	}
	master := make([]byte, vault.KeySize)
	if _, err := rand.Read(master); err != nil {
		return "", err
	}
	agentCA, err := pki.NewCA("claudam agents CA", caValidity, now)
	if err != nil {
		return "", err
	}
	controlCA, err := pki.NewCA("claudam control CA", caValidity, now)
	if err != nil {
		return "", err
	}
	client, err := pki.IssueLeaf(controlCA, pki.LeafSpec{CommonName: "claudam-control", Usage: pki.ClientAuth, Validity: leafValidity}, now)
	if err != nil {
		return "", err
	}
	_, sshPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", err
	}
	sshPEM, err := ssh.MarshalPrivateKey(sshPriv, "claudam-control")
	if err != nil {
		return "", err
	}
	_, relPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", err
	}
	relDER, err := x509.MarshalPKCS8PrivateKey(relPriv)
	if err != nil {
		return "", err
	}
	tok := make([]byte, 32)
	if _, err := rand.Read(tok); err != nil {
		return "", err
	}
	idb := make([]byte, 6)
	if _, err := rand.Read(idb); err != nil {
		return "", err
	}
	inst, _ := json.Marshal(Instance{ControllerID: "ctl-" + hex.EncodeToString(idb), Epoch: 1})
	// X25519 recipients are fixed by decision 08 §2.12 (standard age tooling).
	//lint:ignore SA1019 X25519 is the decided format (08 §2.12, TODO-owner.md M1).
	backupID, err := age.GenerateX25519Identity()
	if err != nil {
		return "", err
	}

	write(MasterKey, master, 0o400)
	write(AgentCAKey, agentCA.KeyPEM, 0o400)
	write(AgentCACert, agentCA.CertPEM, 0o444)
	write(ControlCAKey, controlCA.KeyPEM, 0o400)
	write(ControlCACert, controlCA.CertPEM, 0o444)
	write(ClientKey, client.KeyPEM, 0o400)
	write(ClientCert, client.CertPEM, 0o444)
	write(SSHKey, pem.EncodeToMemory(sshPEM), 0o400)
	write(ReleaseSignKey, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: relDER}), 0o400)
	write(AdminToken, []byte(base64.RawURLEncoding.EncodeToString(tok)+"\n"), 0o400)
	write(InstanceFile, append(inst, '\n'), 0o600)
	// backup.pub last: its presence marks a complete generation.
	write(BackupPub, []byte(backupID.Recipient().String()+"\n"), 0o444)
	if err != nil {
		return "", err
	}
	return backupID.String(), nil
}

// Load reads a complete key directory.
func Load(dir string) (*Dir, error) {
	read := func(name string) ([]byte, error) { return os.ReadFile(filepath.Join(dir, name)) }
	d := &Dir{Path: dir}
	var err error
	b, err := read(MasterKey)
	if err != nil {
		return nil, err
	}
	if d.Master, err = vault.New(b); err != nil {
		return nil, fmt.Errorf("%s: %w", MasterKey, err)
	}
	pair := func(cert, key string) (pki.KeyPair, error) {
		c, err := read(cert)
		if err != nil {
			return pki.KeyPair{}, err
		}
		k, err := read(key)
		if err != nil {
			return pki.KeyPair{}, err
		}
		if !pki.KeyMatches(c, k) {
			return pki.KeyPair{}, fmt.Errorf("%s does not match %s", cert, key)
		}
		return pki.KeyPair{CertPEM: c, KeyPEM: k}, nil
	}
	if d.AgentCA, err = pair(AgentCACert, AgentCAKey); err != nil {
		return nil, err
	}
	if d.ControlCA, err = pair(ControlCACert, ControlCAKey); err != nil {
		return nil, err
	}
	if err := recoverRotation(dir); err != nil {
		return nil, err
	}
	if d.Client, err = pair(ClientCert, ClientKey); err != nil {
		return nil, err
	}
	if _, err := os.Stat(filepath.Join(dir, PrevClientCert)); err == nil {
		prev, err := pair(PrevClientCert, PrevClientKey)
		if err != nil {
			return nil, err
		}
		d.prevClient = &prev
	}
	if b, err = read(SSHKey); err != nil {
		return nil, err
	}
	if d.SSHSigner, err = ssh.ParsePrivateKey(b); err != nil {
		return nil, fmt.Errorf("%s: %w", SSHKey, err)
	}
	d.SSHPublic = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(d.SSHSigner.PublicKey()))) + " claudam-control"
	if b, err = read(ReleaseSignKey); err != nil {
		return nil, err
	}
	blk, _ := pem.Decode(b)
	if blk == nil {
		return nil, fmt.Errorf("%s is not PEM", ReleaseSignKey)
	}
	k, err := x509.ParsePKCS8PrivateKey(blk.Bytes)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", ReleaseSignKey, err)
	}
	var ok bool
	if d.ReleaseKey, ok = k.(ed25519.PrivateKey); !ok {
		return nil, fmt.Errorf("%s is not ed25519", ReleaseSignKey)
	}
	if b, err = read(AdminToken); err != nil {
		return nil, err
	}
	if d.Token = strings.TrimSpace(string(b)); len(d.Token) < 32 {
		return nil, fmt.Errorf("%s is too short", AdminToken)
	}
	if b, err = read(InstanceFile); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &d.Instance); err != nil || d.Instance.ControllerID == "" || d.Instance.Epoch < 1 {
		return nil, fmt.Errorf("%s is invalid", InstanceFile)
	}
	if b, err = read(BackupPub); err != nil {
		return nil, err
	}
	//lint:ignore SA1019 X25519 is the decided format (08 §2.12, TODO-owner.md M1).
	if d.Backup, err = age.ParseX25519Recipient(strings.TrimSpace(string(b))); err != nil {
		return nil, fmt.Errorf("%s: %w", BackupPub, err)
	}
	return d, nil
}

// recoverRotation finishes a RotateClient that stopped part way. The files
// are written in the order client-prev.key, client-prev.crt, client.key,
// client.crt, so client-prev.crt equal to client.crt means the new
// certificate never landed: the old pair is put back and the rotation is
// dropped (the next check starts it again).
func recoverRotation(dir string) error {
	path := func(n string) string { return filepath.Join(dir, n) }
	prevCert, err := os.ReadFile(path(PrevClientCert))
	if errors.Is(err, os.ErrNotExist) {
		// Stopped after client-prev.key: nothing was replaced yet.
		return removeIfExists(path(PrevClientKey))
	}
	if err != nil {
		return err
	}
	cur, err := os.ReadFile(path(ClientCert))
	if err != nil {
		return err
	}
	if !bytes.Equal(prevCert, cur) {
		return nil
	}
	prevKey, err := os.ReadFile(path(PrevClientKey))
	if err != nil {
		return err
	}
	if !pki.KeyMatches(prevCert, prevKey) {
		return fmt.Errorf("%s does not match %s", PrevClientCert, PrevClientKey)
	}
	_ = os.Chmod(path(ClientKey), 0o600)
	if err := pki.WriteFileAtomic(path(ClientKey), prevKey, 0o400); err != nil {
		return err
	}
	if err := removeIfExists(path(PrevClientCert)); err != nil {
		return err
	}
	return removeIfExists(path(PrevClientKey))
}

func removeIfExists(p string) error {
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// SetEpoch rewrites instance.json with a new epoch (takeover writes the file
// before the database, 05 §2.6).
func (d *Dir) SetEpoch(epoch int64) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	inst := d.Instance
	inst.Epoch = epoch
	b, _ := json.Marshal(inst)
	if err := pki.WriteFileAtomic(filepath.Join(d.Path, InstanceFile), append(b, '\n'), 0o600); err != nil {
		return err
	}
	d.Instance = inst
	return nil
}

// ReleasePublicPEM is the release.pub content installed on hosts.
func (d *Dir) ReleasePublicPEM() []byte {
	der, _ := x509.MarshalPKIXPublicKey(d.ReleaseKey.Public())
	return pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der})
}

// SignRelease signs an artifact digest (the lowercase hex sha256 string).
func (d *Dir) SignRelease(sha256hex string) string {
	return base64.StdEncoding.EncodeToString(ed25519.Sign(d.ReleaseKey, []byte(sha256hex)))
}

// ClientPin is the SPKI pin of the controller's client certificate.
func (d *Dir) ClientPin() string {
	p, _ := pki.PinPEM(d.ClientPair().CertPEM)
	return p
}

// AgentCertValidity is the lifetime of an agent server certificate.
const AgentCertValidity = 2 * 365 * 24 * time.Hour

// AgentLeafSpec is the certificate spec of a host's agent (enrollment and
// renewal sign the same thing).
func AgentLeafSpec(name, address string) pki.LeafSpec {
	spec := pki.LeafSpec{CommonName: name, DNSNames: []string{name}, Usage: pki.ServerAuth, Validity: AgentCertValidity}
	if ip := net.ParseIP(address); ip != nil {
		spec.IPs = []net.IP{ip, net.ParseIP("127.0.0.1")}
	}
	return spec
}

// IssueClient signs a new control-plane client pair (renewal, 03 §3.6).
func (d *Dir) IssueClient(now time.Time) (pki.KeyPair, error) {
	return pki.IssueLeaf(d.ControlCA, pki.LeafSpec{CommonName: "claudam-control", Usage: pki.ClientAuth, Validity: leafValidity}, now)
}
