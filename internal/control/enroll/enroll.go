// Package enroll is the SSH enroller (04 §10.1) and agent reinstaller
// (04 §10.4). Every step looks before it acts, so an interrupted enrollment
// can be run again from the start. Remote commands are fixed strings: the
// only values placed into them are constant paths and validated versions;
// file contents travel on stdin. The root password is used for one SSH
// authentication and is never stored, logged or put on a command line.
package enroll

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	agentfiles "claudam/deploy/agent"
	"claudam/internal/agent/config"
	"claudam/internal/agent/probe"
	"claudam/internal/control/agentclient"
	"claudam/internal/control/artifacts"
	"claudam/internal/control/keys"
	"claudam/internal/pki"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// Steps as recorded in hosts.enroll_step.
const (
	StepFingerprints = "Fingerprints"
	StepInstallKey   = "InstallKey"
	StepKeyLogin     = "KeyLogin"
	StepUploadAgent  = "UploadAgent"
	StepInstallUnits = "InstallUnits"
	StepWriteConfig  = "WriteConfig"
	StepInit         = "Init"
	StepCertificate  = "Certificate"
	StepProbe        = "Probe"
	StepStart        = "Start"
	StepDone         = "Done"
	StepStopAgent    = "StopAgent"
	StepResetStore   = "ResetStore"
	StepTrial        = "Trial"
)

// Host phases (05 §2.1).
const (
	PhaseRegistered   = "Registered"
	PhaseEnrolling    = "Enrolling"
	PhaseEnrollFailed = "EnrollFailed"
	PhaseConverging   = "Converging"
)

// Remote paths (04 §1). Those of the new layout only are written by the
// enrollment steps, which refuse a host with the layout from before the
// rename (04 §15.1); the program, its links, trial.json, the store and the
// unit, which a reinstall or a probe trial touches, come from run.l.
const (
	authorizedKeys = "/etc/pve/priv/authorized_keys"
	etcDir         = "/etc/claudam-agent"
	tlsDir         = "/etc/claudam-agent/tls"
	agentYAMLPath  = "/etc/claudam-agent/agent.yaml"
	controllerPath = "/etc/claudam-agent/controller.json"
	controlCAPath  = "/etc/claudam-agent/tls/control-ca.crt"
	agentCAPath    = "/etc/claudam-agent/tls/agent-ca.crt"
	agentCertPath  = "/etc/claudam-agent/tls/agent.crt"
	releasePubPath = "/etc/claudam-agent/release.pub"
	libDir         = "/usr/local/lib/claudam-agent"
)

// recordTmp is where the probe's recordings are written on the host.
func recordTmp(l config.Paths) string { return l.Tmp() + "/probe-record" }

// ErrLegacyLayout refuses an enrollment, or a reinstall that renews the
// certificate, on a host that still has the agent layout from before the
// rename to claudam: both run `claudam-agent init`, which refuses there
// (04 §15.1).
var ErrLegacyLayout = errors.New("this host still has the cc-agent layout from before the rename to claudam (/etc/cc-agent); " +
	"it is not enrolled again and its certificate is not renewed over SSH until the layout is migrated (04 §15.1)")

// AgentCertValidity is the agent certificate's lifetime (08 §2: leaf 2 y).
const AgentCertValidity = keys.AgentCertValidity

// Options configure the enroller.
type Options struct {
	DB   *pg.DB
	Keys *keys.Dir
	Log  *slog.Logger
	// PreferredVersion is the agent version installed when registered
	// (the one built with this claudam-control).
	PreferredVersion string
	// VerifyAgent connects to 9443 with the pinned certificate and reads
	// /v1/info (step 10).
	VerifyAgent func(ctx context.Context, h pg.Host, pin string) error
	// Kick tells the sync about a host that became ready.
	Kick func(host string)
	Now  func() time.Time
	// Root prefixes every remote path (tests only).
	Root string
	// PVEPort is 8006 except in tests.
	PVEPort     int
	DialTimeout time.Duration
	// AgentWait bounds step 10's wait for 9443.
	AgentWait time.Duration
	// AgentInfo connects to 9443 with the pinned certificate and returns
	// /v1/info: the checks after a layout migration and its rollback
	// (04 §15.5).
	AgentInfo func(ctx context.Context, h pg.Host, pin string) (agentclient.Info, error)
	// RecordDir, when set, receives the redacted PVE responses recorded
	// during the probe (10 M2-10), under <host>/<time>/.
	// TODO(owner): recordings are copied into testdata/ by hand (TODO-owner.md M2).
	RecordDir string
}

