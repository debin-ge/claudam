// Package sync runs the control plane's per-host synchronization with the
// agents (01 §7, 03 §3): connect, reseed on a changed store, reconcile the
// manifest, long-poll status, pull events, deliver resources, secrets and
// actions.
package sync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"strconv"
	gosync "sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"claudam/internal/control/agentclient"
	"claudam/internal/control/keys"
	"claudam/internal/control/secrets"
	"claudam/internal/faults"
	"claudam/internal/pki"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// Hooks let later milestones attach control-plane logic to the sync
// without the sync knowing about tenants or proxies.
type Hooks struct {
	// OnStatus runs inside the status batch transaction.
	OnStatus func(ctx context.Context, tx pgx.Tx, host string, items []pg.StatusItem) error
	// OnDelivered runs after a resource generation was accepted.
	OnDelivered func(ctx context.Context, host, kind, name string, gen int64)
	// OnRejected runs when the agent refused a resource with a 4xx answer.
	OnRejected func(ctx context.Context, host, kind, name string, gen int64, code string)
	// AfterStatus runs after a status batch transaction ended.
	AfterStatus func(ctx context.Context, host string, committed bool)
	// OnPurged runs after the agent removed a finished resource (03 §3.2).
	OnPurged func(ctx context.Context, host, kind, name string) error
	// OnImport records the control-plane side of a resource a takeover
	// imported (03 §3.7), inside a savepoint. A non-empty conflict rolls
	// the import of this resource back; notes go into the result.
	OnImport func(ctx context.Context, tx pgx.Tx, host, kind, name string, spec []byte) (notes []any, conflict string, err error)
	// AfterTakeover runs once what a takeover changed for a host is
	// committed.
	AfterTakeover func(ctx context.Context, host string)
}

// Config configures the syncer.
type Config struct {
	DB                *pg.DB
	Keys              *keys.Dir
	Log               *slog.Logger
	Proxy             string // CLAUDAM_AGENT_PROXY
	ReconcileInterval time.Duration
	EventInterval     time.Duration
	PollWait          time.Duration
	HostScan          time.Duration
	MinSchemaRevision int
	// AgentURL maps a host to its agent base URL (tests override it).
	AgentURL func(h pg.Host) string
	// RequestTimeout overrides agentclient.RequestTimeout (tests).
	RequestTimeout time.Duration
	Hooks          Hooks
	// LocalConfirm is CLAUDAM_EXTERNAL_CHECKS=off: an agent upgrade is
	// confirmed over this host's own connection, and CP_AGENT_UPGRADED
	// says so (03 §3.4).
	LocalConfirm bool
}

// Syncer runs one loop per enrolled host.
type Syncer struct {
	cfg   Config
	mu    gosync.Mutex
	hosts map[string]*hostSync
	locks map[string]*gosync.Mutex
	// upgrading marks hosts with an agent upgrade in progress, with the
	// version being installed.
	upgrading map[string]string
	// certMu serializes controller client certificate rotations.
	certMu gosync.Mutex
}

// New builds a syncer with defaults filled in.
func New(cfg Config) *Syncer {
	if cfg.ReconcileInterval == 0 {
		cfg.ReconcileInterval = 600 * time.Second
	}
	if cfg.EventInterval == 0 {
		cfg.EventInterval = 15 * time.Second
	}
	if cfg.PollWait == 0 {
		cfg.PollWait = 30 * time.Second
	}
	if cfg.HostScan == 0 {
		cfg.HostScan = 10 * time.Second
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.AgentURL == nil {
		cfg.AgentURL = func(h pg.Host) string { return "https://" + net.JoinHostPort(h.Address, "9443") }
	}
	return &Syncer{cfg: cfg, hosts: map[string]*hostSync{}}
}

// Run starts host loops until ctx ends.
func (s *Syncer) Run(ctx context.Context) {
	var wg gosync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); s.clientCertLoop(ctx) }()
	t := time.NewTicker(s.cfg.HostScan)
	defer t.Stop()
	for {
		names, err := s.cfg.DB.ListAgentHosts(ctx)
		if err == nil {
			s.mu.Lock()
			for _, n := range names {
				if _, ok := s.hosts[n]; ok {
					continue
				}
				h := &hostSync{s: s, name: n, kick: make(chan struct{}, 1), restart: make(chan struct{}, 1), log: s.cfg.Log.With("host", n)}
				s.hosts[n] = h
				wg.Add(1)
				go func() { defer wg.Done(); h.run(ctx) }()
			}
			s.mu.Unlock()
		}
		select {
		case <-ctx.Done():
			wg.Wait()
			return
		case <-t.C:
		}
	}
}

// Kick wakes the delivery loop of a host (after a database change).
func (s *Syncer) Kick(host string) {
	s.mu.Lock()
	h := s.hosts[host]
	s.mu.Unlock()
	if h != nil {
		h.wake()
	}
}

// restartHost makes a host's session reconnect (its certificates
// changed).
func (s *Syncer) restartHost(host string) {
	s.mu.Lock()
	h := s.hosts[host]
	s.mu.Unlock()
	if h != nil {
		select {
		case h.restart <- struct{}{}:
		default:
		}
	}
}

// Connected reports whether the host's session is up.
func (s *Syncer) Connected(host string) bool {
	s.mu.Lock()
	h := s.hosts[host]
	s.mu.Unlock()
	return h != nil && h.connected.Load()
}

