// Package tenant is the Tenant controller (01 §5.5; 04 §4.5–4.6, §5–7):
// provision one tenant's network, gateway VM and work VM step by step,
// rebuild a VM whose incarnation fell behind, and delete everything once
// the tenant is declared Absent. One tenant at a time does steps (the
// provisioning slot, 01 §6.1); every PVE write goes through the engine's
// serial queue with its four fault points.
package tenant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sort"
	"sync"
	"time"

	"claudam/internal/agent"
	guestexec "claudam/internal/agent/executors/guest"
	"claudam/internal/agent/executors/pve"
	"claudam/internal/agent/sdntx"
	"claudam/internal/core"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
)

const kind = resources.KindTenant

// Operation names (04 §4.5, §4.6). Each is a fault-injection prefix. The
// network steps run as SDN transactions (sdn.lock, sdn.write, sdn.apply,
// sdn.rollback).
const (
	opGwClone    = "tenant.gw.clone"
	opGwConfig   = "tenant.gw.config"
	opGwFW       = "tenant.gw.fw"
	opGwStart    = "tenant.gw.start"
	opGwApply    = "tenant.gw.apply"
	opSelfcheck  = "tenant.gw.selfcheck"
	opWorkClone  = "tenant.work.clone"
	opWorkResize = "tenant.work.resize"
	opWorkConfig = "tenant.work.config"
	opWorkStart  = "tenant.work.start"
	opWorkProbe  = "tenant.work.probe"
	opWorkMark   = "tenant.work.mark"
	// The install writes nothing to PVE; its points are where the VM and
	// the local store can disagree (06 §4.2).
	opWorkInstall = "tenant.work.install"
	opWorkReprobe = "tenant.work.reprobe"
	opDelStop     = "tenant.del.stop"
	opDelWork     = "tenant.del.work"
	opDelGw       = "tenant.del.gw"
	opDelFWFile   = "tenant.del.fwfile"
)

// Controller reconciles Tenant resources.
type Controller struct {
	// waits follow waits on busy VMs per tenant (04 §4.1).
	waitMu sync.Mutex
	waits  map[string]*waitTrack

	A   *agent.Agent
	SDN *sdntx.Manager
	G   *guestexec.Executor
	// Budget overrides the retry budget (tests).
	Budget int
	// Dial is the host-side TCP probe of the triangle check (04 §6.5).
	Dial func(ctx context.Context, addr string) error
	// Anchors are the public anchors of the triangle check.
	Anchors []string
	// SelfcheckArgs are the arguments after "claudam-gw selfcheck".
	SelfcheckArgs []string
	// StopTimeout is the graceful shutdown timeout of the delete steps
	// in seconds (04 §4.6: 60).
	StopTimeout int
	// GuestWaitGateway, GuestWaitWork bound the Guest Agent waits (02 §9).
	GuestWaitGateway, GuestWaitWork time.Duration
	// WaitOverdue overrides resources.WaitOverdue (tests).
	WaitOverdue time.Duration
	// PatrolTick overrides how often the patrol loop looks for due checks.
	PatrolTick time.Duration
	// StatusInterval, SelfcheckInterval override the patrol intervals
	// (tests; 0 = 01 §9.4).
	StatusInterval, SelfcheckInterval time.Duration
	// AfterPatrol runs at the end of each patrol round, after the tenants:
	// the access point's checks share the loop (04 §14.6).
	AfterPatrol []func(ctx context.Context)

	// slotMu guards the provisioning slot decision, inPass (the tenants
	// whose step pass is running in this process) and waiters (the
	// tenants that found the slot taken; releaseSlot wakes them).
	slotMu  sync.Mutex
	inPass  map[string]bool
	waiters map[string]bool

	mu sync.Mutex
	// booted holds the work incarnation whose first boot (cloud-init)
	// finished in this process.
	booted map[string]int64
	// verified holds, per tenant, what the selfcheck that passed in this
	// process was run against (verifiedKey).
	verified map[string]string
	// due holds the next patrol times per tenant.
	due map[string]patrolDue
	// adoptChecked holds the work incarnation whose marker was read for a
	// delivery the local store did not know (04 §7.4), in this process.
	adoptChecked map[string]int64
	// marked holds the work incarnation whose marker is known to carry the
	// delivery, in this process.
	marked map[string]int64
	// installDue holds the agent's own deadline of the install item
	// running in each work VM (04 §7.3a), on the monotonic clock, by
	// tenant, incarnation, item and revision. In memory only: a restart
	// starts it again.
	installDue map[string]time.Duration

	// InstallDeadline overrides an item's timeoutSeconds plus
	// resources.InstallTimeoutSlack as the agent's own deadline (tests).
	InstallDeadline time.Duration
}

