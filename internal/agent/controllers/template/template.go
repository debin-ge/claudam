// Package template is the Template controller (01 §5.4; 04 §4.4, §5.3,
// §8): download the image, create a build VM from it with a configuration
// ISO, install through the Guest Agent, seal it into a PVE template, and
// record the artifact manifest. A failed build is never resumed: Retry
// (and an agent restart in the middle of a build) removes the leftovers by
// their ownership marker and file names and starts again.
package template

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"claudam/internal/agent"
	guestexec "claudam/internal/agent/executors/guest"
	"claudam/internal/agent/executors/pve"
	"claudam/internal/core"
	"claudam/internal/guest"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
)

const kind = resources.KindTemplate

// Operation names (04 §4.4). Each is a fault-injection prefix.
const (
	opDownload   = "tpl.download"
	opISO        = "tpl.iso"
	opCreate     = "tpl.create"
	opResize     = "tpl.resize"
	opStart      = "tpl.start"
	opInstall    = "tpl.install." // + 1-based index
	opSealClean  = "tpl.seal.clean"
	opShutdown   = "tpl.seal.shutdown"
	opDetach     = "tpl.seal.detach"
	opCloudInit  = "tpl.seal.cloudinit"
	opConvert    = "tpl.seal.convert"
	opSealDelete = "tpl.seal.cleanup"
	opReset      = "tpl.reset"
	opRetire     = "tpl.retire"
)

// Controller reconciles Template resources.
type Controller struct {
	A *agent.Agent
	G *guestexec.Executor
	// Budget overrides the retry budget (tests).
	Budget int
	// GWBin returns the claudam-gw binary put on the gateway ISO (guest.GW).
	GWBin func() ([]byte, error)
	// APBin returns the claudam-ap binary put on the access point ISO (guest.AP).
	APBin func() ([]byte, error)
	// WorkDir holds temporary ISO build directories (default: the agent's
	// tmp directory).
	WorkDir string
	// GuestWait bounds the wait for a build VM's Guest Agent (02 §9).
	GuestWait time.Duration
	// ShutdownTimeout is the graceful shutdown timeout in seconds.
	ShutdownTimeout int

	mu sync.Mutex
	// built and installed are what this process did. A build VM this
	// process did not create is a leftover of a crash (04 §8.6).
	built, installed map[string]bool
}

// Register registers the controller with defaults filled in.
func Register(a *agent.Agent, c *Controller) *Controller {
	c.A = a
	if c.G == nil {
		c.G = &guestexec.Executor{PVE: a.PVE, Clock: a.Clock()}
	}
	if c.GWBin == nil {
		c.GWBin = guest.GW
	}
	if c.APBin == nil {
		c.APBin = guest.AP
	}
	if c.GuestWait <= 0 {
		c.GuestWait = resources.GuestCallTimeout(resources.GuestCallTemplateInstall)
	}
	if c.ShutdownTimeout <= 0 {
		c.ShutdownTimeout = 120
	}
	if c.WorkDir == "" {
		c.WorkDir = a.Paths().Tmp()
	}
	c.built, c.installed = map[string]bool{}, map[string]bool{}
	a.Register(c)
	return c
}

// Kind implements agent.Controller.
func (c *Controller) Kind() string { return kind }

// tpl is one template being reconciled.
type tpl struct {
	name   string
	spec   resources.TemplateSpec
	owner  reconcile.Owner
	names  core.Names // the host's naming family (08 rule 3.5)
	role   string     // the marker's role
	marker string
	imgVol string
	isoVol string
	recipe guest.Recipe
}

func newTpl(name string, spec resources.TemplateSpec, names core.Names) *tpl {
	role := map[string]string{resources.RoleGateway: core.MarkerRoleGateway, resources.RoleWork: core.MarkerRoleWork,
		resources.RoleAccess: core.MarkerRoleAccess}[spec.Role]
	return &tpl{name: name, spec: spec, owner: reconcile.Owner{Kind: kind, Name: name}, names: names, role: role,
		marker: names.TemplateVMMarker(name, role),
		imgVol: spec.Storage + ":import/" + spec.Image.Filename,
		isoVol: spec.Storage + ":iso/" + guest.ISOName(names, spec.VMID)}
}

// mine reports whether a VM description is this template's marker, in
// either naming family: a template built before the host's objects were
// migrated keeps the cc marker until it is renamed (08 rule 3.5).
func (t *tpl) mine(desc string) bool {
	m, ok := core.ParseMarker(desc)
	return ok && m.Template == t.name && m.Role == t.role && m.Tenant == "" && !m.Platform &&
		desc == m.Family.TemplateVMMarker(t.name, t.role)
}

