// Package fwconfirm runs the control plane's side of a firewall
// transaction (01 §5.3 steps 0, 5, 6; 03 §3.3): canary pre-check before a
// first enable, FirewallApply, external verification over new connections,
// FirewallConfirm, and one automatic retry after a revert.
//
// Progress lives only in memory: if claudam-control restarts mid-flow the
// transaction is not confirmed and the agent's timer reverts it (03 §3.3).
//
// TODO(owner): confirm that in-memory progress is acceptable (TODO-owner.md M3).
package fwconfirm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/oklog/ulid/v2"

	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// ErrBusy: a flow is already running for the host.
var ErrBusy = errors.New("a firewall transaction is already being run for this host")

// Store is what the flow needs from the control-plane database.
type Store interface {
	GetHost(ctx context.Context, name string) (pg.Host, error)
	GetResource(ctx context.Context, host, kind, name string) (pg.Resource, error)
	GetStatus(ctx context.Context, host, kind, name string) (pg.ResourceStatus, error)
	GetAction(ctx context.Context, id string) (pg.Action, json.RawMessage, error)
	InsertAction(ctx context.Context, a pg.Action) error
	AddEvent(ctx context.Context, host *string, level, code, kind, name, msg string, details any) error
}

// TxInfo is GET /v1/firewall/transaction (03 §2.6).
type TxInfo struct {
	ID               string `json:"id"`
	State            string `json:"state"`
	Nonce            string `json:"nonce"`
	CanaryPort       int    `json:"canaryPort"`
	RulesDigest      string `json:"rulesDigest"`
	FirstEnable      bool   `json:"firstEnable"`
	RemainingSeconds int    `json:"remainingSeconds"`
}

// Probes are the external checks. Every call must use a new connection.
type Probes interface {
	// Transaction reads the open transaction over a new mutual-TLS
	// connection to 9443.
	Transaction(ctx context.Context, h pg.Host) (TxInfo, error)
	// PVECert returns the fingerprint 8006 presents.
	PVECert(ctx context.Context, h pg.Host) (string, error)
	// SSH logs in with the control plane's key and runs an empty command.
	SSH(ctx context.Context, h pg.Host) error
	// Canary reports whether the canary port answers with this node's
	// greeting.
	Canary(ctx context.Context, h pg.Host, port int) (bool, error)
}

// Config configures a Confirmer.
type Config struct {
	Store  Store
	Probes Probes
	Kick   func(host string) // wake the sync after inserting an action
	Log    *slog.Logger
	// Poll is how often the mirror is read (default 1s).
	Poll time.Duration
	// Attempts per external probe (default 3, 03 §3.3).
	Attempts int
	// ActionTTL of the two actions (default 5 minutes, 02 §6.2).
	ActionTTL time.Duration
	// Wait bounds each wait for the agent (default the transaction
	// timeout plus two minutes).
	Wait time.Duration
	// Local is CLAUDAM_EXTERNAL_CHECKS=off: claudam-control runs on the
	// host, so the probes of step 5 reach it over the loopback and prove
	// nothing about the way in from outside. The flow is the same; a
	// confirmed transaction is recorded as confirmed locally (03 §3.3, 08
	// rule 1.17).
	Local bool
}

// Who confirms a transaction (the host detail's firewallConfirm.confirmedBy,
// 03 §3.3).
const (
	ConfirmedExternal = "external"
	ConfirmedLocal    = "local"
)

// Confirmer runs at most one flow per host.
type Confirmer struct {
	cfg     Config
	mu      sync.Mutex
	running map[string]bool
	// attempts is the current attempt of each running flow (the web
	// admin shows it, 03 §4.9).
	attempts map[string]int
	wg       sync.WaitGroup
}