// Register registers the controller with defaults filled in.
func Register(a *agent.Agent, c *Controller) *Controller {
	c.A = a
	if c.G == nil {
		c.G = &guestexec.Executor{PVE: a.PVE, Clock: a.Clock()}
	}
	if c.Dial == nil {
		c.Dial = func(ctx context.Context, addr string) error {
			d := net.Dialer{Timeout: 5 * time.Second}
			conn, err := d.DialContext(ctx, "tcp", addr)
			if err == nil {
				_ = conn.Close()
			}
			return err
		}
	}
	if len(c.Anchors) == 0 {
		c.Anchors = []string{"1.1.1.1:443", "8.8.8.8:443"}
	}
	if len(c.SelfcheckArgs) == 0 {
		c.SelfcheckArgs = []string{"--rounds", "2", "--interval", "30"}
	}
	if c.StopTimeout <= 0 {
		c.StopTimeout = 60
	}
	if c.GuestWaitGateway <= 0 {
		c.GuestWaitGateway = resources.GuestReadyGateway
	}
	if c.GuestWaitWork <= 0 {
		c.GuestWaitWork = resources.GuestReadyWork
	}
	if c.StatusInterval <= 0 {
		c.StatusInterval = resources.GatewayStatusInterval
	}
	if c.SelfcheckInterval <= 0 {
		c.SelfcheckInterval = resources.ProxyHealthInterval
	}
	c.booted, c.verified, c.due = map[string]int64{}, map[string]string{}, map[string]patrolDue{}
	c.adoptChecked, c.marked = map[string]int64{}, map[string]int64{}
	c.installDue = map[string]time.Duration{}
	a.Register(c)
	a.OnRun(c.patrolLoop)
	c.RegisterActions()
	return c
}

// Kind implements agent.Controller.
func (c *Controller) Kind() string { return kind }

// tn is one tenant being reconciled.
type tn struct {
	name  string
	gen   int64
	spec  resources.TenantSpec
	owner reconcile.Owner
	host  int
	// names is the host's naming family (08 rule 3.5).
	names core.Names
	// digests are the step inputs digests of the current spec.
	digests map[string]string
}

func (t *tn) gwMarker() string {
	return t.names.TenantVMMarker(t.name, core.MarkerRoleGateway, t.spec.Gateway.Incarnation)
}

func (t *tn) workMarker() string {
	return t.names.TenantVMMarker(t.name, core.MarkerRoleWork, t.spec.Work.Incarnation)
}