// Enroller runs enrollments and reinstalls, one at a time per host.
type Enroller struct {
	o    Options
	mu   sync.Mutex
	busy map[string]bool
}

// New builds an enroller.
func New(o Options) *Enroller {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.PVEPort == 0 {
		o.PVEPort = 8006
	}
	if o.DialTimeout == 0 {
		o.DialTimeout = 15 * time.Second
	}
	if o.AgentWait == 0 {
		o.AgentWait = 90 * time.Second
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	return &Enroller{o: o, busy: map[string]bool{}}
}

// ErrBusy is returned while another enrollment or reinstall of the same
// host runs.
var ErrBusy = errors.New("an enrollment, reinstall or trial-write probe of this host is already running")

func (e *Enroller) lock(host string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.busy[host] {
		return false
	}
	e.busy[host] = true
	return true
}

func (e *Enroller) unlock(host string) {
	e.mu.Lock()
	delete(e.busy, host)
	e.mu.Unlock()
}

// Busy reports whether a host is being enrolled or reinstalled.
func (e *Enroller) Busy(host string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.busy[host]
}

// CheckFingerprints compares both fingerprints of h with what the host
// presents now (step 1).
func (e *Enroller) CheckFingerprints(ctx context.Context, h pg.Host) error {
	sshFP, err := ReadSSHFingerprint(ctx, net.JoinHostPort(h.Address, strconv.Itoa(h.SSHPort)), e.o.DialTimeout)
	if err != nil {
		return err
	}
	if !contains(h.SSHHostKeyFPs, sshFP) {
		return &FingerprintError{What: "ssh", Seen: sshFP}
	}
	pveFP, err := ReadPVEFingerprint(ctx, net.JoinHostPort(h.Address, strconv.Itoa(e.o.PVEPort)), e.o.DialTimeout)
	if err != nil {
		return err
	}
	if pveFP != h.PVECertFP {
		return &FingerprintError{What: "pve", Seen: pveFP}
	}
	return nil
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// run is one enrollment or reinstall in progress.
type run struct {
	e *Enroller
	h pg.Host
	r *Remote
	// l is the host's agent layout, without Root (x.p adds it): the new
	// one unless layout found the old one.
	l      config.Paths
	step   string
	report json.RawMessage
	setter func(step string) // progress
}

func (x *run) at(step string) {
	x.step = step
	x.setter(step)
}

// Enroll runs 04 §10.1. password may be nil when the control-plane key is
// already installed (a rerun) or for a re-enrollment (reenroll), where the
// owner added the new key by hand (09 §3.3). The caller's password slice
// is cleared once it has been used.
func (e *Enroller) Enroll(ctx context.Context, host string, password []byte, reenroll bool) error {
	if !e.lock(host) {
		clear(password)
		return ErrBusy
	}
	defer e.unlock(host)
	return e.enroll(ctx, host, password, reenroll)
}

// Reserve takes host for an enrollment that starts later: the API takes it
// before it moves the host into Enrolling, so no reinstall or probe trial
// can take it in between and leave the host Enrolling with nothing running
// (03 §4.3). release gives the host back; it may be called more than once.
func (e *Enroller) Reserve(host string) (release func(), ok bool) {
	if !e.lock(host) {
		return nil, false
	}
	var once sync.Once
	return func() { once.Do(func() { e.unlock(host) }) }, true
}

// EnrollReserved runs Enroll for a host taken with Reserve and releases it
// at the end.
func (e *Enroller) EnrollReserved(ctx context.Context, host string, password []byte, reenroll bool, release func()) error {
	defer release()
	return e.enroll(ctx, host, password, reenroll)
}

func (e *Enroller) enroll(ctx context.Context, host string, password []byte, reenroll bool) (err error) {
	defer clear(password)
	h, err := e.o.DB.GetHost(ctx, host)
	if err != nil {
		return err
	}
	x := &run{e: e, h: h, setter: func(step string) {
		_ = e.o.DB.SetEnrollment(context.WithoutCancel(ctx), host, PhaseEnrolling, step, "")
	}}
	defer func() {
		if x.r != nil {
			_ = x.r.Close()
		}
		bg := context.WithoutCancel(ctx)
		if err != nil {
			msg := scrub(err.Error(), password)
			_ = e.o.DB.SetEnrollment(bg, host, PhaseEnrollFailed, x.step, msg)
			_ = e.o.DB.AddEvent(bg, &host, resources.LevelWarning, resources.EvCPHostEnrollFailed, resources.KindHostConfig, host,
				"enrollment failed at "+x.step+": "+msg, map[string]any{"step": x.step, "error": msg, "probe": x.report, "reenroll": reenroll})
			e.o.Log.Warn("enrollment failed", "host", host, "step", x.step, "err", msg)
			return
		}
		_ = e.o.DB.SetEnrollment(bg, host, PhaseConverging, StepDone, "")
		_ = e.o.DB.AddEvent(bg, &host, resources.LevelInfo, resources.EvCPHostEnrolled, resources.KindHostConfig, host,
			"host enrolled", map[string]any{"probe": x.report, "reenroll": reenroll})
		if e.o.Kick != nil {
			e.o.Kick(host)
		}
	}()

	x.at(StepFingerprints)
	if err := e.CheckFingerprints(ctx, h); err != nil {
		return err
	}
	art, data, err := e.artifact(ctx)
	if err != nil {
		return err
	}

	addr := net.JoinHostPort(h.Address, strconv.Itoa(h.SSHPort))
	x.at(StepKeyLogin)
	x.r, err = Dial(ctx, addr, ssh.PublicKeys(e.o.Keys.SSHSigner), h.SSHHostKeyFPs, e.o.DialTimeout)
	var ae *AuthError
	if errors.As(err, &ae) && !reenroll {
		if len(password) == 0 {
			return errors.New("the control-plane key is not installed yet: a root password is required")
		}
		x.at(StepInstallKey)
		if err := e.installKey(ctx, addr, h, password); err != nil {
			return err
		}
		clear(password)
		x.at(StepKeyLogin)
		x.r, err = Dial(ctx, addr, ssh.PublicKeys(e.o.Keys.SSHSigner), h.SSHHostKeyFPs, e.o.DialTimeout)
	}
	if err != nil {
		if reenroll && errors.As(err, &ae) {
			return fmt.Errorf("%w; for a re-enrollment the new control-plane key must be added by hand first (09 §3.3)", err)
		}
		return err
	}
	if _, err := x.r.Run(ctx, "true", nil); err != nil {
		return err
	}
	// Before anything is written: init would refuse anyway, after the
	// program, the units and agent.yaml of the new layout were in place.
	if legacy, err := x.legacyPresent(ctx); err != nil {
		return err
	} else if legacy {
		return ErrLegacyLayout
	}

	x.at(StepUploadAgent)
	if err := x.upload(ctx, art, data, false); err != nil {
		return err
	}
	x.at(StepInstallUnits)
	if err := x.installUnits(ctx); err != nil {
		return err
	}
	x.at(StepWriteConfig)
	if err := x.writeConfig(ctx, reenroll); err != nil {
		return err
	}
	x.at(StepInit)
	csr, err := x.init(ctx)
	if err != nil {
		return err
	}
	x.at(StepCertificate)
	pin, err := x.certificate(ctx, csr, reenroll)
	if err != nil {
		return err
	}
	x.at(StepProbe)
	if err := x.probe(ctx); err != nil {
		return err
	}
	x.at(StepStart)
	return x.start(ctx, pin)
}

// ReinstallOptions are the reinstall-agent switches (03 §4.3).
type ReinstallOptions struct {
	RenewCertificate bool
	ResetStore       bool
	// BundledVersion installs the version built with this claudam-control
	// instead of the one the agent runs now.
	BundledVersion bool
}

// ErrVersionUnavailable means the program a reinstall would install is not
// in the program library (or the agent's version is not known yet).
var ErrVersionUnavailable = errors.New("agent version unavailable for reinstall")

// ReinstallVersion picks the program a reinstall installs (04 §10.4): the
// version the agent last reported in /v1/info, or with bundled the one
// built with this claudam-control. A reinstall skips the upgrade trial, so the
// default never changes the version.
func (e *Enroller) ReinstallVersion(ctx context.Context, host string, bundled bool) (artifacts.Artifact, error) {
	if bundled {
		art, err := artifacts.ForInstall(ctx, e.o.DB, e.o.PreferredVersion)
		if errors.Is(err, pg.ErrNotFound) {
			return art, fmt.Errorf("%w: no agent program registered", ErrVersionUnavailable)
		}
		return art, err
	}
	a, err := e.o.DB.GetAgent(ctx, host)
	if err != nil {
		return artifacts.Artifact{}, err
	}
	if a.Version == "" {
		return artifacts.Artifact{}, fmt.Errorf("%w: the agent has not reported its version yet; set bundledVersion to install %s", ErrVersionUnavailable, e.o.PreferredVersion)
	}
	art, err := artifacts.Get(ctx, e.o.DB, a.Version)
	if errors.Is(err, pg.ErrNotFound) {
		return art, fmt.Errorf("%w: the agent's version %s is not in the program library; set bundledVersion to install %s", ErrVersionUnavailable, a.Version, e.o.PreferredVersion)
	}
	return art, err
}

// Reinstall runs 04 §10.4 over SSH with the control-plane key.
func (e *Enroller) Reinstall(ctx context.Context, host string, o ReinstallOptions) error {
	if !e.lock(host) {
		return ErrBusy
	}
	defer e.unlock(host)
	return e.reinstall(ctx, host, o)
}

// StartReinstall takes the host's lock now and runs Reinstall in the
// background with it held: a second request is refused with ErrBusy
// before the first is answered, and Busy is true from the answer on.
func (e *Enroller) StartReinstall(ctx context.Context, host string, o ReinstallOptions) error {
	if !e.lock(host) {
		return ErrBusy
	}
	go func() {
		defer e.unlock(host)
		_ = e.reinstall(ctx, host, o)
	}()
	return nil
}

func (e *Enroller) reinstall(ctx context.Context, host string, o ReinstallOptions) (err error) {
	h, err := e.o.DB.GetHost(ctx, host)
	if err != nil {
		return err
	}
	x := &run{e: e, h: h, setter: func(step string) {
		_ = e.o.DB.SetEnrollment(context.WithoutCancel(ctx), host, h.Phase, "Reinstall/"+step, "")
	}}
	installed := ""
	defer func() {
		if x.r != nil {
			_ = x.r.Close()
		}
		bg := context.WithoutCancel(ctx)
		if err != nil {
			_ = e.o.DB.SetEnrollment(bg, host, h.Phase, "Reinstall/"+x.step, err.Error())
			_ = e.o.DB.AddEvent(bg, &host, resources.LevelWarning, resources.EvCPHostEnrollFailed, resources.KindHostConfig, host,
				"agent reinstall failed at "+x.step+": "+err.Error(), map[string]any{"step": x.step, "error": err.Error(), "reinstall": true})
			return
		}
		_ = e.o.DB.SetEnrollment(bg, host, h.Phase, "Reinstall/"+StepDone, "")
		_ = e.o.DB.AddEvent(bg, &host, resources.LevelInfo, resources.EvCPAgentReinstalled, resources.KindHostConfig, host,
			"agent reinstalled", map[string]any{"version": installed, "bundledVersion": o.BundledVersion, "renewCertificate": o.RenewCertificate, "resetStore": o.ResetStore})
		if e.o.Kick != nil {
			e.o.Kick(host)
		}
	}()
	art, err := e.ReinstallVersion(ctx, host, o.BundledVersion)
	if err != nil {
		return err
	}
	data, err := e.load(art)
	if err != nil {
		return err
	}
	installed = art.Version
	x.at(StepKeyLogin)
	x.r, err = Dial(ctx, net.JoinHostPort(h.Address, strconv.Itoa(h.SSHPort)), ssh.PublicKeys(e.o.Keys.SSHSigner), h.SSHHostKeyFPs, e.o.DialTimeout)
	if err != nil {
		return err
	}
	if x.l, err = x.layout(ctx); err != nil {
		return err
	}
	if x.l.Legacy && o.RenewCertificate {
		return ErrLegacyLayout
	}
	x.at(StepStopAgent)
	if _, err := x.r.Run(ctx, "systemctl stop "+x.unit(), nil); err != nil {
		return err
	}
	x.at(StepUploadAgent)
	if err := x.upload(ctx, art, data, true); err != nil {
		return err
	}
	if _, err := x.r.Run(ctx, "rm -f "+x.p(x.l.Upgrade()+"/trial.json"), nil); err != nil {
		return err
	}
	if o.ResetStore {
		x.at(StepResetStore)
		// Kept aside, not deleted (04 §10.4).
		suffix := ".reset-" + e.o.Now().UTC().Format("20060102T150405Z")
		db := x.l.DB()
		cmd := "set -e; for f in " + x.p(db) + " " + x.p(db+"-wal") + " " + x.p(db+"-shm") +
			"; do if [ -e \"$f\" ]; then mv -f \"$f\" \"$f" + suffix + "\"; fi; done"
		if _, err := x.r.Run(ctx, cmd, nil); err != nil {
			return err
		}
	}
	pin := ""
	if o.RenewCertificate {
		x.at(StepInit)
		csr, err := x.init(ctx)
		if err != nil {
			return err
		}
		x.at(StepCertificate)
		if pin, err = x.certificate(ctx, csr, true); err != nil {
			return err
		}
	} else {
		a, err := e.o.DB.GetAgent(ctx, host)
		if err != nil {
			return err
		}
		pin = a.CertPin
	}
	x.at(StepStart)
	return x.start(ctx, pin)
}

func (e *Enroller) artifact(ctx context.Context) (artifacts.Artifact, []byte, error) {
	art, err := artifacts.ForInstall(ctx, e.o.DB, e.o.PreferredVersion)
	if err != nil {
		return art, nil, fmt.Errorf("no agent program registered: %w", err)
	}
	data, err := e.load(art)
	return art, data, err
}

// load reads a registered program and checks it against the library.
func (e *Enroller) load(art artifacts.Artifact) ([]byte, error) {
	if !versionRe.MatchString(art.Version) {
		return nil, fmt.Errorf("agent version %q is malformed", art.Version)
	}
	data, err := os.ReadFile(art.Path)
	if err != nil {
		return nil, err
	}
	if sha := sha256Hex(data); sha != art.SHA256 {
		return nil, fmt.Errorf("agent program %s changed on disk (%s, registered %s)", art.Version, sha, art.SHA256)
	}
	return data, nil
}

var versionRe = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.+-]{0,63}$`)

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// installKey logs in once with the password and appends the control-plane
// public key unless it is already there (step 2). The key is matched by
// its type and base64 only, so a key installed under its old comment
// (cc-control, before 08 rule 3.5) is not added a second time.
func (e *Enroller) installKey(ctx context.Context, addr string, h pg.Host, password []byte) error {
	r, err := Dial(ctx, addr, ssh.Password(string(password)), h.SSHHostKeyFPs, e.o.DialTimeout)
	if err != nil {
		return err
	}
	defer r.Close()
	f := q(e.o.Root + authorizedKeys)
	cmd := "set -e; k=$(cat); kb=$(printf '%s' \"$k\" | cut -d ' ' -f 1-2); if [ -f " + f + " ] && grep -qF -e \"$kb\" " + f + "; then exit 0; fi; printf '%s\\n' \"$k\" >> " + f
	_, err = r.Run(ctx, cmd, []byte(strings.TrimSpace(e.o.Keys.SSHPublic)))
	return err
}

// q single-quotes a value for the remote shell.
func q(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func (x *run) p(path string) string { return q(x.e.o.Root + path) }

// layout tells the host's agent layout the way `claudam-agent probe` does
// (config.Detect): the new one when its agent.yaml is there, the old one
// when only the old one's is (04 §15.1).
func (x *run) layout(ctx context.Context) (config.Paths, error) {
	nw, old := config.Paths{}, config.Paths{Legacy: true}
	out, err := x.r.Run(ctx, "if [ -e "+x.p(nw.AgentYAML())+" ]; then echo new; elif [ -e "+x.p(old.AgentYAML())+
		" ]; then echo old; else echo new; fi", nil)
	if err != nil {
		return nw, err
	}
	switch strings.TrimSpace(string(out)) {
	case "new":
		return nw, nil
	case "old":
		return old, nil
	}
	return nw, errors.New("reading the agent layout: unexpected output")
}

// legacyPresent reports whether anything of the old layout's configuration
// is on the host (config.LegacyPresent, which makes init refuse).
func (x *run) legacyPresent(ctx context.Context) (bool, error) {
	out, err := x.r.Run(ctx, "if [ -e "+x.p(config.Paths{Legacy: true}.EtcDir())+" ]; then echo yes; else echo no; fi", nil)
	if err != nil {
		return false, err
	}
	switch strings.TrimSpace(string(out)) {
	case "yes":
		return true, nil
	case "no":
		return false, nil
	}
	return false, errors.New("reading the agent layout: unexpected output")
}

// unit is the agent's service unit in the host's layout.
func (x *run) unit() string { return x.l.AgentUnit() + ".service" }

// remoteSHA returns the sha256 of a remote file, or "" when it is absent.
func (x *run) remoteSHA(ctx context.Context, path string) (string, error) {
	out, err := x.r.Run(ctx, "if [ -f "+x.p(path)+" ]; then sha256sum "+x.p(path)+"; fi", nil)
	if err != nil {
		return "", err
	}
	f := strings.Fields(string(out))
	if len(f) == 0 {
		return "", nil
	}
	return f[0], nil
}

var errDiffers = errors.New("differs")

// writeFile installs data at path with mode unless the content is already
// there. With keep, an existing different file is an error.
func (x *run) writeFile(ctx context.Context, path, mode string, data []byte, keep bool) error {
	_, err := x.putFile(ctx, path, mode, data, keep)
	return err
}

// putFile is writeFile that also reports whether it wrote the content.
func (x *run) putFile(ctx context.Context, path, mode string, data []byte, keep bool) (bool, error) {
	want := sha256Hex(data)
	have, err := x.remoteSHA(ctx, path)
	if err != nil {
		return false, err
	}
	if have == want {
		_, err := x.r.Run(ctx, "chmod "+mode+" "+x.p(path), nil)
		return false, err
	}
	if have != "" && keep {
		return false, fmt.Errorf("%s: %w from what the control plane would write", path, errDiffers)
	}
	tmp := x.p(path + ".claudam-tmp")
	dir := path[:strings.LastIndex(path, "/")]
	cmd := "set -e; umask 077; mkdir -p " + x.p(dir) + "; cat > " + tmp + "; chmod " + mode + " " + tmp + "; mv -f " + tmp + " " + x.p(path)
	if _, err := x.r.Run(ctx, cmd, data); err != nil {
		return true, err
	}
	got, err := x.remoteSHA(ctx, path)
	if err != nil {
		return true, err
	}
	if got != want {
		return true, fmt.Errorf("%s: written content does not verify (%s)", path, got)
	}
	return true, nil
}

func (x *run) readFile(ctx context.Context, path string) ([]byte, error) {
	return x.r.Run(ctx, "if [ -f "+x.p(path)+" ]; then cat "+x.p(path)+"; fi", nil)
}

// upload is step 4 (or the reinstall's switch with relink).
func (x *run) upload(ctx context.Context, art artifacts.Artifact, data []byte, relink bool) error {
	releases, current, confirmed := x.l.Releases(), x.l.Current(), x.l.LastConfirmed()
	dir := releases + "/" + art.Version
	if _, err := x.r.Run(ctx, "set -e; mkdir -p "+x.p(releases)+"; chmod 0755 "+x.p(x.l.ReleaseDir())+" "+x.p(releases), nil); err != nil {
		return err
	}
	if err := x.writeFile(ctx, dir+"/"+x.l.Program(), "0755", data, false); err != nil {
		return err
	}
	if err := x.writeFile(ctx, dir+"/"+x.l.Program()+".sig", "0644", []byte(art.Signature+"\n"), false); err != nil {
		return err
	}
	var cmd string
	if relink {
		// The agent is stopped during a reinstall; no atomic swap needed.
		cmd = "set -e; ln -sfn " + x.p(dir) + " " + x.p(current) + "; ln -sfn " + x.p(dir) + " " + x.p(confirmed)
	} else {
		cmd = "set -e; [ -L " + x.p(current) + " ] || ln -s " + x.p(dir) + " " + x.p(current) +
			"; [ -L " + x.p(confirmed) + " ] || ln -s " + x.p(dir) + " " + x.p(confirmed)
	}
	_, err := x.r.Run(ctx, cmd, nil)
	return err
}

// installUnits is step 5.
func (x *run) installUnits(ctx context.Context) error {
	if _, err := x.writeUnitFiles(ctx); err != nil {
		return err
	}
	_, err := x.r.Run(ctx, "set -e; systemctl daemon-reload; systemctl enable claudam-fw-guard.service", nil)
	return err
}

// writeUnitFiles installs the rollback scripts and the units of the new
// layout and reports whether it wrote any.
func (x *run) writeUnitFiles(ctx context.Context) (bool, error) {
	if _, err := x.r.Run(ctx, "set -e; mkdir -p "+x.p(libDir)+"; chmod 0755 "+x.p(libDir), nil); err != nil {
		return false, err
	}
	wrote := false
	for _, f := range agentfiles.Files {
		data, err := agentfiles.FS.ReadFile(f.Name)
		if err != nil {
			return wrote, err
		}
		w, err := x.putFile(ctx, f.Path, f.Mode, data, false)
		wrote = wrote || w
		if err != nil {
			return wrote, err
		}
	}
	return wrote, nil
}

// AgentYAML renders agent.yaml for a host (04 §1).
func AgentYAML(h pg.Host, pveFP string) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "# written by claudam-control at enrollment; the agent never changes it\n")
	fmt.Fprintf(&b, "schema: 1\nnode: %s\nhostNumber: %d\npublicAddress: %s\nwanBridge: %s\n", h.Name, h.HostNumber, h.Address, h.WANBridge)
	fmt.Fprintf(&b, "listen: [%q, %q]\ncanaryPort: 9444\n", net.JoinHostPort(h.Address, "9443"), "127.0.0.1:9443")
	fmt.Fprintf(&b, "pve:\n  endpoint: https://127.0.0.1:8006\n  tokenFile: /etc/claudam-agent/pve-token\n  certFingerprint: %q\n", pveFP)
	fmt.Fprintf(&b, "dataDir: /var/lib/claudam-agent\nreleaseDir: /opt/claudam-agent\n")
	return b.Bytes()
}

// writeConfig is step 6.
func (x *run) writeConfig(ctx context.Context, reenroll bool) error {
	k := x.e.o.Keys
	if _, err := x.r.Run(ctx, "set -e; mkdir -p "+x.p(tlsDir)+"; chmod 0700 "+x.p(etcDir)+" "+x.p(tlsDir), nil); err != nil {
		return err
	}
	// The identity is written once (invariant 2); a different file means
	// this is not the host that was registered.
	if err := x.writeFile(ctx, agentYAMLPath, "0600", AgentYAML(x.h, x.h.PVECertFP), true); err != nil {
		return err
	}
	ctl, _ := json.Marshal(map[string]any{"controllerId": k.Inst().ControllerID, "epoch": k.Inst().Epoch, "pins": []string{k.ClientPin()}})
	ctl = append(ctl, '\n')
	write := reenroll
	if !reenroll {
		have, err := x.remoteSHA(ctx, controllerPath)
		if err != nil {
			return err
		}
		// Afterwards the agent owns it (renewal, takeover).
		write = have == ""
	}
	if write {
		if err := x.writeFile(ctx, controllerPath, "0600", ctl, false); err != nil {
			return err
		}
		if err := x.e.o.DB.SetControllerPins(ctx, x.h.Name, []string{k.ClientPin()}); err != nil {
			return err
		}
	}
	if err := x.writeFile(ctx, controlCAPath, "0644", k.ControlCA.CertPEM, false); err != nil {
		return err
	}
	if err := x.writeFile(ctx, agentCAPath, "0644", k.AgentCA.CertPEM, false); err != nil {
		return err
	}
	return x.writeFile(ctx, releasePubPath, "0444", k.ReleasePublicPEM(), false)
}

func (x *run) agentCmd(sub string) string {
	cmd := x.p(x.l.Current()+"/"+x.l.Program()) + " " + sub
	if x.e.o.Root != "" {
		cmd += " --root " + q(x.e.o.Root)
	}
	return cmd
}

// init is step 7: returns the certificate request.
func (x *run) init(ctx context.Context) ([]byte, error) {
	out, err := x.r.Run(ctx, x.agentCmd("init"), nil)
	if err != nil {
		return nil, err
	}
	var res struct {
		CSR      string   `json:"csr"`
		Warnings []string `json:"warnings"`
	}
	if err := json.Unmarshal(out, &res); err != nil || res.CSR == "" {
		return nil, errors.New("claudam-agent init: unexpected output")
	}
	for _, w := range res.Warnings {
		x.e.o.Log.Warn("claudam-agent init", "host", x.h.Name, "warning", w)
	}
	return []byte(res.CSR), nil
}

// certificate is step 8: an existing certificate is kept when it is ours,
// for this key, and not close to expiry; otherwise only the public key of
// the request is signed.
func (x *run) certificate(ctx context.Context, csrPEM []byte, renew bool) (string, error) {
	now := x.e.o.Now()
	ca := x.e.o.Keys.AgentCA
	if !renew {
		cur, err := x.readFile(ctx, agentCertPath)
		if err != nil {
			return "", err
		}
		if len(cur) > 0 && pki.SignedBy(cur, ca.CertPEM, pki.ServerAuth, now) == nil && samePublicKey(cur, csrPEM) {
			if c, err := pki.ParseCert(cur); err == nil && c.NotAfter.Sub(now) > 30*24*time.Hour {
				pin := pki.Pin(c)
				return pin, x.e.o.DB.SetAgentPin(ctx, x.h.Name, pin, c.NotAfter)
			}
		}
	}
	certPEM, err := pki.SignCSR(ca, csrPEM, keys.AgentLeafSpec(x.h.Name, x.h.Address), now)
	if err != nil {
		return "", err
	}
	if err := x.writeFile(ctx, agentCertPath, "0644", certPEM, false); err != nil {
		return "", err
	}
	c, err := pki.ParseCert(certPEM)
	if err != nil {
		return "", err
	}
	pin := pki.Pin(c)
	return pin, x.e.o.DB.SetAgentPin(ctx, x.h.Name, pin, c.NotAfter)
}

func samePublicKey(certPEM, csrPEM []byte) bool {
	c, err := pki.ParseCert(certPEM)
	if err != nil {
		return false
	}
	b, _ := pem.Decode(csrPEM)
	if b == nil {
		return false
	}
	csr, err := x509.ParseCertificateRequest(b.Bytes)
	if err != nil {
		return false
	}
	a, err1 := x509.MarshalPKIXPublicKey(c.PublicKey)
	bb, err2 := x509.MarshalPKIXPublicKey(csr.PublicKey)
	return err1 == nil && err2 == nil && bytes.Equal(a, bb)
}

// ProbeFailure is a probe whose required checks failed.
type ProbeFailure struct {
	Failed []string
}

func (e *ProbeFailure) Error() string {
	return "preflight failed: " + strings.Join(e.Failed, ", ")
}

// probe is step 9.
func (x *run) probe(ctx context.Context) error {
	sub := "probe"
	if x.e.o.RecordDir != "" {
		if _, err := x.r.Run(ctx, "set -e; rm -rf "+x.p(recordTmp(x.l))+"; mkdir -p "+x.p(recordTmp(x.l)), nil); err != nil {
			return err
		}
		sub += " --record " + x.p(recordTmp(x.l))
	}
	out, err := x.r.Run(ctx, x.agentCmd(sub), nil)
	if err != nil {
		return err
	}
	if x.e.o.RecordDir != "" {
		// A failed fetch does not fail the enrollment.
		if err := x.fetchRecordings(ctx); err != nil {
			x.e.o.Log.Warn("fetching probe recordings", "host", x.h.Name, "err", err)
		}
	}
	var rep struct {
		Node   string `json:"node"`
		Pass   bool   `json:"pass"`
		Checks []struct {
			ID       string `json:"id"`
			Required bool   `json:"required"`
			Result   string `json:"result"`
		} `json:"checks"`
	}
	if err := json.Unmarshal(out, &rep); err != nil {
		return errors.New("claudam-agent probe: unexpected output")
	}
	x.report = json.RawMessage(bytes.TrimSpace(out))
	if rep.Node != x.h.Name {
		return fmt.Errorf("preflight ran for node %q, registered as %q", rep.Node, x.h.Name)
	}
	var failed []string
	for _, c := range rep.Checks {
		if c.Required && c.Result == "Fail" {
			failed = append(failed, c.ID)
		}
	}
	if !rep.Pass || len(failed) > 0 {
		return &ProbeFailure{Failed: failed}
	}
	return nil
}

// fetchRecordings copies the probe's recordings to RecordDir, redacting
// them once more on this side.
func (x *run) fetchRecordings(ctx context.Context) error {
	return x.fetchRecordingsFrom(ctx, recordTmp(x.l), "")
}

// fetchRecordingsFrom copies the recordings in the remote directory src to
// RecordDir/<host>/<time><suffix>/ and removes src.
func (x *run) fetchRecordingsFrom(ctx context.Context, src, suffix string) error {
	out, err := x.r.Run(ctx, "tar -C "+x.p(src)+" -cf - .", nil)
	if err != nil {
		return err
	}
	dst := filepath.Join(x.e.o.RecordDir, x.h.Name, x.e.o.Now().UTC().Format("20060102T150405Z")+suffix)
	if err := os.MkdirAll(dst, 0o700); err != nil {
		return err
	}
	tr := tar.NewReader(bytes.NewReader(out))
	n := 0
	for {
		hd, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		name := filepath.Base(hd.Name)
		if hd.Typeflag != tar.TypeReg || !strings.HasSuffix(name, ".json") || hd.Size > 4<<20 {
			continue
		}
		b, err := io.ReadAll(io.LimitReader(tr, 4<<20))
		if err != nil {
			return err
		}
		var rec probe.Recording
		if json.Unmarshal(b, &rec) != nil {
			continue
		}
		rec.Body = probe.Redact(rec.Body)
		b, _ = json.MarshalIndent(rec, "", "  ")
		if err := os.WriteFile(filepath.Join(dst, name), append(b, '\n'), 0o600); err != nil {
			return err
		}
		n++
	}
	_, _ = x.r.Run(ctx, "rm -rf "+x.p(src), nil)
	x.e.o.Log.Info("probe recordings fetched", "host", x.h.Name, "files", n, "dir", dst)
	return nil
}

// start is step 10.
func (x *run) start(ctx context.Context, pin string) error {
	if _, err := x.r.Run(ctx, "set -e; systemctl daemon-reload; systemctl enable "+x.unit()+"; systemctl restart "+x.unit(), nil); err != nil {
		return err
	}
	if x.e.o.VerifyAgent == nil {
		return nil
	}
	deadline := time.Now().Add(x.e.o.AgentWait)
	for {
		err := x.e.o.VerifyAgent(ctx, x.h, pin)
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("agent not reachable on 9443: %w", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// scrub removes the password from a message, should any library ever echo
// it.
func scrub(msg string, password []byte) string {
	if len(password) > 0 {
		msg = strings.ReplaceAll(msg, string(password), "<redacted>")
	}
	return msg
}