func metaFailed(name string) string   { return "template_failed:" + name }
func metaManifest(name string) string { return "template_manifest:" + name }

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
	var spec resources.TemplateSpec
	if err := json.Unmarshal(r.SpecBytes, &spec); err != nil {
		return reconcile.Result{}, err
	}
	names, err := a.Names(ctx)
	if err != nil {
		return reconcile.Result{}, err
	}
	t := newTpl(name, spec, names)
	if err := a.Engine.ResolvePending(ctx, t.owner, func(in sqlite.Intent) (reconcile.Resolution, error) {
		return c.resolveIntent(ctx, in)
	}); err != nil {
		if reconcile.ClassOf(err) == reconcile.ClassInProgress {
			return reconcile.Result{RequeueAfter: 5 * time.Second}, nil
		}
		return reconcile.Result{}, err
	}
	var prev resources.TemplateStatus
	if st, err := a.DB.GetStatus(ctx, kind, name); err == nil {
		_ = json.Unmarshal(st.Body, &prev)
	}
	if spec.State == resources.StateAbsent {
		return c.retire(ctx, t, r.Generation, &prev)
	}
	if a.InMaintenance(ctx) {
		// 02 §6: no new steps while a Reboot or UpgradePackages runs.
		return reconcile.Result{RequeueAfter: resources.ResyncTemplateNotReady}, nil
	}
	if missing, err := c.prereqMissing(ctx); err != nil {
		return reconcile.Result{}, err
	} else if missing {
		st := prev
		st.ObservedGeneration, st.Phase = r.Generation, resources.TemplatePhase(resources.TemplatePhaseInput{PrereqMissing: true})
		if err := c.publish(ctx, t, r.Generation, &prev, st); err != nil {
			return reconcile.Result{}, err
		}
		return reconcile.Result{RequeueAfter: resources.ResyncTemplateNotReady}, nil
	}
	if t.recipe, err = guest.RecipeFor(&spec); err != nil {
		return reconcile.Result{}, err // refused at acceptance; not reached
	}
	if err := c.prepare(ctx, t); err != nil {
		switch reconcile.ClassOf(err) {
		case reconcile.ClassInProgress:
			return reconcile.Result{RequeueAfter: 5 * time.Second}, nil
		case reconcile.ClassPaused, reconcile.ClassBlocked:
			// Paused, or mutations halted (04 §4.2): look again later.
			return reconcile.Result{RequeueAfter: resources.ResyncTemplateNotReady}, nil
		}
		return reconcile.Result{}, err
	}

	digests, err := resources.StepDigests(kind, r.SpecBytes)
	if err != nil {
		return reconcile.Result{}, err
	}
	runner := reconcile.StepRunner{E: a.Engine, Kind: kind, Name: name, Generation: r.Generation, Budget: c.Budget,
		Prev: prev.Conditions}
	out, err := runner.Run(ctx, c.steps(t, digests))
	if err != nil {
		return reconcile.Result{}, err
	}
	if out.Failed {
		if err := a.DB.Tx(ctx, func(tx *sqlite.Tx) error { return tx.SetMeta(metaFailed(name), "1") }); err != nil {
			return reconcile.Result{}, err
		}
	}
	st := resources.TemplateStatus{}
	st.ObservedGeneration = r.Generation
	st.Conditions = out.Conditions
	st.Phase = resources.TemplatePhase(resources.TemplatePhaseInput{Failed: out.Failed, Conditions: out.Conditions})
	if st.Phase == resources.TemplateReady {
		if st.Manifest, err = c.loadManifest(ctx, name); err != nil {
			return reconcile.Result{}, err
		}
	}
	if err := c.publish(ctx, t, r.Generation, &prev, st); err != nil {
		return reconcile.Result{}, err
	}
	switch {
	case out.Progress:
		return reconcile.Result{Requeue: true}, nil
	case out.RequeueAfter > 0:
		return reconcile.Result{RequeueAfter: out.RequeueAfter}, nil
	case out.AllDone:
		return reconcile.Result{}, nil // 02 §9: no resync once Ready
	case out.Failed:
		return reconcile.Result{}, nil // waits for Retry
	case out.Blocked != nil:
		return reconcile.Result{RequeueAfter: resources.ResyncTemplateNotReady}, nil
	}
	return reconcile.Result{RequeueAfter: 5 * time.Second}, nil
}

// publish writes the status for the evaluated generation and emits the
// Ready and Failed events on transitions.
func (c *Controller) publish(ctx context.Context, t *tpl, gen int64, prev *resources.TemplateStatus, st resources.TemplateStatus) error {
	refs, err := c.referencedBy(ctx, t.name)
	if err != nil {
		return err
	}
	st.ReferencedBy = refs
	return c.A.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		cur, err := tx.GetResource(kind, t.name)
		if err != nil || cur.Generation != gen {
			return err // 01 §4.2: publish only for the generation evaluated
		}
		if _, err := reconcile.Publish(tx, kind, t.name, gen, st.Phase, st); err != nil {
			return err
		}
		if st.Phase == prev.Phase {
			return nil
		}
		switch st.Phase {
		case resources.TemplateReady:
			return reconcile.AppendEvent(tx, resources.EvTemplateReady, kind, t.name, "template "+t.name+" is ready", map[string]any{"vmid": t.spec.VMID})
		case resources.TemplateFailed:
			return reconcile.AppendEvent(tx, resources.EvTemplateFailed, kind, t.name, "template "+t.name+" failed to build", map[string]any{"vmid": t.spec.VMID})
		}
		return nil
	})
}

