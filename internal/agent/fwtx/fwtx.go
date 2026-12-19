// Package fwtx is the agent side of the host firewall transaction (01 §5.3,
// 04 §9): snapshot the two firewall files, arm an independent rollback
// timer, write the rule set, wait for it to take effect, and accept the
// control plane's confirmation only after re-checking everything under the
// lock shared with the rollback script.
//
// The rollback itself is deploy/agent/fw-rollback.sh, run by a transient
// systemd timer, by claudam-fw-guard.service at boot, or by the agent; it never
// depends on this program. Safety timeouts use the monotonic clock.
package fwtx

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"claudam/internal/agent/actions"
	"claudam/internal/agent/config"
	"claudam/internal/agent/executors/host"
	"claudam/internal/agent/executors/pve"
	"claudam/internal/core"
	"claudam/internal/faults"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
)

// keepDirs is how many finished transaction directories are kept (04 §9.2).
const keepDirs = 10

// Manager runs transactions. One per agent.
type Manager struct {
	Paths  config.Paths
	Node   string
	WAN    string
	PVE    *pve.Client
	Run    host.Runner
	DB     *sqlite.DB
	Engine *reconcile.Engine
	Clock  reconcile.Clock
	Log    *slog.Logger
	// CanaryAddr is where the canary port listens (publicAddress:canaryPort).
	CanaryAddr string
	CanaryPort int
	// Timeout is the rollback timer (300 s); WriteBudget bounds steps 3 and
	// 4 (60 s); EffectWait bounds step 4 (30 s); Poll is the effect poll.
	Timeout     time.Duration
	WriteBudget time.Duration
	EffectWait  time.Duration
	Poll        time.Duration
	// LockWait bounds waiting for the transaction file lock.
	LockWait time.Duration
	// OnChange is called after the persisted state changed (publish status).
	OnChange func()

	mu       sync.Mutex
	armedAt  time.Duration // monotonic, in this process
	armedSet bool
	// adopted: the baseline adoption ran with a declaration in this
	// process (04 §9.5).
	adopted  bool
	canary   net.Listener
	canaryMu sync.Mutex
}

func (m *Manager) defaults() {
	if m.Timeout <= 0 {
		m.Timeout = resources.FirewallTxTimeout
	}
	if m.WriteBudget <= 0 {
		m.WriteBudget = resources.FirewallApplyWriteBudget
	}
	if m.EffectWait <= 0 {
		m.EffectWait = 30 * time.Second
	}
	if m.Poll <= 0 {
		m.Poll = time.Second
	}
	if m.LockWait <= 0 {
		m.LockWait = 120 * time.Second
	}
	if m.Log == nil {
		m.Log = slog.Default()
	}
}

// ---------- paths ----------

func (m *Manager) txRoot() string              { return m.Paths.FwTx() }
func (m *Manager) txDir(id string) string      { return filepath.Join(m.txRoot(), id) }
func (m *Manager) pendingLink() string         { return filepath.Join(m.txRoot(), "pending") }
func (m *Manager) hostFWPath() string          { return "/etc/pve/nodes/" + m.Node + "/host.fw" }
func (m *Manager) clusterFW() string           { return m.Paths.Abs("/etc/pve/firewall/cluster.fw") }
func (m *Manager) hostFW() string              { return m.Paths.Abs(m.hostFWPath()) }
func (m *Manager) timerUnit(id string) string  { return m.Paths.FwRollbackPrefix() + id }
func (m *Manager) clusterScope() string        { return "/cluster/firewall" }
func (m *Manager) hostScope() string           { return m.PVE.N("/firewall") }
func (m *Manager) resultFile(id string) string { return filepath.Join(m.txDir(id), "result") }

// pending returns the transaction id the pending link points to, or "".
func (m *Manager) pending() string {
	t, err := os.Readlink(m.pendingLink())
	if err != nil {
		return ""
	}
	return filepath.Base(t)
}

// result reads the first line of a transaction's result file.
func (m *Manager) result(id string) (string, bool) {
	b, err := os.ReadFile(m.resultFile(id))
	if err != nil {
		return "", false
	}
	line, _, _ := strings.Cut(string(b), "\n")
	return strings.TrimSpace(line), true
}

// ---------- errors ----------

// ErrPending is returned when a transaction is already open.
var ErrPending = errors.New("a firewall transaction is already pending")

// ---------- state ----------

func (m *Manager) row(ctx context.Context) (sqlite.FirewallRow, error) {
	var r sqlite.FirewallRow
	err := m.DB.View(ctx, func(tx *sqlite.Tx) error {
		var e error
		r, e = tx.GetFirewall()
		return e
	})
	return r, err
}

func (m *Manager) put(ctx context.Context, r sqlite.FirewallRow, events ...event) error {
	err := m.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		if err := tx.PutFirewall(r); err != nil {
			return err
		}
		for _, e := range events {
			if err := reconcile.AppendEvent(tx, e.code, resources.KindHostConfig, m.Node, e.msg, e.details); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		m.syncCanary(r.State)
		if m.OnChange != nil {
			m.OnChange()
		}
	}
	return err
}

