// Package agent is the claudam-agent runtime: it owns the local store, the
// reconcile engine, controllers, actions, and implements the 9443 API
// backend (internal/agent/server).
package agent

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"claudam/internal/agent/actions"
	"claudam/internal/agent/config"
	"claudam/internal/agent/executors/pve"
	"claudam/internal/agent/invariants"
	"claudam/internal/agent/server"
	"claudam/internal/agent/vault"
	"claudam/internal/pki"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
	"claudam/internal/version"
)

// Host is the local (non-PVE) executor surface used by the runtime. The
// production implementation lives in internal/agent/executors/host.
type Host interface {
	BootID() (string, error)
}

// Options configure an Agent.
type Options struct {
	Paths    config.Paths
	Identity *config.AgentYAML
	Clock    reconcile.Clock
	PVE      *pve.Client
	Host     Host
	Log      *slog.Logger
	// TaskPoll overrides the PVE task polling interval (tests).
	TaskPoll time.Duration
	// Workers per kind; defaults HostConfig 1, Template 1, Tenant 4.
	Workers map[string]int
}

// Controller reconciles one resource kind.
type Controller interface {
	Kind() string
	Reconcile(ctx context.Context, name string) (reconcile.Result, error)
}

// Agent is the runtime.
type Agent struct {
	opt   Options
	log   *slog.Logger
	clock reconcile.Clock

	DB      *sqlite.DB
	Vault   *vault.Vault
	Engine  *reconcile.Engine
	Actions *actions.Runner
	PVE     *pve.Client
	Host    Host

	ctl      *config.ControllerFile
	serverID *pki.ServerIdentity

	controllers map[string]Controller
	queues      map[string]*reconcile.Queue

	statusMu   sync.Mutex
	statusWake chan struct{}

	startedAt   time.Time
	ready       atomic.Bool
	waitingSeed atomic.Bool
	acceptMu    sync.Mutex // serializes adoption and secret writes

	pauseMu     sync.Mutex
	pauseAt     time.Duration
	pauseCached bool

	hostNet atomic.Value // netip.Prefix of the uplink, from live vmbr0

	rel releaseState

	checksMu sync.Mutex
	checks   map[string]Checker

	metrics metricsCache // work VM monitoring answers (03 §2.1)

	rejectedMu sync.Mutex
	rejected   map[string]bool // controller id and epoch already reported (02 §8)

	// Hooks for later milestones.
	FirewallTx func(ctx context.Context) (any, error)
	// SystemDisks lists the by-id names of system disks (invariant 7); it
	// is refreshed with the uplink network.
	SystemDisks func(ctx context.Context) ([]string, error)
	sysDisks    atomic.Pointer[[]string]

	starters []func(ctx context.Context) error
	loops    []func(ctx context.Context)
	closers  []func()
}

// OnStart adds a recovery hook run by Recover, in order, before the agent
// reports ready (controllers recover their transactions here).
func (a *Agent) OnStart(f func(ctx context.Context) error) { a.starters = append(a.starters, f) }

// OnRun adds a background loop started by Run (patrols); it must return
// when ctx ends.
func (a *Agent) OnRun(f func(ctx context.Context)) { a.loops = append(a.loops, f) }

// OnClose adds a hook run by Close.
func (a *Agent) OnClose(f func()) { a.closers = append(a.closers, f) }

