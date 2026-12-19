// Package sdntx runs SDN changes as one locked transaction (04 §4.2):
// check → lock → persist token → write → dry-run → apply → wait for the
// node reload → verify bridges and the WAN uplink; roll back on failure.
// SDNReady, NetworkReady and VNet deletion all go through Commit.
package sdntx

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"claudam/internal/agent/executors/host"
	"claudam/internal/agent/executors/pve"
	"claudam/internal/agent/invariants"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
)

// Host paths (inside Root).
const (
	InterfacesNew = "/etc/network/interfaces.new"
	LockFile      = "/etc/pve/sdn/.lock" // 07 §2.1: the lock token in clear
)

// Condition reasons (02 §6).
const (
	ReasonPendingNetworkChanges = "PendingNetworkChanges"
	ReasonForeignPending        = "ForeignPendingSDNChanges"
	ReasonApplyFailed           = "ApplyFailed"
	ReasonBridgeMissing         = "BridgeMissing"
	ReasonUplinkChanged         = "UplinkChanged"
	// ReasonBridgeNotRemoved: the bridge of a deleted VNet is still in
	// the kernel (04 §4.2, 07 §2.31).
	ReasonBridgeNotRemoved = resources.BlockedBridgeNotRemoved
)

// Transaction phases persisted in meta sdn_tx (05 §3.1).
const (
	phaseLocking  = "locking"
	phaseLocked   = "locked"
	phaseApplying = "applying"
)

// MetaTx is the meta key holding the transaction progress.
const MetaTx = "sdn_tx"

type txState struct {
	Phase string `json:"phase"`
	At    int64  `json:"at"`              // unix ms before the lock request
	Since int64  `json:"since,omitempty"` // unix s before the apply request
}

// Write is one SDN write, relative to /cluster/sdn.
type Write struct {
	Method string // POST, PUT or DELETE
	Path   string // "zones", "vnets", "vnets/gwout/subnets", "vnets/tnX"
	Params pve.Params
}

// Change is the content of one transaction.
type Change struct {
	Owner reconcile.Owner
	// VNets are the VNet names this change touches; every other VNet name
	// must stay out of the dry-run diff (04 §4.2 step 5).
	VNets   []string
	Writes  []Write
	Present []string // bridges that must be in the kernel afterwards
	// Absent are VNets this change deletes: their stanzas may leave the
	// dry-run diff (step 5) and their bridges must be gone from the kernel
	// afterwards (step 9).
	Absent []string
	// Lingering are VNets this change deletes while a VM's NIC is still on
	// their bridge, which ifupdown2 then keeps in the kernel (07 §2.31):
	// step 5 as Absent, not checked in step 9. The caller moves the NICs
	// and calls Sweep (04 §4.2, §15.4.3).
	Lingering []string
}

// Manager runs SDN transactions for one node.
type Manager struct {
	Root     string // host filesystem root ("" or "/" in production)
	Node     string
	Identity invariants.Identity // WANBridge and PublicAddress from agent.yaml
	PVE      *pve.Client
	Run      host.Runner
	DB       *sqlite.DB
	Engine   *reconcile.Engine
	Clock    reconcile.Clock
	Log      *slog.Logger
	// Poll is the polling interval while waiting for the reload task.
	Poll time.Duration
	// ReloadWait bounds the search for the node's srvreload task.
	ReloadWait time.Duration

	uplinkBad  atomic.Bool
	pendingNet atomic.Bool
}

func (m *Manager) abs(p string) string { return filepath.Join(m.Root, p) }

func (m *Manager) log() *slog.Logger {
	if m.Log != nil {
		return m.Log
	}
	return slog.Default()
}

func (m *Manager) poll() time.Duration {
	if m.Poll > 0 {
		return m.Poll
	}
	return time.Second
}

func (m *Manager) reloadWait() time.Duration {
	if m.ReloadWait > 0 {
		return m.ReloadWait
	}
	return 2 * time.Minute
}