type event struct {
	code    string
	msg     string
	details map[string]any
}

// State returns the persisted firewall state row.
func (m *Manager) State(ctx context.Context) (sqlite.FirewallRow, error) { return m.row(ctx) }

// Status renders status.firewall (02 §2.2).
func (m *Manager) Status(ctx context.Context, spec *resources.HostConfigSpec) (resources.FirewallStatus, error) {
	r, err := m.row(ctx)
	if err != nil {
		return resources.FirewallStatus{}, err
	}
	st := resources.FirewallStatus{State: r.State, BaselineDigest: r.BaselineDigest}
	if spec != nil {
		st.PendingChange = resources.FirewallDigest(spec) != r.BaselineDigest
		if !st.PendingChange && !spec.Names().Legacy && r.BaselineDigest != "" {
			// After the family migration the rules are the same but their
			// comments still carry the old prefix until a FirewallApply
			// (04 §15.4.5).
			st.PendingChange = m.legacyComments(ctx)
		}
	}
	if r.TxID != "" && (r.State == resources.FirewallArmed || r.State == resources.FirewallPendingConfirm) {
		st.Transaction = &resources.FirewallTxInfo{ID: r.TxID, State: r.State, Nonce: r.TxNonce, CanaryPort: m.CanaryPort,
			RulesDigest: r.TxRulesDigest, FirstEnable: r.TxPrevState == resources.FirewallDisabled}
	}
	if r.LastTxID != "" {
		st.LastTransaction = &resources.FirewallTxOutcome{ID: r.LastTxID, Result: r.LastTxResult, Reason: r.LastTxReason}
	}
	return st, nil
}

// legacyComments reports whether a host rule's comment starts with the
// old family's marker prefix ("cc:"). A failed read reports false: the
// flag is advice, the next pass reads again.
func (m *Manager) legacyComments(ctx context.Context) bool {
	rules, err := m.PVE.FirewallRules(ctx, m.hostScope())
	if err != nil {
		return false
	}
	for _, r := range rules {
		if strings.HasPrefix(r["comment"], core.CC.Mark("")) {
			return true
		}
	}
	return false
}

// TxView is GET /v1/firewall/transaction (03 §2.6).
type TxView struct {
	ID               string `json:"id"`
	State            string `json:"state"`
	Nonce            string `json:"nonce"`
	CanaryPort       int    `json:"canaryPort"`
	RulesDigest      string `json:"rulesDigest"`
	FirstEnable      bool   `json:"firstEnable"`
	RemainingSeconds int    `json:"remainingSeconds"`
}

// Transaction returns the open transaction, if any.
func (m *Manager) Transaction(ctx context.Context) (*TxView, error) {
	m.defaults()
	r, err := m.row(ctx)
	if err != nil {
		return nil, err
	}
	if r.TxID == "" || (r.State != resources.FirewallArmed && r.State != resources.FirewallPendingConfirm) || m.pending() != r.TxID {
		return nil, nil
	}
	m.mu.Lock()
	remaining := m.Timeout
	if m.armedSet {
		remaining = m.Timeout - (m.Clock.Mono() - m.armedAt)
	}
	m.mu.Unlock()
	if remaining < 0 {
		remaining = 0
	}
	return &TxView{ID: r.TxID, State: r.State, Nonce: r.TxNonce, CanaryPort: m.CanaryPort, RulesDigest: r.TxRulesDigest,
		FirstEnable: r.TxPrevState == resources.FirewallDisabled, RemainingSeconds: int(remaining / time.Second)}, nil
}

// ---------- reading the live rule set ----------

// Live reads what PVE has now.
func (m *Manager) Live(ctx context.Context) (resources.HostRuleSet, error) {
	rs := resources.HostRuleSet{}
	opts, err := m.PVE.FirewallOptions(ctx, m.clusterScope())
	if err != nil {
		return rs, err
	}
	rs.Options = opts
	if rs.Aliases, err = m.PVE.Aliases(ctx, m.clusterScope()); err != nil {
		return rs, err
	}
	for k, v := range rs.Aliases {
		rs.Aliases[k] = resources.AliasCIDRFromPVE(v)
	}
	rules, err := m.PVE.FirewallRules(ctx, m.hostScope())
	if err != nil {
		return rs, err
	}
	for _, r := range rules {
		rs.Rules = append(rs.Rules, resources.HostRuleFromPVE(r))
	}
	return rs, nil
}

// kernelHasRules looks for the host input chain accepting 9443 and 8006
// in `iptables -S`. The exact wording on PVE is still to be verified
// (04 §13 #7): only the chain name and --dport values are relied on.
func kernelHasRules(out string) bool {
	has := map[string]bool{}
	for _, l := range strings.Split(out, "\n") {
		if !strings.HasPrefix(l, "-A PVEFW-HOST-IN") {
			continue
		}
		for _, p := range []string{"9443", "8006"} {
			if strings.Contains(l, "--dport "+p+" ") || strings.HasSuffix(l, "--dport "+p) {
				has[p] = true
			}
		}
	}
	return has["9443"] && has["8006"]
}

