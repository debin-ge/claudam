// Package accesspoint is the AccessPoint controller (02 §10, 04 §14): the
// platform's access point VM on this host, its VM firewall, its `claudam-ap`
// configuration, the port forward in the host nat table, and one account
// per group, aligned with the groups' own Tenant declarations. Every PVE
// and host write goes through the engine's serial queue; the access point
// takes no provisioning slot.
package accesspoint

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"claudam/internal/agent"
	guestexec "claudam/internal/agent/executors/guest"
	"claudam/internal/agent/executors/host"
	"claudam/internal/agent/invariants"
	"claudam/internal/core"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
)

const kind = resources.KindAccessPoint

// Operation names (04 §14.3–14.6). Each is a fault-injection prefix.
const (
	opClone         = "ap.clone"
	opConfig        = "ap.config"
	opFW            = "ap.fw"
	opStart         = "ap.start"
	opApply         = "ap.apply"
	opDNAT          = "ap.dnat"
	opDelDNAT       = "ap.del.dnat"
	opDelStop       = "ap.del.stop"
	opDelVM         = "ap.del.vm"
	opDelFWFile     = "ap.del.fwfile"
	opHealthStart   = "health.ap.start"
	opHealthRestart = "health.ap.restart"
	opHealthApply   = "health.ap.apply"
	opHealthFW      = "health.ap.fw"
	opHealthDNAT    = "health.ap.dnat"
)

// Controller reconciles AccessPoint resources.
type Controller struct {
	A *agent.Agent
	G *guestexec.Executor
	// Run runs host commands (iptables); default real commands.
	Run host.Runner
	// Budget overrides the retry budget (tests).
	Budget int
	// StopTimeout is the graceful shutdown timeout of the delete steps in
	// seconds (04 §14.5: 60).
	StopTimeout int
	// GuestWait bounds the Guest Agent wait (02 §9: 180 s).
	GuestWait time.Duration
	// Probe is the host-side SSH key exchange of SSHReachable (04 §14.7):
	// it returns the SHA256 fingerprint of the ed25519 host key at addr.
	Probe func(ctx context.Context, addr string) (string, error)
	// SharedPatrol: the patrol runs in the tenants' slow patrol loop
	// (04 §14.6), which calls PatrolOnce; no loop of its own.
	SharedPatrol bool
	// PatrolTick, StatusInterval, ProbeInterval and RelayInterval override
	// the patrol timing (tests).
	PatrolTick, StatusInterval, ProbeInterval, RelayInterval time.Duration

	mu sync.Mutex
	// due holds the next patrol times per access point (monotonic clock,
	// not persisted: after a restart everything is read at once).
	due map[string]patrolDue
	// backoff holds the failed account writes per access point and group;
	// in memory only, a restart retries at once (04 §14.7).
	backoff map[string]map[string]*acctBackoff
	// fps caches host key fingerprints by secret name and version.
	fps map[string]string
	// waits follows the waits on someone else's task or lock.
	waits map[string]*waitTrack
}

// Register registers the controller with defaults filled in.
func Register(a *agent.Agent, c *Controller) *Controller {
	c.A = a
	if c.G == nil {
		c.G = &guestexec.Executor{PVE: a.PVE, Clock: a.Clock()}
	}
	if c.Run == nil {
		c.Run = host.ExecRunner{Timeout: time.Minute}
	}
	if c.StopTimeout <= 0 {
		c.StopTimeout = 60
	}
	if c.GuestWait <= 0 {
		c.GuestWait = resources.GuestReadyAccess
	}
	if c.Probe == nil {
		c.Probe = probeHostKey
	}
	if c.StatusInterval <= 0 {
		c.StatusInterval = resources.AccessStatusInterval
	}
	if c.ProbeInterval <= 0 {
		c.ProbeInterval = resources.AccessProbeInterval
	}
	if c.RelayInterval <= 0 {
		c.RelayInterval = resources.AccessRelayCheckInterval
	}
	c.due, c.backoff, c.fps = map[string]patrolDue{}, map[string]map[string]*acctBackoff{}, map[string]string{}
	a.Register(c)
	if !c.SharedPatrol {
		a.OnRun(c.patrolLoop)
	}
	return c
}

