// Package upgrade is the agent's minimal upgrade channel (04 §11, 06 M2):
// switch `current` to a staged release under a trial timer, restart, and
// let the independent rollback script undo it when the new version does not
// get confirmed. The full trial hardening is M7.
package upgrade

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"claudam/internal/agent/config"
	"claudam/internal/agent/executors/host"
	"claudam/internal/faults"
	"claudam/internal/pki"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
)

// Unit names (04 §2) come from the layout (config.Paths): an agent on a
// host whose layout is not migrated yet uses the cc- units the installed
// rollback script knows (08 rule 3.5).
const (
	TrialTimeout = 600 * time.Second
	DrainTimeout = 5 * time.Minute
)

// Trial is trial.json (04 §11): one key per line, string values, so the
// rollback script can read it with sed.
type Trial struct {
	Version        string
	SHA256         string
	Previous       string
	BootID         string
	TimeoutSeconds int
	StartedAt      string
}

func (t Trial) marshal() []byte {
	var b bytes.Buffer
	b.WriteString("{\n")
	kv := [][2]string{{"version", t.Version}, {"sha256", t.SHA256}, {"previous", t.Previous}, {"bootId", t.BootID},
		{"timeoutSeconds", strconv.Itoa(t.TimeoutSeconds)}, {"startedAt", t.StartedAt}}
	for i, p := range kv {
		k, _ := json.Marshal(p[0])
		v, _ := json.Marshal(p[1])
		fmt.Fprintf(&b, "  %s: %s", k, v)
		if i < len(kv)-1 {
			b.WriteString(",")
		}
		b.WriteString("\n")
	}
	b.WriteString("}\n")
	return b.Bytes()
}

func parseTrial(b []byte) (Trial, error) {
	var m map[string]string
	if err := json.Unmarshal(b, &m); err != nil {
		return Trial{}, err
	}
	n, _ := strconv.Atoi(m["timeoutSeconds"])
	return Trial{Version: m["version"], SHA256: m["sha256"], Previous: m["previous"], BootID: m["bootId"],
		TimeoutSeconds: n, StartedAt: m["startedAt"]}, nil
}

// Upgrader implements agent.Upgrader.
type Upgrader struct {
	Paths   config.Paths
	Run     host.Runner
	Engine  *reconcile.Engine
	Clock   reconcile.Clock
	Version string // the running version
	BootID  func() (string, error)

	mu       sync.Mutex
	trial    *Trial
	trialAt  time.Duration // monotonic time this process saw the trial
	starting bool
}

func (u *Upgrader) trialPath() string { return filepath.Join(u.Paths.Upgrade(), "trial.json") }

func (u *Upgrader) systemctl(ctx context.Context, args ...string) (string, error) {
	out, err := u.Run.Run(ctx, nil, "systemctl", args...)
	return strings.TrimSpace(string(out)), err
}

func (u *Upgrader) active(ctx context.Context, unit string) bool {
	out, err := u.systemctl(ctx, "is-active", unit)
	return err == nil && out == "active"
}

