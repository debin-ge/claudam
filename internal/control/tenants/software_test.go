package tenants_test

import (
	"strings"
	"testing"

	"claudam/internal/control/ctltest"
	"claudam/internal/control/scheduler"
	"claudam/internal/control/tenants"
	"claudam/internal/resources"
)

func list(names ...string) *[]string { return &names }

func names(sw []resources.SoftwareItem) string {
	var out []string
	for _, it := range sw {
		out = append(out, it.Name)
	}
	return strings.Join(out, ",")
}

func minRev(t *testing.T, e *ctltest.Env, id string) int {
	t.Helper()
	var rev int
	if err := e.DB.Pool.QueryRow(e.Ctx, `SELECT min_schema_revision FROM resources WHERE kind = 'Tenant' AND name = $1`, id).Scan(&rev); err != nil {
		t.Fatal(err)
	}
	return rev
}

func wantCode(t *testing.T, err error, code string) *resources.Error {
	t.Helper()
	re, ok := resources.AsError(err)
	if !ok || re.Code != code {
		t.Fatalf("want %s, got %v", code, err)
	}
	return re
}

// PATCH software (03 §4.6): replaces the list and copies the current
// content, the same list again included; an empty list takes the field
// out; an old agent refuses a non-empty list with 409 AgentTooOld.
func TestPatchSoftware(t *testing.T) {
	e := setup(t)
	id := ready(t, e)
	gen := e.Gen(id)

	g, err := e.Tenants.Apply(e.Ctx, id, tenants.Patch{Software: list("nodejs")})
	if err != nil || g != gen+1 || names(e.Spec(id).Work.Software) != "nodejs" || minRev(t, e, id) != resources.RevisionWorkSoftware {
		t.Fatalf("%v %d %+v", err, g, e.Spec(id).Work.Software)
	}
	if got := e.Tenant(id).Software; strings.Join(got, ",") != "nodejs" {
		t.Fatalf("names %v", got)
	}
	e.WantPhase(id, tenants.Updating, "")

	// The same list after the item changed picks up the new content.
	e.PutSoftware("nodejs", "echo new\n", "node --version")
	g2, err := e.Tenants.Apply(e.Ctx, id, tenants.Patch{Software: list("nodejs")})
	if sw := e.Spec(id).Work.Software; err != nil || g2 != g+1 || sw[0].Revision != 2 || sw[0].Script != "echo new\n" {
		t.Fatalf("%v %d %+v", err, g2, sw)
	}
	// And unchanged content leaves the declaration as it is.
	if g3, err := e.Tenants.Apply(e.Ctx, id, tenants.Patch{Software: list("nodejs")}); err != nil || g3 != g2 {
		t.Fatalf("same content %v %d", err, g3)
	}

	g4, err := e.Tenants.Apply(e.Ctx, id, tenants.Patch{Software: list()})
	if err != nil || g4 != g2+1 || e.Spec(id).Work.Software != nil || minRev(t, e, id) != resources.RevisionBase || len(e.Tenant(id).Software) != 0 {
		t.Fatalf("empty: %v %d", err, g4)
	}

	// Unknown names: 400 with details.unknown, nothing changed.
	re := wantCode(t, mustErr(e.Tenants.Apply(e.Ctx, id, tenants.Patch{Software: list("nodejs", "nope")})), resources.CodeSchemaInvalidValue)
	if strings.Join(re.Details["unknown"].([]string), ",") != "nope" || e.Gen(id) != g4 {
		t.Fatalf("unknown %v gen %d", re.Details, e.Gen(id))
	}
	// Without the item another one requires, or with it behind: the same.
	lacks(t, mustErr(e.Tenants.Apply(e.Ctx, id, tenants.Patch{Software: list("meridian")})), "meridian", "nodejs")
	lacks(t, mustErr(e.Tenants.Apply(e.Ctx, id, tenants.Patch{Software: list("meridian", "nodejs")})), "meridian", "nodejs")
	if e.Gen(id) != g4 || len(e.Tenant(id).Software) != 0 {
		t.Fatalf("a refused list was kept: %v gen %d", e.Tenant(id).Software, e.Gen(id))
	}

	// An old agent: 409 for a non-empty list, an empty one still goes.
	e.SetAgentRevision("metal-a", resources.RevisionAccessPoint)
	re = wantCode(t, mustErr(e.Tenants.Apply(e.Ctx, id, tenants.Patch{Software: list("nodejs")})), resources.CodeConflict)
	if re.Details["reason"] != tenants.ReasonAgentTooOld || e.Gen(id) != g4 || len(e.Tenant(id).Software) != 0 {
		t.Fatalf("old agent %v", re.Details)
	}
	if _, err := e.Tenants.Apply(e.Ctx, id, tenants.Patch{Software: list()}); err != nil {
		t.Fatalf("empty list on old agent: %v", err)
	}
}