// Reconcile implements agent.Controller.
func (c *Controller) Reconcile(ctx context.Context, name string) (reconcile.Result, error) {
	a := c.A
	r, err := a.DB.GetResource(ctx, kind, name)
	if errors.Is(err, sqlite.ErrNotFound) {
		// Purged (or never here): forget local bookkeeping.
		return reconcile.Result{}, c.forget(ctx, name)
	}
	if err != nil {
		return reconcile.Result{}, err
	}
	var spec resources.TenantSpec
	if err := json.Unmarshal(r.SpecBytes, &spec); err != nil {
		return reconcile.Result{}, err
	}
	digests, err := resources.StepDigests(kind, r.SpecBytes)
	if err != nil {
		return reconcile.Result{}, err
	}
	names, err := a.Names(ctx)
	if err != nil {
		return reconcile.Result{}, err
	}
	t := &tn{name: name, gen: r.Generation, spec: spec, owner: reconcile.Owner{Kind: kind, Name: name},
		host: a.Identity().HostNumber, names: names, digests: digests}
	if err := a.Engine.ResolvePending(ctx, t.owner, func(in sqlite.Intent) (reconcile.Resolution, error) {
		return c.resolveIntent(ctx, t, in)
	}); err != nil {
		if reconcile.ClassOf(err) == reconcile.ClassInProgress {
			return reconcile.Result{RequeueAfter: 5 * time.Second}, nil
		}
		return reconcile.Result{}, err
	}
	var prev resources.TenantStatus
	if st, err := a.DB.GetStatus(ctx, kind, name); err == nil {
		_ = json.Unmarshal(st.Body, &prev)
	}
	inf, err := c.loadInfo(ctx, name)
	if err != nil {
		return reconcile.Result{}, err
	}
	if inf, err = c.adoptDelivered(ctx, t, inf); err != nil {
		return reconcile.Result{}, err
	}
	if spec.State == resources.StateAbsent {
		c.releaseSlot(ctx, name)
		return c.remove(ctx, t, &prev, inf)
	}
	if a.InMaintenance(ctx) {
		// 02 §6: no new steps while a Reboot or UpgradePackages runs.
		return reconcile.Result{RequeueAfter: resources.ResyncTenant}, nil
	}

	incomplete, err := c.incomplete(ctx, t)
	if err != nil {
		return reconcile.Result{}, err
	}
	if incomplete {
		if why, err := c.prereqMissing(ctx, t); err != nil {
			return reconcile.Result{}, err
		} else if why != nil {
			c.releaseSlot(ctx, name)
			return reconcile.Result{RequeueAfter: resources.ResyncTemplateNotReady}, c.publishWaiting(ctx, t, &prev, inf, why)
		}
		if holder, ok, err := c.takeSlot(ctx, name); err != nil {
			return reconcile.Result{}, err
		} else if !ok {
			if prev.Phase == resources.TenantFailed && prev.ObservedGeneration == t.gen {
				// Out of retries: only Retry or new inputs try again (01
				// §5.6), so the wait does not turn Failed into Pending.
				if stuck, err := c.exhausted(ctx, t); err != nil {
					return reconcile.Result{}, err
				} else if stuck {
					return reconcile.Result{RequeueAfter: resources.ResyncTenant}, nil
				}
			}
			why := &waiting{reason: resources.ReasonNotEvaluated,
				msg: "waiting for the provisioning slot (held by " + holder + ")"}
			return reconcile.Result{RequeueAfter: resources.ResyncTemplateNotReady}, c.publishWaiting(ctx, t, &prev, inf, why)
		}
		// takeSlot marked this pass; it ends once the status is published.
		defer c.endPass(name)
	}

	runner := reconcile.StepRunner{E: a.Engine, Kind: kind, Name: name, Generation: t.gen, Budget: c.Budget,
		Prev: prev.Conditions,
		// TENANT_STEP_FAILED stays with the Failed phase (status.go, 02 §8).
		DoneEvent: resources.EvTenantStepDone}
	out, err := runner.Run(ctx, c.steps(ctx, t))
	if err != nil {
		return reconcile.Result{}, err
	}
	if inf, err = c.loadInfo(ctx, name); err != nil {
		return reconcile.Result{}, err
	}
	var health []resources.Condition
	var healthBusy *resources.VMBusy
	if out.AllDone {
		hc, redo, hbusy, err := c.health(ctx, t, &prev)
		if err != nil {
			if reconcile.ClassOf(err) == reconcile.ClassInProgress {
				return reconcile.Result{RequeueAfter: 5 * time.Second}, nil
			}
			return reconcile.Result{}, err
		}
		if redo {
			// The gateway is rebuilt by the steps (04 §4.7); say so now,
			// not only after the next pass has run them.
			why := &waiting{step: resources.CondGatewayCreated, reason: "Rebuilding",
				msg: fmt.Sprintf("gateway VM %d is gone and is rebuilt", spec.Gateway.VMID), rebuild: true}
			return reconcile.Result{Requeue: true}, c.publishWaiting(ctx, t, &prev, inf, why)
		}
		health, healthBusy = hc, hbusy
	}
	st := c.status(ctx, t, &prev, inf, out, health, healthBusy)
	if st.Phase == resources.TenantReady && (!inf.EverReady || inf.WorkDeliveredInc < spec.Work.Incarnation) {
		inf.EverReady, inf.WorkDeliveredInc = true, spec.Work.Incarnation
		if err := c.saveInfo(ctx, name, inf); err != nil {
			return reconcile.Result{}, err
		}
		st.EverReady = true
	}
	if err := c.publish(ctx, t, &prev, st); err != nil {
		return reconcile.Result{}, err
	}
	if inf.WorkDeliveredInc >= spec.Work.Incarnation {
		// Not a step: a failed write is retried on the next pass and
		// does not hold back the status.
		if err := c.markDelivered(ctx, t); err != nil {
			a.Log().Warn("delivery not written to the work VM marker", "tenant", name, "err", err)
		}
	}
	if st.Phase != resources.TenantProvisioning && st.Phase != resources.TenantUpdating {
		c.releaseSlot(ctx, name)
	}
	switch {
	case out.Progress:
		return reconcile.Result{Requeue: true}, nil
	case out.Blocked != nil && blockedReason(out.Blocked.Reason) == resources.BlockedInsufficientCapacity:
		return reconcile.Result{RequeueAfter: resources.CapacityRecheck}, nil
	case out.RequeueAfter > 0:
		return reconcile.Result{RequeueAfter: out.RequeueAfter}, nil
	case out.Blocked != nil:
		return reconcile.Result{RequeueAfter: resources.ResyncTenant}, nil
	case out.AllDone:
		return reconcile.Result{RequeueAfter: resources.ResyncTenantSettled}, nil
	case out.Failed:
		return reconcile.Result{RequeueAfter: resources.ResyncTenant}, nil
	}
	return reconcile.Result{RequeueAfter: 5 * time.Second}, nil
}