// Recover runs at startup. With a trial.json naming the running version
// the agent is in trial mode: mutations stay held until confirmation. A
// trial.json naming another version is left to the rollback script.
func (u *Upgrader) Recover(ctx context.Context) error {
	b, err := os.ReadFile(u.trialPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	t, err := parseTrial(b)
	if err != nil {
		return fmt.Errorf("trial.json: %w", err)
	}
	if t.Version != u.Version {
		return nil
	}
	if confirmed, err := os.Readlink(u.Paths.LastConfirmed()); err == nil && filepath.Base(confirmed) == t.Version {
		// A confirmation was cut short after last-confirmed moved
		// (upgrade:confirmed): finish it instead of a second trial with no
		// timer left behind it.
		_, _ = u.systemctl(ctx, "stop", u.Paths.TrialUnit()+".timer")
		if err := os.Remove(u.trialPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		u.prune(t.Version, t.Previous)
		return nil
	}
	u.mu.Lock()
	u.trial, u.trialAt = &t, u.Clock.Mono()
	u.mu.Unlock()
	if u.Engine != nil {
		u.Engine.Hold(true)
	}
	faults.Point("upgrade:trial")
	return nil
}

// Attach installs the engine once the agent runtime exists (Recover runs
// before it, so that a failing startup can still roll back).
func (u *Upgrader) Attach(e *reconcile.Engine) {
	u.Engine = e
	if _, _, ok := u.Trial(); ok {
		e.Hold(true)
	}
}

// InTrial reports whether this process is the version under trial.
func (u *Upgrader) InTrial() bool {
	_, _, ok := u.Trial()
	return ok
}

// SelfCheckFailed starts the rollback unit; the caller exits afterwards
// (04 §11: "任一项失败：主动启动回滚单元后退出").
func (u *Upgrader) SelfCheckFailed(ctx context.Context) {
	u.mu.Lock()
	inTrial := u.trial != nil
	u.mu.Unlock()
	if inTrial {
		_, _ = u.systemctl(ctx, "start", "--no-block", u.Paths.RollbackUnit())
	}
}

// Trial implements agent.Upgrader.
func (u *Upgrader) Trial() (string, time.Duration, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.trial == nil {
		return "", 0, false
	}
	rem := time.Duration(u.trial.TimeoutSeconds)*time.Second - (u.Clock.Mono() - u.trialAt)
	return u.trial.Version, max(rem, 0), true
}

// Start implements agent.Upgrader: Draining → Trial → restart.
func (u *Upgrader) Start(ctx context.Context, rel resources.AgentRelease) error {
	u.mu.Lock()
	if u.starting || u.trial != nil {
		u.mu.Unlock()
		return errors.New("an upgrade is already in progress")
	}
	u.starting = true
	u.mu.Unlock()
	ok := false
	defer func() {
		u.mu.Lock()
		u.starting = false
		u.mu.Unlock()
		if !ok {
			u.Engine.Hold(false)
		}
	}()

	dir := filepath.Join(u.Paths.Releases(), rel.Version)
	if err := checkSHA(filepath.Join(dir, u.Paths.Program()), rel.SHA256); err != nil {
		return err
	}
	if err := u.Engine.Drain(ctx, DrainTimeout); err != nil {
		return fmt.Errorf("draining: %w", err)
	}
	faults.Point("upgrade:staged")
	prev, err := os.Readlink(u.Paths.LastConfirmed())
	if err != nil {
		return fmt.Errorf("last-confirmed: %w", err)
	}
	boot, err := u.BootID()
	if err != nil {
		return err
	}
	t := Trial{Version: rel.Version, SHA256: rel.SHA256, Previous: filepath.Base(prev), BootID: boot,
		TimeoutSeconds: int(TrialTimeout / time.Second), StartedAt: u.Clock.Now().UTC().Format(time.RFC3339)}
	if err := os.MkdirAll(u.Paths.Upgrade(), 0o700); err != nil {
		return err
	}
	if err := pki.WriteFileAtomic(u.trialPath(), t.marshal(), 0o600); err != nil {
		return err
	}
	// A leftover transient unit from an earlier trial would make
	// systemd-run fail.
	_, _ = u.systemctl(ctx, "stop", u.Paths.TrialUnit()+".timer")
	_, _ = u.systemctl(ctx, "reset-failed", u.Paths.TrialUnit()+".timer", u.Paths.TrialUnit()+".service")
	_, err = u.Run.Run(ctx, nil, "systemd-run", "--unit="+u.Paths.TrialUnit(), "--on-active="+strconv.Itoa(t.TimeoutSeconds),
		"--timer-property=AccuracySec=1s", "/bin/systemctl", "start", "--no-block", u.Paths.RollbackUnit())
	if err != nil || !u.active(ctx, u.Paths.TrialUnit()+".timer") {
		_ = os.Remove(u.trialPath())
		_, _ = u.systemctl(ctx, "stop", u.Paths.TrialUnit()+".timer")
		return fmt.Errorf("trial timer is not running: %v", err)
	}
	faults.Point("upgrade:timer-started")
	if err := swapLink(u.Paths, u.Paths.Current(), dir); err != nil {
		_ = os.Remove(u.trialPath())
		_, _ = u.systemctl(ctx, "stop", u.Paths.TrialUnit()+".timer")
		return err
	}
	ok = true
	faults.Point("upgrade:switched")
	// The restart kills this process; the new version takes over.
	_, err = u.systemctl(ctx, "restart", "--no-block", u.Paths.AgentUnit())
	return err
}

// Confirm implements agent.Upgrader.
func (u *Upgrader) Confirm(ctx context.Context, version, sha string) error {
	u.mu.Lock()
	t := u.trial
	u.mu.Unlock()
	if t == nil {
		return errors.New("no trial in progress")
	}
	if t.Version != version || t.SHA256 != sha {
		return fmt.Errorf("trial is for %s %s", t.Version, t.SHA256)
	}
	_, _ = u.systemctl(ctx, "stop", u.Paths.TrialUnit()+".timer")
	if u.active(ctx, u.Paths.TrialUnit()+".timer") {
		return errors.New("trial timer is still running")
	}
	cur, err := os.Readlink(u.Paths.Current())
	if err != nil {
		return err
	}
	if err := swapLink(u.Paths, u.Paths.LastConfirmed(), cur); err != nil {
		return err
	}
	faults.Point("upgrade:confirmed")
	if err := os.Remove(u.trialPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	u.mu.Lock()
	u.trial = nil
	u.mu.Unlock()
	u.Engine.Hold(false)
	u.prune(filepath.Base(cur), t.Previous)
	return nil
}

// prune keeps only the current and the previous release directories.
func (u *Upgrader) prune(keep ...string) {
	ents, err := os.ReadDir(u.Paths.Releases())
	if err != nil {
		return
	}
	k := map[string]bool{}
	for _, v := range keep {
		k[v] = true
	}
	var drop []string
	for _, e := range ents {
		if e.IsDir() && !k[e.Name()] {
			drop = append(drop, e.Name())
		}
	}
	sort.Strings(drop)
	for _, d := range drop {
		_ = os.RemoveAll(filepath.Join(u.Paths.Releases(), d))
	}
}

// swapLink points link at target atomically, through a temporary link
// named after the layout ("current.claudam-new", "current.cc-new").
func swapLink(p config.Paths, link, target string) error {
	tmp := link + p.NewSuffix()
	_ = os.Remove(tmp)
	if err := os.Symlink(target, tmp); err != nil {
		return err
	}
	return os.Rename(tmp, link)
}

func checkSHA(path, want string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return fmt.Errorf("release %s: digest %s, want %s", path, got, want)
	}
	return nil
}

// ReadFailed reads failed.json: one JSON object per line (04 §11).
func ReadFailed(path string) ([]map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []map[string]string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var m map[string]string
		if json.Unmarshal([]byte(line), &m) == nil {
			out = append(out, m)
		}
	}
	return out, sc.Err()
}