func mustErr(_ int64, err error) error { return err }

// lacks checks the refusal of a list where item is without late in front of
// it (03 §4.10).
func lacks(t *testing.T, err error, item, late string) {
	t.Helper()
	re := wantCode(t, err, resources.CodeSchemaInvalidValue)
	if got, _ := re.Details["requires"].([]string); re.Details["field"] != "software" || re.Details["item"] != item || strings.Join(got, ",") != late {
		t.Fatalf("%v %v", err, re.Details)
	}
}

// A tenant not scheduled yet has no list to change: it gets all items when
// it is scheduled (03 §4.6).
func TestPatchSoftwareUnscheduled(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	r, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k-u", Count: 1})
	if err != nil || r.Unschedulable != 1 {
		t.Fatalf("%v %+v", err, r)
	}
	id := r.Tenants[0].ID
	wantCode(t, mustErr(e.Tenants.Apply(e.Ctx, id, tenants.Patch{Software: list("nodejs")})), resources.CodeConflict)
	if got := e.Tenant(id).Software; len(got) != 0 {
		t.Fatalf("names %v", got)
	}
}

// reset-work (03 §4.6, 08 rule 5.24) copies all items as they are now, in
// their order, whatever list the tenant had; items no tenant can have are
// 400 and the incarnation stays.
func TestResetWorkSoftware(t *testing.T) {
	e := setup(t)
	r, err := e.Sched.Provision(e.Ctx, scheduler.Request{Key: "k-r", Count: 1})
	if err != nil || r.Unschedulable != 0 {
		t.Fatalf("%v %+v", err, r)
	}
	id := r.Tenants[0].ID
	inc := e.Spec(id).Work.Incarnation

	// The operator took meridian off this one; a reset brings it back.
	if _, err := e.Tenants.Apply(e.Ctx, id, tenants.Patch{Software: list("nodejs")}); err != nil {
		t.Fatal(err)
	}
	e.PutSoftware("tool", "true\n", "true")
	e.OrderSoftware("tool", "nodejs", "meridian")
	e.PutSoftware("nodejs", "echo fixed\n", "node --version")
	if _, err := e.Tenants.ResetWork(e.Ctx, id, ""); err != nil {
		t.Fatal(err)
	}
	spec := e.Spec(id)
	if spec.Work.Incarnation != inc+1 || names(spec.Work.Software) != "tool,nodejs,meridian" || spec.Work.Software[1].Script != "echo fixed\n" ||
		strings.Join(e.Tenant(id).Software, ",") != "tool,nodejs,meridian" {
		t.Fatalf("reset %+v", spec.Work)
	}

	gen := e.Gen(id)
	e.Exec(`UPDATE software_items SET position = 0 WHERE name = 'meridian'`)
	lacks(t, mustErr(e.Tenants.ResetWork(e.Ctx, id, "")), "meridian", "nodejs")
	if e.Gen(id) != gen || e.Spec(id).Work.Incarnation != inc+1 {
		t.Fatalf("a refused reset changed %+v", e.Spec(id).Work)
	}
	e.OrderSoftware("nodejs", "meridian", "tool")

	// An old agent does not take items; without any it does.
	e.SetAgentRevision("metal-a", resources.RevisionAccessPoint)
	re := wantCode(t, mustErr(e.Tenants.ResetWork(e.Ctx, id, "")), resources.CodeConflict)
	if re.Details["reason"] != tenants.ReasonAgentTooOld || e.Gen(id) != gen {
		t.Fatalf("old agent %v", re.Details)
	}
	e.NoSoftware()
	if _, err := e.Tenants.ResetWork(e.Ctx, id, ""); err != nil {
		t.Fatalf("no items on an old agent: %v", err)
	}
	if spec = e.Spec(id); spec.Work.Incarnation != inc+2 || spec.Work.Software != nil || minRev(t, e, id) != resources.RevisionBase {
		t.Fatalf("none %+v", spec.Work)
	}
}