// enforcement is what `pve-firewall status` and `iptables -S` show.
// pending: status reports changes the daemon has not applied yet; it
// compiles the current files and compares them with the kernel (07 §2.1).
type enforcement struct {
	running, enabled, pending, kernel bool
}

func (m *Manager) enforcement(ctx context.Context) (e enforcement) {
	if out, err := m.Run.Run(ctx, nil, "pve-firewall", "status"); err == nil {
		s := string(out)
		e.running = strings.Contains(s, "/running")
		e.enabled = strings.Contains(s, "enabled/")
		e.pending = strings.Contains(s, "(pending changes)")
	}
	if out, err := m.Run.Run(ctx, nil, "iptables", "-S"); err == nil {
		e.kernel = kernelHasRules(string(out))
	}
	return
}

// Enforced reports whether pve-firewall runs, is enabled and the kernel
// holds the base rules.
func (m *Manager) Enforced(ctx context.Context) (running, enabled, kernel bool) {
	e := m.enforcement(ctx)
	return e.running, e.enabled, e.kernel
}

// ---------- files ----------

func writeSync(path string, data []byte, mode os.FileMode) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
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
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	_ = d.Sync()
	return nil
}

func snapshot(src, dir, name string) error {
	b, err := os.ReadFile(src)
	if errors.Is(err, os.ErrNotExist) {
		return writeSync(filepath.Join(dir, name+".absent"), nil, 0o600)
	}
	if err != nil {
		return err
	}
	return writeSync(filepath.Join(dir, name+".before"), b, 0o600)
}