// New builds a Confirmer with defaults.
func New(cfg Config) *Confirmer {
	if cfg.Poll <= 0 {
		cfg.Poll = time.Second
	}
	if cfg.Attempts <= 0 {
		cfg.Attempts = 3
	}
	if cfg.ActionTTL <= 0 {
		cfg.ActionTTL = 5 * time.Minute
	}
	if cfg.Wait <= 0 {
		cfg.Wait = resources.FirewallTxTimeout + 2*time.Minute
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	return &Confirmer{cfg: cfg, running: map[string]bool{}, attempts: map[string]int{}}
}

// Running reports whether a flow runs for host.
func (c *Confirmer) Running(host string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.running[host]
}

// State reports whether a flow runs for host and which attempt it is on
// (0 before the first one starts). It lives only in this process.
func (c *Confirmer) State(host string) (running bool, attempt int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.running[host], c.attempts[host]
}

// ConfirmedBy is how this control plane confirms: external, or local
// with CLAUDAM_EXTERNAL_CHECKS=off.
func (c *Confirmer) ConfirmedBy() string {
	if c.cfg.Local {
		return ConfirmedLocal
	}
	return ConfirmedExternal
}

// Wait blocks until every flow ended (tests, shutdown).
func (c *Confirmer) Wait() { c.wg.Wait() }

// Outcome is the end of a flow (for tests and logs).
type Outcome struct {
	Confirmed bool
	Attempts  int
	Reason    string
}

// Start begins the flow for host and returns the FirewallApply action id.
// The canary pre-check of a first enable runs before the action is
// stored. jobs outlives the request; done (optional) receives the outcome.
func (c *Confirmer) Start(ctx, jobs context.Context, host string, done func(Outcome)) (string, error) {
	c.mu.Lock()
	if c.running[host] {
		c.mu.Unlock()
		return "", ErrBusy
	}
	c.running[host] = true
	c.mu.Unlock()
	f := &flow{c: c, host: host}
	id, err := f.begin(ctx)
	if err != nil {
		c.release(host)
		return "", err
	}
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		defer c.release(host)
		out := f.finish(jobs, id)
		if done != nil {
			done(out)
		}
	}()
	return id, nil
}

func (c *Confirmer) release(host string) {
	c.mu.Lock()
	delete(c.running, host)
	delete(c.attempts, host)
	c.mu.Unlock()
}

// ---------- one flow ----------

type flow struct {
	c        *Confirmer
	host     string
	h        pg.Host
	first    bool // first enable: the firewall was Disabled
	canaryUp bool // canary answered before the first enable
	attempt  int
}

func (f *flow) event(ctx context.Context, level, code, msg string, details any) {
	host := f.host
	if err := f.c.cfg.Store.AddEvent(context.WithoutCancel(ctx), &host, level, code, resources.KindHostConfig, f.host, msg, details); err != nil {
		f.c.cfg.Log.Warn("recording event failed", "code", code, "err", err)
	}
}

func (f *flow) firewall(ctx context.Context) (resources.FirewallStatus, bool, error) {
	st, err := f.c.cfg.Store.GetStatus(ctx, f.host, resources.KindHostConfig, f.host)
	if errors.Is(err, pg.ErrNotFound) {
		return resources.FirewallStatus{}, false, nil
	}
	if err != nil {
		return resources.FirewallStatus{}, false, err
	}
	var s resources.HostConfigStatus
	if err := json.Unmarshal(st.Status, &s); err != nil {
		return resources.FirewallStatus{}, false, err
	}
	return s.Firewall, true, nil
}

// begin does step 0 and stores FirewallApply.
func (f *flow) begin(ctx context.Context) (string, error) {
	f.attempt++
	f.c.mu.Lock()
	f.c.attempts[f.host] = f.attempt
	f.c.mu.Unlock()
	h, err := f.c.cfg.Store.GetHost(ctx, f.host)
	if err != nil {
		return "", err
	}
	f.h = h
	r, err := f.c.cfg.Store.GetResource(ctx, f.host, resources.KindHostConfig, f.host)
	if err != nil {
		return "", err
	}
	var spec resources.HostConfigSpec
	if err := json.Unmarshal(r.SpecBytes, &spec); err != nil {
		return "", err
	}
	fw, ok, err := f.firewall(ctx)
	if err != nil {
		return "", err
	}
	f.first = !ok || fw.State == resources.FirewallDisabled
	f.canaryUp = false
	if f.first {
		// Step 0: the canary must answer now so that "no longer answers"
		// later means something.
		f.canaryUp = f.anyCanary(ctx, resources.FirewallCanaryPort)
		if !f.canaryUp {
			f.c.cfg.Log.Info("canary port not reachable before the first enable; the reverse check is skipped", "host", f.host)
		}
	}
	pre := resources.FirewallApplyPre{Generation: r.Generation, RulesDigest: resources.FirewallDigest(&spec)}
	return f.insert(ctx, resources.ActionFirewallApply, pre)
}

func (f *flow) insert(ctx context.Context, kind string, pre any) (string, error) {
	id := ulid.Make().String()
	ttl := int(f.c.cfg.ActionTTL / time.Second)
	body, err := json.Marshal(map[string]any{"id": id, "kind": kind,
		"target":     map[string]any{"kind": resources.KindHostConfig, "name": f.host},
		"ttlSeconds": ttl, "preconditions": pre, "params": map[string]any{}})
	if err != nil {
		return "", err
	}
	a := pg.Action{ID: id, Host: f.host, Kind: kind, TargetKind: resources.KindHostConfig, TargetName: f.host,
		Body: body, ExpiresAt: time.Now().Add(f.c.cfg.ActionTTL)}
	if err := f.c.cfg.Store.InsertAction(ctx, a); err != nil {
		return "", err
	}
	if f.c.cfg.Kick != nil {
		f.c.cfg.Kick(f.host)
	}
	return id, nil
}