// Client returns a client for a host (enrollment, upgrades, takeover). It
// accepts the agent's next certificate while a renewal is in flight and
// presents the client certificate this agent accepts (03 §3.6).
func (s *Syncer) Client(ctx context.Context, host string) (*agentclient.Client, error) {
	a, err := s.cfg.DB.GetAgent(ctx, host)
	if err != nil {
		return nil, err
	}
	return s.dial(ctx, a, s.pairFor(a))
}

func (s *Syncer) dial(ctx context.Context, a pg.Agent, pair pki.KeyPair) (*agentclient.Client, error) {
	h, err := s.cfg.DB.GetHost(ctx, a.Host)
	if err != nil {
		return nil, err
	}
	if a.CertPin == "" {
		return nil, errors.New("host has no pinned agent certificate")
	}
	id := s.identity(pair)
	host := a.Host
	id.Refused = func(path string, e *agentclient.Error) { s.controllerRefused(host, path, e) }
	c, err := agentclient.NewPinned(s.cfg.AgentURL(h), a.CertPin, a.NextCertPin, id, s.cfg.Proxy)
	if c != nil {
		c.Timeout = s.cfg.RequestTimeout
	}
	return c, err
}

// pairFor picks the client certificate an agent accepts: the current one,
// unless a rotation is unfinished and this agent only knows the old one.
func (s *Syncer) pairFor(a pg.Agent) pki.KeyPair {
	k := s.cfg.Keys
	cur := k.ClientPair()
	prev := k.PrevClientPair()
	if prev == nil || slices.Contains(a.ControllerPins, k.ClientPin()) {
		return cur
	}
	if slices.Contains(a.ControllerPins, k.PrevClientPin()) {
		return *prev
	}
	return cur
}

// Verify connects to a host's agent with a given pin and reads /v1/info
// (enrollment step 10).
func (s *Syncer) Verify(ctx context.Context, h pg.Host, pin string) error {
	_, err := s.AgentInfo(ctx, h, pin)
	return err
}