// exhausted reports whether the first step not done for the current
// inputs is out of retries (the runner reports it Failed without acting).
func (c *Controller) exhausted(ctx context.Context, t *tn) (bool, error) {
	var states map[string]sqlite.StepState
	if err := c.A.DB.View(ctx, func(tx *sqlite.Tx) error {
		var err error
		states, err = tx.ListSteps(kind, t.name)
		return err
	}); err != nil {
		return false, err
	}
	budget := c.Budget
	if budget <= 0 {
		budget = c.A.Engine.RetryBudget(ctx)
	}
	for _, s := range resources.TenantSteps {
		st := states[s.Step]
		if !st.Done || st.InputsDigest != t.digests[s.Step] {
			return st.FailStreak >= budget, nil
		}
	}
	return false, nil
}

// incomplete reports whether some step is not done for the current inputs.
func (c *Controller) incomplete(ctx context.Context, t *tn) (bool, error) {
	var states map[string]sqlite.StepState
	if err := c.A.DB.View(ctx, func(tx *sqlite.Tx) error {
		var err error
		states, err = tx.ListSteps(kind, t.name)
		return err
	}); err != nil {
		return false, err
	}
	for _, s := range resources.TenantSteps {
		st := states[s.Step]
		if !st.Done || st.InputsDigest != t.digests[s.Step] {
			return true, nil
		}
	}
	return false, nil
}

// waiting is why a tenant cannot do steps yet (phase Pending). step is
// the condition that carries the reason ("" for the first step not done).
type waiting struct {
	step, reason, msg string
	// rebuild: nothing is missing, the steps are about to run again
	// (04 §4.7 the gateway is gone), so the phase is not Pending.
	rebuild bool
}

