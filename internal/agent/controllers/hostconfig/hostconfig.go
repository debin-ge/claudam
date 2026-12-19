// Package hostconfig is the HostConfig controller (01 §5, 04 §4.3, §12):
// the host sections converge independently as step conditions, the
// firewall is reported from its transaction state, and health items are
// observed and auto-corrected with flapping protection.
package hostconfig

import (
	"claudam/internal/agent/capacity"
	"claudam/internal/agent/observers"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"claudam/internal/agent"
	"claudam/internal/agent/executors/host"
	"claudam/internal/agent/executors/pve"
	"claudam/internal/agent/fwtx"
	"claudam/internal/agent/sdntx"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
)

const kind = resources.KindHostConfig

// Controller reconciles the HostConfig of this node.
type Controller struct {
	// Observers are the host patrols whose results the health reads.
	Observers *observers.Observers
	A         *agent.Agent
	Settings  *host.Settings
	FW        *fwtx.Manager
	SDN       *sdntx.Manager
	// Budget overrides the retry budget (tests).
	Budget int
	// RebootWait and HostActionPoll override the host action timings
	// (tests); zero means the defaults of 04 §4.8.
	RebootWait     time.Duration
	HostActionPoll time.Duration
	// proc identifies this process for the host action interval.
	proc string
}

// Kind implements agent.Controller.
func (c *Controller) Kind() string { return kind }

// Register registers the controller.
func Register(a *agent.Agent, c *Controller) *Controller {
	c.A = a
	a.Register(c)
	return c
}

// Reconcile implements agent.Controller.
func (c *Controller) Reconcile(ctx context.Context, name string) (reconcile.Result, error) {
	a := c.A
	r, err := a.DB.GetResource(ctx, kind, name)
	if errors.Is(err, sqlite.ErrNotFound) {
		return reconcile.Result{}, nil
	}
	if err != nil {
		return reconcile.Result{}, err
	}
	var spec resources.HostConfigSpec
	if err := json.Unmarshal(r.SpecBytes, &spec); err != nil {
		return reconcile.Result{}, err
	}
	var prev resources.HostConfigStatus
	if st, err := a.DB.GetStatus(ctx, kind, name); err == nil {
		_ = json.Unmarshal(st.Body, &prev)
	}
	now := a.Clock().Now().UTC().Format(time.RFC3339)
	if perr := c.probePVE(ctx); perr != nil {
		return c.publishPVEDown(ctx, name, prev, perr, now)
	}
	owner := reconcile.Owner{Kind: kind, Name: name}
	if err := a.Engine.ResolvePending(ctx, owner, func(in sqlite.Intent) (reconcile.Resolution, error) {
		return c.resolveIntent(ctx, in)
	}); err != nil {
		if reconcile.ClassOf(err) == reconcile.ClassInProgress {
			return reconcile.Result{RequeueAfter: 5 * time.Second}, nil
		}
		return reconcile.Result{}, err
	}
	digests, err := resources.StepDigests(kind, r.SpecBytes)
	if err != nil {
		return reconcile.Result{}, err
	}
	// Finish a firewall transaction that ended outside the agent (the
	// timer rolled back) before anything reads the firewall state
	// (04 §9.6; R4 found it was only done at agent start, 07 §2.9).
	if err := c.FW.Refresh(ctx); err != nil {
		return reconcile.Result{}, err
	}
	// A new store got its HostConfig only after the agent started: adopt
	// the live firewall now (04 §9.5; the store-reset drill found it left
	// Disabled with every tenant waiting for the host).
	if err := c.FW.AdoptBaseline(ctx, &spec); err != nil {
		return reconcile.Result{}, err
	}
	runner := reconcile.StepRunner{E: a.Engine, Kind: kind, Name: name, Generation: r.Generation, Budget: c.Budget,
		Prev: prev.Conditions, Independent: true,
		DoneEvent: resources.EvHostStepDone, FailedEvent: resources.EvHostStepFailed}
	out, err := runner.Run(ctx, c.steps(owner, &spec, digests))
	if err != nil {
		return reconcile.Result{}, err
	}

	fwStatus, err := c.FW.Status(ctx, &spec)
	if err != nil {
		return reconcile.Result{}, err
	}
	conds := orderConditions(append(out.Conditions, c.firewallCondition(ctx, fwStatus, r.Generation, prev.Conditions, now)))
	conds = append(conds, c.health(ctx, name, &spec, out.Conditions, r.Generation, prev.Conditions, now)...)
	conds = append(conds, c.observed(ctx, r.Generation, prev.Conditions, now)...)

	paused := a.PausedStatusView()
	st := resources.HostConfigStatus{
		Firewall: fwStatus, Agent: a.AgentStatusView(), Boot: a.BootStatusView(), Paused: paused,
		DeleteQuota: a.DeleteQuotaView(ctx), Capacity: c.capacity(ctx, &spec, prev.Capacity),
	}
	st.ObservedGeneration = r.Generation
	st.Conditions = conds
	st.Phase = resources.HostConfigPhase(resources.HostPhaseInput{Maintenance: a.InMaintenance(ctx), Paused: paused.Active, Conditions: conds})
	if err := a.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		// Publish only for the generation evaluated (01 §4.2).
		cur, err := tx.GetResource(kind, name)
		if err != nil || cur.Generation != r.Generation {
			return err
		}
		if _, err = reconcile.Publish(tx, kind, name, r.Generation, st.Phase, st); err != nil {
			return err
		}
		if err := pveEvent(tx, name, prev.Conditions, conds); err != nil {
			return err
		}
		return pauseEvent(tx, name, prev.Paused, paused)
	}); err != nil {
		return reconcile.Result{}, err
	}
	switch {
	case out.Progress:
		return reconcile.Result{Requeue: true}, nil
	case out.RequeueAfter > 0:
		return reconcile.Result{RequeueAfter: min(out.RequeueAfter, resources.ResyncHostConfig)}, nil
	case out.Blocked != nil:
		// Blocked sections re-check by themselves (04 §4.2 step 1).
		return reconcile.Result{RequeueAfter: 30 * time.Second}, nil
	case !out.AllDone && !out.Failed:
		return reconcile.Result{RequeueAfter: 5 * time.Second}, nil
	}
	return reconcile.Result{RequeueAfter: resources.ResyncHostConfig}, nil
}