// AgentInfo connects to a host's agent with a given pin and returns its
// /v1/info (the checks after a layout migration, 04 §15.5).
func (s *Syncer) AgentInfo(ctx context.Context, h pg.Host, pin string) (agentclient.Info, error) {
	c, err := agentclient.New(s.cfg.AgentURL(h), pin, s.identity(s.cfg.Keys.ClientPair()), s.cfg.Proxy)
	if err != nil {
		return agentclient.Info{}, err
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return c.Info(ctx)
}

func (s *Syncer) identity(pair pki.KeyPair) agentclient.Identity {
	k := s.cfg.Keys
	return agentclient.Identity{
		ControllerID: k.Inst().ControllerID,
		Epoch:        func() int64 { return k.Inst().Epoch },
		Client:       pair,
		AgentCA:      k.AgentCA.CertPEM,
	}
}

// ReadOnlyRefusedPrefix starts the read-only reason set when an agent
// refuses this controller.
const ReadOnlyRefusedPrefix = "refused by agent"

// controllerRefused handles an agent refusing this controller with
// StaleController or UnknownController (01 §7.1, 03 §3.7 and §4.1). The
// agent's epoch is remembered so the next takeover starts above it. Outside
// a takeover (whose result reports the refusal) the control plane turns
// read-only until the next takeover, whatever the request was.
func (s *Syncer) controllerRefused(host, path string, e *agentclient.Error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db := s.cfg.DB
	agentEpoch, known := epochOf(e.Details["epoch"])
	if known {
		if err := db.NoteAgentEpoch(ctx, agentEpoch); err != nil {
			s.cfg.Log.Warn("recording the agent's epoch failed", "host", host, "err", err)
		}
	}
	if path == agentclient.TakeoverPath {
		return
	}
	reason := fmt.Sprintf("%s %s (%s); run a takeover", ReadOnlyRefusedPrefix, host, e.Code)
	set, err := db.SetReadOnlyIfWritable(ctx, reason)
	if err != nil {
		s.cfg.Log.Warn("turning read-only failed", "host", host, "err", err)
		return
	}
	if !set {
		return
	}
	own := s.cfg.Keys.Inst().Epoch
	details := map[string]any{"host": host, "code": e.Code, "path": path, "epoch": own, "epochLabel": keys.EpochLabel(own)}
	if known {
		details["agentEpoch"], details["agentEpochLabel"] = agentEpoch, keys.EpochLabel(agentEpoch)
	}
	s.cfg.Log.Error("control plane is read-only", "reason", reason)
	if err := db.AddEvent(ctx, &host, resources.LevelCritical, resources.EvCPEpochMismatch, "", "", reason, details); err != nil {
		s.cfg.Log.Warn("recording event failed", "code", resources.EvCPEpochMismatch, "err", err)
	}
}

// refused reports whether err is an agent refusing this controller; the
// client hook has already handled it.
func refused(err error) bool {
	return agentclient.IsCode(err, resources.CodeStaleController) || agentclient.IsCode(err, resources.CodeUnknownController)
}

// ---------- per host ----------

type hostSync struct {
	s         *Syncer
	name      string
	log       *slog.Logger
	kick      chan struct{}
	restart   chan struct{}
	connected atomic.Bool

	// connectedSince is when the current session got through /v1/info and
	// the store check; zero until then. Only the run goroutine touches it.
	connectedSince time.Time

	// rejected remembers generations refused with a 4xx answer so they are
	// not resent (03 §3.2); a new generation clears it.
	rejMu    gosync.Mutex
	rejected map[string]int64
}

func (h *hostSync) wake() {
	select {
	case h.kick <- struct{}{}:
	default:
	}
}

func (h *hostSync) db() *pg.DB { return h.s.cfg.DB }

func (h *hostSync) event(ctx context.Context, level, code, kind, name, msg string, details any) {
	host := h.name
	if err := h.db().AddEvent(ctx, &host, level, code, kind, name, msg, details); err != nil {
		h.log.Warn("recording event failed", "code", code, "err", err)
	}
}

// Reconnect schedule (03 §3.1).
const (
	reconnectMin = 2 * time.Second
	reconnectMax = 60 * time.Second
	// stableSession is how long a session must stay connected for its end
	// to start the schedule over. Shorter ones keep backing off so an agent
	// that accepts and then drops every session is not hammered every 2 s.
	stableSession = 60 * time.Second
)

// reconnectBackoff is the wait between failed sessions of one host.
type reconnectBackoff struct {
	next     time.Duration
	failures int
}

func (b *reconnectBackoff) reset() { b.next, b.failures = reconnectMin, 0 }

// failed records a session that ended with an error after staying connected
// for connectedFor (zero if it never connected) and returns the wait before
// the next attempt.
func (b *reconnectBackoff) failed(connectedFor time.Duration) time.Duration {
	if b.next == 0 || connectedFor >= stableSession {
		b.reset()
	}
	wait := b.next
	b.failures++
	b.next = min(2*b.next, reconnectMax)
	return wait
}

func (h *hostSync) run(ctx context.Context) {
	var backoff reconnectBackoff
	backoff.reset()
	for ctx.Err() == nil {
		h.connectedSince = time.Time{}
		err := h.session(ctx)
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, errSessionRestart) {
			// Planned reconnect (store or certificate change): not an
			// outage.
			backoff.reset()
			select {
			case <-ctx.Done():
				return
			case <-time.After(500 * time.Millisecond):
			}
			continue
		}
		if h.connected.Swap(false) {
			h.event(ctx, resources.LevelWarning, resources.EvCPHostOffline, "", "", "agent connection lost", map[string]any{"error": err.Error()})
		}
		var connectedFor time.Duration
		if !h.connectedSince.IsZero() {
			connectedFor = time.Since(h.connectedSince)
		}
		wait := backoff.failed(connectedFor)
		h.log.Info("agent session ended", "err", err, "failures", backoff.failures, "connectedFor", connectedFor.Round(time.Second), "retryIn", wait)
		var ae *agentclient.Error
		if errors.As(err, &ae) && ae.RetryAfter > 0 {
			wait = ae.RetryAfter
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

var errSessionRestart = errors.New("session restart requested")

// session runs one connected period. It returns when the connection fails
// or the agent store changes.
func (h *hostSync) session(ctx context.Context) error {
	c, err := h.s.Client(ctx, h.name)
	if err != nil {
		return err
	}
	defer c.Close()
	info, err := c.Info(ctx)
	if err != nil {
		return err
	}
	if err := h.db().UpdateAgentInfo(ctx, h.name, info.Version, info.SchemaRevision, info.BootID); err != nil {
		return err
	}
	if err := h.checkStore(ctx, info.StoreID); err != nil {
		return err
	}
	h.connectedSince = time.Now()
	if !h.connected.Swap(true) {
		h.event(ctx, resources.LevelInfo, resources.EvCPHostOnline, "", "", "agent connected", map[string]any{"version": info.Version})
	}
	if err := h.reconcile(ctx, c); err != nil {
		return err
	}

	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	errc := make(chan error, 5)
	go func() { errc <- h.certLoop(sctx) }()
	go func() { errc <- h.statusLoop(sctx, c, info.StoreID) }()
	go func() { errc <- h.eventLoop(sctx, c, info.StoreID) }()
	go func() { errc <- h.deliveryLoop(sctx, c) }()
	go func() {
		t := time.NewTicker(h.s.cfg.ReconcileInterval)
		defer t.Stop()
		for {
			select {
			case <-sctx.Done():
				errc <- sctx.Err()
				return
			case <-t.C:
				if err := h.reconcile(sctx, c); err != nil {
					errc <- err
					return
				}
			}
		}
	}()
	err = <-errc
	cancel()
	return err
}

// certLoop keeps the host's certificates current (03 §3.6): at session
// start and every CertCheckInterval. A changed certificate restarts the
// session so its connections use the new one; a failure is logged and
// retried at the next check.
func (h *hostSync) certLoop(ctx context.Context) error {
	t := time.NewTicker(CertCheckInterval)
	defer t.Stop()
	for {
		changed, err := h.s.maintainHostCerts(ctx, h.name)
		if err != nil && ctx.Err() == nil {
			h.log.Warn("certificate maintenance failed", "err", err)
		}
		if changed {
			return errSessionRestart
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-h.restart:
			return errSessionRestart
		case <-t.C:
		}
	}
}

// checkStore adopts the first store id or reseeds on a change (03 §3.5).
func (h *hostSync) checkStore(ctx context.Context, storeID string) error {
	a, err := h.db().GetAgent(ctx, h.name)
	if err != nil {
		return err
	}
	switch a.StoreID {
	case storeID:
		return nil
	case "":
		return h.db().AdoptStoreID(ctx, h.name, storeID)
	}
	lost, err := h.db().ResetForReseed(ctx, h.name, storeID)
	if err != nil {
		return err
	}
	h.resetRejected()
	h.event(ctx, resources.LevelCritical, resources.EvCPAgentStoreChanged, "", "", "agent store changed; resending everything",
		map[string]any{"previousStoreId": a.StoreID, "storeId": storeID, "actionsLost": lost})
	return nil
}

func (h *hostSync) resetRejected() {
	h.rejMu.Lock()
	h.rejected = nil
	h.rejMu.Unlock()
}

// ---------- reconciliation (01 §7.5) ----------

type key struct{ kind, name string }

func (h *hostSync) reconcile(ctx context.Context, c *agentclient.Client) error {
	l := h.s.hostLock(h.name)
	l.Lock()
	defer l.Unlock()
	if a, err := h.db().GetAgent(ctx, h.name); err != nil {
		return err
	} else if pendingTakeover(a) {
		// A takeover that could not reach this host earlier (03 §3.7).
		in, err := h.db().GetInstance(ctx)
		if err != nil {
			return err
		}
		if in.Epoch != h.s.cfg.Keys.Inst().Epoch {
			return nil // the takeover itself has not committed yet
		}
		r := h.s.takeoverHost(ctx, c, h.name, "takeover finished on reconnect")
		if r.State != TakeoverDone {
			return fmt.Errorf("takeover of %s: %s", h.name, r.Error)
		}
		level := resources.LevelInfo
		if len(r.Held) > 0 || len(r.Conflicts) > 0 {
			level = resources.LevelCritical
		}
		h.event(ctx, level, resources.EvCPHostTakenOver, "", "", "takeover finished for this host", r)
		h.wake()
		return nil
	}
	m, err := c.Manifest(ctx)
	if err != nil {
		return err
	}
	if a, err := h.db().GetAgent(ctx, h.name); err == nil && a.StoreID != m.StoreID {
		return errSessionRestart
	}
	agentRes := map[key]struct {
		gen    int64
		digest string
	}{}
	for _, r := range m.Resources {
		agentRes[key{r.Kind, r.Name}] = struct {
			gen    int64
			digest string
		}{r.Generation, r.SpecDigest}
	}
	tomb := map[key]int64{}
	for _, t := range m.Tombstones {
		tomb[key{t.Kind, t.Name}] = t.LastGeneration
	}
	dbRes, err := h.db().ListResources(ctx, h.name)
	if err != nil {
		return err
	}
	var conflicts []map[string]any
	known := map[key]bool{}
	for _, r := range dbRes {
		k := key{r.Kind, r.Name}
		known[k] = true
		if r.DeletedAt != nil {
			continue
		}
		if _, ok := tomb[k]; ok {
			// DELETE went through but was not recorded.
			if err := h.db().MarkPurged(ctx, h.name, r.Kind, r.Name); err != nil {
				return err
			}
			continue
		}
		ar, ok := agentRes[k]
		switch {
		case r.HeldReason != nil:
			// Held by a takeover until the operator decides (03 §3.7).
		case !ok || ar.gen < r.Generation:
			// Missing or older on the agent: deliver again.
			if _, err := h.db().Pool.Exec(ctx, `UPDATE resources SET delivered_generation = LEAST(delivered_generation, $4)
				WHERE host = $1 AND kind = $2 AND name = $3`, h.name, r.Kind, r.Name, max(ar.gen, 0)); err != nil {
				return err
			}
		case ar.gen > r.Generation:
			conflicts = append(conflicts, map[string]any{"kind": r.Kind, "name": r.Name, "case": "AgentNewer",
				"agentGeneration": ar.gen, "generation": r.Generation})
		case ar.digest != r.SpecDigest:
			conflicts = append(conflicts, map[string]any{"kind": r.Kind, "name": r.Name, "case": "DigestMismatch",
				"agentGeneration": ar.gen, "generation": r.Generation})
		default:
			if err := h.db().MarkDelivered(ctx, h.name, r.Kind, r.Name, r.Generation); err != nil {
				return err
			}
		}
	}
	for k := range agentRes {
		if !known[k] {
			h.event(ctx, resources.LevelWarning, resources.EvCPReconcileConflict, k.kind, k.name,
				"agent holds a resource the database does not know; not deleting it", map[string]any{"case": "AgentOnly"})
		}
	}
	// Secrets: re-send versions the agent lost.
	have := map[string]bool{}
	for _, s := range m.Secrets {
		have[s.Name+"/"+strconv.FormatInt(s.Version, 10)] = true
	}
	if _, err := h.db().Pool.Exec(ctx, `UPDATE secrets SET delivered = false WHERE host = $1 AND delivered AND purged_at IS NULL
		AND NOT (name || '/' || version::text = ANY($2))`, h.name, keysOf(have)); err != nil {
		return err
	}
	// Open actions: refresh from the agent.
	if err := h.refreshOpenActions(ctx, c); err != nil {
		return err
	}
	result := "ok"
	if len(conflicts) > 0 {
		result = "conflict"
		reason := fmt.Sprintf("reconciliation conflict on %d resource(s); run a takeover", len(conflicts))
		if err := h.db().SetWriteBlocked(ctx, h.name, &reason); err != nil {
			return err
		}
		h.event(ctx, resources.LevelCritical, resources.EvCPReconcileConflict, "", "", reason, map[string]any{"conflicts": conflicts})
	}
	if err := h.db().SetReconcileResult(ctx, h.name, result); err != nil {
		return err
	}
	h.wake()
	return nil
}

func keysOf(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func (h *hostSync) refreshOpenActions(ctx context.Context, c *agentclient.Client) error {
	open, err := h.db().OpenActions(ctx, h.name)
	if err != nil {
		return err
	}
	for _, a := range open {
		rec, err := c.GetAction(ctx, a.ID)
		if err != nil {
			var ae *agentclient.Error
			if errors.As(err, &ae) && ae.Status == 404 {
				continue // left for the reseed path; the store did not change
			}
			return err
		}
		if err := h.db().UpdateActionState(ctx, h.name, a.ID, rec.Status.State, rec.Status.Reason, rec.Status.Result); err != nil {
			return err
		}
	}
	return nil
}

// ---------- status and events ----------

func (h *hostSync) statusLoop(ctx context.Context, c *agentclient.Client, storeID string) error {
	for {
		a, err := h.db().GetAgent(ctx, h.name)
		if err != nil {
			return err
		}
		ch, err := c.StatusChanges(ctx, storeID, a.StatusSeq, h.s.cfg.PollWait)
		if err != nil {
			if agentclient.IsCode(err, resources.CodeStoreChanged) {
				return errSessionRestart
			}
			return err
		}
		if len(ch.Items) == 0 {
			// A poll that brings no change is contact too: the scheduler
			// takes a host without contact for 10 minutes as offline (R7,
			// 03 §3.1).
			if ch.Seq > a.StatusSeq {
				_ = h.db().ApplyStatusBatch(ctx, h.name, storeID, ch.Seq, nil, nil)
			} else if err := h.db().TouchAgent(ctx, h.name); err != nil {
				return err
			}
			continue
		}
		items := make([]pg.StatusItem, 0, len(ch.Items))
		var actions []resources.LastAction
		for _, it := range ch.Items {
			var cs resources.CommonStatus
			_ = json.Unmarshal(it.Status, &cs)
			items = append(items, pg.StatusItem{Kind: it.Kind, Name: it.Name, Generation: it.Generation, StatusSeq: it.StatusSeq,
				ObservedGeneration: cs.ObservedGeneration, Phase: cs.Phase, Status: it.Status})
			if cs.LastAction != nil {
				actions = append(actions, *cs.LastAction)
			}
		}
		err = h.db().ApplyStatusBatch(ctx, h.name, storeID, ch.Seq, items, func(tx pgx.Tx) error {
			faults.Point("sync:status-batch-pre-commit")
			if h.s.cfg.Hooks.OnStatus != nil {
				return h.s.cfg.Hooks.OnStatus(ctx, tx, h.name, items)
			}
			return nil
		})
		if h.s.cfg.Hooks.AfterStatus != nil {
			h.s.cfg.Hooks.AfterStatus(ctx, h.name, err == nil)
		}
		if err != nil {
			return err
		}
		for _, it := range items {
			if it.Phase == resources.TenantDeleted || it.Phase == resources.TemplateRetired {
				h.wake() // purge (03 §3.2)
				break
			}
		}
		for _, la := range actions {
			if err := h.syncAction(ctx, c, la); err != nil {
				return err
			}
		}
	}
}

func finalAction(state string) bool {
	switch state {
	case resources.ActionSucceeded, resources.ActionFailed, resources.ActionRejected, resources.ActionExpired, resources.ActionLost:
		return true
	}
	return false
}

func (h *hostSync) syncAction(ctx context.Context, c *agentclient.Client, la resources.LastAction) error {
	a, _, err := h.db().GetAction(ctx, la.ID)
	if errors.Is(err, pg.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if a.Host != h.name {
		// Another host's action: this agent's report never changes it
		// (03 §2.5).
		h.log.Warn("agent reported another host's action; ignored", "action", la.ID, "actionHost", a.Host)
		return nil
	}
	if finalAction(a.State) || a.State == la.State {
		return nil
	}
	rec, err := c.GetAction(ctx, la.ID)
	if err != nil {
		return err
	}
	return h.db().UpdateActionState(ctx, h.name, la.ID, rec.Status.State, rec.Status.Reason, rec.Status.Result)
}

func (h *hostSync) eventLoop(ctx context.Context, c *agentclient.Client, storeID string) error {
	t := time.NewTicker(h.s.cfg.EventInterval)
	defer t.Stop()
	for {
		if err := h.pullEvents(ctx, c, storeID); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}

func (h *hostSync) pullEvents(ctx context.Context, c *agentclient.Client, storeID string) error {
	for {
		a, err := h.db().GetAgent(ctx, h.name)
		if err != nil {
			return err
		}
		ev, err := c.Events(ctx, a.EventSeq, 500)
		if err != nil {
			return err
		}
		if len(ev.Items) == 0 {
			return nil
		}
		rows := make([]pg.Event, 0, len(ev.Items))
		for _, e := range ev.Items {
			seq := e.Seq
			t, err := time.Parse(time.RFC3339Nano, e.Time)
			if err != nil {
				t = time.Now()
			}
			r := pg.Event{AgentSeq: &seq, Time: t, Level: e.Level, Code: e.Code, Message: e.Message}
			if e.Resource != nil {
				r.ResourceKind, r.ResourceName = e.Resource.Kind, e.Resource.Name
			}
			if e.Code == resources.EvControllerTakeover {
				labelEpochs(e.Details, "epoch", "previousEpoch")
			}
			if e.Details != nil {
				r.Details, _ = json.Marshal(e.Details)
			}
			rows = append(rows, r)
		}
		if err := h.db().ImportAgentEvents(ctx, h.name, storeID, rows, ev.LastSeq); err != nil {
			return err
		}
		if len(ev.Items) < 500 {
			return nil
		}
	}
}

// ---------- delivery ----------

func (h *hostSync) writable(ctx context.Context) (bool, error) {
	in, err := h.db().GetInstance(ctx)
	if err != nil {
		return false, err
	}
	if in.ReadOnlyReason != nil || in.Epoch != h.s.cfg.Keys.Inst().Epoch {
		return false, nil
	}
	a, err := h.db().GetAgent(ctx, h.name)
	if err != nil {
		return false, err
	}
	return a.WriteBlockedReason == nil, nil
}

func (h *hostSync) deliveryLoop(ctx context.Context, c *agentclient.Client) error {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		ok, err := h.writable(ctx)
		if err != nil {
			return err
		}
		if ok {
			if err := h.deliver(ctx, c); err != nil {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		case <-h.kick:
		}
	}
}

// upgradeUnconfirmed reports whether a tenant with install items has to
// wait (03 §3.2): this control plane is upgrading the agent, or the agent
// says it is not running its last confirmed version. A version in trial
// can still be rolled back to one that ignores the items and delivers the
// tenant without them (04 §13 item 30). An answer the agent refuses
// counts as unconfirmed.
func (h *hostSync) upgradeUnconfirmed(ctx context.Context, c deliverer) (bool, error) {
	if up, _ := h.s.Upgrading(h.name); up {
		return true, nil
	}
	st, err := c.GetRelease(ctx)
	if err != nil {
		if agentclient.IsClientError(err) {
			h.log.Warn("release state refused; tenants with install items wait", "err", err)
			return true, nil
		}
		return true, err
	}
	var running, confirmed string
	_ = json.Unmarshal(st.Running, &running)
	_ = json.Unmarshal(st.LastConfirmed, &confirmed)
	return st.State != resources.AgentRunning || running == "" || running != confirmed, nil
}

func (h *hostSync) isRejected(kind, name string, gen int64) bool {
	h.rejMu.Lock()
	defer h.rejMu.Unlock()
	return h.rejected[kind+"/"+name] == gen
}

func (h *hostSync) markRejected(kind, name string, gen int64) {
	h.rejMu.Lock()
	defer h.rejMu.Unlock()
	if h.rejected == nil {
		h.rejected = map[string]int64{}
	}
	h.rejected[kind+"/"+name] = gen
}

// deliver sends everything pending: secrets, then resources in kind order,
// then actions. Network errors end the session (resent on reconnect);
// 4xx answers are recorded and not retried. Resources and secrets that
// need a newer agent than this one stay pending (03 §3.2a).
func (h *hostSync) deliver(ctx context.Context, c deliverer) error {
	a, err := h.db().GetAgent(ctx, h.name)
	if err != nil {
		return err
	}
	rev := a.SchemaRevision
	secs, err := h.db().UndeliveredSecrets(ctx, h.name)
	if err != nil {
		return err
	}
	for _, s := range secs {
		if resources.SecretMinSchemaRevision(s.Type) > rev {
			continue
		}
		body, err := secrets.Open(h.s.cfg.Keys.Master, s)
		if err != nil {
			return fmt.Errorf("opening secret %s/%d: %w", s.Name, s.Version, err)
		}
		_, err = c.PutSecret(ctx, s.Name, s.Version, body)
		clear(body)
		if err != nil {
			if refused(err) {
				return nil
			}
			if agentclient.IsClientError(err) {
				h.event(ctx, resources.LevelCritical, resources.EvCPReconcileConflict, "", "", "agent refused a secret",
					map[string]any{"secret": s.Name, "version": s.Version, "error": err.Error()})
				continue
			}
			return err
		}
		if err := h.db().MarkSecretDelivered(ctx, h.name, s.Name, s.Version); err != nil {
			return err
		}
	}

	res, err := h.db().Undelivered(ctx, h.name)
	if err != nil {
		return err
	}
	unconfirmed := -1 // asked at most once per round, only when needed
	for _, r := range res {
		if h.isRejected(r.Kind, r.Name, r.Generation) || r.MinSchemaRevision > rev {
			continue
		}
		if r.Kind == resources.KindTenant && r.MinSchemaRevision >= resources.RevisionWorkSoftware {
			if unconfirmed < 0 {
				held, err := h.upgradeUnconfirmed(ctx, c)
				if err != nil {
					return err
				}
				unconfirmed = 0
				if held {
					unconfirmed = 1
				}
			}
			if unconfirmed == 1 {
				continue
			}
		}
		if err := h.deliverResource(ctx, c, r); err != nil {
			return err
		}
	}

	if err := h.purge(ctx, c); err != nil {
		return err
	}
	if err := h.cleanSecrets(ctx, c, rev); err != nil {
		return err
	}

	acts, err := h.db().PendingActions(ctx, h.name)
	if err != nil {
		return err
	}
	for _, a := range acts {
		if time.Now().After(a.ExpiresAt) {
			if err := h.db().UpdateActionState(ctx, h.name, a.ID, resources.ActionExpired, "not sent before it expired", nil); err != nil {
				return err
			}
			continue
		}
		rec, err := c.SubmitAction(ctx, a.Body)
		if err != nil {
			if agentclient.IsClientError(err) {
				var ae *agentclient.Error
				errors.As(err, &ae)
				if err := h.db().UpdateActionState(ctx, h.name, a.ID, resources.ActionRejected, ae.Code, nil); err != nil {
					return err
				}
				continue
			}
			return err
		}
		if err := h.db().UpdateActionState(ctx, h.name, a.ID, rec.Status.State, rec.Status.Reason, rec.Status.Result); err != nil {
			return err
		}
	}
	return nil
}

func (h *hostSync) deliverResource(ctx context.Context, c deliverer, r pg.Resource) error {
	res, err := c.PutResource(ctx, r.Kind, r.Name, h.name, r.Generation, r.SpecBytes, r.SpecDigest)
	if err != nil {
		var ae *agentclient.Error
		if !errors.As(err, &ae) || ae.Status >= 500 {
			return err
		}
		switch ae.Code {
		case resources.CodeStaleController, resources.CodeUnknownController:
			return nil // read-only already (controllerRefused)
		case resources.CodeStaleGeneration, resources.CodeGenerationConflict:
			reason := fmt.Sprintf("agent holds a different %s/%s (%s); run a takeover", r.Kind, r.Name, ae.Code)
			if err := h.db().SetWriteBlocked(ctx, h.name, &reason); err != nil {
				return err
			}
			h.event(ctx, resources.LevelCritical, resources.EvCPReconcileConflict, r.Kind, r.Name, reason, ae.Details)
			return nil
		}
		h.markRejected(r.Kind, r.Name, r.Generation)
		h.event(ctx, resources.LevelWarning, resources.EvResourceRejected, r.Kind, r.Name, "agent refused the resource: "+ae.Message,
			map[string]any{"code": ae.Code, "generation": r.Generation, "details": ae.Details})
		if h.s.cfg.Hooks.OnRejected != nil {
			h.s.cfg.Hooks.OnRejected(ctx, h.name, r.Kind, r.Name, r.Generation, ae.Code)
		}
		return nil
	}
	if res.Generation != r.Generation || res.SpecDigest != r.SpecDigest {
		return fmt.Errorf("agent acknowledged %s/%s with generation %d digest %s", r.Kind, r.Name, res.Generation, res.SpecDigest)
	}
	faults.Point("sync:after-put-before-mark-delivered")
	if err := h.db().MarkDelivered(ctx, h.name, r.Kind, r.Name, r.Generation); err != nil {
		return err
	}
	if h.s.cfg.Hooks.OnDelivered != nil {
		h.s.cfg.Hooks.OnDelivered(ctx, h.name, r.Kind, r.Name, r.Generation)
	}
	return nil
}

// purge removes finished deletions from the agent (03 §3.2): Absent, the
// mirrored status at the current generation, and a final phase.
// remover is the part of the agent client that purge and cleanSecrets
// use (tests substitute it).
type remover interface {
	DeleteResource(ctx context.Context, kind, name string) error
	DeleteSecret(ctx context.Context, name string, version int64) error
}

// deliverer is the part of the agent client that deliver uses (tests
// substitute it).
type deliverer interface {
	remover
	GetRelease(ctx context.Context) (agentclient.ReleaseState, error)
	PutSecret(ctx context.Context, name string, version int64, body []byte) (bool, error)
	PutResource(ctx context.Context, kind, name, host string, gen int64, spec []byte, digest string) (agentclient.PutResult, error)
	SubmitAction(ctx context.Context, body []byte) (resources.ActionRecord, error)
}

func (h *hostSync) purge(ctx context.Context, c remover) error {
	rows, err := h.db().Pool.Query(ctx, `SELECT r.kind, r.name FROM resources r
		JOIN resource_status s ON s.host = r.host AND s.kind = r.kind AND s.name = r.name
		WHERE r.host = $1 AND r.deleted_at IS NULL AND r.spec->>'state' = 'Absent' AND s.observed_generation = r.generation
		AND r.delivered_generation = r.generation
		AND (((r.kind = 'Tenant' OR r.kind = 'AccessPoint') AND s.phase = 'Deleted') OR (r.kind = 'Template' AND s.phase = 'Retired'))`, h.name)
	if err != nil {
		return err
	}
	var done []key
	for rows.Next() {
		var k key
		if err := rows.Scan(&k.kind, &k.name); err != nil {
			rows.Close()
			return err
		}
		done = append(done, k)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, k := range done {
		if err := c.DeleteResource(ctx, k.kind, k.name); err != nil && !agentclient.IsCode(err, resources.CodeNotFound) {
			if refused(err) {
				return nil
			}
			if agentclient.IsClientError(err) {
				h.event(ctx, resources.LevelWarning, resources.EvCPReconcileConflict, k.kind, k.name, "agent refused to remove a finished resource",
					map[string]any{"error": err.Error()})
				continue
			}
			return err
		}
		faults.Point("sync:after-delete-before-mark-purged")
		if err := h.db().MarkPurged(ctx, h.name, k.kind, k.name); err != nil {
			return err
		}
		if h.s.cfg.Hooks.OnPurged != nil {
			if err := h.s.cfg.Hooks.OnPurged(ctx, h.name, k.kind, k.name); err != nil {
				return err
			}
		}
	}
	// A purge recorded before a crash (or while read-only) still needs its
	// follow-up.
	return h.s.releasePurgedTenants(ctx, h.name)
}

// releasePurgedTenants runs OnPurged for tenants whose resource is recorded
// as purged but whose slot and proxy are not released yet. OnPurged is
// idempotent.
func (s *Syncer) releasePurgedTenants(ctx context.Context, host string) error {
	if s.cfg.Hooks.OnPurged == nil {
		return nil
	}
	names, err := s.unreleasedTenants(ctx, host)
	if err != nil {
		return err
	}
	for _, n := range names {
		if err := s.cfg.Hooks.OnPurged(ctx, host, resources.KindTenant, n); err != nil {
			return err
		}
	}
	return nil
}

// unreleasedTenants lists tenants recorded as purged whose tenants row is
// not finished yet.
func (s *Syncer) unreleasedTenants(ctx context.Context, host string) ([]string, error) {
	rows, err := s.cfg.DB.Pool.Query(ctx, `SELECT r.name FROM resources r JOIN tenants t ON t.id = r.name
		WHERE r.host = $1 AND r.kind = 'Tenant' AND r.deleted_at IS NOT NULL AND t.purged_at IS NULL ORDER BY r.name`, host)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// secretReferenced is true when a current spec of a resource not purged
// references the secret version s (03 §3.2): a Tenant's proxy credentials
// or password hash or Meridian key, an AccessPoint account's platform or host key.
const secretReferenced = `EXISTS (
	SELECT 1 FROM resources r WHERE r.host = s.host AND r.deleted_at IS NULL AND (
		(r.kind = 'Tenant' AND (
			(r.spec->'gateway'->'proxy'->'credentials'->>'name' = s.name AND (r.spec->'gateway'->'proxy'->'credentials'->>'version')::bigint = s.version)
			OR (r.spec->'work'->'meridian'->'key'->>'name' = s.name AND (r.spec->'work'->'meridian'->'key'->>'version')::bigint = s.version)
			OR (r.spec->'work'->'rootPasswordHash'->>'name' = s.name AND (r.spec->'work'->'rootPasswordHash'->>'version')::bigint = s.version)))
		OR (r.kind = 'AccessPoint' AND EXISTS (
			SELECT 1 FROM jsonb_array_elements(COALESCE(r.spec->'accounts', '[]'::jsonb)) a WHERE
				(a->'platformKey'->>'name' = s.name AND (a->'platformKey'->>'version')::bigint = s.version)
				OR (a->'hostKey'->>'name' = s.name AND (a->'hostKey'->>'version')::bigint = s.version)))))`

// cleanSecrets deletes secret versions no current spec references (03
// §3.2), once every resource of the host this agent can take (rev) is
// delivered at its generation. The purge is recorded only if nothing
// references the version by then; otherwise it is sent again.
func (h *hostSync) cleanSecrets(ctx context.Context, c remover, rev int) error {
	var undelivered int
	if err := h.db().Pool.QueryRow(ctx, `SELECT count(*) FROM resources WHERE host = $1 AND deleted_at IS NULL AND delivered_generation < generation
		AND held_reason IS NULL AND min_schema_revision <= $2`,
		h.name, rev).Scan(&undelivered); err != nil {
		return err
	}
	if undelivered > 0 {
		return nil
	}
	rows, err := h.db().Pool.Query(ctx, `SELECT s.name, s.version, s.delivered FROM secrets s
		WHERE s.host = $1 AND s.purged_at IS NULL AND NOT `+secretReferenced+`
		ORDER BY s.name, s.version`, h.name)
	if err != nil {
		return err
	}
	type sv struct {
		name      string
		version   int64
		delivered bool
	}
	var list []sv
	for rows.Next() {
		var x sv
		if err := rows.Scan(&x.name, &x.version, &x.delivered); err != nil {
			rows.Close()
			return err
		}
		list = append(list, x)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, x := range list {
		if x.delivered {
			err := c.DeleteSecret(ctx, x.name, x.version)
			switch {
			case err == nil, agentclient.IsCode(err, resources.CodeNotFound):
			case agentclient.IsCode(err, resources.CodeSecretInUse):
				continue // still referenced on the agent: next round
			default:
				return err
			}
		}
		faults.Point("sync:secret-deleted-before-purged")
		tag, err := h.db().Pool.Exec(ctx, `UPDATE secrets s SET purged_at = now() WHERE s.host = $1 AND s.name = $2 AND s.version = $3
			AND NOT `+secretReferenced, h.name, x.name, x.version)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 && x.delivered {
			// Referenced again meanwhile (an account came back): the agent
			// may have just dropped it, so send it again.
			if _, err := h.db().Pool.Exec(ctx, `UPDATE secrets SET delivered = false WHERE host = $1 AND name = $2 AND version = $3 AND purged_at IS NULL`,
				h.name, x.name, x.version); err != nil {
				return err
			}
		}
	}
	return nil
}

// epochOf reads an epoch from decoded JSON details.
func epochOf(v any) (int64, bool) {
	switch n := v.(type) {
	case float64:
		return int64(n), n >= 0 && n == float64(int64(n))
	case int64:
		return n, n >= 0
	case json.Number:
		i, err := n.Int64()
		return i, err == nil && i >= 0
	}
	return 0, false
}

// labelEpochs adds "<key>Label" next to each epoch in details (02 §8).
func labelEpochs(details map[string]any, names ...string) {
	for _, k := range names {
		if e, ok := epochOf(details[k]); ok {
			details[k+"Label"] = keys.EpochLabel(e)
		}
	}
}