// prereqMissing checks the prerequisites of the steps not yet done (01
// §4.3 Pending): the host sections, the templates for the VM creation
// steps, the secrets for the steps that use them.
func (c *Controller) prereqMissing(ctx context.Context, t *tn) (*waiting, error) {
	a := c.A
	host, err := c.hostConds(ctx)
	if err != nil {
		return nil, err
	}
	for _, need := range []string{resources.CondFirewallConfirmed, resources.CondSDNReady, resources.CondPoolsReady,
		resources.CondLocalStorageReady, resources.CondDataDiskReady} {
		if !host[need] {
			return &waiting{reason: resources.ReasonWaitingForHost, msg: "host condition " + need + " is not true"}, nil
		}
	}
	var states map[string]sqlite.StepState
	if err := a.DB.View(ctx, func(tx *sqlite.Tx) error {
		var err error
		states, err = tx.ListSteps(kind, t.name)
		return err
	}); err != nil {
		return nil, err
	}
	done := func(step string) bool {
		st := states[step]
		return st.Done && st.InputsDigest == t.digests[step]
	}
	if !done(resources.CondGatewayCreated) {
		if ok, err := c.templateReady(ctx, t.spec.Templates.Gateway, resources.RoleGateway); err != nil || !ok {
			return &waiting{step: resources.CondGatewayCreated, reason: "TemplateNotReady", msg: "template " + t.spec.Templates.Gateway + " is not ready"}, err
		}
	}
	if !done(resources.CondGatewayConfigured) && !a.HasSecret(ctx, t.spec.Gateway.Proxy.Credentials) {
		return &waiting{step: resources.CondGatewayConfigured, reason: "WaitingForSecret", msg: "secret " + secretLabel(t.spec.Gateway.Proxy.Credentials) + " has not arrived"}, nil
	}
	if m := t.spec.Work.Meridian; m != nil && !done(resources.CondWorkSoftwareInstalled) && !a.HasSecret(ctx, m.Key) {
		return &waiting{step: resources.CondWorkSoftwareInstalled, reason: "WaitingForSecret", msg: "secret " + secretLabel(m.Key) + " has not arrived"}, nil
	}
	if !done(resources.CondWorkCreated) {
		if ok, err := c.templateReady(ctx, t.spec.Templates.Work, resources.RoleWork); err != nil || !ok {
			return &waiting{step: resources.CondWorkCreated, reason: "TemplateNotReady", msg: "template " + t.spec.Templates.Work + " is not ready"}, err
		}
		if !a.HasSecret(ctx, t.spec.Work.RootPasswordHash) {
			return &waiting{step: resources.CondWorkCreated, reason: "WaitingForSecret", msg: "secret " + secretLabel(t.spec.Work.RootPasswordHash) + " has not arrived"}, nil
		}
	}
	return nil, nil
}

func secretLabel(r resources.SecretRef) string {
	return r.Name + "/" + itoa64(r.Version)
}

// hostConds returns which HostConfig conditions are true.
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
	if err := json.Unmarshal(st.Body, &hs); err != nil {
		return out, nil
	}
	for _, cd := range hs.Conditions {
		out[cd.Type] = cd.IsTrue()
	}
	return out, nil
}

// templateReady reports whether a template is declared here, Present,
// of the role and Ready.
func (c *Controller) templateReady(ctx context.Context, name, role string) (bool, error) {
	spec, phase, err := c.template(ctx, name)
	if err != nil || spec == nil {
		return false, err
	}
	return spec.State == resources.StatePresent && spec.Role == role && phase == resources.TemplateReady, nil
}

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

// ---------- provisioning slot (01 §6.1) ----------

const metaSlot = "tenant_slot"

// takeSlot gives the slot to name when it is free, already name's, or
// held by a tenant that no longer does steps. It returns the holder when
// the slot stays taken.
//
// The holder does steps while a pass of it runs in this process (its
// status is published only when the pass ends, so its first pass still
// shows the Pending of the wait) or while its published phase is
// Provisioning or Updating (between passes, R7, 04 §4.5). slotMu makes
// the look and the take one step across the workers; on success name is
// marked as in a pass until endPass.
func (c *Controller) takeSlot(ctx context.Context, name string) (string, bool, error) {
	c.slotMu.Lock()
	defer c.slotMu.Unlock()
	holder := ""
	ok := false
	err := c.A.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		cur, err := tx.Meta(metaSlot)
		if err != nil {
			return err
		}
		if cur != "" && cur != name {
			st, err := tx.GetStatus(kind, cur)
			busy := c.inPass[cur] || (err == nil && (st.Phase == resources.TenantProvisioning || st.Phase == resources.TenantUpdating))
			if err != nil && !errors.Is(err, sqlite.ErrNotFound) {
				return err
			}
			if busy {
				if r, err := tx.GetResource(kind, cur); err == nil {
					var s resources.TenantSpec
					if json.Unmarshal(r.SpecBytes, &s) == nil && s.State == resources.StatePresent {
						holder = cur
						return nil
					}
				}
			}
		}
		ok = true
		if cur == name {
			return nil
		}
		return tx.SetMeta(metaSlot, name)
	})
	switch {
	case err != nil:
	case ok:
		if c.inPass == nil {
			c.inPass = map[string]bool{}
		}
		c.inPass[name] = true
		delete(c.waiters, name)
	default:
		if c.waiters == nil {
			c.waiters = map[string]bool{}
		}
		c.waiters[name] = true
	}
	return holder, ok, err
}