// capacity reports the admission numbers without a request (02 §2.2), for
// the scheduler. A read failure keeps the previous report.
func (c *Controller) capacity(ctx context.Context, spec *resources.HostConfigSpec, prev json.RawMessage) json.RawMessage {
	in, err := capacity.Gather(ctx, c.A.PVE, c.A.Threads, spec, spec.Identity.HostNumber, capacity.Storages(spec), nil)
	if err != nil {
		c.A.Log().Debug("capacity not gathered", "err", err)
		return prev
	}
	b, err := json.Marshal(capacity.ReportOf(in.Admit(nil)))
	if err != nil {
		return prev
	}
	return b
}

// orderConditions sorts step conditions in the 02 §7.1 table order.
func orderConditions(cs []resources.Condition) []resources.Condition {
	pos := map[string]int{}
	for i, d := range resources.HostConfigConditions {
		pos[d.Type] = i
	}
	sort.SliceStable(cs, func(i, j int) bool { return pos[cs[i].Type] < pos[cs[j].Type] })
	return cs
}

func (c *Controller) resolveIntent(ctx context.Context, in sqlite.Intent) (reconcile.Resolution, error) {
	pc := c.A.PVE
	if in.Op != opDataDisk {
		return reconcile.Abort, nil
	}
	if _, ok, err := pc.StorageConfig(ctx, in.ObjectID); err != nil {
		return reconcile.KeepPending, err
	} else if ok {
		return reconcile.Commit, nil
	}
	running, err := pc.Tasks(ctx, "", "active", "dircreate", 0)
	if err != nil {
		return reconcile.KeepPending, err
	}
	if len(running) > 0 {
		return reconcile.KeepPending, nil
	}
	return reconcile.Abort, nil
}

// ---------- steps ----------

const (
	opSSH       = "host.ssh"
	opKernel    = "host.kernel"
	opServices  = "host.services"
	opLocal     = "host.storage.local"
	opDataDisk  = "host.storage.datadisk"
	opPools     = "host.pools"
	gwoutVNet   = "gwout"
	localStore  = "local"
	mountPrefix = "/mnt/pve/"
)

// hostStep adapts a host-side section: Check errors other than Blocked
// only mean "not yet", so Apply runs.
func (c *Controller) hostStep(typ, digest, op string, check, apply func(ctx context.Context) error) reconcile.Step {
	return reconcile.Step{Type: typ, InputsDigest: digest,
		Check: func(ctx context.Context) (bool, error) {
			err := check(ctx)
			if err == nil {
				return true, nil
			}
			if reconcile.ClassOf(err) == reconcile.ClassBlocked {
				return false, err
			}
			return false, nil
		},
		Apply: func(ctx context.Context) error {
			return c.A.Engine.Mutate(ctx, func(ctx context.Context) error {
				start := c.A.Clock().Mono()
				err := apply(ctx)
				c.journal(ctx, op, start, err)
				return err
			})
		},
	}
}

func (c *Controller) journal(ctx context.Context, op string, start time.Duration, err error) {
	summary := ""
	if err != nil {
		summary = err.Error()
		if len(summary) > 512 {
			summary = summary[:512]
		}
	}
	_ = c.A.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		return tx.Journal(kind, c.A.Identity().Node, op, "end", err == nil, c.A.Clock().Mono()-start, "", summary)
	})
}