// Commit runs ch as one transaction under the mutation lock.
func (m *Manager) Commit(ctx context.Context, ch Change) error {
	return m.Engine.Mutate(ctx, func(ctx context.Context) error {
		if err := m.recoverLocked(ctx); err != nil {
			return err
		}
		return m.commitLocked(ctx, ch)
	})
}

// Recover finishes a transaction interrupted by a crash (04 §4.2).
func (m *Manager) Recover(ctx context.Context) error {
	return m.Engine.Mutate(ctx, m.recoverLocked)
}

func (m *Manager) commitLocked(ctx context.Context, ch Change) error {
	owner := ch.Owner
	// Step 1: nothing pending on the host.
	if err := m.checkInterfacesNew(ctx, owner); err != nil {
		return err
	}
	// Step 2: lock without allow-pending. The phase goes to disk first so a
	// crash between the request and step 3 can still find the token.
	st := txState{Phase: phaseLocking, At: m.Clock.Now().UnixMilli()}
	if err := m.saveState(ctx, &st, ""); err != nil {
		return err
	}
	var token string
	err := m.Engine.DoLocked(ctx, reconcile.Op{Name: "sdn.lock", Owner: owner, ObjectType: "sdn", ObjectID: "lock", NoIntent: true,
		Send: func(ctx context.Context) (string, error) {
			var err error
			token, err = m.PVE.SDNLock(ctx)
			return "", err
		}})
	if err != nil {
		_ = m.saveState(ctx, nil, "")
		return lockError(err)
	}
	// Step 3: persist the token.
	st.Phase = phaseLocked
	if err := m.saveState(ctx, &st, token); err != nil {
		return err
	}
	// Step 4: writes.
	for _, w := range ch.Writes {
		w := w
		err := m.Engine.DoLocked(ctx, reconcile.Op{Name: "sdn.write", Owner: owner, ObjectType: "sdn", ObjectID: w.Path, NoIntent: true,
			Send: func(ctx context.Context) (string, error) { return "", m.write(ctx, w, token) }})
		if err != nil {
			return m.abort(ctx, owner, token, reconcile.Transient(ReasonApplyFailed, "SDN write %s %s: %v", w.Method, w.Path, err))
		}
	}
	// Step 5: dry-run.
	if err := m.checkDiff(ctx, ch.VNets, slices.Concat(ch.Absent, ch.Lingering)); err != nil {
		return m.abort(ctx, owner, token, err)
	}
	// Step 6: apply.
	st.Phase, st.Since = phaseApplying, m.Clock.Now().Unix()-1
	if err := m.saveState(ctx, &st, token); err != nil {
		return err
	}
	var applyErr error
	err = m.Engine.DoLocked(ctx, reconcile.Op{Name: "sdn.apply", Owner: owner, ObjectType: "sdn", ObjectID: "apply", NoIntent: true,
		Send: func(ctx context.Context) (string, error) { return m.PVE.SDNApply(ctx, token) }})
	if err != nil {
		if reconcile.ClassOf(err) == reconcile.ClassInProgress {
			return err // the task is still running; recovery resumes
		}
		if !errors.Is(err, reconcile.ErrTaskFailed) && m.ownsLock(token) {
			// The request never started a task: nothing was applied.
			return m.abort(ctx, owner, token, reconcile.Transient(ReasonApplyFailed, "SDN apply: %v", err))
		}
		applyErr = reconcile.Transient(ReasonApplyFailed, "SDN apply: %v", err)
		m.log().Error("sdn apply failed", "err", err)
		if m.ownsLock(token) {
			m.rollback(ctx, owner, token)
		}
	}
	// Step 7: the node reload task.
	if err := m.waitReload(ctx, st.Since, true); err != nil {
		if reconcile.ClassOf(err) == reconcile.ClassInProgress {
			return err
		}
		if applyErr == nil {
			applyErr = err
		}
	}
	// Step 9: verify.
	if err := m.CheckUplink(ctx); err != nil {
		_ = m.saveState(ctx, nil, "")
		return err
	}
	_ = m.saveState(ctx, nil, "")
	if applyErr != nil {
		return applyErr
	}
	return m.checkBridges(ctx, ch.Present, ch.Absent)
}