// referencedBy counts Present tenants that use the template.
func (c *Controller) referencedBy(ctx context.Context, name string) (int, error) {
	n := 0
	err := c.A.DB.View(ctx, func(tx *sqlite.Tx) error {
		l, err := tx.ListResources(resources.KindTenant)
		if err != nil {
			return err
		}
		for _, r := range l {
			var s resources.TenantSpec
			if err := json.Unmarshal(r.SpecBytes, &s); err != nil {
				return err
			}
			if s.State == resources.StatePresent && (s.Templates.Gateway == name || s.Templates.Work == name) {
				n++
			}
		}
		return nil
	})
	return n, err
}

// prereqMissing reports whether the host is not yet ready for templates
// (01 §5.4: SDNReady, LocalStorageReady, PoolsReady).
func (c *Controller) prereqMissing(ctx context.Context) (bool, error) {
	st, err := c.A.DB.GetStatus(ctx, resources.KindHostConfig, c.A.Identity().Node)
	if errors.Is(err, sqlite.ErrNotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	var hs resources.HostConfigStatus
	if err := json.Unmarshal(st.Body, &hs); err != nil {
		return true, nil
	}
	need := map[string]bool{resources.CondSDNReady: false, resources.CondLocalStorageReady: false, resources.CondPoolsReady: false}
	for _, cd := range hs.Conditions {
		if _, ok := need[cd.Type]; ok && cd.IsTrue() {
			need[cd.Type] = true
		}
	}
	for _, ok := range need {
		if !ok {
			return true, nil
		}
	}
	return false, nil
}

func (c *Controller) loadManifest(ctx context.Context, name string) (*resources.TemplateManifest, error) {
	var raw string
	if err := c.A.DB.View(ctx, func(tx *sqlite.Tx) error {
		var err error
		raw, err = tx.Meta(metaManifest(name))
		return err
	}); err != nil {
		return nil, err
	}
	if raw == "" {
		return nil, nil
	}
	return DecodeManifest(raw)
}

// DecodeManifest reads a stored manifest. The agent before the rename to
// claudam stored the two program versions under ccgwVersion and
// ccapVersion (02 §3.1, 08 rule 3.5); they are read into the new keys.
func DecodeManifest(raw string) (*resources.TemplateManifest, error) {
	var m struct {
		resources.TemplateManifest
		LegacyGW string `json:"ccgwVersion"`
		LegacyAP string `json:"ccapVersion"`
	}
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return nil, err
	}
	if m.GWVersion == "" {
		m.GWVersion = m.LegacyGW
	}
	if m.APVersion == "" {
		m.APVersion = m.LegacyAP
	}
	return &m.TemplateManifest, nil
}

func (c *Controller) flag(m map[string]bool, name string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return m[name]
}

func (c *Controller) setFlag(m map[string]bool, name string, v bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if v {
		m[name] = true
	} else {
		delete(m, name)
	}
}

// ---------- crash recovery ----------

func (c *Controller) resolveIntent(ctx context.Context, in sqlite.Intent) (reconcile.Resolution, error) {
	pc := c.A.PVE
	switch in.Op {
	case opCreate:
		vmid, _ := strconv.Atoi(in.ObjectID)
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
	case opDownload, opISO:
		storage, _, _ := strings.Cut(in.ObjectID, ":")
		ok, err := c.volumeExists(ctx, storage, in.ObjectID)
		if err != nil {
			return reconcile.KeepPending, err
		}
		if ok {
			return reconcile.Commit, nil
		}
		typ := "download"
		if in.Op == opISO {
			typ = "imgcopy"
		}
		running, err := pc.Tasks(ctx, "", "active", typ, 0)
		if err != nil {
			return reconcile.KeepPending, err
		}
		if len(running) > 0 {
			return reconcile.KeepPending, nil
		}
		return reconcile.Abort, nil
	}
	return reconcile.Abort, nil
}

// anyAtBudget reports whether a step of the template is still Failed.
func (c *Controller) anyAtBudget(ctx context.Context, name string) (bool, error) {
	budget := c.Budget
	if budget <= 0 {
		budget = resources.RetryBudgetDefault
	}
	found := false
	err := c.A.DB.View(ctx, func(tx *sqlite.Tx) error {
		steps, err := tx.ListSteps(kind, name)
		for _, s := range steps {
			found = found || s.FailStreak >= budget
		}
		return err
	})
	return found, err
}

var buildSteps = []string{resources.CondBuildVMCreated, resources.CondInstalled, resources.CondSealed}