// Kind implements agent.Controller.
func (c *Controller) Kind() string { return kind }

// ap is one access point being reconciled.
type ap struct {
	name    string
	gen     int64
	spec    resources.AccessPointSpec
	owner   reconcile.Owner
	id      invariants.Identity
	digests map[string]string
	// names is the host's naming family (08 rule 3.5).
	names core.Names
}

func (p *ap) marker() string { return p.names.AccessPointVMMarker(p.spec.Incarnation) }

// natObject is the intent object of the port forward writes (04 §14.7):
// "nat/" and the chain of the host's family.
func (p *ap) natObject() string { return "nat/" + p.names.AccessNATChain() }

func (c *Controller) load(ctx context.Context, r sqlite.Resource) (*ap, error) {
	var spec resources.AccessPointSpec
	if err := json.Unmarshal(r.SpecBytes, &spec); err != nil {
		return nil, err
	}
	digests, err := resources.StepDigests(kind, r.SpecBytes)
	if err != nil {
		return nil, err
	}
	names, err := c.A.Names(ctx)
	if err != nil {
		return nil, err
	}
	return &ap{name: r.Name, gen: r.Generation, spec: spec, owner: reconcile.Owner{Kind: kind, Name: r.Name},
		id: c.A.Identity(), digests: digests, names: names}, nil
}

