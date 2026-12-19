package probe

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"claudam/internal/agent/config"
	"claudam/internal/agent/executors/host"
	"claudam/internal/agent/executors/pve"
	"claudam/internal/agent/invariants"
	"claudam/internal/agent/sdntx"
	"claudam/internal/core"
	"claudam/internal/reconcile"
	"claudam/internal/store/sqlite"
)

// The trial-write mode (04 §10.3 last paragraph, §13 items 2, 8, 9, 10):
// one temporary VNet in a temporary zone through the normal SDN
// transaction, one minimal VM in the template VMID range on it, then both
// removed. It changes PVE and only runs when asked for (`--trial`). With
// --record the write responses are recorded like the read-only ones.

// Names of the temporary objects. The VNet name carries an upper-case
// letter on purpose (item 10).
const (
	TrialZone      = "cltrial"
	TrialVNet      = "clTrialA"
	TrialVNetLower = "cltriala"
	TrialVMName    = "claudam-probe-trial"
)

// TrialEnv is what the trial needs.
type TrialEnv struct {
	Paths config.Paths
	Y     *config.AgentYAML
	PVE   *pve.Client
	Run   host.Runner
	Clock reconcile.Clock
	Log   *slog.Logger
	// Poll overrides task polling (tests).
	Poll time.Duration
}

// TrialItem reports one 04 §13 item.
type TrialItem struct {
	Item    int    `json:"item"`
	Result  string `json:"result"` // Pass, Fail, Info
	Message string `json:"message,omitempty"`
	Value   any    `json:"value,omitempty"`
}

// TrialReport is the output of `claudam-agent probe --trial`.
type TrialReport struct {
	Node        string      `json:"node"`
	GeneratedAt string      `json:"generatedAt"`
	Completed   bool        `json:"completed"` // created and removed everything
	Items       []TrialItem `json:"items"`
	Leftovers   []string    `json:"leftovers,omitempty"`
	Error       string      `json:"error,omitempty"`
}

// TrialDB is the trial's own store (SDN lock token and intents), so an
// interrupted trial is cleaned up by running it again.
func TrialDB(p config.Paths) string {
	return filepath.Join(p.DataDir(), "probe-trial.db")
}

type trial struct {
	env TrialEnv
	ctx context.Context
	r   *TrialReport
	db  *sqlite.DB
	eng *reconcile.Engine
	sdn *sdntx.Manager
}

var trialOwner = reconcile.Owner{Kind: "Probe", Name: "trial"}

func (t *trial) item(n int, result, msg string, v any) {
	t.r.Items = append(t.r.Items, TrialItem{Item: n, Result: result, Message: msg, Value: v})
}

// The control plane starts it over SSH (03 §4.3 probe-trial).
// Trial runs the trial writes and always tries to remove what it created.
func Trial(ctx context.Context, env TrialEnv) *TrialReport {
	if env.Clock == nil {
		env.Clock = reconcile.NewRealClock()
	}
	if env.Log == nil {
		env.Log = slog.Default()
	}
	r := &TrialReport{Node: env.Y.Node, GeneratedAt: env.Clock.Now().UTC().Format(time.RFC3339)}
	if err := runTrial(ctx, env, r); err != nil {
		r.Error = err.Error()
	}
	return r
}