// TODO(owner): a crash leftover is reset keeping the downloaded image
// (04 §8.6); only Retry downloads again (TODO-owner.md M4).
//
// prepare runs before the steps. After Retry it removes everything the
// failed build left (04 §8.6); a build VM this process did not create is
// a crash leftover and is removed, keeping the downloaded image; a vanished
// VM or image undoes the steps that relied on it.
func (c *Controller) prepare(ctx context.Context, t *tpl) error {
	var failed string
	if err := c.A.DB.View(ctx, func(tx *sqlite.Tx) error {
		var err error
		failed, err = tx.Meta(metaFailed(t.name))
		return err
	}); err != nil {
		return err
	}
	if failed != "" {
		still, err := c.anyAtBudget(ctx, t.name)
		if err != nil || still {
			return err // stays Failed; leftovers are kept for inspection
		}
		// Retry cleared the counters: start over from scratch.
		if err := c.reset(ctx, t, true); err != nil {
			return err
		}
		return c.A.DB.Tx(ctx, func(tx *sqlite.Tx) error { return tx.SetMeta(metaFailed(t.name), "") })
	}
	cfg, exists, err := c.A.PVE.VMConfig(ctx, t.spec.VMID)
	if err != nil {
		return err
	}
	if exists {
		if !t.mine(cfg["description"]) {
			return nil // someone else's: BuildVMCreated reports the conflict
		}
		if b, err := c.A.PVE.Busy(ctx, t.spec.VMID, cfg); err != nil {
			return err
		} else if b != nil {
			return pve.BusyError(b)
		}
		if cfg["template"] == "1" || c.flag(c.built, t.name) {
			return nil
		}
		return c.reset(ctx, t, false)
	}
	c.setFlag(c.built, t.name, false)
	c.setFlag(c.installed, t.name, false)
	if err := c.A.Engine.Invalidate(ctx, kind, t.name, buildSteps...); err != nil {
		return err
	}
	img, err := c.volumeExists(ctx, t.spec.Storage, t.imgVol)
	if err != nil || img {
		return err
	}
	return c.A.Engine.Invalidate(ctx, kind, t.name, resources.CondImageDownloaded)
}

// reset removes the build VM (never a finished template) and the ISO, and
// with full also the downloaded image; the steps start over.
func (c *Controller) reset(ctx context.Context, t *tpl, full bool) error {
	a := c.A
	vmid := t.spec.VMID
	cfg, exists, err := a.PVE.VMConfig(ctx, vmid)
	if err != nil {
		return err
	}
	if exists && t.mine(cfg["description"]) && cfg["template"] != "1" {
		if busy, err := a.PVE.InProgress(ctx, vmid, cfg); err != nil {
			return err
		} else if busy {
			return reconcile.InProgress("VM %d is busy", vmid)
		}
		if err := c.destroyVM(ctx, t, opReset); err != nil {
			return err
		}
	}
	vols := []string{t.isoVol}
	if full {
		vols = append(vols, t.imgVol)
	}
	for _, v := range vols {
		if err := c.deleteVolume(ctx, t, opReset, v); err != nil {
			return err
		}
	}
	c.setFlag(c.built, t.name, false)
	c.setFlag(c.installed, t.name, false)
	steps := buildSteps
	if full {
		steps = append([]string{resources.CondImageDownloaded}, buildSteps...)
	}
	if err := a.DB.Tx(ctx, func(tx *sqlite.Tx) error { return tx.SetMeta(metaManifest(t.name), "") }); err != nil {
		return err
	}
	a.Log().Info("template build reset", "template", t.name, "full", full)
	return a.Engine.Invalidate(ctx, kind, t.name, steps...)
}

// destroyVM stops and destroys our VM (04 §4.6 order).
func (c *Controller) destroyVM(ctx context.Context, t *tpl, op string) error {
	a := c.A
	vmid := t.spec.VMID
	st, err := a.PVE.VMStatus(ctx, vmid)
	if err != nil {
		return err
	}
	id := strconv.Itoa(vmid)
	if st.Status == "running" {
		if err := a.Engine.Do(ctx, reconcile.Op{Name: op, Owner: t.owner, ObjectType: "vm", ObjectID: id, NoIntent: true,
			Send: func(ctx context.Context) (string, error) { return a.PVE.Stop(ctx, vmid) }}); err != nil {
			return err
		}
	}
	return a.Engine.Do(ctx, reconcile.Op{Name: op, Owner: t.owner, ObjectType: "vm", ObjectID: id, NoIntent: true,
		Send: func(ctx context.Context) (string, error) { return a.PVE.Destroy(ctx, vmid) }})
}

func (c *Controller) volumeExists(ctx context.Context, storage, volid string) (bool, error) {
	vols, err := c.A.PVE.StorageContent(ctx, storage, 0, "")
	if err != nil {
		return false, err
	}
	for _, v := range vols {
		if v.VolID == volid {
			return true, nil
		}
	}
	return false, nil
}