// Reconcile implements agent.Controller.
func (c *Controller) Reconcile(ctx context.Context, name string) (reconcile.Result, error) {
	a := c.A
	r, err := a.DB.GetResource(ctx, kind, name)
	if errors.Is(err, sqlite.ErrNotFound) {
		return reconcile.Result{}, c.forget(ctx, name)
	}
	if err != nil {
		return reconcile.Result{}, err
	}
	p, err := c.load(ctx, r)
	if err != nil {
		return reconcile.Result{}, err
	}
	if err := a.Engine.ResolvePending(ctx, p.owner, func(in sqlite.Intent) (reconcile.Resolution, error) {
		return c.resolveIntent(ctx, in)
	}); err != nil {
		if reconcile.ClassOf(err) == reconcile.ClassInProgress {
			return reconcile.Result{RequeueAfter: 5 * time.Second}, nil
		}
		return reconcile.Result{}, err
	}
	var prev resources.AccessPointStatus
	if st, err := a.DB.GetStatus(ctx, kind, name); err == nil {
		_ = json.Unmarshal(st.Body, &prev)
	}
	inf, err := c.loadInfo(ctx, name)
	if err != nil {
		return reconcile.Result{}, err
	}
	if p.spec.State == resources.StateAbsent {
		return c.remove(ctx, p, &prev, inf)
	}
	if a.InMaintenance(ctx) {
		// 02 §6: no steps while a Reboot or UpgradePackages runs.
		return reconcile.Result{RequeueAfter: resources.ResyncTenant}, nil
	}
	states, err := c.stepStates(ctx, p.name)
	if err != nil {
		return reconcile.Result{}, err
	}
	if !p.done(states, resources.CondAccessPointCreated) || !p.done(states, resources.CondAccessPointFirewalled) {
		if why, err := c.prereqMissing(ctx, p, states); err != nil {
			return reconcile.Result{}, err
		} else if why != nil {
			return reconcile.Result{RequeueAfter: resources.ResyncTemplateNotReady}, c.publishWaiting(ctx, p, &prev, inf, why)
		}
	}

	steps := c.steps(p)
	// AccessPointForwarded waits for the forwarding switches without using
	// the retry budget (04 §14.4, §14.7).
	fwdValues, fwdOK := host.Forwarding(a.Paths(), p.id.WANBridge, p.names)
	holdForward := !p.done(states, resources.CondAccessPointForwarded) && !fwdOK
	if holdForward {
		steps = steps[:len(steps)-1]
	}
	runner := reconcile.StepRunner{E: a.Engine, Kind: kind, Name: name, Generation: p.gen, Budget: c.Budget,
		Prev: prev.Conditions}
	out, err := runner.Run(ctx, steps)
	if err != nil {
		return reconcile.Result{}, err
	}
	firstThree := out.AllDone
	if holdForward {
		out.Conditions = append(out.Conditions, c.forwardHeld(p, &prev, out.AllDone, fwdValues))
		if out.AllDone {
			out.AllDone, out.Current = false, resources.CondAccessPointForwarded
			if out.RequeueAfter == 0 || out.RequeueAfter > resources.ForwardingRecheck {
				out.RequeueAfter = resources.ForwardingRecheck
			}
		}
	} else {
		firstThree = out.AllDone || out.Current == resources.CondAccessPointForwarded
	}
	if inf, err = c.loadInfo(ctx, name); err != nil {
		return reconcile.Result{}, err
	}
	var health []resources.Condition
	var healthBusy *resources.VMBusy
	running := false
	if firstThree {
		h, err := c.health(ctx, p, &prev, out.AllDone)
		if err != nil {
			if reconcile.ClassOf(err) == reconcile.ClassInProgress {
				return reconcile.Result{RequeueAfter: 5 * time.Second}, nil
			}
			return reconcile.Result{}, err
		}
		if h.redo {
			why := &waiting{step: resources.CondAccessPointCreated, reason: "Rebuilding",
				msg: fmt.Sprintf("access point VM %d is gone and is rebuilt", p.spec.VMID), rebuild: true}
			return reconcile.Result{Requeue: true}, c.publishWaiting(ctx, p, &prev, inf, why)
		}
		if out.AllDone {
			health, healthBusy = h.conds, h.busy
		}
		running = h.running
	}
	accounts, accCond := c.accounts(ctx, p, &prev, firstThree && running)
	if out.AllDone {
		health = insertAccounts(health, accCond, &prev, p.gen, c.now())
	}
	st := c.status(ctx, p, &prev, inf, out, health, healthBusy, accounts)
	if err := c.publish(ctx, p, &prev, inf, st); err != nil {
		return reconcile.Result{}, err
	}
	switch {
	case out.Progress:
		return reconcile.Result{Requeue: true}, nil
	case out.RequeueAfter > 0:
		return reconcile.Result{RequeueAfter: out.RequeueAfter}, nil
	case out.Blocked != nil, out.Failed:
		return reconcile.Result{RequeueAfter: resources.ResyncTenant}, nil
	case out.AllDone:
		return reconcile.Result{RequeueAfter: c.settledResync(p)}, nil
	}
	return reconcile.Result{RequeueAfter: 5 * time.Second}, nil
}

// settledResync is the next pass of a settled access point: every minute
// (the port forward), sooner when an account write waits out its backoff.
func (c *Controller) settledResync(p *ap) time.Duration {
	d := resources.ResyncAccessPointSettled
	mono := c.A.Clock().Mono()
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, b := range c.backoff[p.name] {
		if w := time.Duration(b.next) - mono; w > 0 && w < d {
			d = w
		} else if w <= 0 {
			d = time.Second
		}
	}
	return d
}

