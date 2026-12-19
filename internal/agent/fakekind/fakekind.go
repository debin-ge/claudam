//go:build fakeresource

// Package fakekind is the test-only fake resource of M1-10: a kind with
// three steps, each creating one object on the simulated PVE, used to test
// the reconcile framework, the protocol and crash recovery before real
// controllers exist. It is compiled only with the build tag fakeresource;
// the program installed on a host does not contain it.
package fakekind

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"time"

	"claudam/internal/agent"
	"claudam/internal/agent/executors/pve"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
)

// Kind is the fake kind name.
const Kind = "Fake"

// Step condition types.
const (
	StepA = "FakeA"
	StepB = "FakeB"
	StepC = "FakeC"
)

// Phases.
const (
	PhasePending      = "Pending"
	PhaseProvisioning = "Provisioning"
	PhaseReady        = "Ready"
	PhaseFailed       = "Failed"
	PhaseBlocked      = "Blocked"
	PhaseDeleting     = "Deleting"
	PhaseDeleted      = "Deleted"
)

// Spec is the fake spec: three VMIDs, one per step; label goes into the
// third VM's description.
type Spec struct {
	State string `json:"state"`
	VMIDs []int  `json:"vmids"`
	Label string `json:"label"`
}

// Status is the fake status.
type Status struct {
	resources.CommonStatus
}

var nameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,30}$`)

func init() {
	resources.RegisterKind(resources.ExtraKind{
		Name:   Kind,
		NameRe: nameRe.MatchString,
		Decode: func(b []byte) (any, error) {
			var s Spec
			if err := resources.DecodeStrict(b, &s); err != nil {
				return nil, err
			}
			if s.State != resources.StatePresent && s.State != resources.StateAbsent {
				return nil, resources.Errf(resources.CodeSchemaInvalidValue, "state must be Present or Absent").WithDetail("field", "state")
			}
			if len(s.VMIDs) != 3 {
				return nil, resources.Errf(resources.CodeSchemaInvalidValue, "vmids must hold 3 entries").WithDetail("field", "vmids")
			}
			for _, v := range s.VMIDs {
				if v < 100 || v > 999999 {
					return nil, resources.Errf(resources.CodeSchemaInvalidValue, "vmid out of range").WithDetail("field", "vmids")
				}
			}
			return &s, nil
		},
		Steps: []resources.StepInputs{
			{Step: StepA, Inputs: []string{"vmids"}},
			{Step: StepB, Inputs: []string{"vmids"}},
			{Step: StepC, Inputs: []string{"vmids", "label"}},
		},
		Mutability: []resources.FieldRule{
			{Path: "state", Mut: resources.StateNoReturn},
			{Path: "vmids", Mut: resources.Immutable},
			{Path: "label", Mut: resources.Mutable},
		},
		Conditions: []resources.CondDef{
			{Type: StepA, Class: resources.ClassStep, Reasons: []string{resources.BlockedOwnershipConflict}},
			{Type: StepB, Class: resources.ClassStep, Reasons: []string{resources.BlockedOwnershipConflict}},
			{Type: StepC, Class: resources.ClassStep, Reasons: []string{resources.BlockedOwnershipConflict}},
		},
	})
}

// Marker is the ownership marker written into each VM's description.
func Marker(name string, step int, label string) string {
	m := fmt.Sprintf("claudam:fake=%s;step=%d", name, step)
	if step == 2 && label != "" {
		m += ";label=" + label
	}
	return m
}

// Controller reconciles Fake resources.
type Controller struct {
	A *agent.Agent
	// Budget overrides the retry budget (tests).
	Budget int
}

// Register registers the controller with the agent.
func Register(a *agent.Agent) *Controller {
	c := &Controller{A: a}
	a.Register(c)
	return c
}

// Kind implements agent.Controller.
func (c *Controller) Kind() string { return Kind }

// Reconcile implements agent.Controller.
func (c *Controller) Reconcile(ctx context.Context, name string) (reconcile.Result, error) {
	a := c.A
	r, err := a.DB.GetResource(ctx, Kind, name)
	if errors.Is(err, sqlite.ErrNotFound) {
		return reconcile.Result{}, nil
	}
	if err != nil {
		return reconcile.Result{}, err
	}
	var spec Spec
	if err := json.Unmarshal(r.SpecBytes, &spec); err != nil {
		return reconcile.Result{}, err
	}
	owner := reconcile.Owner{Kind: Kind, Name: name}
	// Finish intents left by a crash before deciding anything.
	if err := a.Engine.ResolvePending(ctx, owner, func(in sqlite.Intent) (reconcile.Resolution, error) {
		vmid, _ := strconv.Atoi(in.ObjectID)
		cfg, exists, err := a.PVE.VMConfig(ctx, vmid)
		if err != nil {
			return reconcile.KeepPending, err
		}
		if in.Op == "fake.destroy" {
			if !exists {
				return reconcile.Commit, nil
			}
			if cfg["lock"] != "" {
				return reconcile.KeepPending, nil
			}
			return reconcile.Abort, nil
		}
		if !exists {
			busy, err := a.PVE.InProgress(ctx, vmid, nil)
			if err != nil || busy {
				return reconcile.KeepPending, err
			}
			return reconcile.Abort, nil
		}
		if cfg["lock"] != "" {
			return reconcile.KeepPending, nil
		}
		return reconcile.Commit, nil
	}); err != nil {
		if reconcile.ClassOf(err) == reconcile.ClassInProgress {
			return reconcile.Result{RequeueAfter: time.Second}, nil
		}
		return reconcile.Result{}, err
	}

	digests, err := resources.StepDigests(Kind, r.SpecBytes)
	if err != nil {
		return reconcile.Result{}, err
	}
	var prev Status
	if st, err := a.DB.GetStatus(ctx, Kind, name); err == nil {
		_ = json.Unmarshal(st.Body, &prev)
	}
	runner := reconcile.StepRunner{E: a.Engine, Kind: Kind, Name: name, Generation: r.Generation, Budget: c.Budget,
		Prev: prev.Conditions}

	var steps []reconcile.Step
	absent := spec.State == resources.StateAbsent
	for i, typ := range []string{StepA, StepB, StepC} {
		i, typ := i, typ
		vmid := spec.VMIDs[i]
		want := Marker(name, i, spec.Label)
		if absent {
			steps = append(steps, c.deleteStep(typ, digests[typ], name, vmid, i))
			continue
		}
		steps = append(steps, reconcile.Step{Type: typ, InputsDigest: digests[typ],
			Check: func(ctx context.Context) (bool, error) { return c.check(ctx, name, vmid, i, want) },
			Apply: func(ctx context.Context) error { return c.apply(ctx, owner, vmid, i, name, want) },
		})
	}
	out, err := runner.Run(ctx, steps)
	if err != nil {
		return reconcile.Result{}, err
	}
	phase := phaseOf(absent, out, prev.Phase)
	st := Status{CommonStatus: resources.CommonStatus{ObservedGeneration: r.Generation, Phase: phase, Conditions: out.Conditions}}
	if err := a.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		// Only publish for the generation we evaluated (01 §4.2).
		cur, err := tx.GetResource(Kind, name)
		if err != nil || cur.Generation != r.Generation {
			return err
		}
		_, err = reconcile.Publish(tx, Kind, name, r.Generation, phase, st)
		return err
	}); err != nil {
		return reconcile.Result{}, err
	}
	switch {
	case out.Progress:
		return reconcile.Result{Requeue: true}, nil
	case out.RequeueAfter > 0:
		return reconcile.Result{RequeueAfter: out.RequeueAfter}, nil
	case !out.AllDone && !out.Failed && out.Blocked == nil:
		return reconcile.Result{RequeueAfter: time.Second}, nil
	}
	return reconcile.Result{RequeueAfter: resources.ResyncTenant}, nil
}

func phaseOf(absent bool, out reconcile.Outcome, prev string) string {
	switch {
	case absent && out.AllDone:
		return PhaseDeleted
	case out.Blocked != nil:
		return PhaseBlocked
	case out.Failed:
		return PhaseFailed
	case absent:
		return PhaseDeleting
	case out.AllDone:
		return PhaseReady
	case prev == "" || prev == PhasePending:
		return PhaseProvisioning
	}
	return PhaseProvisioning
}

func (c *Controller) check(ctx context.Context, name string, vmid, step int, want string) (bool, error) {
	cfg, exists, err := c.A.PVE.VMConfig(ctx, vmid)
	if err != nil || !exists {
		return false, err
	}
	if cfg["lock"] != "" {
		return false, reconcile.InProgress("VM %d is locked (%s)", vmid, cfg["lock"])
	}
	if cfg["description"] == want {
		return true, nil
	}
	// Ours (another label) or someone else's?
	base := Marker(name, step, "")
	if len(cfg["description"]) >= len(base) && cfg["description"][:len(base)] == base {
		return false, nil
	}
	return false, reconcile.Blocked(resources.BlockedOwnershipConflict, "VM %d is not owned by %s", vmid, name)
}

func (c *Controller) apply(ctx context.Context, owner reconcile.Owner, vmid, step int, name, want string) error {
	a := c.A
	_, exists, err := a.PVE.VMConfig(ctx, vmid)
	if err != nil {
		return err
	}
	if exists {
		// Ours with an old label: update the description synchronously.
		return a.Engine.Do(ctx, reconcile.Op{Name: "fake.label", Owner: owner, ObjectType: "vm", ObjectID: strconv.Itoa(vmid), NoIntent: true,
			Send: func(ctx context.Context) (string, error) {
				return "", a.PVE.SetConfig(ctx, vmid, pve.Params{"description": want})
			}})
	}
	return a.Engine.Do(ctx, reconcile.Op{Name: "fake.create", Owner: owner, ObjectType: "vm", ObjectID: strconv.Itoa(vmid),
		Send: func(ctx context.Context) (string, error) {
			return a.PVE.CreateVM(ctx, pve.Params{"vmid": vmid, "name": fmt.Sprintf("fk-%s-%d", name, step), "description": want,
				"memory": 128, "cores": 1})
		}})
}

func (c *Controller) deleteStep(typ, digest, name string, vmid, step int) reconcile.Step {
	a := c.A
	owner := reconcile.Owner{Kind: Kind, Name: name}
	base := Marker(name, step, "")
	return reconcile.Step{Type: typ, InputsDigest: digest + ":absent",
		Check: func(ctx context.Context) (bool, error) {
			cfg, exists, err := a.PVE.VMConfig(ctx, vmid)
			if err != nil {
				return false, err
			}
			if !exists {
				return true, nil
			}
			if cfg["lock"] != "" {
				return false, reconcile.InProgress("VM %d is locked", vmid)
			}
			d := cfg["description"]
			if len(d) < len(base) || d[:len(base)] != base {
				// Not ours: never delete it; the step is satisfied for us.
				return true, nil
			}
			return false, nil
		},
		Apply: func(ctx context.Context) error {
			st, err := a.PVE.VMStatus(ctx, vmid)
			if err != nil {
				return err
			}
			if st.Status == "running" {
				if err := a.Engine.Do(ctx, reconcile.Op{Name: "fake.stop", Owner: owner, ObjectType: "vm", ObjectID: strconv.Itoa(vmid), NoIntent: true,
					Send: func(ctx context.Context) (string, error) { return a.PVE.Stop(ctx, vmid) }}); err != nil {
					return err
				}
			}
			return a.Engine.Do(ctx, reconcile.Op{Name: "fake.destroy", Owner: owner, ObjectType: "vm", ObjectID: strconv.Itoa(vmid),
				Send: func(ctx context.Context) (string, error) { return a.PVE.Destroy(ctx, vmid) }})
		},
	}
}