func (c *Controller) deleteVolume(ctx context.Context, t *tpl, op, volid string) error {
	ok, err := c.volumeExists(ctx, t.spec.Storage, volid)
	if err != nil || !ok {
		return err
	}
	return c.A.Engine.Do(ctx, reconcile.Op{Name: op, Owner: t.owner, ObjectType: "volume", ObjectID: volid, NoIntent: true,
		Send: func(ctx context.Context) (string, error) { return c.A.PVE.DeleteVolume(ctx, t.spec.Storage, volid) }})
}

// ---------- retire ----------

func (c *Controller) retire(ctx context.Context, t *tpl, gen int64, prev *resources.TemplateStatus) (reconcile.Result, error) {
	a := c.A
	cfg, exists, err := a.PVE.VMConfig(ctx, t.spec.VMID)
	if err != nil {
		return reconcile.Result{}, err
	}
	if exists && t.mine(cfg["description"]) {
		if busy, err := a.PVE.InProgress(ctx, t.spec.VMID, cfg); err != nil {
			return reconcile.Result{}, err
		} else if busy {
			return reconcile.Result{RequeueAfter: 5 * time.Second}, nil
		}
		if err := c.destroyVM(ctx, t, opRetire); err != nil {
			return reconcile.Result{}, err
		}
	}
	for _, v := range []string{t.isoVol, t.imgVol} {
		if err := c.deleteVolume(ctx, t, opRetire, v); err != nil {
			return reconcile.Result{}, err
		}
	}
	c.setFlag(c.built, t.name, false)
	c.setFlag(c.installed, t.name, false)
	if err := a.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		if err := tx.SetMeta(metaManifest(t.name), ""); err != nil {
			return err
		}
		return tx.SetMeta(metaFailed(t.name), "")
	}); err != nil {
		return reconcile.Result{}, err
	}
	st := resources.TemplateStatus{CommonStatus: prev.CommonStatus}
	st.ObservedGeneration = gen
	st.Phase = resources.TemplatePhase(resources.TemplatePhaseInput{Retired: true})
	return reconcile.Result{}, c.publish(ctx, t, gen, prev, st)
}

// ---------- steps ----------

func (c *Controller) steps(t *tpl, d map[string]string) []reconcile.Step {
	return []reconcile.Step{
		{Type: resources.CondImageDownloaded, InputsDigest: d[resources.CondImageDownloaded],
			Check: func(ctx context.Context) (bool, error) { return c.checkImage(ctx, t) },
			Apply: func(ctx context.Context) error { return c.applyImage(ctx, t) }},
		{Type: resources.CondBuildVMCreated, InputsDigest: d[resources.CondBuildVMCreated],
			Check: func(ctx context.Context) (bool, error) { return c.checkBuildVM(ctx, t) },
			Apply: func(ctx context.Context) error { return c.applyBuildVM(ctx, t) }},
		{Type: resources.CondInstalled, InputsDigest: d[resources.CondInstalled],
			Check: func(ctx context.Context) (bool, error) { return c.checkInstalled(ctx, t) },
			Apply: func(ctx context.Context) error { return c.applyInstalled(ctx, t) }},
		{Type: resources.CondSealed, InputsDigest: d[resources.CondSealed],
			Check: func(ctx context.Context) (bool, error) { return c.checkSealed(ctx, t) },
			Apply: func(ctx context.Context) error { return c.applySealed(ctx, t) }},
	}
}

// ownVM reads the VM: exists, ours, config. A VM with another marker is
// an ownership conflict (never touched).
func (c *Controller) ownVM(ctx context.Context, t *tpl) (map[string]string, bool, error) {
	cfg, exists, err := c.A.PVE.VMConfig(ctx, t.spec.VMID)
	if err != nil || !exists {
		return nil, false, err
	}
	if !t.mine(cfg["description"]) {
		e := reconcile.Blocked(resources.BlockedOwnershipConflict, "VM %d is not owned by template %s", t.spec.VMID, t.name)
		e.Details = map[string]any{"vmid": t.spec.VMID}
		return nil, false, e
	}
	return cfg, true, nil
}

func isTemplate(cfg map[string]string) bool { return cfg["template"] == "1" }

// ImageDownloaded.

func (c *Controller) checkImage(ctx context.Context, t *tpl) (bool, error) {
	cfg, ok, err := c.ownVM(ctx, t)
	if err == nil && ok && isTemplate(cfg) {
		return true, nil // sealed: the image was deleted on purpose
	}
	return c.volumeExists(ctx, t.spec.Storage, t.imgVol)
}

func (c *Controller) applyImage(ctx context.Context, t *tpl) error {
	if err := retired(t); err != nil {
		return err
	}
	algo, sum, _ := strings.Cut(t.spec.Image.Checksum, ":")
	err := c.A.Engine.Do(ctx, reconcile.Op{Name: opDownload, Owner: t.owner, ObjectType: "volume", ObjectID: t.imgVol,
		Send: func(ctx context.Context) (string, error) {
			return c.A.PVE.DownloadURL(ctx, t.spec.Storage, pve.Params{"url": t.spec.Image.URL, "content": "import",
				"filename": t.spec.Image.Filename, "checksum": sum, "checksum-algorithm": algo})
		}})
	switch {
	case err == nil:
		return nil
	case strings.Contains(err.Error(), "checksum mismatch"):
		// 04 §8.6: a wrong checksum does not get better by retrying.
		return reconcile.Final("ChecksumMismatch", "image checksum does not match %s", t.spec.Image.Checksum)
	case errors.Is(err, reconcile.ErrTaskFailed):
		return reconcile.Wrap(reconcile.ClassTransient, "DownloadFailed", err)
	}
	return err
}