// New opens the store and builds the runtime. It does not start serving.
func New(ctx context.Context, opt Options) (*Agent, error) {
	if opt.Clock == nil {
		opt.Clock = reconcile.NewRealClock()
	}
	if opt.Log == nil {
		opt.Log = slog.Default()
	}
	a := &Agent{opt: opt, log: opt.Log, clock: opt.Clock, PVE: opt.PVE, Host: opt.Host,
		controllers: map[string]Controller{}, queues: map[string]*reconcile.Queue{},
		statusWake: make(chan struct{}), startedAt: opt.Clock.Now()}
	p := opt.Paths
	for _, d := range []string{p.DataDir(), p.Artifacts(), p.FwTx(), p.Upgrade(), p.HostBackup(), p.Tmp()} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}
	db, created, aside, err := sqlite.OpenOrRecreate(p.DB(), sqlite.Options{Now: opt.Clock.Now})
	if err != nil {
		return nil, fmt.Errorf("open agent store: %w", err)
	}
	a.DB = db
	db.SetStatusHook(a.notifyStatus)
	if created {
		a.waitingSeed.Store(true)
		details := map[string]any{"storeId": db.StoreID()}
		if aside != "" {
			details["previous"] = aside
		}
		_ = db.Tx(ctx, func(tx *sqlite.Tx) error {
			return reconcile.AppendEvent(tx, resources.EvAgentStoreCreated, "", "", "local store created; waiting for the control plane to reseed", details)
		})
	} else {
		var hasHC bool
		_ = db.View(ctx, func(tx *sqlite.Tx) error {
			l, err := tx.ListResources(resources.KindHostConfig)
			hasHC = len(l) > 0
			return err
		})
		a.waitingSeed.Store(!hasHC)
	}
	if err := vault.Generate(p.DataKey()); err != nil {
		return nil, err
	}
	if a.Vault, err = vault.Load(p.DataKey()); err != nil {
		return nil, err
	}
	if err := a.checkDataKey(ctx); err != nil {
		return nil, err
	}
	if a.ctl, err = config.LoadController(p.ControllerJSON()); err != nil {
		return nil, err
	}
	a.Engine = &reconcile.Engine{DB: db, Clock: opt.Clock, Tasks: opt.PVE, Paused: a.Paused, Policies: a.hostPolicies, TaskPoll: opt.TaskPoll}
	a.Actions = actions.NewRunner(db, opt.Clock)
	a.Actions.TargetExists = a.resourceExists
	a.Actions.OnFinish = func(act resources.Action, _ string) { a.Enqueue(act.Target.Kind, act.Target.Name) }
	a.registerBaseActions()
	a.serverID = &pki.ServerIdentity{}
	return a, nil
}

// checkDataKey drops local secret ciphertexts made under another data key
// (05 §3.5); affected tenants wait for the control plane to resend.
func (a *Agent) checkDataKey(ctx context.Context) error {
	return a.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		cur, err := tx.Meta(sqlite.MetaDataKeyID)
		if err != nil {
			return err
		}
		if cur != "" && cur != a.Vault.KeyID() {
			n, err := tx.DeleteSecretsNotKey(a.Vault.KeyID())
			if err != nil {
				return err
			}
			if err := reconcile.AppendEvent(tx, resources.EvInvariantViolation, "", "", "data key changed; local secrets discarded", map[string]any{"discarded": n}); err != nil {
				return err
			}
		}
		return tx.SetMeta(sqlite.MetaDataKeyID, a.Vault.KeyID())
	})
}

// Register adds a controller.
func (a *Agent) Register(c Controller) {
	a.controllers[c.Kind()] = c
	a.queues[c.Kind()] = reconcile.NewQueue(a.clock)
}

// Clock returns the agent clock.
func (a *Agent) Clock() reconcile.Clock { return a.clock }

// Log returns the logger.
func (a *Agent) Log() *slog.Logger { return a.log }

// Paths returns the agent paths.
func (a *Agent) Paths() config.Paths { return a.opt.Paths }

// Identity returns the local identity (invariant 2) with the live uplink.
func (a *Agent) Identity() invariants.Identity {
	y := a.opt.Identity
	id := invariants.Identity{Node: y.Node, HostNumber: y.HostNumber, PublicAddress: y.PublicAddress, WANBridge: y.WANBridge}
	if p, ok := a.hostNet.Load().(netip.Prefix); ok {
		id.HostNetwork = p
	}
	if d := a.sysDisks.Load(); d != nil {
		id.SystemDisks = *d
	}
	return id
}

// AgentYAML returns the raw identity file.
func (a *Agent) AgentYAML() *config.AgentYAML { return a.opt.Identity }

// WaitingForSeed reports whether the store was recreated and no HostConfig
// has arrived yet: the agent observes only and changes nothing.
func (a *Agent) WaitingForSeed() bool { return a.waitingSeed.Load() }