// forwardHeld is the AccessPointForwarded condition while the forwarding
// switches are not both 1: ForwardingDisabled when it would run now,
// NotEvaluated behind an earlier step.
func (c *Controller) forwardHeld(p *ap, prev *resources.AccessPointStatus, reached bool, values map[string]string) resources.Condition {
	cd := resources.Condition{Type: resources.CondAccessPointForwarded, Class: resources.ClassStep, Status: resources.CondUnknown,
		Reason: resources.ReasonNotEvaluated, ObservedGeneration: p.gen, InputsDigest: p.digests[resources.CondAccessPointForwarded]}
	if reached {
		cd.Status, cd.Reason = resources.CondFalse, resources.ReasonForwardingDisabled
		cd.Message = "the forwarding switch of " + p.id.WANBridge + " or " + p.names.PlatVNet() + " is not 1; the agent does not change it"
		cd.Details = rawJSON(map[string]any{"forwarding": values})
	}
	return withTransition(cd, prev.Conditions, c.now())
}

// stepStates reads the step rows of an access point.
func (c *Controller) stepStates(ctx context.Context, name string) (map[string]sqlite.StepState, error) {
	var states map[string]sqlite.StepState
	err := c.A.DB.View(ctx, func(tx *sqlite.Tx) error {
		var err error
		states, err = tx.ListSteps(kind, name)
		return err
	})
	return states, err
}

// done reports whether a step is done for the current inputs.
func (p *ap) done(states map[string]sqlite.StepState, step string) bool {
	st := states[step]
	return st.Done && st.InputsDigest == p.digests[step]
}

// waiting is why the steps cannot start (phase Pending before the first
// Ready), or that they run again (rebuild).
type waiting struct {
	step, reason, msg string
	rebuild           bool
}

// prereqMissing checks what the first two steps need (04 §14.3): the host
// conditions SDNReady and FirewallConfirmed, and a Ready template of the
// role Access for the clone.
func (c *Controller) prereqMissing(ctx context.Context, p *ap, states map[string]sqlite.StepState) (*waiting, error) {
	hostConds, err := c.hostConds(ctx)
	if err != nil {
		return nil, err
	}
	for _, need := range []string{resources.CondSDNReady, resources.CondFirewallConfirmed} {
		if !hostConds[need] {
			return &waiting{reason: resources.ReasonWaitingForHost, msg: "host condition " + need + " is not true"}, nil
		}
	}
	if !p.done(states, resources.CondAccessPointCreated) {
		if ok, err := c.templateReady(ctx, p.spec.Template); err != nil || !ok {
			return &waiting{step: resources.CondAccessPointCreated, reason: "TemplateNotReady", msg: "template " + p.spec.Template + " is not ready"}, err
		}
	}
	return nil, nil
}

func (c *Controller) hostConds(ctx context.Context) (map[string]bool, error) {
	out := map[string]bool{}
	st, err := c.A.DB.GetStatus(ctx, resources.KindHostConfig, c.A.Identity().Node)
	if errors.Is(err, sqlite.ErrNotFound) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	var hs resources.HostConfigStatus
	if json.Unmarshal(st.Body, &hs) != nil {
		return out, nil
	}
	for _, cd := range hs.Conditions {
		out[cd.Type] = cd.IsTrue()
	}
	return out, nil
}

// template reads a template declaration and its phase (nil when absent).
func (c *Controller) template(ctx context.Context, name string) (*resources.TemplateSpec, string, error) {
	r, err := c.A.DB.GetResource(ctx, resources.KindTemplate, name)
	if errors.Is(err, sqlite.ErrNotFound) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	var s resources.TemplateSpec
	if err := json.Unmarshal(r.SpecBytes, &s); err != nil {
		return nil, "", err
	}
	phase := ""
	if st, err := c.A.DB.GetStatus(ctx, resources.KindTemplate, name); err == nil {
		phase = st.Phase
	}
	return &s, phase, nil
}

func (c *Controller) templateReady(ctx context.Context, name string) (bool, error) {
	s, phase, err := c.template(ctx, name)
	if err != nil || s == nil {
		return false, err
	}
	return s.State == resources.StatePresent && s.Role == resources.RoleAccess && phase == resources.TemplateReady, nil
}

// ---------- local bookkeeping ----------