// BuildVMCreated.

func (c *Controller) checkBuildVM(ctx context.Context, t *tpl) (bool, error) {
	cfg, ok, err := c.ownVM(ctx, t)
	if err != nil || !ok {
		return false, err
	}
	if isTemplate(cfg) {
		return true, nil
	}
	if cfg["lock"] != "" {
		return false, reconcile.InProgress("VM %d is locked (%s)", t.spec.VMID, cfg["lock"])
	}
	if !c.flag(c.built, t.name) {
		return false, nil
	}
	st, err := c.A.PVE.VMStatus(ctx, t.spec.VMID)
	if err != nil || st.Status != "running" {
		return false, err
	}
	return c.A.PVE.GuestPing(ctx, t.spec.VMID) == nil, nil
}

func (c *Controller) applyBuildVM(ctx context.Context, t *tpl) error {
	// The image may already be there (another template downloaded the same
	// file), so ImageDownloaded alone does not stop a retired recipe.
	if err := retired(t); err != nil {
		return err
	}
	a := c.A
	vmid := t.spec.VMID
	cfg, exists, err := c.ownVM(ctx, t)
	if err != nil {
		return err
	}
	if exists && !c.flag(c.built, t.name) {
		return c.reset(ctx, t, false)
	}
	if !exists {
		if err := c.deleteVolume(ctx, t, opReset, t.isoVol); err != nil { // stale ISO
			return err
		}
		iso, err := c.buildISO(t)
		if err != nil {
			return err
		}
		if err := a.Engine.Do(ctx, reconcile.Op{Name: opISO, Owner: t.owner, ObjectType: "volume", ObjectID: t.isoVol,
			Send: func(ctx context.Context) (string, error) {
				return a.PVE.Upload(ctx, t.spec.Storage, "iso", guest.ISOName(t.names, vmid), iso)
			}}); err != nil {
			return err
		}
		if err := a.Engine.Do(ctx, reconcile.Op{Name: opCreate, Owner: t.owner, ObjectType: "vm", ObjectID: strconv.Itoa(vmid),
			Send: func(ctx context.Context) (string, error) { return a.PVE.CreateVM(ctx, c.createParams(t)) }}); err != nil {
			if errors.Is(err, reconcile.ErrTaskFailed) {
				return reconcile.Wrap(reconcile.ClassTransient, "ImportFailed", err)
			}
			return err
		}
		c.setFlag(c.built, t.name, true)
		if cfg, _, err = c.ownVM(ctx, t); err != nil {
			return err
		}
	}
	if want := t.recipe.ResizeGiB; want > 0 && diskBytes(cfg["scsi0"]) < int64(want)<<30 {
		if err := a.Engine.Do(ctx, reconcile.Op{Name: opResize, Owner: t.owner, ObjectType: "vm", ObjectID: strconv.Itoa(vmid), NoIntent: true,
			Send: func(ctx context.Context) (string, error) {
				return a.PVE.Resize(ctx, vmid, "scsi0", strconv.Itoa(want)+"G")
			}}); err != nil {
			return err
		}
	}
	st, err := a.PVE.VMStatus(ctx, vmid)
	if err != nil {
		return err
	}
	if st.Status != "running" {
		if err := a.Engine.Do(ctx, reconcile.Op{Name: opStart, Owner: t.owner, ObjectType: "vm", ObjectID: strconv.Itoa(vmid), NoIntent: true,
			Send: func(ctx context.Context) (string, error) { return a.PVE.Start(ctx, vmid) }}); err != nil {
			return err
		}
	}
	// Waiting for the Guest Agent does not hold the mutation queue (04 §4.1).
	return c.G.WaitReady(ctx, vmid, c.GuestWait)
}

// createParams is the build VM of 04 §4.4 and §5.3.
func (c *Controller) createParams(t *tpl) pve.Params {
	s := t.spec
	p := pve.Params{
		"vmid": s.VMID, "name": t.names.TemplateVMName(t.name), "description": t.marker,
		"pool": t.names.PoolTemplate(), "tags": t.names.PoolTemplate(),
		"cores": s.Sizes.Cores, "memory": s.Sizes.MemoryMiB, "balloon": 0,
		"agent": "enabled=1", "allow-ksm": 0, "scsihw": "virtio-scsi-single", "serial0": "socket", "ostype": "l26",
		"scsi0": s.Storage + ":0,import-from=" + t.imgVol + ",discard=on,ssd=1,iothread=1",
		"boot":  "order=scsi0",
		"ide2":  t.isoVol + ",media=cdrom",
		"net0":  "virtio=" + guest.BuildMAC(s.VMID) + ",bridge=gwout",
	}
	if s.Role == resources.RoleGateway || s.Role == resources.RoleAccess {
		p["tablet"] = 0
	}
	return p
}