func (c *Controller) steps(owner reconcile.Owner, spec *resources.HostConfigSpec, d map[string]string) []reconcile.Step {
	s := c.Settings
	return []reconcile.Step{
		c.hostStep(resources.CondSSHHardened, d[resources.CondSSHHardened], opSSH,
			func(ctx context.Context) error { return s.CheckSSH(ctx, spec.SSH) },
			func(ctx context.Context) error { return s.EnsureSSH(ctx, spec.SSH) }),
		c.hostStep(resources.CondKernelConfigured, d[resources.CondKernelConfigured], opKernel,
			func(ctx context.Context) error { return s.CheckKernel(ctx, spec.Kernel) },
			func(ctx context.Context) error { return s.EnsureKernel(ctx, spec.Kernel) }),
		c.hostStep(resources.CondServicesConfigured, d[resources.CondServicesConfigured], opServices,
			func(ctx context.Context) error { return s.CheckServices(ctx, spec.Services) },
			func(ctx context.Context) error { return s.EnsureServices(ctx, spec.Services) }),
		{Type: resources.CondLocalStorageReady, InputsDigest: d[resources.CondLocalStorageReady],
			Check: func(ctx context.Context) (bool, error) { return c.checkLocal(ctx, spec) },
			Apply: func(ctx context.Context) error { return c.applyLocal(ctx, owner, spec) }},
		{Type: resources.CondDataDiskReady, InputsDigest: d[resources.CondDataDiskReady],
			Check: func(ctx context.Context) (bool, error) { return c.checkDataDisks(ctx, spec) },
			Apply: func(ctx context.Context) error { return c.applyDataDisks(ctx, owner, spec) }},
		{Type: resources.CondSDNReady, InputsDigest: d[resources.CondSDNReady],
			Check: func(ctx context.Context) (bool, error) { return c.checkSDN(ctx, spec) },
			Apply: func(ctx context.Context) error { return c.applySDN(ctx, owner, spec) }},
		{Type: resources.CondPoolsReady, InputsDigest: d[resources.CondPoolsReady],
			Check: func(ctx context.Context) (bool, error) { return c.checkPools(ctx, spec) },
			Apply: func(ctx context.Context) error { return c.applyPools(ctx, owner, spec) }},
		{Type: resources.CondObjectsMigrated, InputsDigest: d[resources.CondObjectsMigrated],
			Check: func(ctx context.Context) (bool, error) { return c.checkObjects(ctx, spec) },
			Apply: func(ctx context.Context) error { return c.applyObjects(ctx, owner, spec) }},
	}
}

// ---------- local storage (04 §12.4) ----------