func (m *Manager) write(ctx context.Context, w Write, token string) error {
	p := pve.Params{}
	for k, v := range w.Params {
		p[k] = v
	}
	switch w.Method {
	case http.MethodPost:
		return m.PVE.SDNCreate(ctx, w.Path, p, token)
	case http.MethodPut:
		return m.PVE.SDNUpdate(ctx, w.Path, p, token)
	case http.MethodDelete:
		return m.PVE.SDNDelete(ctx, w.Path, token)
	}
	return fmt.Errorf("unknown SDN write method %q", w.Method)
}

// abort rolls back (step 8) and returns cause.
func (m *Manager) abort(ctx context.Context, owner reconcile.Owner, token string, cause error) error {
	m.rollback(ctx, owner, token)
	_ = m.saveState(ctx, nil, "")
	return cause
}

// rollback discards pending changes with the token and releases the lock;
// if that fails it releases the lock alone.
func (m *Manager) rollback(ctx context.Context, owner reconcile.Owner, token string) {
	err := m.Engine.DoLocked(ctx, reconcile.Op{Name: "sdn.rollback", Owner: owner, ObjectType: "sdn", ObjectID: "rollback", NoIntent: true,
		Send: func(ctx context.Context) (string, error) { return "", m.PVE.SDNRollback(ctx, token) }})
	if err == nil {
		return
	}
	m.log().Error("sdn rollback failed; releasing the lock", "err", err)
	if err := m.PVE.SDNUnlock(ctx, token); err != nil {
		m.log().Error("sdn unlock failed", "err", err)
	}
}

// recoverLocked handles sdn_tx left by a crash (04 §4.2 "崩溃恢复").
func (m *Manager) recoverLocked(ctx context.Context) error {
	st, token, err := m.loadState(ctx)
	if err != nil || (st == nil && token == "") {
		return err
	}
	owner := reconcile.Owner{Kind: "SDN", Name: "recover"}
	if st == nil {
		st = &txState{Phase: phaseLocked}
	}
	switch st.Phase {
	case phaseLocking:
		if tok := m.lockFileToken(); tok != "" && tokenTime(tok) >= st.At-2000 {
			m.log().Warn("sdn: adopting the lock taken before a crash and rolling back")
			m.rollback(ctx, owner, tok)
		}
	case phaseLocked:
		if m.ownsLock(token) {
			m.rollback(ctx, owner, token)
		} else {
			m.log().Warn("sdn: the lock recorded before a crash is no longer held")
		}
	case phaseApplying:
		if m.ownsLock(token) {
			m.rollback(ctx, owner, token)
			break
		}
		// The apply committed and released the lock synchronously (07
		// §2.1); its reloadnetworkall task may still be starting the node
		// reload.
		if running, err := m.PVE.Tasks(ctx, "", "active", "reloadnetworkall", st.Since); err != nil {
			return err
		} else if len(running) > 0 {
			return reconcile.InProgress("the SDN apply started before a restart is still running")
		}
		if err := m.waitReload(ctx, st.Since, false); err != nil && reconcile.ClassOf(err) == reconcile.ClassInProgress {
			return err
		}
		if err := m.CheckUplink(ctx); err != nil {
			_ = m.saveState(ctx, nil, "")
			return err
		}
	}
	return m.saveState(ctx, nil, "")
}

// ---------- steps ----------

func (m *Manager) checkInterfacesNew(ctx context.Context, owner reconcile.Owner) error {
	_, err := os.Stat(m.abs(InterfacesNew))
	exists := err == nil
	if v := invariants.Inv9SDNApply(exists, false); v != nil {
		if !m.pendingNet.Swap(true) {
			m.Engine.Event(ctx, resources.EvHostPendingNetworkChanges, owner.Kind, owner.Name,
				"/etc/network/interfaces.new exists; SDN apply held until it is gone", nil)
		}
		return reconcile.Blocked(ReasonPendingNetworkChanges, "%s", v.Error())
	}
	m.pendingNet.Store(false)
	return nil
}