// failure is why an attempt ended; retry says whether a second attempt
// may help (the transaction was reverted or aborted, not refused).
type failure struct {
	reason string
	retry  bool
}

func (e *failure) Error() string { return e.reason }

// finish runs the rest of the flow and the single retry.
func (f *flow) finish(ctx context.Context, applyID string) Outcome {
	for {
		err := f.attemptFrom(ctx, applyID)
		if err == nil {
			return Outcome{Confirmed: true, Attempts: f.attempt}
		}
		var fe *failure
		retry := errors.As(err, &fe) && fe.retry
		if retry && f.attempt < 2 && ctx.Err() == nil {
			f.c.cfg.Log.Warn("firewall transaction failed; retrying once", "host", f.host, "reason", err)
			id, berr := f.begin(ctx)
			if berr == nil {
				applyID = id
				continue
			}
			err = berr
		}
		f.event(ctx, resources.LevelCritical, resources.EvCPFirewallGaveUp, "firewall transaction not confirmed: "+err.Error(),
			map[string]any{"attempts": f.attempt, "reason": err.Error()})
		return Outcome{Attempts: f.attempt, Reason: err.Error()}
	}
}

// attemptFrom follows one transaction from its FirewallApply action.
func (f *flow) attemptFrom(ctx context.Context, applyID string) error {
	a, result, err := f.waitAction(ctx, applyID)
	if err != nil {
		return err
	}
	switch a.State {
	case resources.ActionSucceeded:
	case resources.ActionFailed:
		return &failure{reason: "FirewallApply failed: " + a.Reason, retry: true}
	default:
		return &failure{reason: "FirewallApply " + a.State + ": " + a.Reason}
	}
	var res struct {
		TransactionID string `json:"transactionId"`
	}
	if err := json.Unmarshal(result, &res); err != nil || res.TransactionID == "" {
		return &failure{reason: "FirewallApply returned no transaction id"}
	}
	txID := res.TransactionID

	info, err := f.waitPending(ctx, txID)
	if err != nil {
		return err
	}
	if item, err := f.verify(ctx, txID, info); err != nil {
		f.event(ctx, resources.LevelWarning, resources.EvCPFirewallVerifyFail, "external verification failed: "+item,
			map[string]any{"transactionId": txID, "item": item, "error": err.Error()})
		// Not confirming: the agent's timer reverts the transaction.
		var fe *failure
		if werr := f.waitEnd(ctx, txID); werr != nil && !errors.As(werr, &fe) {
			return werr
		}
		return &failure{reason: "external verification failed (" + item + ")", retry: true}
	}
	// Step 6, with one more try after a rejected confirmation while the
	// transaction is still open (03 §3.3).
	for try := 0; try < 2; try++ {
		id, err := f.insert(ctx, resources.ActionFirewallConfirm, resources.FirewallConfirmPre{TransactionID: txID, Nonce: info.Nonce})
		if err != nil {
			return err
		}
		ca, _, err := f.waitAction(ctx, id)
		if err != nil {
			return err
		}
		if ca.State == resources.ActionSucceeded {
			break
		}
		f.c.cfg.Log.Warn("FirewallConfirm not accepted", "host", f.host, "state", ca.State, "reason", ca.Reason)
		fw, _, err := f.firewall(ctx)
		if err != nil {
			return err
		}
		if fw.Transaction == nil || fw.Transaction.ID != txID || fw.State != resources.FirewallPendingConfirm {
			break
		}
		info.Nonce = fw.Transaction.Nonce
	}
	if err := f.waitEnd(ctx, txID); err != nil {
		return err
	}
	if f.c.cfg.Local {
		// Beside the agent's HOST_FIREWALL_CONFIRMED: nothing outside the
		// host checked the way in (03 §3.3).
		f.event(ctx, resources.LevelWarning, resources.EvCPFirewallConfirmedLocally,
			"firewall transaction confirmed from the host itself; whether it can be reached from outside was not checked",
			map[string]any{"transactionId": txID, "rulesDigest": info.RulesDigest})
	}
	return nil
}