func splitContent(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

func (c *Controller) checkLocal(ctx context.Context, spec *resources.HostConfigSpec) (bool, error) {
	cfg, ok, err := c.A.PVE.StorageConfig(ctx, localStore)
	if err != nil {
		return false, err
	}
	if !ok {
		return false, reconcile.Blocked("StorageMissing", "storage local does not exist")
	}
	return slices.Equal(splitContent(cfg["content"]), spec.Storage.Local.Content), nil
}

func (c *Controller) applyLocal(ctx context.Context, owner reconcile.Owner, spec *resources.HostConfigSpec) error {
	return c.A.Engine.Do(ctx, reconcile.Op{Name: opLocal, Owner: owner, ObjectType: "storage", ObjectID: localStore, NoIntent: true,
		Send: func(ctx context.Context) (string, error) {
			return "", c.A.PVE.UpdateStorage(ctx, localStore, pve.Params{"content": strings.Join(spec.Storage.Local.Content, ",")})
		}})
}

// ---------- data disks (04 §12.5) ----------

func (c *Controller) checkDataDisks(ctx context.Context, spec *resources.HostConfigSpec) (bool, error) {
	for _, d := range spec.Storage.DataDisks {
		ok, err := c.checkDataDisk(ctx, d)
		if err != nil || !ok {
			return false, err
		}
	}
	return true, nil
}

func (c *Controller) checkDataDisk(ctx context.Context, d resources.DataDiskSpec) (bool, error) {
	pc := c.A.PVE
	cfg, ok, err := pc.StorageConfig(ctx, d.Name)
	if err != nil || !ok {
		return false, err
	}
	st, err := pc.StorageStatus(ctx, d.Name)
	if err != nil {
		return false, err
	}
	if !st.Active {
		return false, nil
	}
	res, err := c.Settings.ResolveDataDisk(ctx, d)
	if err != nil && reconcile.ReasonOf(err) != "DiskIsSystemDisk" {
		return false, err
	}
	mounted, err := c.Settings.MountedDisk(ctx, mountPrefix+d.Name)
	if err != nil {
		return false, err
	}
	if mounted != res.Dev {
		// The storage exists but something else backs it: only report.
		return false, reconcile.Blocked("WrongDeviceMounted", "%s%s is backed by %q, not %s (%s)", mountPrefix, d.Name, mounted, d.DeviceByID, res.Dev)
	}
	return slices.Equal(splitContent(cfg["content"]), sortedCopy(d.Content)), nil
}

func sortedCopy(s []string) []string {
	out := slices.Clone(s)
	sort.Strings(out)
	return out
}

func (c *Controller) applyDataDisks(ctx context.Context, owner reconcile.Owner, spec *resources.HostConfigSpec) error {
	for _, d := range spec.Storage.DataDisks {
		if ok, err := c.checkDataDisk(ctx, d); err != nil {
			return err
		} else if ok {
			continue
		}
		if err := c.applyDataDisk(ctx, owner, d); err != nil {
			return err
		}
	}
	return nil
}

func (c *Controller) applyDataDisk(ctx context.Context, owner reconcile.Owner, d resources.DataDiskSpec) error {
	pc := c.A.PVE
	_, exists, err := pc.StorageConfig(ctx, d.Name)
	if err != nil {
		return err
	}
	if !exists {
		res, err := c.Settings.ResolveDataDisk(ctx, d)
		if err != nil {
			return err
		}
		used, err := c.pveUsed(ctx, res.Dev)
		if err != nil {
			return err
		}
		if err := c.Settings.CheckBlank(ctx, res.Dev, used); err != nil {
			return err
		}
		err = c.A.Engine.Do(ctx, reconcile.Op{Name: opDataDisk, Owner: owner, ObjectType: "storage", ObjectID: d.Name,
			Send: func(ctx context.Context) (string, error) {
				// Resolve once more right before the destructive call.
				again, err := c.Settings.ResolveDataDisk(ctx, d)
				if err != nil {
					return "", err
				}
				if again.Dev != res.Dev {
					return "", reconcile.Transient("DiskNotFound", "%s moved from %s to %s", d.DeviceByID, res.Dev, again.Dev)
				}
				return pc.CreateDirectoryStorage(ctx, again.Dev, d.Name, d.Filesystem)
			}})
		if err != nil {
			return err
		}
	}
	return c.A.Engine.Do(ctx, reconcile.Op{Name: opDataDisk + ".content", Owner: owner, ObjectType: "storage", ObjectID: d.Name, NoIntent: true,
		Send: func(ctx context.Context) (string, error) {
			return "", pc.UpdateStorage(ctx, d.Name, pve.Params{"content": strings.Join(sortedCopy(d.Content), ",")})
		}})
}

func (c *Controller) pveUsed(ctx context.Context, dev string) (string, error) {
	disks, err := c.A.PVE.Disks(ctx)
	if err != nil {
		return "", err
	}
	for _, d := range disks {
		if d.DevPath == dev {
			return d.Used, nil
		}
	}
	return "", nil
}

// ---------- SDN (04 §4.3 SDNReady) ----------

type vnetWant struct {
	name string
	v    resources.VNetSpec
}

// sdnWants: gwout and the platform VNet of the host's naming family
// (plat, or ccplat on a host not yet migrated; 08 rule 3.5). Validation
// guarantees the platform VNet is declared.
func sdnWants(spec *resources.HostConfigSpec) []vnetWant {
	plat, pv, _ := spec.Platform()
	return []vnetWant{{gwoutVNet, spec.SDN.VNets.Gwout}, {plat, pv}}
}

func boolParam(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// sdnPlan observes SDN (pending view) and returns the writes still needed.
func (c *Controller) sdnPlan(ctx context.Context, spec *resources.HostConfigSpec) ([]sdntx.Write, error) {
	pc := c.A.PVE
	var writes []sdntx.Write
	find := func(kind, key, id string) (map[string]string, error) {
		objs, err := pc.SDNObjects(ctx, kind, true)
		if err != nil {
			return nil, err
		}
		for _, o := range objs {
			if o[key] == id && o["state"] != "deleted" {
				return o, nil
			}
		}
		return nil, nil
	}
	zone, err := find("zones", "zone", spec.SDN.Zone)
	if err != nil {
		return nil, err
	}
	if zone == nil {
		writes = append(writes, sdntx.Write{Method: http.MethodPost, Path: "zones", Params: pve.Params{"zone": spec.SDN.Zone, "type": "simple"}})
	} else if zone["type"] != "simple" {
		return nil, reconcile.Blocked(resources.BlockedOwnershipConflict, "SDN zone %s exists with type %s", spec.SDN.Zone, zone["type"])
	}
	for _, w := range sdnWants(spec) {
		vn, err := find("vnets", "vnet", w.name)
		if err != nil {
			return nil, err
		}
		iso := boolParam(w.v.IsolatePorts)
		switch {
		case vn == nil:
			p := pve.Params{"vnet": w.name, "zone": spec.SDN.Zone}
			if w.v.IsolatePorts {
				p["isolate-ports"] = 1
			}
			writes = append(writes, sdntx.Write{Method: http.MethodPost, Path: "vnets", Params: p})
		case vn["zone"] != spec.SDN.Zone:
			return nil, reconcile.Blocked(resources.BlockedOwnershipConflict, "VNet %s exists in zone %s", w.name, vn["zone"])
		case boolParam(vn["isolate-ports"] == "1") != iso:
			writes = append(writes, sdntx.Write{Method: http.MethodPut, Path: "vnets/" + w.name, Params: pve.Params{"isolate-ports": iso}})
		}
		if w.v.Subnet == "" {
			continue
		}
		have := false
		if vn != nil {
			subs, err := pc.Subnets(ctx, w.name)
			if err != nil {
				return nil, err
			}
			for _, s := range subs {
				if s["cidr"] == w.v.Subnet && s["state"] != "deleted" {
					have = true
				}
			}
		}
		if !have {
			p := pve.Params{"subnet": w.v.Subnet, "type": "subnet", "gateway": w.v.Gateway}
			if w.v.SNAT {
				p["snat"] = 1
			}
			writes = append(writes, sdntx.Write{Method: http.MethodPost, Path: "vnets/" + w.name + "/subnets", Params: p})
		}
	}
	return writes, nil
}

func (c *Controller) checkSDN(ctx context.Context, spec *resources.HostConfigSpec) (bool, error) {
	if !spec.Names().Legacy {
		// The old family's zone must be gone first (04 §15.4.1).
		if ch, err := SDNMigration(ctx, c.A.PVE, reconcile.Owner{}); err != nil || ch != nil {
			return false, err
		}
	}
	writes, err := c.sdnPlan(ctx, spec)
	if err != nil || len(writes) > 0 {
		return false, err
	}
	// Nothing of ours pending; bridges up with their gateway address.
	for _, kind := range []string{"zones", "vnets"} {
		objs, err := c.A.PVE.SDNObjects(ctx, kind, true)
		if err != nil {
			return false, err
		}
		for _, o := range objs {
			id := o["zone"]
			if kind == "vnets" {
				id = o["vnet"]
			}
			if (id == spec.SDN.Zone || id == gwoutVNet || id == spec.Names().PlatVNet()) && o["state"] != "" {
				return false, nil
			}
		}
	}
	br, err := c.A.PVE.Bridges(ctx)
	if err != nil {
		return false, err
	}
	// PVE's listing only for presence; the gateway address as the kernel
	// has it (R3: the listing's cidr never matched, 07 §2.7).
	for _, w := range sdnWants(spec) {
		if _, ok := br[w.name]; !ok {
			return false, nil
		}
		if w.v.Gateway == "" {
			continue
		}
		addrs, err := c.SDN.BridgeAddrs(ctx, w.name)
		if err != nil {
			return false, err
		}
		if !slices.ContainsFunc(addrs, func(a string) bool { return strings.HasPrefix(a, w.v.Gateway+"/") }) {
			return false, nil
		}
	}
	return true, nil
}

func (c *Controller) applySDN(ctx context.Context, owner reconcile.Owner, spec *resources.HostConfigSpec) error {
	if !spec.Names().Legacy {
		ch, err := SDNMigration(ctx, c.A.PVE, owner)
		if err != nil {
			return err
		}
		if ch != nil {
			return c.SDN.Commit(ctx, *ch)
		}
	}
	writes, err := c.sdnPlan(ctx, spec)
	if err != nil {
		return err
	}
	plat := spec.Names().PlatVNet()
	return c.SDN.Commit(ctx, sdntx.Change{Owner: owner, VNets: []string{gwoutVNet, plat}, Writes: writes,
		Present: []string{gwoutVNet, plat}})
}

// ---------- pools ----------

func (c *Controller) checkPools(ctx context.Context, spec *resources.HostConfigSpec) (bool, error) {
	have, err := c.A.PVE.Pools(ctx)
	if err != nil {
		return false, err
	}
	for _, p := range spec.Pools {
		if !have[p] {
			return false, nil
		}
	}
	if !spec.Names().Legacy {
		// The old family's pools are emptied and deleted (04 §15.4.2).
		for _, p := range legacyPools {
			if have[p[0]] {
				return false, nil
			}
		}
	}
	return true, nil
}

func (c *Controller) applyPools(ctx context.Context, owner reconcile.Owner, spec *resources.HostConfigSpec) error {
	have, err := c.A.PVE.Pools(ctx)
	if err != nil {
		return err
	}
	for _, p := range spec.Pools {
		if have[p] {
			continue
		}
		p := p
		if err := c.A.Engine.Do(ctx, reconcile.Op{Name: opPools, Owner: owner, ObjectType: "pool", ObjectID: p, NoIntent: true,
			Send: func(ctx context.Context) (string, error) { return "", c.A.PVE.CreatePool(ctx, p) }}); err != nil {
			return err
		}
	}
	if spec.Names().Legacy {
		return nil
	}
	return c.movePools(ctx, owner, have)
}

// ---------- firewall condition ----------

// firewallCondition reports FirewallConfirmed from the transaction state
// (it is not a step: only FirewallApply changes rules, 02 §5).
func (c *Controller) firewallCondition(ctx context.Context, fw resources.FirewallStatus, gen int64, prev []resources.Condition, now string) resources.Condition {
	cond := resources.Condition{Type: resources.CondFirewallConfirmed, Class: resources.ClassStep, ObservedGeneration: gen}
	switch fw.State {
	case resources.FirewallConfirmed:
		cond.Status, cond.Reason = resources.CondTrue, resources.ReasonDone
	case resources.FirewallArmed, resources.FirewallPendingConfirm:
		cond.Status, cond.Reason = resources.CondFalse, "TransactionPending"
	case resources.FirewallDrifted:
		cond.Status, cond.Reason = resources.CondFalse, "Drifted"
		cond.Message = "host firewall rules differ from the confirmed baseline"
	default:
		cond.Status, cond.Reason = resources.CondFalse, "Disabled"
		switch {
		case fw.LastTransaction == nil:
			cond.Reason = "NotApplied"
		case fw.LastTransaction.Result == resources.TxReverted:
			cond.Reason = "Reverted"
			cond.Message = "last transaction reverted: " + fw.LastTransaction.Reason
		}
	}
	return withTransition(cond, prev, now)
}

func withTransition(c resources.Condition, prev []resources.Condition, now string) resources.Condition {
	for _, p := range prev {
		if p.Type == c.Type && p.Status == c.Status {
			c.LastTransitionTime = p.LastTransitionTime
		}
	}
	if c.LastTransitionTime == "" {
		c.LastTransitionTime = now
	}
	return c
}

// ---------- health (04 §4.7, 01 §6.5) ----------

func healthCond(typ string, ok bool, reason, msg string, gen int64, prev []resources.Condition, now string) resources.Condition {
	c := resources.Condition{Type: typ, Class: resources.ClassHealth, ObservedGeneration: gen, Status: resources.CondTrue, Reason: resources.ReasonHealthy}
	if !ok {
		c.Status, c.Reason, c.Message = resources.CondFalse, reason, msg
	}
	return withTransition(c, prev, now)
}

func condFalse(conds []resources.Condition, typ string) bool {
	for _, c := range conds {
		if c.Type == typ {
			return c.Status == resources.CondFalse
		}
	}
	return false
}

func stepDone(conds []resources.Condition, typ string) bool {
	for _, c := range conds {
		if c.Type == typ {
			return c.IsTrue()
		}
	}
	return false
}

// health observes the host health items owned by this controller and
// corrects what 01 §6.5 says to correct.
func (c *Controller) health(ctx context.Context, name string, spec *resources.HostConfigSpec, steps []resources.Condition, gen int64, prev []resources.Condition, now string) []resources.Condition {
	a := c.A
	var out []resources.Condition
	correctAllowed := !a.Paused() && a.Engine.Halted() == nil

	// pve-firewall service (PVEHealthy) and the firewall switch
	// (FirewallEnforced).
	running, _, _ := c.FW.Enforced(ctx)
	res, err := a.Engine.Correct(ctx, kind, name, "pve-firewall.service", !running, func(ctx context.Context) error {
		if !correctAllowed {
			return reconcile.ErrPaused
		}
		return a.Engine.Do(ctx, reconcile.Op{Name: "health.host.fwservice", Owner: reconcile.Owner{Kind: kind, Name: name},
			ObjectType: "host", ObjectID: name, NoIntent: true,
			Send: func(ctx context.Context) (string, error) {
				_, err := c.Settings.Run.Run(ctx, nil, "systemctl", "start", "pve-firewall.service")
				return "", err
			}})
	})
	pveOK := err == nil && (!res.Drift || res.Corrected)
	pveReason, pveMsg := "FirewallServiceDown", "pve-firewall is not running"
	if res.Flapping {
		pveReason = resources.ReasonFlapping
	}
	// A write failed on a read-only /etc/pve and none succeeded since
	// (02 §7.1).
	if reconcile.ReasonOf(a.Engine.GlobalCause()) == reasonConfigFSReadOnly {
		pveOK, pveReason, pveMsg = false, reasonConfigFSReadOnly, "/etc/pve is read-only"
	}
	out = append(out, healthCond(resources.CondPVEHealthy, pveOK, pveReason, pveMsg, gen, prev, now))

	obs, oerr := c.FW.Observe(ctx, nil)
	enforcedOK, enforcedReason := true, ""
	if oerr == nil && obs.DisabledExternally {
		// Once per switch-off: not again while it stays off uncorrected
		// (02 §8).
		if !condFalse(prev, resources.CondFirewallEnforced) {
			a.Engine.Event(ctx, resources.EvHostFirewallDisabledExt, kind, name, "host firewall switched off from outside", nil)
		}
		res, err := a.Engine.Correct(ctx, kind, name, "firewall.enable", true, func(ctx context.Context) error {
			if !correctAllowed {
				return reconcile.ErrPaused
			}
			o, err := c.FW.Observe(ctx, func() bool { return true })
			if err == nil && !o.Reenabled {
				err = fmt.Errorf("firewall not re-enabled")
			}
			return err
		})
		enforcedOK = err == nil && res.Corrected
		enforcedReason = "DisabledExternally"
		if res.Flapping {
			enforcedReason = resources.ReasonFlapping
		}
	} else if oerr == nil {
		_, _ = a.Engine.Correct(ctx, kind, name, "firewall.enable", false, nil)
	}
	out = append(out, healthCond(resources.CondFirewallEnforced, enforcedOK, enforcedReason, "the host firewall was switched off", gen, prev, now))

	// Host settings: only sections that converged are watched.
	type item struct {
		step, id, reason string
		check, fix       func(ctx context.Context) error
	}
	s := c.Settings
	items := []item{
		{resources.CondKernelConfigured, "kernel", "SMTEnabled",
			func(ctx context.Context) error { return s.CheckKernel(ctx, spec.Kernel) },
			func(ctx context.Context) error { return s.EnsureKernel(ctx, spec.Kernel) }},
		{resources.CondSSHHardened, "ssh", "PasswordAuthEnabled",
			func(ctx context.Context) error { return s.CheckSSH(ctx, spec.SSH) },
			func(ctx context.Context) error { return s.EnsureSSH(ctx, spec.SSH) }},
		{resources.CondServicesConfigured, "services", "RpcbindRunning",
			func(ctx context.Context) error { return s.CheckServices(ctx, spec.Services) },
			func(ctx context.Context) error { return s.EnsureServices(ctx, spec.Services) }},
	}
	syncOK, syncReason, syncMsg := true, "", ""
	for _, it := range items {
		if !stepDone(steps, it.step) {
			continue
		}
		cerr := it.check(ctx)
		reason := it.reason
		if it.id == "kernel" && reconcile.ReasonOf(cerr) == "SysctlFailed" {
			reason = "SysctlDrifted"
		}
		fix := it.fix
		res, err := a.Engine.Correct(ctx, kind, name, it.id, cerr != nil, func(ctx context.Context) error {
			if !correctAllowed {
				return reconcile.ErrPaused
			}
			return a.Engine.Mutate(ctx, fix)
		})
		if cerr != nil && (err != nil || !res.Corrected) && syncOK {
			syncOK, syncReason, syncMsg = false, reason, cerr.Error()
			if res.Flapping {
				syncReason = resources.ReasonFlapping
			}
		}
	}
	out = append(out, healthCond(resources.CondHostSettingsInSync, syncOK, syncReason, syncMsg, gen, prev, now))
	return out
}

// observed turns the observers' stored results into the report-only
// health conditions (04 §4.7); an item not read yet is Unknown.
func (c *Controller) observed(ctx context.Context, gen int64, prev []resources.Condition, now string) []resources.Condition {
	var obs map[string]observers.Observation
	_ = c.A.DB.View(ctx, func(tx *sqlite.Tx) error {
		var err error
		obs, err = observers.Load(tx)
		return err
	})
	var out []resources.Condition
	for _, typ := range observers.Conditions {
		cd := resources.Condition{Type: typ, Class: resources.ClassHealth, ObservedGeneration: gen,
			Status: resources.CondUnknown, Reason: resources.ReasonNotEvaluated}
		if o, ok := obs[typ]; ok {
			cd.Status, cd.Reason, cd.Message, cd.Details = o.Status, o.Reason, o.Message, o.Details
		}
		out = append(out, withTransition(cd, prev, now))
	}
	return out
}

// Global reasons of the PVE client (pve.classify) that PVEHealthy reports.
const (
	reasonAPIUnreachable   = "APIUnreachable"
	reasonTokenInvalid     = "TokenInvalid"
	reasonConfigFSReadOnly = "ConfigFSReadOnly"
)

// apiDown: the local PVE API cannot be used at all.
func apiDown(reason string) bool {
	return reason == reasonAPIUnreachable || reason == reasonTokenInvalid
}

// probePVE reads the local PVE API once per pass (02 §7.1). When it cannot
// be used, the global backoff is reported and the error returned; when it
// reads again, a backoff caused by it being down is cleared at once.
// Other errors are left to the steps.
func (c *Controller) probePVE(ctx context.Context) error {
	a := c.A
	if a.PVE == nil {
		return nil
	}
	if _, err := a.PVE.Version(ctx); err != nil {
		if reconcile.ClassOf(err) == reconcile.ClassGlobal && apiDown(reconcile.ReasonOf(err)) {
			a.Engine.ReportGlobal(err)
			return err
		}
		return nil
	}
	if apiDown(reconcile.ReasonOf(a.Engine.GlobalCause())) {
		a.Engine.ClearGlobal()
	}
	return nil
}

// publishPVEDown republishes the last status with PVEHealthy False while
// the local PVE API cannot be used (02 §7.1). Nothing else is evaluated
// in this pass, so observedGeneration and the other conditions stay as
// they were; the phase follows the changed condition.
func (c *Controller) publishPVEDown(ctx context.Context, name string, prev resources.HostConfigStatus, perr error, now string) (reconcile.Result, error) {
	a := c.A
	reason := reconcile.ReasonOf(perr)
	msg := "the local PVE API cannot be reached"
	if reason == reasonTokenInvalid {
		msg = "the local PVE API refuses the agent's token"
	}
	pc := healthCond(resources.CondPVEHealthy, false, reason, msg, prev.ObservedGeneration, prev.Conditions, now)
	conds := make([]resources.Condition, 0, len(prev.Conditions)+1)
	found := false
	for _, cd := range prev.Conditions {
		if cd.Type == resources.CondPVEHealthy {
			cd, found = pc, true
		}
		conds = append(conds, cd)
	}
	if !found {
		conds = append(conds, pc)
	}
	st := prev
	st.Conditions = conds
	st.Agent, st.Boot, st.Paused = a.AgentStatusView(), a.BootStatusView(), a.PausedStatusView()
	st.DeleteQuota = a.DeleteQuotaView(ctx)
	st.Phase = resources.HostConfigPhase(resources.HostPhaseInput{Maintenance: a.InMaintenance(ctx), Paused: st.Paused.Active, Conditions: conds})
	err := a.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		if _, err := reconcile.Publish(tx, kind, name, prev.ObservedGeneration, st.Phase, st); err != nil {
			return err
		}
		if err := pveEvent(tx, name, prev.Conditions, conds); err != nil {
			return err
		}
		return pauseEvent(tx, name, prev.Paused, st.Paused)
	})
	if err != nil {
		return reconcile.Result{}, err
	}
	d, _ := a.Engine.GlobalHold()
	return reconcile.Result{RequeueAfter: max(d, 5*time.Second)}, nil
}