func (c *Controller) buildISO(t *tpl) ([]byte, error) {
	var bin []byte
	var err error
	switch t.spec.Role {
	case resources.RoleGateway:
		bin, err = c.GWBin()
	case resources.RoleAccess:
		bin, err = c.APBin()
	}
	if err != nil {
		return nil, err
	}
	files, err := guest.BuildISOFiles(t.spec.Role, t.spec.VMID, t.spec.BuildAddress, core.GwoutGateway(c.A.Identity().HostNumber), bin)
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(c.WorkDir, "claudam-tpl-iso-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	return guest.BuildISO(dir, files)
}

// diskBytes reads size=… of a disk config value.
func diskBytes(v string) int64 {
	for _, p := range strings.Split(v, ",") {
		s, ok := strings.CutPrefix(p, "size=")
		if !ok || s == "" {
			continue
		}
		mult := int64(1)
		switch s[len(s)-1] {
		case 'K':
			mult = 1 << 10
		case 'M':
			mult = 1 << 20
		case 'G':
			mult = 1 << 30
		case 'T':
			mult = 1 << 40
		}
		if mult != 1 {
			s = s[:len(s)-1]
		}
		n, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return 0
		}
		return int64(n * float64(mult))
	}
	return 0
}

// retired refuses to build a template of a retired recipe: one already
// built stays in use, none is built again (02 §7.3, 08 rule 3.5).
func retired(t *tpl) error {
	if !t.recipe.Retired {
		return nil
	}
	return reconcile.Final(resources.ReasonRecipeRetired, "recipe version %d of role %s is retired and not built again; declare a template with the current recipe",
		t.recipe.Version, t.spec.Role)
}

// Installed.

func (c *Controller) checkInstalled(ctx context.Context, t *tpl) (bool, error) {
	cfg, ok, err := c.ownVM(ctx, t)
	if err != nil || !ok {
		return false, err
	}
	return isTemplate(cfg) || c.flag(c.installed, t.name), nil
}

func (c *Controller) applyInstalled(ctx context.Context, t *tpl) error {
	if err := retired(t); err != nil {
		return err
	}
	if !c.flag(c.built, t.name) {
		if err := c.reset(ctx, t, false); err != nil {
			return err
		}
		return reconcile.InProgress("build VM of %s was reset", t.name)
	}
	for i, cmd := range t.recipe.Install {
		if err := c.run(ctx, t, opInstall+strconv.Itoa(i+1), cmd); err != nil {
			return err
		}
	}
	// Listing packages reads only; it does not take the mutation queue.
	res, err := c.G.Run(ctx, guestexec.Call{VMID: t.spec.VMID, Kind: resources.GuestCallTemplateInstall, Argv: guest.Argv, Stdin: []byte(t.recipe.Packages.Script)})
	if err != nil {
		return err
	}
	if res.ExitCode != 0 || res.Truncated {
		return reconcile.Transient("InstallFailed", "listing packages exited %d", res.ExitCode)
	}
	inv := guest.ParseInventory(string(res.Stdout), t.recipe.PackageNames)
	m := resources.TemplateManifest{ImageChecksum: t.spec.Image.Checksum, RecipeVersion: t.recipe.Version, Packages: inv.Packages}
	if m.Packages == nil {
		m.Packages = []string{}
	}
	if t.spec.Role == resources.RoleGateway {
		if inv.SingBox == "" || inv.GW == "" {
			return reconcile.Transient("SelfTestFailed", "sing-box or claudam-gw version missing from the package list")
		}
		m.SingBox = &resources.VersionedSum{Version: inv.SingBox, Checksum: t.spec.Recipe.SingBox.Checksum}
		m.GWVersion = inv.GW
	}
	if t.spec.Role == resources.RoleAccess {
		if inv.AP == "" {
			return reconcile.Transient("SelfTestFailed", "claudam-ap version missing from the package list")
		}
		m.APVersion = inv.AP
	}
	b, _ := json.Marshal(m)
	if err := c.A.DB.Tx(ctx, func(tx *sqlite.Tx) error { return tx.SetMeta(metaManifest(t.name), string(b)) }); err != nil {
		return err
	}
	c.setFlag(c.installed, t.name, true)
	return nil
}