// Enqueue schedules a reconcile.
func (a *Agent) Enqueue(kind, name string) {
	if q := a.queues[kind]; q != nil {
		q.Add(name)
	}
}

// EnqueueAfter schedules a reconcile later.
func (a *Agent) EnqueueAfter(kind, name string, d time.Duration) {
	if q := a.queues[kind]; q != nil {
		q.AddAfter(name, d)
	}
}

// EnqueueAll schedules every resource of every registered kind.
func (a *Agent) EnqueueAll(ctx context.Context) {
	_ = a.DB.View(ctx, func(tx *sqlite.Tx) error {
		l, err := tx.ListResources("")
		for _, r := range l {
			a.Enqueue(r.Kind, r.Name)
		}
		return err
	})
}

func (a *Agent) resourceExists(ctx context.Context, kind, name string) bool {
	_, err := a.DB.GetResource(ctx, kind, name)
	return err == nil
}

// Recover runs startup recovery: step timers restart with the monotonic
// clock, actions are decided, and the uplink network is read.
func (a *Agent) Recover(ctx context.Context) error {
	if err := a.DB.Tx(ctx, func(tx *sqlite.Tx) error { return tx.ResetStepTimers() }); err != nil {
		return err
	}
	if err := a.Actions.Recover(ctx); err != nil {
		return err
	}
	a.refreshHostNetwork(ctx)
	for _, f := range a.starters {
		if err := f(ctx); err != nil {
			return err
		}
	}
	a.reportRollbacks(ctx)
	_ = a.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		return reconcile.AppendEvent(tx, resources.EvAgentStarted, "", "", "agent started", map[string]any{"version": version.Version})
	})
	a.ready.Store(true)
	return nil
}

func (a *Agent) refreshHostNetwork(ctx context.Context) {
	if a.SystemDisks != nil {
		if d, err := a.SystemDisks(ctx); err == nil {
			a.sysDisks.Store(&d)
		} else {
			a.log.Warn("listing system disks", "err", err)
		}
	}
	if a.PVE == nil {
		return
	}
	br, err := a.PVE.Bridges(ctx)
	if err != nil {
		return
	}
	if b, ok := br[a.opt.Identity.WANBridge]; ok && b.CIDR != "" {
		if p, err := netip.ParsePrefix(b.CIDR); err == nil {
			a.hostNet.Store(p.Masked())
		}
	}
}

// Alive is the watchdog's liveness check (04 §2): the local store answers
// a read within ctx.
func (a *Agent) Alive(ctx context.Context) error {
	return a.DB.View(ctx, func(tx *sqlite.Tx) error {
		_, err := tx.ListResources(resources.KindHostConfig)
		return err
	})
}

// Run starts workers, the action runner and periodic resync, and blocks.
func (a *Agent) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for kind, c := range a.controllers {
		n := a.opt.Workers[kind]
		if n <= 0 {
			n = 1
			if kind == resources.KindTenant {
				n = 4
			}
		}
		q := a.queues[kind]
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				a.worker(ctx, c, q)
			}()
		}
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		a.Actions.Run(ctx)
	}()
	wg.Add(1)
	go func() {
		defer wg.Done()
		a.retentionLoop(ctx)
	}()
	for _, f := range a.loops {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f(ctx)
		}()
	}
	a.EnqueueAll(ctx)
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-ctx.Done():
				return
			case <-a.clock.After(resources.ResyncTenant):
				a.EnqueueAll(ctx)
				a.refreshHostNetwork(ctx)
			}
		}
	}()
	<-ctx.Done()
	for _, q := range a.queues {
		q.Close()
	}
	wg.Wait()
}

func (a *Agent) worker(ctx context.Context, c Controller, q *reconcile.Queue) {
	for {
		name, ok := q.Get(ctx)
		if !ok {
			return
		}
		res, err := a.reconcileOne(ctx, c, name)
		q.Done(name)
		switch {
		case err != nil:
			if ctx.Err() != nil {
				return
			}
			a.log.Warn("reconcile error", "kind", c.Kind(), "name", name, "err", err)
			q.AddAfter(name, 5*time.Second)
		case res.Requeue:
			q.Add(name)
		case res.RequeueAfter > 0:
			q.AddAfter(name, res.RequeueAfter)
		}
	}
}