// lock takes the transaction lock shared with fw-rollback.sh (flock(2) on
// fw-tx/.lock; the script uses flock(1) on the same file).
func (m *Manager) lock(ctx context.Context) (func(), error) {
	f, err := os.OpenFile(filepath.Join(m.txRoot(), ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	start := m.Clock.Mono()
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			f.Close()
			return nil, err
		}
		if m.Clock.Mono()-start > m.LockWait {
			f.Close()
			return nil, errors.New("timed out waiting for the transaction lock")
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func newID() (id, nonce string) {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	n := make([]byte, 16)
	_, _ = rand.Read(n)
	return time.Now().UTC().Format("20060102T150405Z") + "-" + hex.EncodeToString(b), hex.EncodeToString(n)
}

// Manifest is manifest.json (04 §9.2).
type Manifest struct {
	ID             string `json:"id"`
	Action         string `json:"action"`
	FirstEnable    bool   `json:"firstEnable"`
	RulesDigest    string `json:"rulesDigest"`
	Nonce          string `json:"nonce"`
	TimeoutSeconds int    `json:"timeoutSeconds"`
	TimerUnit      string `json:"timerUnit"`
}

// ---------- Apply (steps 1-4) ----------

// Apply runs steps 1 to 4 for the rule set of spec and returns the
// transaction id once it is PendingConfirm. It holds the mutation queue for
// the whole run, so nothing else writes to PVE meanwhile.
func (m *Manager) Apply(ctx context.Context, actionID string, spec *resources.HostConfigSpec) (string, error) {
	m.defaults()
	m.mu.Lock()
	defer m.mu.Unlock()
	var id string
	err := m.Engine.Mutate(ctx, func(ctx context.Context) error {
		var err error
		id, err = m.apply(ctx, actionID, spec)
		return err
	})
	return id, err
}

func (m *Manager) apply(ctx context.Context, actionID string, spec *resources.HostConfigSpec) (string, error) {
	r, err := m.row(ctx)
	if err != nil {
		return "", err
	}
	if m.pending() != "" || r.TxID != "" {
		return "", ErrPending
	}
	target := resources.DesiredHostFirewall(spec)
	digest := target.Digest()
	id, nonce := newID()
	dir := m.txDir(id)

	// Step 1: save the current state.
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	if err := snapshot(m.clusterFW(), dir, "cluster.fw"); err != nil {
		return "", err
	}
	if err := snapshot(m.hostFW(), dir, "host.fw"); err != nil {
		return "", err
	}
	if err := writeSync(filepath.Join(dir, "host.fw.path"), []byte(m.hostFWPath()+"\n"), 0o600); err != nil {
		return "", err
	}
	man, _ := json.MarshalIndent(Manifest{ID: id, Action: actionID, FirstEnable: r.State == resources.FirewallDisabled,
		RulesDigest: digest, Nonce: nonce, TimeoutSeconds: int(m.Timeout / time.Second), TimerUnit: m.timerUnit(id) + ".timer"}, "", "  ")
	if err := writeSync(filepath.Join(dir, "manifest.json"), man, 0o600); err != nil {
		return "", err
	}
	prev := r.State
	r.TxID, r.TxNonce, r.TxRulesDigest, r.TxPrevState = id, nonce, digest, prev
	if err := m.put(ctx, r); err != nil {
		return "", err
	}
	faults.Point("fw:snapshotted")

	// Step 2: arm the rollback.
	if err := m.arm(ctx, id); err != nil {
		_ = os.Remove(m.pendingLink())
		_ = writeSync(m.resultFile(id), []byte("Aborted "+nowUTC()+"\n"), 0o600)
		r.TxID, r.TxNonce, r.TxRulesDigest, r.TxPrevState = "", "", "", ""
		r.LastTxID, r.LastTxResult, r.LastTxReason = id, resources.TxAborted, "rollback timer could not be armed: "+err.Error()
		_ = m.put(ctx, r)
		return "", fmt.Errorf("arming the rollback: %w", err)
	}
	r.State = resources.FirewallArmed
	if err := m.put(ctx, r, event{resources.EvHostFirewallTxStarted, "firewall transaction " + id + " armed",
		map[string]any{"transaction": id, "rulesDigest": digest, "firstEnable": prev == resources.FirewallDisabled}}); err != nil {
		return "", err
	}
	faults.Point("fw:armed")

	// Steps 3 and 4 share one budget; past it the agent rolls back itself.
	start := m.Clock.Mono()
	fail := func(cause error) (string, error) {
		m.Log.Warn("firewall transaction failed; rolling back", "transaction", id, "err", cause)
		if err := m.rollbackNow(ctx, id); err != nil {
			return "", fmt.Errorf("%v; rollback: %w", cause, err)
		}
		return "", cause
	}
	// Checked before every write (04 §9.3, steps 3 and 4): once the budget is
	// spent or the transaction has ended (the timer reverted it), nothing more
	// of it is written to PVE.
	guard := func() error {
		if m.Clock.Mono()-start > m.WriteBudget {
			return errOverBudget(m.WriteBudget)
		}
		if !m.open(id) {
			return fmt.Errorf("transaction %s ended while its rules were being written", id)
		}
		return nil
	}
	if err := m.writeRules(ctx, target, guard); err != nil {
		return fail(fmt.Errorf("writing rules: %w", err))
	}
	live, err := m.Live(ctx)
	if err != nil {
		return fail(err)
	}
	if got := live.Digest(); got != digest {
		return fail(fmt.Errorf("read-back digest %s differs from %s", got, digest))
	}
	faults.Point("fw:rules-written")
	if err := m.waitEffect(ctx, target.Options["enable"] == "1", start); err != nil {
		return fail(err)
	}
	// Under the lock shared with the script: a timer that fired meanwhile
	// has written the result, and the transaction is recorded as it ended
	// instead of becoming PendingConfirm.
	unlock, err := m.lock(ctx)
	if err != nil {
		return fail(err)
	}
	if !m.open(id) {
		unlock()
		if err := m.finish(ctx, id); err != nil {
			return "", err
		}
		return "", fmt.Errorf("transaction %s ended before it became PendingConfirm", id)
	}
	r.State = resources.FirewallPendingConfirm
	err = m.put(ctx, r)
	unlock()
	if err != nil {
		return "", err
	}
	faults.Point("fw:pending")
	return id, nil
}

// open reports whether transaction id is still open: the pending link
// points to it and no result has been written.
func (m *Manager) open(id string) bool {
	if m.pending() != id {
		return false
	}
	_, done := m.result(id)
	return !done
}

func errOverBudget(budget time.Duration) error {
	return fmt.Errorf("steps 3 and 4 took longer than %s", budget)
}

func nowUTC() string { return time.Now().UTC().Format("2006-01-02T15:04:05Z") }

func (m *Manager) arm(ctx context.Context, id string) error {
	tmp := m.pendingLink() + ".tmp"
	_ = os.Remove(tmp)
	if err := os.Symlink(id, tmp); err != nil {
		return err
	}
	if err := os.Rename(tmp, m.pendingLink()); err != nil {
		return err
	}
	if err := syncDir(m.txRoot()); err != nil {
		return err
	}
	unit := m.timerUnit(id)
	if _, err := m.Run.Run(ctx, nil, "systemd-run", "--unit="+unit, fmt.Sprintf("--on-active=%d", int(m.Timeout/time.Second)),
		"--timer-property=AccuracySec=1s", m.Paths.FwRollbackScript(), id, "timer"); err != nil {
		return err
	}
	if _, err := m.Run.Run(ctx, nil, "systemctl", "is-active", unit+".timer"); err != nil {
		_, _ = m.Run.Run(ctx, nil, "systemctl", "stop", unit+".timer")
		return fmt.Errorf("timer %s is not active: %w", unit, err)
	}
	m.armedAt, m.armedSet = m.Clock.Mono(), true
	return nil
}

// writeRules writes alias, host rules, then the cluster options with
// enable last (04 §9.3 step 3). Missing rules are added before extra ones
// are deleted, so the base rules are never absent. guard runs before every
// write; an error from it stops the writing.
func (m *Manager) writeRules(ctx context.Context, target resources.HostRuleSet, guard func() error) error {
	do := func(name string, fn func(ctx context.Context) error) error {
		if err := guard(); err != nil {
			return err
		}
		return m.Engine.DoLocked(ctx, reconcile.Op{Name: name, Owner: reconcile.Owner{Kind: resources.KindHostConfig, Name: m.Node},
			ObjectType: "host", ObjectID: m.Node, NoIntent: true,
			Send: func(ctx context.Context) (string, error) { return "", fn(ctx) }})
	}
	aliases, err := m.PVE.Aliases(ctx, m.clusterScope())
	if err != nil {
		return err
	}
	want := target.Aliases[resources.FirewallAlias]
	if cur, ok := aliases[resources.FirewallAlias]; !ok {
		if err := do("host.fw.alias", func(ctx context.Context) error {
			return m.PVE.CreateAlias(ctx, m.clusterScope(), resources.FirewallAlias, want)
		}); err != nil {
			return err
		}
	} else if resources.AliasCIDRFromPVE(cur) != want {
		if err := do("host.fw.alias", func(ctx context.Context) error {
			return m.PVE.UpdateAlias(ctx, m.clusterScope(), resources.FirewallAlias, want)
		}); err != nil {
			return err
		}
	}
	read := func() ([]resources.HostRule, error) {
		raw, err := m.PVE.FirewallRules(ctx, m.hostScope())
		if err != nil {
			return nil, err
		}
		out := make([]resources.HostRule, 0, len(raw))
		for _, r := range raw {
			out = append(out, resources.HostRuleFromPVE(r))
		}
		return out, nil
	}
	cur, err := read()
	if err != nil {
		return err
	}
	for i, t := range target.Rules {
		// The comment counts too: it carries the naming family's prefix
		// (04 §9.3 step 3, §15.4.5).
		if i < len(cur) && resources.SameRule(cur[i], t) && cur[i].Comment == t.Comment {
			continue
		}
		t := t
		// PVE puts a new rule at position 0 (07 §2.9); move it down to i.
		if err := do("host.fw.rule.add", func(ctx context.Context) error {
			return m.PVE.AddFirewallRule(ctx, m.hostScope(), pve.Params(t.PVEParams()))
		}); err != nil {
			return err
		}
		if i > 0 {
			moveto := i + 1
			if err := do("host.fw.rule.move", func(ctx context.Context) error {
				return m.PVE.MoveFirewallRule(ctx, m.hostScope(), 0, moveto)
			}); err != nil {
				return err
			}
		}
		if cur, err = read(); err != nil {
			return err
		}
	}
	for len(cur) > len(target.Rules) {
		pos := len(cur) - 1
		if err := do("host.fw.rule.delete", func(ctx context.Context) error {
			return m.PVE.DeleteFirewallRule(ctx, m.hostScope(), pos)
		}); err != nil {
			return err
		}
		if cur, err = read(); err != nil {
			return err
		}
	}
	if err := do("host.fw.options", func(ctx context.Context) error {
		return m.PVE.SetFirewallOptions(ctx, m.clusterScope(), pve.Params{"policy_in": target.Options["policy_in"], "policy_out": target.Options["policy_out"]})
	}); err != nil {
		return err
	}
	return do("host.fw.enable", func(ctx context.Context) error {
		return m.PVE.SetFirewallOptions(ctx, m.clusterScope(), pve.Params{"enable": target.Options["enable"]})
	})
}

// waitEffect is step 4: the daemon runs, the firewall is enabled, the
// daemon has applied the files (no pending changes; when rules change, the
// old ones already satisfy the other checks), and the kernel holds the base
// rules. Steps 3 and 4 together stay within WriteBudget: rules seen in
// effect after it still fail.
func (m *Manager) waitEffect(ctx context.Context, enable bool, start time.Duration) error {
	limit := m.Clock.Mono() + m.EffectWait
	for {
		e := m.enforcement(ctx)
		now := m.Clock.Mono()
		if now-start > m.WriteBudget {
			return errOverBudget(m.WriteBudget)
		}
		if enable && e.running && e.enabled && !e.pending && e.kernel {
			return nil
		}
		if !enable && !e.enabled {
			return nil
		}
		if now >= limit {
			return fmt.Errorf("rules not in effect (running=%v enabled=%v pending=%v kernel=%v)", e.running, e.enabled, e.pending, e.kernel)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-m.Clock.After(m.Poll):
		}
	}
}

// rollbackNow runs the rollback script with reason agent and records the
// outcome.
func (m *Manager) rollbackNow(ctx context.Context, id string) error {
	if _, err := m.Run.Run(ctx, nil, m.Paths.FwRollbackScript(), id, "agent"); err != nil {
		return err
	}
	return m.finish(ctx, id)
}

// ---------- Confirm (step 7) ----------

// Check is FirewallConfirm's acceptance check: the transaction named must
// be the open one.
func (m *Manager) Check(ctx context.Context, id, nonce string) (string, error) {
	r, err := m.row(ctx)
	if err != nil {
		return "", err
	}
	if r.TxID == "" || r.TxID != id {
		return "transactionId: not the open transaction", nil
	}
	if subtle.ConstantTimeCompare([]byte(r.TxNonce), []byte(nonce)) != 1 {
		return "nonce: does not match", nil
	}
	return "", nil
}

// Confirm accepts the confirmation after re-checking everything under the
// lock. A failed check returns an actions.Rejection naming the item and
// leaves the timer running.
func (m *Manager) Confirm(ctx context.Context, id, nonce string) (string, error) {
	m.defaults()
	m.mu.Lock()
	defer m.mu.Unlock()
	unlock, err := m.lock(ctx)
	if err != nil {
		return "", err
	}
	defer unlock()
	r, err := m.row(ctx)
	if err != nil {
		return "", err
	}
	unit := m.timerUnit(id) + ".timer"
	switch {
	case m.pending() != id:
		return "", actions.Reject("pending: transaction %s is not pending", id)
	case func() bool { _, done := m.result(id); return done }():
		return "", actions.Reject("result: transaction %s already finished", id)
	case func() bool { _, err := m.Run.Run(ctx, nil, "systemctl", "is-active", unit); return err != nil }():
		return "", actions.Reject("timer: %s is not running", unit)
	case r.TxID != id || subtle.ConstantTimeCompare([]byte(r.TxNonce), []byte(nonce)) != 1:
		return "", actions.Reject("transaction: id or nonce does not match")
	case r.State != resources.FirewallPendingConfirm:
		return "", actions.Reject("state: %s, not PendingConfirm", r.State)
	}
	live, err := m.Live(ctx)
	if err != nil {
		return "", err
	}
	// The control plane only ever declares an enabled firewall in this
	// release (02 §2.1); a transaction that disables it cannot be confirmed
	// and reverts.
	if live.Options["enable"] != "1" {
		return "", actions.Reject("enabled: the firewall is not enabled")
	}
	if got := live.Digest(); got != r.TxRulesDigest {
		return "", actions.Reject("rules: digest %s differs from %s", got, r.TxRulesDigest)
	}
	if _, _, kernel := m.Enforced(ctx); !kernel {
		return "", actions.Reject("kernel: base rules not found in the host input chain")
	}
	faults.Point("fw:confirm-checked")
	// The result file is the commit point (04 §9.3 step 7): a timer that
	// fires after this finds it and exits, so there is no gap.
	if err := writeSync(m.resultFile(id), []byte("Confirmed "+nowUTC()+"\n"), 0o600); err != nil {
		return "", err
	}
	if err := os.Remove(m.pendingLink()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	_ = syncDir(m.txRoot())
	if _, err := m.Run.Run(ctx, nil, "systemctl", "stop", unit); err != nil {
		m.Log.Warn("stopping the rollback timer", "unit", unit, "err", err)
	}
	if _, err := m.Run.Run(ctx, nil, "systemctl", "is-active", unit); err == nil {
		m.Log.Warn("rollback timer still active after stop; it will find the result and exit", "unit", unit)
	}
	faults.Point("fw:timer-cancelled")
	if err := m.commitConfirmed(ctx, r, id, live); err != nil {
		return "", err
	}
	m.armedSet = false
	m.prune()
	return r.TxRulesDigest, nil
}

func (m *Manager) commitConfirmed(ctx context.Context, r sqlite.FirewallRow, id string, live resources.HostRuleSet) error {
	b, _ := json.Marshal(live.Rules)
	digest := r.TxRulesDigest
	if r.TxID != id || digest == "" {
		digest = live.Digest()
	}
	r.State, r.BaselineDigest, r.BaselineRules = resources.FirewallConfirmed, digest, string(b)
	r.TxID, r.TxNonce, r.TxRulesDigest, r.TxPrevState = "", "", "", ""
	r.LastTxID, r.LastTxResult, r.LastTxReason = id, resources.TxConfirmed, ""
	return m.put(ctx, r, event{resources.EvHostFirewallConfirmed, "firewall transaction " + id + " confirmed",
		map[string]any{"transaction": id, "baselineDigest": digest}})
}

// ---------- outcomes, recovery ----------

// finish records the outcome written by the script (or by Confirm) for a
// transaction that has a result file.
func (m *Manager) finish(ctx context.Context, id string) error {
	res, ok := m.result(id)
	if !ok {
		return fmt.Errorf("transaction %s has no result", id)
	}
	if m.pending() == id {
		_ = os.Remove(m.pendingLink())
	}
	r, err := m.row(ctx)
	if err != nil {
		return err
	}
	if r.TxID != id {
		return nil // already recorded
	}
	m.armedSet = false
	f := strings.Fields(res)
	switch {
	case len(f) > 0 && f[0] == "Confirmed":
		live, err := m.Live(ctx)
		if err != nil {
			return err
		}
		return m.commitConfirmed(ctx, r, id, live)
	case len(f) > 0 && f[0] == "Reverted":
		reason := ""
		if len(f) > 1 {
			reason = f[1]
		}
		prev := r.TxPrevState
		if prev == "" || prev == resources.FirewallArmed || prev == resources.FirewallPendingConfirm {
			prev = resources.FirewallDisabled
		}
		r.State = prev
		r.TxID, r.TxNonce, r.TxRulesDigest, r.TxPrevState = "", "", "", ""
		r.LastTxID, r.LastTxResult, r.LastTxReason = id, resources.TxReverted, reason
		m.prune()
		return m.put(ctx, r, event{resources.EvHostFirewallReverted, "firewall transaction " + id + " reverted (" + reason + ")",
			map[string]any{"transaction": id, "reason": reason, "state": prev}})
	default: // Aborted
		r.TxID, r.TxNonce, r.TxRulesDigest, r.TxPrevState = "", "", "", ""
		r.LastTxID, r.LastTxResult, r.LastTxReason = id, resources.TxAborted, res
		return m.put(ctx, r)
	}
}

// Refresh picks up outcomes that happened outside the agent (timer, boot
// guard) and rolls back a pending transaction whose timer is gone.
func (m *Manager) Refresh(ctx context.Context) error {
	m.defaults()
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.refresh(ctx, false)
}

func (m *Manager) refresh(ctx context.Context, startup bool) error {
	r, err := m.row(ctx)
	if err != nil {
		return err
	}
	pend := m.pending()
	switch {
	case pend != "":
		if _, done := m.result(pend); done {
			if r.TxID == "" {
				_ = os.Remove(m.pendingLink())
				return nil
			}
			return m.finish(ctx, pend)
		}
		_, err := m.Run.Run(ctx, nil, "systemctl", "is-active", m.timerUnit(pend)+".timer")
		timerOn := err == nil
		if timerOn && r.TxID == pend && r.State == resources.FirewallPendingConfirm {
			if startup {
				m.armedAt, m.armedSet = m.Clock.Mono(), true
			}
			return nil // keep waiting for the confirmation
		}
		if timerOn && r.TxID == pend && r.State == resources.FirewallArmed && !startup {
			return nil // Apply is still writing (holds m.mu elsewhere only when running)
		}
		// Timer gone, or the writing phase was interrupted: roll back now.
		m.Log.Warn("rolling back a pending firewall transaction", "transaction", pend, "timer", timerOn, "state", r.State)
		if r.TxID == "" {
			r.TxID, r.TxPrevState = pend, resources.FirewallDisabled
			if err := m.put(ctx, r); err != nil {
				return err
			}
		}
		return m.rollbackNow(ctx, pend)
	case r.TxID != "":
		if _, done := m.result(r.TxID); done {
			return m.finish(ctx, r.TxID)
		}
		// Crashed before the pending link existed: nothing was changed.
		r.LastTxID, r.LastTxResult, r.LastTxReason = r.TxID, resources.TxAborted, "interrupted before the rollback was armed"
		r.TxID, r.TxNonce, r.TxRulesDigest, r.TxPrevState = "", "", "", ""
		return m.put(ctx, r)
	}
	return nil
}

// Recover runs at startup: files win over the table (05 §3.3). Without a
// baseline (new or recreated store) the live rule set decides the state
// (04 §9.5 last row).
func (m *Manager) Recover(ctx context.Context, spec *resources.HostConfigSpec) error {
	m.defaults()
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := os.MkdirAll(m.txRoot(), 0o700); err != nil {
		return err
	}
	if err := m.refresh(ctx, true); err != nil {
		return err
	}
	if err := m.adoptLocked(ctx, spec); err != nil {
		return err
	}
	r, err := m.row(ctx)
	if err != nil {
		return err
	}
	m.syncCanary(r.State)
	return nil
}

// AdoptBaseline runs the adoption of Recover once the HostConfig is
// there: a new store starts before the control plane resends it (04 §9.5
// last row). It runs once per process; later calls do nothing.
func (m *Manager) AdoptBaseline(ctx context.Context, spec *resources.HostConfigSpec) error {
	m.defaults()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.adopted {
		return nil
	}
	if err := m.adoptLocked(ctx, spec); err != nil {
		return err
	}
	r, err := m.row(ctx)
	if err != nil {
		return err
	}
	m.syncCanary(r.State)
	return nil
}

// adoptLocked adopts the live rules when the row was never set up: no
// baseline, no transaction, never one before (a new or recreated store).
func (m *Manager) adoptLocked(ctx context.Context, spec *resources.HostConfigSpec) error {
	if spec == nil {
		return nil
	}
	r, err := m.row(ctx)
	if err != nil {
		return err
	}
	if r.TxID == "" && r.BaselineDigest == "" && r.State == resources.FirewallDisabled && r.LastTxID == "" {
		if err := m.adopt(ctx, r, spec); err != nil {
			return err
		}
	}
	m.adopted = true
	return nil
}

func (m *Manager) adopt(ctx context.Context, r sqlite.FirewallRow, spec *resources.HostConfigSpec) error {
	live, err := m.Live(ctx)
	if err != nil {
		return err
	}
	if live.Options["enable"] != "1" {
		return nil
	}
	b, _ := json.Marshal(live.Rules)
	if live.Digest() == resources.FirewallDigest(spec) {
		r.State, r.BaselineDigest, r.BaselineRules = resources.FirewallConfirmed, live.Digest(), string(b)
		return m.put(ctx, r)
	}
	r.State = resources.FirewallDrifted
	return m.put(ctx, r, event{resources.EvHostFirewallDrifted, "firewall enabled with rules that differ from the declaration; no baseline",
		map[string]any{"liveDigest": live.Digest()}})
}

// prune keeps the newest finished transaction directories.
func (m *Manager) prune() {
	ents, err := os.ReadDir(m.txRoot())
	if err != nil {
		return
	}
	var done []string
	pend := m.pending()
	for _, e := range ents {
		if !e.IsDir() || e.Name() == pend {
			continue
		}
		if _, ok := m.result(e.Name()); ok {
			done = append(done, e.Name())
		}
	}
	sort.Strings(done) // ids start with the UTC time
	for len(done) > keepDirs {
		_ = os.RemoveAll(m.txDir(done[0]))
		done = done[1:]
	}
}

// ---------- inspection (04 §9.6) ----------

// Observation is one firewall inspection.
type Observation struct {
	State          string
	LiveDigest     string
	Enabled        bool
	ServiceRunning bool
	Kernel         bool
	// DisabledExternally: Confirmed, rules equal the baseline, but the
	// firewall was switched off.
	DisabledExternally bool
	Reenabled          bool
	Drifted            bool
}

// Observe inspects the firewall and applies the two rules of 04 §9.6:
// re-enable a firewall switched off with baseline rules (when correct
// allows it), and mark Drifted when the rules differ. It never touches an
// open transaction.
func (m *Manager) Observe(ctx context.Context, correct func() bool) (Observation, error) {
	m.defaults()
	m.mu.Lock()
	defer m.mu.Unlock()
	var o Observation
	r, err := m.row(ctx)
	if err != nil {
		return o, err
	}
	o.State = r.State
	live, err := m.Live(ctx)
	if err != nil {
		return o, err
	}
	o.LiveDigest = live.Digest()
	o.Enabled = live.Options["enable"] == "1"
	o.ServiceRunning, _, o.Kernel = m.Enforced(ctx)
	if r.TxID != "" || m.pending() != "" {
		return o, nil
	}
	asEnabled := live
	asEnabled.Options = map[string]string{}
	for k, v := range live.Options {
		asEnabled.Options[k] = v
	}
	asEnabled.Options["enable"] = "1"
	switch r.State {
	case resources.FirewallConfirmed:
		if !o.Enabled && asEnabled.Digest() == r.BaselineDigest {
			o.DisabledExternally = true
			if correct != nil && correct() {
				err := m.Engine.Do(ctx, reconcile.Op{Name: "host.fw.reenable", Owner: reconcile.Owner{Kind: resources.KindHostConfig, Name: m.Node},
					ObjectType: "host", ObjectID: m.Node, NoIntent: true,
					Send: func(ctx context.Context) (string, error) {
						return "", m.PVE.SetFirewallOptions(ctx, m.clusterScope(), pve.Params{"enable": "1"})
					}})
				if err != nil {
					return o, err
				}
				o.Reenabled = true
				m.Engine.Event(ctx, resources.EvHostFirewallReenabled, resources.KindHostConfig, m.Node, "host firewall re-enabled", nil)
			}
			return o, nil
		}
		if o.LiveDigest != r.BaselineDigest {
			o.Drifted = true
			r.State = resources.FirewallDrifted
			return o, m.put(ctx, r, event{resources.EvHostFirewallDrifted, "host firewall rules differ from the baseline",
				map[string]any{"liveDigest": o.LiveDigest, "baselineDigest": r.BaselineDigest}})
		}
	case resources.FirewallDrifted:
		o.Drifted = true
		if r.BaselineDigest != "" && o.LiveDigest == r.BaselineDigest {
			// Changed back by hand: the baseline is in force again.
			o.Drifted = false
			r.State = resources.FirewallConfirmed
			return o, m.put(ctx, r)
		}
	}
	return o, nil
}

// ---------- canary port (03 §2.6) ----------

func (m *Manager) syncCanary(state string) {
	open := state == resources.FirewallDisabled || state == resources.FirewallArmed || state == resources.FirewallPendingConfirm
	m.canaryMu.Lock()
	defer m.canaryMu.Unlock()
	if m.CanaryAddr == "" {
		return
	}
	switch {
	case open && m.canary == nil:
		ln, err := net.Listen("tcp", m.CanaryAddr)
		if err != nil {
			m.Log.Warn("canary port", "addr", m.CanaryAddr, "err", err)
			return
		}
		m.canary = ln
		line := []byte("claudam-canary " + m.Node + "\n")
		go func() {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				_ = c.SetWriteDeadline(time.Now().Add(2 * time.Second))
				_, _ = c.Write(line)
				_ = c.Close()
			}
		}()
	case !open && m.canary != nil:
		_ = m.canary.Close()
		m.canary = nil
	}
}

// CanaryAddrBound returns the canary listener's address, if open (tests).
func (m *Manager) CanaryAddrBound() string {
	m.canaryMu.Lock()
	defer m.canaryMu.Unlock()
	if m.canary == nil {
		return ""
	}
	return m.canary.Addr().String()
}

// Close stops the canary listener.
func (m *Manager) Close() {
	m.canaryMu.Lock()
	defer m.canaryMu.Unlock()
	if m.canary != nil {
		_ = m.canary.Close()
		m.canary = nil
	}
}

// TxAction returns the action id recorded in a transaction's manifest.
func (m *Manager) TxAction(id string) string {
	b, err := os.ReadFile(filepath.Join(m.txDir(id), "manifest.json"))
	if err != nil {
		return ""
	}
	var man Manifest
	if json.Unmarshal(b, &man) != nil {
		return ""
	}
	return man.Action
}
