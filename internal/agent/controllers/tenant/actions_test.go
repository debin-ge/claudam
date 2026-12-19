package tenant_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/oklog/ulid/v2"

	"claudam/internal/agent/controllers/tenant"
	"claudam/internal/resources"
)

func (e *env) action(kind string, pre, params any) resources.ActionRecord {
	e.t.Helper()
	aid := ulid.Make().String()
	b, _ := json.Marshal(map[string]any{"id": aid, "kind": kind, "target": map[string]any{"kind": resources.KindTenant, "name": id},
		"ttlSeconds": 300, "preconditions": pre, "params": params})
	ctx := context.Background()
	if _, _, err := e.a.Actions.Submit(ctx, b); err != nil {
		e.t.Fatal(err)
	}
	e.a.Actions.RunPending(ctx)
	rec, err := e.a.Actions.Get(ctx, aid)
	if err != nil {
		e.t.Fatal(err)
	}
	return rec
}

// Verify reruns the selfcheck and, on request, probes the delivered work
// VM once (Explicit); neither changes a condition. RestartGatewayServices
// runs `claudam-gw restart-services` on the declared gateway incarnation.
func TestTenantActions(t *testing.T) {
	e := newEnv(t)
	e.declare()
	e.converge(60)
	e.wantPhase(resources.TenantReady)
	before := e.statusJSON()
	probes := e.g.count("/bin/sh -s")

	rec := e.action(resources.ActionVerify, resources.GenerationPre{Generation: e.gen}, resources.VerifyParams{})
	var vr tenant.VerifyResult
	_ = json.Unmarshal(rec.Status.Result, &vr)
	if rec.Status.State != resources.ActionSucceeded || vr.Verdict != "Pass" || vr.EgressIP == "" || vr.Work != nil {
		t.Fatalf("verify %+v %s", rec.Status, rec.Status.Result)
	}
	if n := e.g.count("/bin/sh -s"); n != probes {
		t.Fatal("verify without includeWork probed the work VM")
	}

	rec = e.action(resources.ActionVerify, resources.GenerationPre{Generation: e.gen}, resources.VerifyParams{IncludeWork: true})
	vr = tenant.VerifyResult{}
	_ = json.Unmarshal(rec.Status.Result, &vr)
	if rec.Status.State != resources.ActionSucceeded || vr.Work == nil || !vr.Work.OK || len(vr.Work.Checks) == 0 {
		t.Fatalf("verify includeWork %+v %s", rec.Status, rec.Status.Result)
	}
	if n := e.g.count("/bin/sh -s"); n != probes+1 {
		t.Fatalf("work probe ran %d times", n-probes)
	}

	rec = e.action(resources.ActionVerify, resources.GenerationPre{Generation: e.gen + 1}, resources.VerifyParams{})
	if rec.Status.State != resources.ActionRejected {
		t.Fatalf("stale generation %+v", rec.Status)
	}

	rec = e.action(resources.ActionRestartGatewayServices, resources.GatewayIncarnationPre{GatewayIncarnation: e.spec.Gateway.Incarnation}, map[string]any{})
	if rec.Status.State != resources.ActionSucceeded || e.g.count("restart-services") != 1 {
		t.Fatalf("restart %+v %s", rec.Status, rec.Status.Result)
	}
	rec = e.action(resources.ActionRestartGatewayServices, resources.GatewayIncarnationPre{GatewayIncarnation: e.spec.Gateway.Incarnation + 1}, map[string]any{})
	if rec.Status.State != resources.ActionRejected || e.g.count("restart-services") != 1 {
		t.Fatalf("stale incarnation %+v", rec.Status)
	}

	// The actions changed no condition.
	e.converge(3)
	var a, b resources.TenantStatus
	_ = json.Unmarshal([]byte(before), &a)
	_ = json.Unmarshal([]byte(e.statusJSON()), &b)
	for i := range a.Conditions {
		if a.Conditions[i].Status != b.Conditions[i].Status || a.Conditions[i].Reason != b.Conditions[i].Reason {
			t.Fatalf("condition changed: %+v → %+v", a.Conditions[i], b.Conditions[i])
		}
	}
}