// info is what the controller keeps between passes (meta ap_info:<name>).
type info struct {
	EverReady    bool   `json:"everReady,omitempty"`
	Template     string `json:"template,omitempty"`
	ConfigDigest string `json:"configDigest,omitempty"`
	// ReadyInc is the incarnation ACCESS_POINT_READY was recorded for.
	ReadyInc int64 `json:"readyInc,omitempty"`
}

func metaInfo(name string) string { return "ap_info:" + name }

func (c *Controller) loadInfo(ctx context.Context, name string) (*info, error) {
	inf := &info{}
	err := c.A.DB.View(ctx, func(tx *sqlite.Tx) error {
		raw, err := tx.Meta(metaInfo(name))
		if err != nil || raw == "" {
			return err
		}
		return json.Unmarshal([]byte(raw), inf)
	})
	return inf, err
}

func (c *Controller) updateInfo(ctx context.Context, name string, f func(inf *info)) error {
	return c.A.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		inf := &info{}
		if raw, err := tx.Meta(metaInfo(name)); err != nil {
			return err
		} else if raw != "" {
			if err := json.Unmarshal([]byte(raw), inf); err != nil {
				return err
			}
		}
		f(inf)
		return tx.SetMeta(metaInfo(name), string(rawJSON(inf)))
	})
}

// forget drops what was kept for a purged access point.
func (c *Controller) forget(ctx context.Context, name string) error {
	c.mu.Lock()
	delete(c.due, name)
	delete(c.backoff, name)
	c.mu.Unlock()
	return c.A.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		if err := tx.DeleteHealth(kind, name); err != nil {
			return err
		}
		for _, k := range []string{metaInfo(name), metaPatrol(name)} {
			if v, err := tx.Meta(k); err != nil {
				return err
			} else if v != "" {
				if err := tx.SetMeta(k, ""); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func (c *Controller) now() string { return c.A.Clock().Now().UTC().Format(time.RFC3339) }

func rawJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func withTransition(cd resources.Condition, prev []resources.Condition, now string) resources.Condition {
	for _, p := range prev {
		if p.Type == cd.Type && p.Status == cd.Status {
			cd.LastTransitionTime = p.LastTransitionTime
		}
	}
	if cd.LastTransitionTime == "" {
		cd.LastTransitionTime = now
	}
	return cd
}

func (c *Controller) event(ctx context.Context, code, name, msg string, details map[string]any) error {
	return c.A.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		return reconcile.AppendEvent(tx, code, kind, name, msg, details)
	})
}

// ---------- crash recovery ----------

// resolveIntent decides a pending intent after a restart (04 §4.1): a
// clone like a group's; the port forward writes are dropped, the step
// compares the chain again (04 §14.7).
func (c *Controller) resolveIntent(ctx context.Context, in sqlite.Intent) (reconcile.Resolution, error) {
	if in.Op != opClone {
		return reconcile.Abort, nil
	}
	pc := c.A.PVE
	var vmid int
	if _, err := fmt.Sscanf(in.ObjectID, "%d", &vmid); err != nil {
		return reconcile.Abort, nil
	}
	cfg, exists, err := pc.VMConfig(ctx, vmid)
	if err != nil {
		return reconcile.KeepPending, err
	}
	if exists {
		if cfg["lock"] != "" {
			return reconcile.KeepPending, nil
		}
		return reconcile.Commit, nil
	}
	busy, err := pc.InProgress(ctx, vmid, nil)
	if err != nil || busy {
		return reconcile.KeepPending, err
	}
	return reconcile.Abort, nil
}

// probeHostKey is the default Probe: an SSH key exchange that accepts only
// ssh-ed25519, keeps the host key and hangs up before authenticating.
func probeHostKey(ctx context.Context, addr string) (string, error) {
	d := net.Dialer{Timeout: 10 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	return keyExchange(conn, addr)
}