// run executes one recipe command through the mutation queue and maps
// its exit code (04 §8.6).
func (c *Controller) run(ctx context.Context, t *tpl, op string, cmd guest.Command) error {
	var res guestexec.Result
	err := c.A.Engine.Do(ctx, reconcile.Op{Name: op, Owner: t.owner, ObjectType: "vm", ObjectID: strconv.Itoa(t.spec.VMID), NoIntent: true,
		Send: func(ctx context.Context) (string, error) {
			var err error
			res, err = c.G.Run(ctx, guestexec.Call{VMID: t.spec.VMID, Kind: resources.GuestCallTemplateInstall, Argv: guest.Argv, Stdin: []byte(cmd.Script)})
			return "", err
		}})
	if reconcile.ReasonOf(err) == "GuestTimeout" {
		return reconcile.Transient("GuestAgentTimeout", "%s: %v", cmd.Name, err)
	}
	if err != nil {
		return err
	}
	out := firstLine(string(res.Stdout) + "\n" + res.Stderr)
	switch res.ExitCode {
	case 0:
		return nil
	case guest.ExitArtifactChecksum:
		return reconcile.Final("ArtifactChecksumMismatch", "%s: sing-box checksum does not match", cmd.Name)
	case guest.ExitSelfTest:
		return reconcile.Transient("SelfTestFailed", "%s: %s", cmd.Name, out)
	}
	return reconcile.Transient("InstallFailed", "%s exited %d: %s", cmd.Name, res.ExitCode, out)
}

func firstLine(s string) string {
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			if len(l) > 200 {
				l = l[:200]
			}
			return l
		}
	}
	return ""
}

// Sealed.

func (c *Controller) checkSealed(ctx context.Context, t *tpl) (bool, error) {
	cfg, ok, err := c.ownVM(ctx, t)
	if err != nil || !ok || !isTemplate(cfg) {
		return false, err
	}
	if cfg["net0"] != "" {
		return false, nil
	}
	if t.recipe.CloudInitDisk != strings.Contains(cfg["ide2"], "cloudinit") {
		return false, nil
	}
	for _, v := range []string{t.isoVol, t.imgVol} {
		if ok, err := c.volumeExists(ctx, t.spec.Storage, v); err != nil || ok {
			return false, err
		}
	}
	return true, nil
}

func (c *Controller) applySealed(ctx context.Context, t *tpl) error {
	a := c.A
	vmid := t.spec.VMID
	id := strconv.Itoa(vmid)
	cfg, ok, err := c.ownVM(ctx, t)
	if err != nil {
		return err
	}
	if !ok {
		return reconcile.InProgress("build VM of %s is gone", t.name)
	}
	if !isTemplate(cfg) {
		if !c.flag(c.built, t.name) || !c.flag(c.installed, t.name) {
			if err := c.reset(ctx, t, false); err != nil {
				return err
			}
			return reconcile.InProgress("build VM of %s was reset", t.name)
		}
		st, err := a.PVE.VMStatus(ctx, vmid)
		if err != nil {
			return err
		}
		if st.Status == "running" {
			for _, cmd := range t.recipe.Seal {
				if err := c.run(ctx, t, opSealClean, cmd); err != nil {
					return err
				}
			}
			if err := a.Engine.Do(ctx, reconcile.Op{Name: opShutdown, Owner: t.owner, ObjectType: "vm", ObjectID: id, NoIntent: true,
				Send: func(ctx context.Context) (string, error) { return a.PVE.Shutdown(ctx, vmid, c.ShutdownTimeout) }}); err != nil {
				return err
			}
		}
		if cfg["ide2"] != "" && !strings.Contains(cfg["ide2"], "cloudinit") || cfg["net0"] != "" {
			if err := a.Engine.Do(ctx, reconcile.Op{Name: opDetach, Owner: t.owner, ObjectType: "vm", ObjectID: id, NoIntent: true,
				Send: func(ctx context.Context) (string, error) {
					return "", a.PVE.SetConfig(ctx, vmid, pve.Params{"delete": "ide2,net0"})
				}}); err != nil {
				return err
			}
		}
		if t.recipe.CloudInitDisk {
			if err := a.Engine.Do(ctx, reconcile.Op{Name: opCloudInit, Owner: t.owner, ObjectType: "vm", ObjectID: id, NoIntent: true,
				Send: func(ctx context.Context) (string, error) {
					return "", a.PVE.SetConfig(ctx, vmid, pve.Params{"ide2": t.spec.Storage + ":cloudinit"})
				}}); err != nil {
				return err
			}
		}
		if err := a.Engine.Do(ctx, reconcile.Op{Name: opConvert, Owner: t.owner, ObjectType: "vm", ObjectID: id, NoIntent: true,
			Send: func(ctx context.Context) (string, error) { return a.PVE.ConvertTemplate(ctx, vmid) }}); err != nil {
			if errors.Is(err, reconcile.ErrTaskFailed) {
				return reconcile.Wrap(reconcile.ClassTransient, "ConvertFailed", err)
			}
			return err
		}
	}
	if err := c.deleteVolume(ctx, t, opDetach, t.isoVol); err != nil {
		return err
	}
	return c.deleteVolume(ctx, t, opSealDelete, t.imgVol)
}

// Describe is used in logs and tests.
func (t *tpl) String() string { return fmt.Sprintf("%s(vmid %d)", t.name, t.spec.VMID) }