func (a *Agent) reconcileOne(ctx context.Context, c Controller, name string) (res reconcile.Result, err error) {
	if a.WaitingForSeed() && c.Kind() != resources.KindHostConfig {
		return reconcile.Result{RequeueAfter: 10 * time.Second}, nil
	}
	return c.Reconcile(ctx, name)
}

// Paused reports whether /etc/claudam-agent/pause is in effect (01 §6.6). The
// file may contain "until=<RFC 3339>"; when the time cannot be trusted the
// agent stays paused (05 §1).
func (a *Agent) Paused() bool {
	a.pauseMu.Lock()
	defer a.pauseMu.Unlock()
	now := a.clock.Mono()
	if a.pauseAt != 0 && now-a.pauseAt < time.Second {
		return a.pauseCached
	}
	a.pauseAt = now
	a.pauseCached = a.readPause()
	return a.pauseCached
}

func (a *Agent) readPause() bool {
	b, err := os.ReadFile(a.opt.Paths.Pause())
	if err != nil {
		return false
	}
	s := strings.TrimSpace(string(b))
	if v, ok := strings.CutPrefix(s, "until="); ok {
		t, err := time.Parse(time.RFC3339, strings.TrimSpace(v))
		if err != nil {
			return true
		}
		// TODO(owner): until= is a wall time (04 §2 file format); a clock
		// set back extends the pause (TODO-owner.md M6).
		return a.clock.Now().Before(t)
	}
	return true
}

// InvalidatePauseCache forces the next Paused call to re-read the file.
func (a *Agent) InvalidatePauseCache() {
	a.pauseMu.Lock()
	a.pauseAt = 0
	a.pauseMu.Unlock()
}

// ---------- serving ----------

// LoadServerIdentity installs the agent certificate from disk, finishing an
// interrupted renewal if needed.
func (a *Agent) LoadServerIdentity() error {
	p := a.opt.Paths
	key, kerr := os.ReadFile(p.TLSKey())
	cert, cerr := os.ReadFile(p.TLSCert())
	if kerr == nil && cerr == nil && pki.KeyMatches(cert, key) {
		return a.serverID.Set(pki.KeyPair{CertPEM: cert, KeyPEM: key})
	}
	// Interrupted renewal: the new certificate is staged next to the key.
	if newCert, err := os.ReadFile(p.TLSCert() + ".new"); err == nil && kerr == nil && pki.KeyMatches(newCert, key) {
		if err := os.Rename(p.TLSCert()+".new", p.TLSCert()); err != nil {
			return err
		}
		return a.serverID.Set(pki.KeyPair{CertPEM: newCert, KeyPEM: key})
	}
	if kerr != nil {
		return kerr
	}
	if cerr != nil {
		return cerr
	}
	return errors.New("agent certificate does not match its key")
}

// TLSConfig returns the server TLS configuration.
func (a *Agent) TLSConfig() (*tls.Config, error) {
	ca, err := os.ReadFile(a.opt.Paths.ControlCA())
	if err != nil {
		return nil, err
	}
	return pki.ServerConfig(a.serverID, ca, a.ctl.Pins)
}

// Handler returns the HTTP handler.
func (a *Agent) Handler() http.Handler { return server.New(a, a.log) }

// Serve listens on addr until ctx ends.
func (a *Agent) Serve(ctx context.Context, ln net.Listener) error {
	cfg, err := a.TLSConfig()
	if err != nil {
		return err
	}
	// Handshake failures from scanners on the public port are expected;
	// they go to the debug level instead of flooding the journal.
	srv := &http.Server{Handler: a.Handler(), TLSConfig: cfg, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 120 * time.Second,
		ErrorLog: slog.NewLogLogger(a.log.Handler(), slog.LevelDebug)}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	err = srv.Serve(tls.NewListener(ln, cfg))
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Close closes the store.
func (a *Agent) Close() error {
	for i := len(a.closers) - 1; i >= 0; i-- {
		a.closers[i]()
	}
	return a.DB.Close()
}