func runTrial(ctx context.Context, env TrialEnv, r *TrialReport) error {
	db, err := sqlite.Open(TrialDB(env.Paths), sqlite.Options{Now: env.Clock.Now})
	if err != nil {
		return fmt.Errorf("trial store: %w", err)
	}
	defer db.Close()
	poll := env.Poll
	if poll <= 0 {
		poll = time.Second
	}
	eng := &reconcile.Engine{DB: db, Clock: env.Clock, Tasks: env.PVE, TaskPoll: poll}
	y := env.Y
	sdn := &sdntx.Manager{Root: env.Paths.Root, Node: y.Node, PVE: env.PVE, Run: env.Run, DB: db, Engine: eng, Clock: env.Clock,
		Log: env.Log, Poll: poll,
		Identity: invariants.Identity{Node: y.Node, HostNumber: y.HostNumber, PublicAddress: y.PublicAddress, WANBridge: y.WANBridge}}
	t := &trial{env: env, ctx: ctx, r: r, db: db, eng: eng, sdn: sdn}

	// A previous interrupted run: roll back its SDN transaction and remove
	// its objects first.
	if err := sdn.Recover(ctx); err != nil {
		return fmt.Errorf("recovering an earlier trial: %w", err)
	}
	if err := t.cleanup(); err != nil {
		return fmt.Errorf("removing an earlier trial's objects: %w", err)
	}

	vnet, err := t.createSDN()
	if err != nil {
		t.r.Leftovers = t.leftovers()
		return err
	}
	verr := t.vm(vnet)
	cerr := t.cleanup()
	t.r.Leftovers = t.leftovers()
	if err := errors.Join(verr, cerr); err != nil {
		return err
	}
	r.Completed = len(r.Leftovers) == 0
	return nil
}

func (t *trial) since() int64 { return t.env.Clock.Now().Add(-time.Minute).Unix() }

// createSDN creates the zone and the VNet (items 9 and 10).
func (t *trial) createSDN() (string, error) {
	start := t.since()
	try := func(name string) error {
		return t.sdn.Commit(t.ctx, sdntx.Change{Owner: trialOwner, VNets: []string{name}, Present: []string{name}, Writes: []sdntx.Write{
			{Method: http.MethodPost, Path: "zones", Params: pve.Params{"zone": TrialZone, "type": "simple"}},
			{Method: http.MethodPost, Path: "vnets", Params: pve.Params{"vnet": name, "zone": TrialZone}},
		}})
	}
	vnet := TrialVNet
	if err := try(vnet); err != nil {
		if reconcile.ClassOf(err) == reconcile.ClassBlocked {
			return "", err // pending network changes, someone else's SDN changes, uplink
		}
		t.item(10, "Fail", "a VNet name with an upper-case letter did not work: "+err.Error(), nil)
		vnet = TrialVNetLower
		if err := try(vnet); err != nil {
			return "", fmt.Errorf("creating the trial VNet: %w", err)
		}
	} else {
		t.item(10, "Pass", "VNet "+vnet+" created, applied and its bridge came up", nil)
	}
	tasks := map[string]int{}
	for _, typ := range []string{"reloadnetworkall", "srvreload"} {
		ts, err := t.env.PVE.Tasks(t.ctx, "", "", typ, start)
		if err == nil {
			tasks[typ] = len(ts)
		}
	}
	t.item(9, "Info", "dry-run diff format and reload tasks: see the recorded responses (--record)", map[string]any{"tasksSeen": tasks})
	return vnet, nil
}

// vm creates the minimal VM on the VNet with allow-ksm=0 and a VM firewall
// file, then destroys it (items 2 and 8).
func (t *trial) vm(vnet string) error {
	pc := t.env.PVE
	vmid, err := t.freeVMID()
	if err != nil {
		return err
	}
	id := strconv.Itoa(vmid)
	err = t.eng.Do(t.ctx, reconcile.Op{Name: "probe.trial.create", Owner: trialOwner, ObjectType: "vm", ObjectID: id,
		Send: func(ctx context.Context) (string, error) {
			return pc.CreateVM(ctx, pve.Params{"vmid": vmid, "name": TrialVMName, "memory": 64, "cores": 1, "allow-ksm": 0,
				"net0": "virtio,bridge=" + vnet + ",firewall=1"})
		}})
	if err != nil {
		t.item(2, "Fail", "creating a VM with allow-ksm=0: "+err.Error(), nil)
		return nil
	}
	t.item(2, "Pass", "allow-ksm=0 accepted with the token; import-from is exercised by the first template build (M4)", nil)
	fwFile := t.env.Paths.Abs("/etc/pve/firewall/" + id + ".fw")
	if err := pc.SetFirewallOptions(t.ctx, pc.N("/qemu/%d/firewall", vmid), pve.Params{"enable": 1}); err != nil {
		t.item(8, "Fail", "enabling the VM firewall: "+err.Error(), nil)
	}
	_, statErr := os.Stat(fwFile)
	before := statErr == nil
	if err := t.destroy(vmid); err != nil {
		return err
	}
	_, statErr = os.Stat(fwFile)
	after := statErr == nil
	t.item(8, "Info", "whether /etc/pve/firewall/<vmid>.fw survives the destroy", map[string]any{"vmid": vmid, "existedBefore": before, "existsAfter": after})
	return nil
}