// waitAction waits for an action's final state in the mirror.
func (f *flow) waitAction(ctx context.Context, id string) (pg.Action, json.RawMessage, error) {
	deadline := time.Now().Add(f.c.cfg.ActionTTL + time.Minute)
	for {
		a, result, err := f.c.cfg.Store.GetAction(ctx, id)
		if err != nil && !errors.Is(err, pg.ErrNotFound) {
			return a, nil, err
		}
		if err == nil {
			switch a.State {
			case resources.ActionSucceeded, resources.ActionFailed, resources.ActionRejected, resources.ActionExpired, resources.ActionLost:
				return a, result, nil
			}
		}
		if time.Now().After(deadline) {
			return a, nil, &failure{reason: "action " + id + " did not finish in time"}
		}
		if err := f.sleep(ctx); err != nil {
			return a, nil, err
		}
	}
}

// waitPending waits until the agent publishes txID as PendingConfirm.
func (f *flow) waitPending(ctx context.Context, txID string) (*resources.FirewallTxInfo, error) {
	deadline := time.Now().Add(f.c.cfg.Wait)
	for {
		fw, _, err := f.firewall(ctx)
		if err != nil {
			return nil, err
		}
		if fw.Transaction != nil && fw.Transaction.ID == txID && fw.State == resources.FirewallPendingConfirm {
			return fw.Transaction, nil
		}
		if lt := fw.LastTransaction; lt != nil && lt.ID == txID {
			return nil, &failure{reason: "transaction " + lt.Result + ": " + lt.Reason, retry: lt.Result != resources.TxConfirmed}
		}
		if time.Now().After(deadline) {
			return nil, &failure{reason: "transaction " + txID + " never reached PendingConfirm"}
		}
		if err := f.sleep(ctx); err != nil {
			return nil, err
		}
	}
}

// waitEnd waits for the transaction's outcome; nil means Confirmed.
func (f *flow) waitEnd(ctx context.Context, txID string) error {
	deadline := time.Now().Add(f.c.cfg.Wait)
	for {
		fw, _, err := f.firewall(ctx)
		if err != nil {
			return err
		}
		if lt := fw.LastTransaction; lt != nil && lt.ID == txID && (fw.Transaction == nil || fw.Transaction.ID != txID) {
			if lt.Result == resources.TxConfirmed {
				return nil
			}
			return &failure{reason: "transaction " + lt.Result + ": " + lt.Reason, retry: true}
		}
		if time.Now().After(deadline) {
			return &failure{reason: "transaction " + txID + " has no outcome"}
		}
		if err := f.sleep(ctx); err != nil {
			return err
		}
	}
}

func (f *flow) sleep(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(f.c.cfg.Poll):
		return nil
	}
}

// ---------- step 5 ----------

// verify runs the external checks; on failure it names the item.
func (f *flow) verify(ctx context.Context, txID string, published *resources.FirewallTxInfo) (string, error) {
	p := f.c.cfg.Probes
	var tx TxInfo
	if err := f.retry(ctx, func(ctx context.Context) error {
		var err error
		tx, err = p.Transaction(ctx, f.h)
		return err
	}); err != nil {
		return "9443", err
	}
	if tx.ID != txID || tx.Nonce != published.Nonce {
		return "9443", fmt.Errorf("the transaction read over a new connection does not match the published one")
	}
	if err := f.retry(ctx, func(ctx context.Context) error {
		fp, err := p.PVECert(ctx, f.h)
		if err == nil && fp != f.h.PVECertFP {
			err = fmt.Errorf("8006 presents %s, registered %s", fp, f.h.PVECertFP)
		}
		return err
	}); err != nil {
		return "8006", err
	}
	if err := f.retry(ctx, func(ctx context.Context) error { return p.SSH(ctx, f.h) }); err != nil {
		return "22", err
	}
	if f.first && f.canaryUp {
		port := published.CanaryPort
		if port == 0 {
			port = resources.FirewallCanaryPort
		}
		if f.anyCanary(ctx, port) {
			return "canary", fmt.Errorf("the canary port still answers with the firewall enabled")
		}
	}
	return "", nil
}

// retry runs a must-pass probe up to Attempts times.
func (f *flow) retry(ctx context.Context, fn func(ctx context.Context) error) error {
	var err error
	for i := 0; i < f.c.cfg.Attempts; i++ {
		if err = fn(ctx); err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return err
}

// anyCanary reports whether any of Attempts tries reached the canary.
func (f *flow) anyCanary(ctx context.Context, port int) bool {
	for i := 0; i < f.c.cfg.Attempts; i++ {
		if ok, err := f.c.cfg.Probes.Canary(ctx, f.h, port); err == nil && ok {
			return true
		}
	}
	return false
}