// endPass ends the step pass takeSlot marked.
func (c *Controller) endPass(name string) {
	c.slotMu.Lock()
	defer c.slotMu.Unlock()
	delete(c.inPass, name)
}

// releaseSlot frees the slot if name holds it and wakes the tenants
// waiting for it. Every caller is done with the slot for now, so name
// stops waiting too. Neither name nor tenants that do not wait are woken:
// waking all, the releaser included, made a Failed or Blocked tenant take
// the slot, fail and release it again without pause (R7, 04 §4.5).
func (c *Controller) releaseSlot(ctx context.Context, name string) {
	c.slotMu.Lock()
	delete(c.waiters, name)
	released := false
	_ = c.A.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		cur, err := tx.Meta(metaSlot)
		if err != nil || cur != name {
			return err
		}
		released = true
		return tx.SetMeta(metaSlot, "")
	})
	var wake []string
	if released {
		for w := range c.waiters {
			wake = append(wake, w)
		}
	}
	c.slotMu.Unlock()
	sort.Strings(wake)
	for _, w := range wake {
		c.A.Enqueue(kind, w)
	}
}

// ---------- local bookkeeping ----------

// info is what the controller keeps about a tenant between passes and
// restarts (meta tenant_info:<name>). It holds no secret.
type info struct {
	EverReady bool `json:"everReady"`
	// WorkDeliveredInc is the work incarnation that reached Ready; from
	// then on the agent does not call that VM's Guest Agent (01 §5.5).
	WorkDeliveredInc int64 `json:"workDeliveredInc"`
	// GatewayTemplate, WorkTemplate are the templates the current VMs
	// were cloned from.
	GatewayTemplate string `json:"gatewayTemplate,omitempty"`
	WorkTemplate    string `json:"workTemplate,omitempty"`
	ConfigDigest    string `json:"configDigest,omitempty"`
	SecretVersion   int64  `json:"secretVersion,omitempty"`
	EgressIP        string `json:"egressIP,omitempty"`
	// Proxy is the ProxyVerified details of the last passed check.
	Proxy       json.RawMessage `json:"proxy,omitempty"`
	SSHHostKeys []string        `json:"sshHostKeys,omitempty"`
	Probe       json.RawMessage `json:"probe,omitempty"`
	// ProbeInc is the work incarnation whose acceptance probe passed.
	ProbeInc int64 `json:"probeInc,omitempty"`
	// PasswordInc, PasswordVersion: the password hash written to that
	// work incarnation (cipassword cannot be read back).
	PasswordInc     int64 `json:"passwordInc,omitempty"`
	PasswordVersion int64 `json:"passwordVersion,omitempty"`
	// Deletion bookkeeping (04 §4.6 step 1): the delete was counted
	// against the quota, or it is held by the quota.
	DeleteCounted bool `json:"deleteCounted,omitempty"`
	DeleteHeld    bool `json:"deleteHeld,omitempty"`
	// ResetCounted is the work incarnation whose rebuild was counted.
	ResetCounted int64 `json:"resetCounted,omitempty"`
	ResetHeld    bool  `json:"resetHeld,omitempty"`
}

func metaInfo(name string) string { return "tenant_info:" + name }

func (c *Controller) loadInfo(ctx context.Context, name string) (*info, error) {
	var raw string
	if err := c.A.DB.View(ctx, func(tx *sqlite.Tx) error {
		var err error
		raw, err = tx.Meta(metaInfo(name))
		return err
	}); err != nil {
		return nil, err
	}
	inf := &info{}
	if raw != "" {
		if err := json.Unmarshal([]byte(raw), inf); err != nil {
			return nil, err
		}
	}
	return inf, nil
}

func (c *Controller) saveInfo(ctx context.Context, name string, inf *info) error {
	b, err := json.Marshal(inf)
	if err != nil {
		return err
	}
	return c.A.DB.Tx(ctx, func(tx *sqlite.Tx) error { return tx.SetMeta(metaInfo(name), string(b)) })
}

// updateInfo reads, changes and writes the info in one transaction.
func (c *Controller) updateInfo(ctx context.Context, name string, fn func(inf *info)) error {
	return c.A.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		raw, err := tx.Meta(metaInfo(name))
		if err != nil {
			return err
		}
		inf := &info{}
		if raw != "" {
			if err := json.Unmarshal([]byte(raw), inf); err != nil {
				return err
			}
		}
		fn(inf)
		b, err := json.Marshal(inf)
		if err != nil {
			return err
		}
		return tx.SetMeta(metaInfo(name), string(b))
	})
}