func (t *trial) freeVMID() (int, error) {
	lo, hi := core.TemplateVMIDRange(t.env.Y.HostNumber)
	vms, err := t.env.PVE.ListVMs(t.ctx)
	if err != nil {
		return 0, err
	}
	used := map[int]bool{}
	for _, v := range vms {
		used[v.VMID] = true
	}
	for id := hi; id >= lo; id-- { // from the top: templates are built from the bottom
		if !used[id] {
			return id, nil
		}
	}
	return 0, errors.New("no free VMID in the template range")
}

func (t *trial) destroy(vmid int) error {
	return t.eng.Do(t.ctx, reconcile.Op{Name: "probe.trial.destroy", Owner: trialOwner, ObjectType: "vm", ObjectID: strconv.Itoa(vmid), NoIntent: true,
		Send: func(ctx context.Context) (string, error) { return t.env.PVE.Destroy(ctx, vmid) }})
}

// cleanup removes the trial VM (found by name in the template range) and
// the trial zone with its VNets.
func (t *trial) cleanup() error {
	pc := t.env.PVE
	lo, hi := core.TemplateVMIDRange(t.env.Y.HostNumber)
	vms, err := pc.ListVMs(t.ctx)
	if err != nil {
		return err
	}
	for _, v := range vms {
		if v.Name == TrialVMName && v.VMID >= lo && v.VMID <= hi {
			if err := t.destroy(v.VMID); err != nil {
				return err
			}
		}
	}
	var writes []sdntx.Write
	var gone []string
	vnets, err := pc.SDNObjects(t.ctx, "vnets", true)
	if err != nil {
		return err
	}
	for _, v := range vnets {
		if v["zone"] == TrialZone && v["state"] != "deleted" {
			writes = append(writes, sdntx.Write{Method: http.MethodDelete, Path: "vnets/" + v["vnet"]})
			gone = append(gone, v["vnet"])
		}
	}
	zones, err := pc.SDNObjects(t.ctx, "zones", true)
	if err != nil {
		return err
	}
	for _, z := range zones {
		if z["zone"] == TrialZone && z["state"] != "deleted" {
			writes = append(writes, sdntx.Write{Method: http.MethodDelete, Path: "zones/" + TrialZone})
		}
	}
	if len(writes) == 0 {
		return nil
	}
	return t.sdn.Commit(t.ctx, sdntx.Change{Owner: trialOwner, VNets: gone, Writes: writes, Absent: gone})
}

// leftovers lists trial objects still present.
func (t *trial) leftovers() []string {
	var out []string
	pc := t.env.PVE
	if vms, err := pc.ListVMs(t.ctx); err == nil {
		for _, v := range vms {
			if v.Name == TrialVMName {
				out = append(out, "vm/"+strconv.Itoa(v.VMID))
			}
		}
	}
	for _, kind := range []string{"zones", "vnets"} {
		objs, err := pc.SDNObjects(t.ctx, kind, true)
		if err != nil {
			continue
		}
		for _, o := range objs {
			if o["zone"] == TrialZone && o["state"] != "deleted" {
				id := o["zone"]
				if kind == "vnets" {
					id = o["vnet"]
				}
				out = append(out, kind+"/"+id)
			}
		}
	}
	return out
}
