package api_test

import (
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"

	"claudam/internal/control/ctltest"
	"claudam/internal/core"
	"claudam/internal/resources"
	"claudam/internal/resources/fixture"
	"claudam/internal/store/pg"
	"claudam/internal/version"
)

// legacyHost turns metal-a into a host set up before the rename: its
// HostConfig in the cc family, delivered and converged, every step true.
func legacyHost(t *testing.T, e *ctltest.Env) int64 {
	t.Helper()
	spec := fixture.LegacyHostConfigSpec()
	spec.Identity.Node = "metal-a"
	b, err := resources.Canonicalize(spec)
	if err != nil {
		t.Fatal(err)
	}
	var gen int64
	if err := e.DB.Tx(e.Ctx, func(tx pgx.Tx) error {
		gen, _, err = pg.PutResource(e.Ctx, tx, "metal-a", resources.KindHostConfig, "metal-a", b, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.DB.MarkDelivered(e.Ctx, "metal-a", resources.KindHostConfig, "metal-a", gen); err != nil {
		t.Fatal(err)
	}
	reportHost(e, gen, resources.CondTrue)
	return gen
}

func reportHost(e *ctltest.Env, gen int64, step string) {
	var conds []resources.Condition
	for _, c := range resources.HostConfigConditions {
		if c.Class == resources.ClassStep {
			conds = append(conds, resources.Condition{Type: c.Type, Class: resources.ClassStep, Status: step, ObservedGeneration: gen})
		}
	}
	st := resources.HostConfigStatus{CommonStatus: resources.CommonStatus{ObservedGeneration: gen, Phase: resources.HostReady, Conditions: conds},
		Firewall: resources.FirewallStatus{State: resources.FirewallConfirmed},
		Agent:    resources.AgentStatus{Version: "1.0.0", SchemaRevision: version.SchemaRevision, State: resources.AgentRunning}}
	e.ReportStatus("metal-a", resources.KindHostConfig, "metal-a", gen, resources.HostReady, st)
}

func wantReason(t *testing.T, what string, code int, out map[string]any, status int, reason string) {
	t.Helper()
	errObj, _ := out["error"].(map[string]any)
	details, _ := errObj["details"].(map[string]any)
	if code != status || (reason != "" && details["reason"] != reason) {
		t.Fatalf("%s: %d %v, want %d %s", what, code, out, status, reason)
	}
}

// 03 §4.3 migrate-objects: the checks before, then one generation in the
// new family; PATCH never changes the family.
func TestMigrateObjects(t *testing.T) {
	e, c := setup(t)
	const path = "/api/v1/hosts/metal-a/migrate-objects"
	body := `{"confirm":"metal-a"}`

	// A new-family host has nothing to migrate.
	code, out := c.do("POST", path, body, nil)
	wantReason(t, "new family", code, out, 409, "AlreadyMigrated")

	gen := legacyHost(t, e)
	code, out = c.do("POST", path, `{"confirm":"metal"}`, nil)
	wantReason(t, "wrong confirm", code, out, 400, "")
	if code, _ := c.do("POST", "/api/v1/hosts/nope/migrate-objects", `{"confirm":"nope"}`, nil); code != 404 {
		t.Fatalf("unknown host: %d", code)
	}

	// The agent must be at revision 5 with its upgrade confirmed.
	e.SetAgentRevision("metal-a", resources.RevisionObjectMigration-1)
	code, out = c.do("POST", path, body, nil)
	wantReason(t, "old agent", code, out, 409, "AgentTooOld")
	e.SetAgentRevision("metal-a", version.SchemaRevision)
	e.SetAgentStatus("metal-a", resources.AgentStatus{Version: "1.0.1", SchemaRevision: version.SchemaRevision, State: "Trial"})
	code, out = c.do("POST", path, body, nil)
	wantReason(t, "upgrade on trial", code, out, 409, "AgentTooOld")
	if d := out["error"].(map[string]any)["details"].(map[string]any); d["agentState"] != "Trial" {
		t.Fatalf("details %v", d)
	}

	// The HostConfig must be converged, every step true.
	reportHost(e, gen, resources.CondFalse)
	code, out = c.do("POST", path, body, nil)
	wantReason(t, "steps false", code, out, 409, "NotConverged")
	reportHost(e, gen-1, resources.CondTrue)
	code, out = c.do("POST", path, body, nil)
	wantReason(t, "older generation", code, out, 409, "NotConverged")
	reportHost(e, gen, resources.CondTrue)

	// Nothing on the host in transit: a template not yet converged.
	e.AddAccessTemplate("metal-a", "ap-1", 1)
	code, out = c.do("POST", path, body, nil)
	wantReason(t, "template in transit", code, out, 409, "ResourcesInTransit")
	tpl, err := e.DB.GetResource(e.Ctx, "metal-a", resources.KindTemplate, "ap-1")
	if err != nil {
		t.Fatal(err)
	}
	var tst resources.TemplateStatus
	tst.ObservedGeneration, tst.Phase = tpl.Generation, resources.TemplateBuilding
	e.ReportStatus("metal-a", resources.KindTemplate, "ap-1", tpl.Generation, resources.TemplateBuilding, tst)
	code, out = c.do("POST", path, body, nil)
	wantReason(t, "template building", code, out, 409, "ResourcesInTransit")
	tst.Phase = resources.TemplateReady
	e.ReportStatus("metal-a", resources.KindTemplate, "ap-1", tpl.Generation, resources.TemplateReady, tst)

	// PATCH does not change the family.
	newSpec := fixture.LegacyHostConfigSpec().InFamily(core.Claudam)
	patch, _ := json.Marshal(map[string]any{"pools": newSpec.Pools,
		"sdn": map[string]any{"zone": newSpec.SDN.Zone, "vnets": map[string]any{"ccplat": nil, "plat": newSpec.SDN.VNets.Plat}}})
	code, out = c.do("PATCH", "/api/v1/hosts/metal-a/config", string(patch), map[string]string{"Content-Type": "application/merge-patch+json"})
	errObj, _ := out["error"].(map[string]any)
	if d, _ := errObj["details"].(map[string]any); code != 422 || errObj["code"] != resources.CodeImmutableFieldChanged || d["field"] != "sdn.zone" {
		t.Fatalf("PATCH to the new family: %d %v", code, out)
	}

	code, out = c.do("POST", path, body, nil)
	if code != 200 || out["generation"].(float64) != float64(gen+1) || out["firewallApplyNeeded"] != true {
		t.Fatalf("migrate: %d %v", code, out)
	}
	r, err := e.DB.GetResource(e.Ctx, "metal-a", resources.KindHostConfig, "metal-a")
	if err != nil {
		t.Fatal(err)
	}
	var got resources.HostConfigSpec
	if err := json.Unmarshal(r.SpecBytes, &got); err != nil {
		t.Fatal(err)
	}
	want := fixture.LegacyHostConfigSpec().InFamily(core.Claudam)
	want.Identity.Node = "metal-a"
	wb, _ := resources.Canonicalize(want)
	if string(r.SpecBytes) != string(wb) || got.SDN.Zone != core.SDNZone || r.MinSchemaRevision != resources.RevisionClaudamNames {
		t.Fatalf("stored\n%s\nwant\n%s (min revision %d)", r.SpecBytes, wb, r.MinSchemaRevision)
	}
	if n := auditCount(e, path); n == 0 {
		t.Fatal("not audited")
	}
	// Once only.
	code, out = c.do("POST", path, body, nil)
	wantReason(t, "again", code, out, 409, "AlreadyMigrated")
}