// forget drops the bookkeeping of a purged tenant.
func (c *Controller) forget(ctx context.Context, name string) error {
	c.mu.Lock()
	delete(c.booted, name)
	delete(c.verified, name)
	delete(c.adoptChecked, name)
	delete(c.marked, name)
	c.dropInstallDeadlines(name)
	c.mu.Unlock()
	c.releaseSlot(ctx, name)
	return c.A.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		if err := tx.DeleteHealth(kind, name); err != nil {
			return err
		}
		if err := tx.DeleteWorkInstall(name); err != nil {
			return err
		}
		if v, err := tx.Meta(metaPatrol(name)); err != nil {
			return err
		} else if v != "" {
			if err := tx.SetMeta(metaPatrol(name), ""); err != nil {
				return err
			}
		}
		if v, err := tx.Meta(metaInfo(name)); err != nil || v == "" {
			return err
		}
		return tx.SetMeta(metaInfo(name), "")
	})
}

func itoa64(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// ---------- delivery on PVE (04 §7.4) ----------

// adoptDelivered takes the delivery of the current work incarnation from
// the work VM's marker when the local store does not know it (a new
// store): the steps then treat the work VM as delivered and never call its
// Guest Agent. The marker is read once per process and incarnation.
func (c *Controller) adoptDelivered(ctx context.Context, t *tn, inf *info) (*info, error) {
	w := t.spec.Work
	if inf.WorkDeliveredInc >= w.Incarnation {
		return inf, nil
	}
	c.mu.Lock()
	checked := c.adoptChecked[t.name] == w.Incarnation
	c.mu.Unlock()
	if checked {
		return inf, nil
	}
	cfg, exists, err := c.A.PVE.VMConfig(ctx, w.VMID)
	if err != nil {
		return nil, err
	}
	if m, ok := parseOwner(cfg); exists && ok && m.Tenant == t.name && m.Role == core.MarkerRoleWork &&
		m.Incarnation == w.Incarnation && m.Delivered == w.Incarnation {
		// cipassword cannot be read back; the hash is create-only (02
		// §4.1), so the declared version is the one written.
		if err := c.updateInfo(ctx, t.name, func(i *info) {
			i.EverReady, i.WorkDeliveredInc = true, w.Incarnation
			i.PasswordInc, i.PasswordVersion = w.Incarnation, w.RootPasswordHash.Version
		}); err != nil {
			return nil, err
		}
		c.A.Log().Info("work VM adopted as delivered", "tenant", t.name, "vmid", w.VMID, "incarnation", w.Incarnation)
		if inf, err = c.loadInfo(ctx, t.name); err != nil {
			return nil, err
		}
	}
	c.mu.Lock()
	c.adoptChecked[t.name] = w.Incarnation
	c.mu.Unlock()
	return inf, nil
}

// markDelivered writes the delivery into the work VM's marker, also for a
// delivery recorded before the marker carried it. A busy VM waits for a
// later pass; a marker that is not this incarnation's is left to the
// health check.
func (c *Controller) markDelivered(ctx context.Context, t *tn) error {
	w := t.spec.Work
	c.mu.Lock()
	done := c.marked[t.name] == w.Incarnation
	c.mu.Unlock()
	if done {
		return nil
	}
	pc := c.A.PVE
	cfg, exists, err := pc.VMConfig(ctx, w.VMID)
	if err != nil || !exists {
		return err
	}
	m, ok := parseOwner(cfg)
	if !ok || m.Tenant != t.name || m.Role != core.MarkerRoleWork || m.Incarnation != w.Incarnation {
		return nil
	}
	if m.Delivered != w.Incarnation {
		if b, err := pc.Busy(ctx, w.VMID, cfg); err != nil || b != nil {
			return err
		}
		if err := c.setConfig(ctx, t, opWorkMark, w.VMID, pve.Params{"description": t.names.DeliveredWorkMarker(t.name, w.Incarnation)}); err != nil {
			return err
		}
	}
	c.mu.Lock()
	c.marked[t.name] = w.Incarnation
	c.mu.Unlock()
	return nil
}