// pveEvent records PVEHealthy turning False because the local PVE API
// cannot be used, and turning back (02 §8), in the publishing transaction.
func pveEvent(tx *sqlite.Tx, name string, prev, cur []resources.Condition) error {
	was, is := apiDownReason(prev), apiDownReason(cur)
	switch {
	case is != "" && was == "":
		return reconcile.AppendEvent(tx, resources.EvHostPVEUnreachable, kind, name, "local PVE API cannot be used: "+is, map[string]any{"reason": is})
	case is == "" && was != "":
		return reconcile.AppendEvent(tx, resources.EvHostPVERecovered, kind, name, "local PVE API usable again", map[string]any{"reason": was})
	}
	return nil
}

func apiDownReason(conds []resources.Condition) string {
	for _, c := range conds {
		if c.Type == resources.CondPVEHealthy && c.Status == resources.CondFalse && apiDown(c.Reason) {
			return c.Reason
		}
	}
	return ""
}

// pauseEvent records the pause switch turning on or off however it
// happened: the file created or removed on the host, its until= passing,
// or a Pause or Resume action (02 §8; R8 found only the actions did).
func pauseEvent(tx *sqlite.Tx, name string, prev, cur resources.PausedStatus) error {
	switch {
	case cur.Active && !prev.Active:
		details := map[string]any{"source": cur.Source}
		msg := "host paused"
		if cur.Until != nil {
			details["until"] = *cur.Until
			msg += " until " + *cur.Until
		}
		return reconcile.AppendEvent(tx, resources.EvHostPaused, kind, name, msg, details)
	case !cur.Active && prev.Active:
		return reconcile.AppendEvent(tx, resources.EvHostResumed, kind, name, "host resumed", nil)
	}
	return nil
}