func lockError(err error) error {
	msg := pve.MessageOf(err)
	switch {
	case strings.Contains(msg, "pending"):
		return reconcile.Blocked(ReasonForeignPending, "SDN has unapplied changes from someone else: %s", msg)
	case strings.Contains(msg, "locked"):
		return reconcile.Blocked(ReasonForeignPending, "SDN is locked by someone else: %s", msg)
	}
	var re *reconcile.Error
	if errors.As(err, &re) {
		return err // classified by the client (e.g. PVE unreachable: Global)
	}
	return reconcile.Transient(ReasonApplyFailed, "SDN lock: %v", err)
}

// checkDiff: no line the diff adds or removes may name a VNet outside ours
// or vmbr0 as a whole word (04 §4.2 step 5). Context lines are unchanged
// configuration: a new stanza sorted before another tenant's carries that
// tenant's "auto"/"iface" lines as context (R7, 07 §2.12).
func (m *Manager) checkDiff(ctx context.Context, ours, dropped []string) error {
	diff, err := m.PVE.SDNDryRun(ctx)
	if err != nil {
		return reconcile.Transient(ReasonApplyFailed, "SDN dry-run: %v", err)
	}
	changed, err := changedLinesExcept(diff, dropped)
	if err != nil {
		return reconcile.Transient(ReasonApplyFailed, "SDN dry-run diff does not parse: %v", err)
	}
	mine := map[string]bool{}
	for _, v := range ours {
		mine[v] = true
	}
	others := map[string]bool{m.Identity.WANBridge: true}
	for _, pending := range []bool{false, true} {
		objs, err := m.PVE.SDNObjects(ctx, "vnets", pending)
		if err != nil {
			return reconcile.Transient(ReasonApplyFailed, "SDN vnets: %v", err)
		}
		for _, o := range objs {
			if v := o["vnet"]; v != "" && !mine[v] {
				others[v] = true
			}
		}
	}
	names := make([]string, 0, len(others))
	for name := range others {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		re := regexp.MustCompile(`(^|[^A-Za-z0-9_.-])` + regexp.QuoteMeta(name) + `($|[^A-Za-z0-9_.-])`)
		for _, l := range changed {
			if re.MatchString(l) {
				return reconcile.Transient(ReasonApplyFailed, "SDN dry-run diff changes a line naming %q, which this change does not touch: %q", name, l)
			}
		}
	}
	return nil
}

// changedLines returns the lines a unified diff of one file adds or
// removes: not the file header, the hunk headers or the context lines. A
// diff that does not parse is an error (the check then fails closed).
// Within one run of changes (no context line in between) the k-th removed
// and the k-th added line drop out when both are the same ifupdown2 hook
// command up to shell quoting (requoted, 04 §4.2 step 5): a PVE upgrade
// rewrote the SNAT hooks that way (07 §2.20).
func changedLines(diff string) ([]string, error) { return changedLinesExcept(diff, nil) }

// changedLinesExcept is changedLines leaving out the removed lines of a
// stanza of a VNet in dropped, the ones this change deletes (04 §4.2 step
// 5, second exception): a VNet with an SNAT subnet loses lines naming the
// WAN bridge with its stanza (07 §2.30). A removed line belongs to the
// stanza of the last "auto"/"iface" line before it in the old file, seen
// in the same hunk, up to a blank line; without that header in view it is
// checked as usual.
func changedLinesExcept(diff string, dropped []string) ([]string, error) {
	drop := map[string]bool{}
	for _, v := range dropped {
		drop[v] = true
	}
	lines := strings.Split(diff, "\n")
	if n := len(lines); lines[n-1] == "" {
		lines = lines[:n-1]
	}
	i := 0
	// The file header ("--- old", "+++ new") comes before the first hunk.
	for ; i < len(lines) && !strings.HasPrefix(lines[i], "@@"); i++ {
		if !strings.HasPrefix(lines[i], "--- ") && !strings.HasPrefix(lines[i], "+++ ") {
			return nil, fmt.Errorf("line %d: %q before the first hunk", i+1, lines[i])
		}
	}
	var out, dels, adds []string
	flush := func() {
		for k := range dels {
			if k < len(adds) && requoted(dels[k], adds[k]) {
				dels[k], adds[k] = "\x00", "\x00"
			}
		}
		for _, l := range append(dels, adds...) {
			if l != "\x00" {
				out = append(out, l)
			}
		}
		dels, adds = nil, nil
	}
	for i < len(lines) {
		oldN, newN, err := hunkCounts(lines[i])
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", i+1, err)
		}
		i++
		// stanza is the old file's stanza the next old line is in, as far
		// as this hunk shows it.
		stanza := ""
		track := func(l string) {
			f := strings.Fields(l)
			switch {
			case len(f) == 0:
				stanza = ""
			case len(f) >= 2 && (f[0] == "auto" || f[0] == "iface"):
				stanza = f[1]
			}
		}
		for oldN > 0 || newN > 0 {
			if i >= len(lines) {
				return nil, errors.New("the last hunk is shorter than its header says")
			}
			l := lines[i]
			i++
			switch {
			case strings.HasPrefix(l, `\`): // "\ No newline at end of file"
				continue
			case l == "" || l[0] == ' ': // context (an empty line may lose its space)
				oldN, newN = oldN-1, newN-1
				flush()
				if l != "" {
					track(l[1:])
				} else {
					track("")
				}
			case l[0] == '-':
				oldN--
				track(l[1:])
				if drop[stanza] {
					continue
				}
				dels = append(dels, l[1:])
			case l[0] == '+':
				newN--
				adds = append(adds, l[1:])
			default:
				return nil, fmt.Errorf("line %d: %q inside a hunk", i, l)
			}
			if oldN < 0 || newN < 0 {
				return nil, fmt.Errorf("line %d: the hunk is longer than its header says", i)
			}
		}
		for i < len(lines) && strings.HasPrefix(lines[i], `\`) {
			i++
		}
		flush()
	}
	return out, nil
}

// hookKeys are the interfaces(5) options ifupdown2 hands to the shell.
var hookKeys = map[string]bool{"pre-up": true, "up": true, "post-up": true, "pre-down": true, "down": true, "post-down": true}

// requoted reports whether a and b are hook lines that run the same
// command: equal words after shell quote removal. A line with anything the
// shell would expand or treat specially outside single quotes is never
// requoted, nor is one that does not split cleanly.
func requoted(a, b string) bool {
	if a == b {
		return false
	}
	wa, okA := hookWords(a)
	wb, okB := hookWords(b)
	return okA && okB && slices.Equal(wa, wb)
}

// hookWords splits a hook line the way sh would, for the plain subset:
// blanks separate words, single quotes are literal, double quotes may hold
// only characters that need no quoting. Anything else is not plain.
func hookWords(l string) ([]string, bool) {
	var words []string
	var w strings.Builder
	inWord := false
	end := func() {
		if inWord {
			words = append(words, w.String())
		}
		w.Reset()
		inWord = false
	}
	for i := 0; i < len(l); i++ {
		c := l[i]
		switch {
		case c == ' ' || c == '\t':
			end()
		case c == '\'':
			j := strings.IndexByte(l[i+1:], '\'')
			if j < 0 {
				return nil, false
			}
			w.WriteString(l[i+1 : i+1+j])
			inWord, i = true, i+1+j
		case c == '"':
			j := strings.IndexByte(l[i+1:], '"')
			if j < 0 {
				return nil, false
			}
			in := l[i+1 : i+1+j]
			for k := 0; k < len(in); k++ {
				if !plainByte(in[k]) && in[k] != ' ' && in[k] != '\t' {
					return nil, false
				}
			}
			w.WriteString(in)
			inWord, i = true, i+1+j
		case plainByte(c):
			w.WriteByte(c)
			inWord = true
		default:
			return nil, false
		}
	}
	end()
	if len(words) < 2 || !hookKeys[words[0]] {
		return nil, false
	}
	return words, true
}

// plainByte: printable ASCII the shell takes literally anywhere in a word.
func plainByte(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		return true
	}
	return strings.IndexByte("-_./:,=+@%^", c) >= 0
}

var hunkRe = regexp.MustCompile(`^@@ -\d+(?:,(\d+))? \+\d+(?:,(\d+))? @@`)

// hunkCounts reads the old and new line counts of a hunk header; an
// omitted count is 1.
func hunkCounts(l string) (int, int, error) {
	m := hunkRe.FindStringSubmatch(l)
	if m == nil {
		return 0, 0, fmt.Errorf("not a hunk header: %q", l)
	}
	n := func(s string) int {
		if s == "" {
			return 1
		}
		v, _ := strconv.Atoi(s)
		return v
	}
	return n(m[1]), n(m[2]), nil
}

// waitReload finds this node's srvreload task started after since and waits
// for it (step 7). With mustFind, a task that never shows up is an error.
func (m *Manager) waitReload(ctx context.Context, since int64, mustFind bool) error {
	deadline := m.Clock.Mono() + m.reloadWait()
	for {
		tasks, err := m.PVE.Tasks(ctx, "", "", "srvreload", since)
		if err != nil {
			return err
		}
		var upid string
		for _, t := range tasks {
			if t.ID == "networking" && t.StartTime >= since {
				upid = t.UPID
				if t.Running {
					break
				}
			}
		}
		if upid != "" {
			st, err := m.Engine.WaitTask(ctx, upid)
			if err != nil {
				return err
			}
			if st != "OK" {
				return reconcile.Transient(ReasonApplyFailed, "node network reload: %s", st)
			}
			return nil
		}
		if !mustFind {
			return nil
		}
		if m.Clock.Mono() > deadline {
			return reconcile.Transient(ReasonApplyFailed, "no srvreload task for this node after the SDN apply")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-m.Clock.After(m.poll()):
		}
	}
}

// checkBridges is step 9 for the bridges: as the kernel has them, not
// PVE's network listing, which reads the configuration (07 §2.31).
func (m *Manager) checkBridges(ctx context.Context, present, absent []string) error {
	if len(present) == 0 && len(absent) == 0 {
		return nil
	}
	links, err := m.KernelLinks(ctx)
	if err != nil {
		return err
	}
	for _, b := range present {
		if _, ok := links[b]; !ok {
			return reconcile.Transient(ReasonBridgeMissing, "bridge %s is not on the node after the SDN apply", b)
		}
	}
	for _, b := range absent {
		if _, ok := links[b]; ok {
			return notRemoved(b, portsOf(links, b))
		}
	}
	return nil
}

// notRemoved: a deleted VNet's bridge is still in the kernel. With ports
// on it ifupdown2 keeps it and only someone else can take them away
// (Blocked); without, another reload should have removed it (Transient,
// 04 §4.2).
func notRemoved(bridge string, ports []string) error {
	if len(ports) > 0 {
		e := reconcile.Blocked(ReasonBridgeNotRemoved, "bridge %s of a deleted VNet is still on the node with %s on it; "+
			"ifupdown2 keeps a bridge with VM ports (07 §2.31), it goes with one more SDN apply once they are gone", bridge, strings.Join(ports, ", "))
		e.Details = map[string]any{"bridge": bridge, "ports": ports}
		return e
	}
	e := reconcile.Transient(ReasonBridgeNotRemoved, "bridge %s of a deleted VNet is still on the node after a reload, with nothing on it", bridge)
	e.Details = map[string]any{"bridge": bridge, "ports": []string{}}
	return e
}

// KernelLinks lists the node's network devices as the kernel has them
// (ip -j link show): name → the bridge it is a port of, "" for none.
func (m *Manager) KernelLinks(ctx context.Context) (map[string]string, error) {
	out, err := m.Run.Run(ctx, nil, "ip", "-j", "link", "show")
	if err != nil {
		return nil, fmt.Errorf("ip link: %w", err)
	}
	var links []struct {
		IfName string `json:"ifname"`
		Master string `json:"master"`
	}
	if err := json.Unmarshal(out, &links); err != nil {
		return nil, fmt.Errorf("ip link: %w", err)
	}
	res := make(map[string]string, len(links))
	for _, l := range links {
		if l.IfName != "" {
			res[l.IfName] = l.Master
		}
	}
	return res, nil
}

func portsOf(links map[string]string, bridge string) []string {
	ports := []string{}
	for name, master := range links {
		if master == bridge {
			ports = append(ports, name)
		}
	}
	sort.Strings(ports)
	return ports
}

// KernelBridge reports whether the kernel has a network device named name
// and the devices that are ports of it, sorted (04 §4.2 step 9).
func (m *Manager) KernelBridge(ctx context.Context, name string) (bool, []string, error) {
	links, err := m.KernelLinks(ctx)
	if err != nil {
		return false, nil, err
	}
	if _, ok := links[name]; !ok {
		return false, nil, nil
	}
	return true, portsOf(links, name), nil
}

// Sweep removes bridges that stayed in the kernel after their VNets were
// deleted (04 §4.2 "留在内核里的网桥", 07 §2.31). A bridge that is not in
// the kernel, or whose VNet is still in the SDN configuration, is left
// alone; one with ports on it is Blocked (BridgeNotRemoved) without a
// reload; the others get one SDN transaction without writes, whose node
// reload removes them, and step 9 requires them gone.
func (m *Manager) Sweep(ctx context.Context, owner reconcile.Owner, bridges []string) error {
	links, err := m.KernelLinks(ctx)
	if err != nil {
		return err
	}
	var left []string
	for _, b := range bridges {
		if _, ok := links[b]; ok {
			left = append(left, b)
		}
	}
	if len(left) == 0 {
		return nil
	}
	for _, pending := range []bool{false, true} {
		objs, err := m.PVE.SDNObjects(ctx, "vnets", pending)
		if err != nil {
			return err
		}
		for _, o := range objs {
			if o["state"] != "deleted" {
				left = slices.DeleteFunc(left, func(b string) bool { return b == o["vnet"] })
			}
		}
	}
	for _, b := range left {
		if ports := portsOf(links, b); len(ports) > 0 {
			return notRemoved(b, ports)
		}
	}
	if len(left) == 0 {
		return nil
	}
	m.log().Info("sdn: one more apply to remove bridges left in the kernel", "bridges", left)
	return m.Commit(ctx, Change{Owner: owner, Absent: left})
}

// ---------- uplink (step 9 and the periodic check) ----------

// CheckUplink verifies the WAN bridge address and default route with
// ip -j. When wrong it halts all mutations (04 §4.2) and returns the Blocked
// error; when right again it lifts the halt.
// TODO(owner): 09 has no handling step for HOST_UPLINK_CHANGED yet (TODO-owner.md M3).
func (m *Manager) CheckUplink(ctx context.Context) error {
	addrs, dev, err := m.uplink(ctx)
	if err != nil {
		return err
	}
	if v := invariants.Inv9Uplink(m.Identity, addrs, dev); v != nil {
		if !m.uplinkBad.Swap(true) {
			m.Engine.Event(ctx, resources.EvHostUplinkChanged, "HostConfig", m.Node, v.Error(),
				map[string]any{"bridge": m.Identity.WANBridge, "defaultDev": dev})
			m.log().Error("WAN uplink changed; all changes stopped", "err", v)
		}
		m.Engine.Halt(ReasonUplinkChanged, v.Error())
		return reconcile.Blocked(ReasonUplinkChanged, "%s", v.Error())
	}
	if m.uplinkBad.Swap(false) {
		m.log().Warn("WAN uplink is correct again; changes resume")
	}
	m.Engine.Unhalt()
	return nil
}

// Watch runs CheckUplink now and every interval until ctx ends.
func (m *Manager) Watch(ctx context.Context, every time.Duration) {
	for {
		if err := m.CheckUplink(ctx); err != nil && reconcile.ClassOf(err) != reconcile.ClassBlocked {
			m.log().Warn("uplink check failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-m.Clock.After(every):
		}
	}
}

// BridgeAddrs lists the addresses (address/prefix) on one host network
// device as the kernel reports them (ip -j addr show dev). The SDN check
// reads gateway addresses here, not from PVE's network listing (04 §4.2,
// 07 §2.7).
func (m *Manager) BridgeAddrs(ctx context.Context, dev string) ([]string, error) {
	out, err := m.Run.Run(ctx, nil, "ip", "-j", "addr", "show", "dev", dev)
	if err != nil {
		return nil, fmt.Errorf("ip addr: %w", err)
	}
	var links []struct {
		AddrInfo []struct {
			Family    string `json:"family"`
			Local     string `json:"local"`
			PrefixLen int    `json:"prefixlen"`
		} `json:"addr_info"`
	}
	if err := json.Unmarshal(out, &links); err != nil {
		return nil, fmt.Errorf("ip addr: %w", err)
	}
	var addrs []string
	for _, l := range links {
		for _, a := range l.AddrInfo {
			addrs = append(addrs, fmt.Sprintf("%s/%d", a.Local, a.PrefixLen))
		}
	}
	return addrs, nil
}

func (m *Manager) uplink(ctx context.Context) ([]string, string, error) {
	addrs, err := m.BridgeAddrs(ctx, m.Identity.WANBridge)
	if err != nil {
		return nil, "", err
	}
	out, err := m.Run.Run(ctx, nil, "ip", "-j", "route", "show", "default")
	if err != nil {
		return nil, "", fmt.Errorf("ip route: %w", err)
	}
	var routes []struct {
		Dev string `json:"dev"`
	}
	if err := json.Unmarshal(out, &routes); err != nil {
		return nil, "", fmt.Errorf("ip route: %w", err)
	}
	dev := ""
	if len(routes) > 0 {
		dev = routes[0].Dev
	}
	return addrs, dev, nil
}

// ---------- state ----------

func (m *Manager) loadState(ctx context.Context) (*txState, string, error) {
	var raw, token string
	err := m.DB.View(ctx, func(tx *sqlite.Tx) error {
		var err error
		if raw, err = tx.Meta(MetaTx); err != nil {
			return err
		}
		token, err = tx.Meta(sqlite.MetaSDNLockToken)
		return err
	})
	if err != nil || raw == "" {
		return nil, token, err
	}
	var st txState
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		return nil, token, fmt.Errorf("meta %s: %w", MetaTx, err)
	}
	return &st, token, nil
}

// saveState writes the phase and the token together; nil clears both.
func (m *Manager) saveState(ctx context.Context, st *txState, token string) error {
	raw := ""
	if st != nil {
		b, _ := json.Marshal(st)
		raw = string(b)
	}
	return m.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		if err := tx.SetMeta(MetaTx, raw); err != nil {
			return err
		}
		return tx.SetMeta(sqlite.MetaSDNLockToken, token)
	})
}

func (m *Manager) lockFileToken() string {
	b, err := os.ReadFile(m.abs(LockFile))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// ownsLock reports whether the SDN lock is held with token.
func (m *Manager) ownsLock(token string) bool {
	return token != "" && m.lockFileToken() == token
}

// tokenTime returns the unix ms embedded in a UUIDv7 token, or -1.
func tokenTime(tok string) int64 {
	h := strings.ReplaceAll(tok, "-", "")
	if len(h) != 32 || h[12] != '7' {
		return -1
	}
	b, err := hex.DecodeString(h[:12])
	if err != nil {
		return -1
	}
	var ms int64
	for _, c := range b {
		ms = ms<<8 | int64(c)
	}
	return ms
}
