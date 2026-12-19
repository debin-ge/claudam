package reconcile_test

import (
	"context"
	"testing"
	"time"

	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
)

func flapEvents(t *testing.T, e *reconcile.Engine, code string) int {
	t.Helper()
	n := 0
	_ = e.DB.View(context.Background(), func(tx *sqlite.Tx) error {
		evs, _, err := tx.EventsAfter(0, 1000)
		for _, ev := range evs {
			if ev.Code == code {
				n++
			}
		}
		return err
	})
	return n
}

// More than FlapLimitDefault corrections in the window: Flapping, only
// observed; a quiet FlapQuietToRecover clears it (01 §6.5, 06 M6).
func TestCorrectFlappingAndRecovery(t *testing.T) {
	e, _, _ := env(t)
	clk := reconcile.NewFakeClock(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	e.Clock = clk
	ctx := context.Background()
	fixes := 0
	fix := func(context.Context) error { fixes++; return nil }
	for i := 0; i < resources.FlapLimitDefault; i++ {
		res, err := e.Correct(ctx, resources.KindTenant, "aB3xQ9", "gateway.power", true, fix)
		if err != nil || !res.Corrected || res.Flapping {
			t.Fatalf("correction %d: %v %+v", i+1, err, res)
		}
		clk.Advance(time.Minute)
	}
	res, _ := e.Correct(ctx, resources.KindTenant, "aB3xQ9", "gateway.power", true, fix)
	if !res.Flapping || res.Corrected || fixes != resources.FlapLimitDefault {
		t.Fatalf("sixth %+v fixes %d", res, fixes)
	}
	if flapEvents(t, e, resources.EvDriftFlapping) != 1 {
		t.Fatal("no DRIFT_FLAPPING")
	}
	// Still drifting: observed only, the quiet hour does not start.
	clk.Advance(30 * time.Minute)
	res, _ = e.Correct(ctx, resources.KindTenant, "aB3xQ9", "gateway.power", true, fix)
	if !res.Flapping || fixes != resources.FlapLimitDefault {
		t.Fatalf("%+v", res)
	}
	// No drift, but not quiet long enough.
	clk.Advance(59 * time.Minute)
	if res, _ = e.Correct(ctx, resources.KindTenant, "aB3xQ9", "gateway.power", false, nil); !res.Flapping {
		t.Fatal("recovered too early")
	}
	clk.Advance(2 * time.Minute)
	if res, _ = e.Correct(ctx, resources.KindTenant, "aB3xQ9", "gateway.power", false, nil); res.Flapping {
		t.Fatal("not recovered after a quiet hour")
	}
	if flapEvents(t, e, resources.EvDriftFlappingCleared) != 1 {
		t.Fatal("no DRIFT_FLAPPING_CLEARED")
	}
	if res, _ = e.Correct(ctx, resources.KindTenant, "aB3xQ9", "gateway.power", true, fix); !res.Corrected {
		t.Fatalf("correction did not resume: %+v", res)
	}
}

// A refused fix (paused) is not a correction and never leads to Flapping.
func TestCorrectRefusedFixDoesNotCount(t *testing.T) {
	e, _, _ := env(t)
	ctx := context.Background()
	for i := 0; i < 3*resources.FlapLimitDefault; i++ {
		res, err := e.Correct(ctx, resources.KindTenant, "aB3xQ9", "work.power", true,
			func(context.Context) error { return reconcile.ErrPaused })
		if err == nil || res.Corrected || res.Flapping {
			t.Fatalf("%d: %v %+v", i, err, res)
		}
	}
}

// The engine applies the host's policies (02 §1.3) when the caller does
// not override them: flap limit, retry budget, backoff ceiling.
func TestPoliciesFromHost(t *testing.T) {
	e, _, _ := env(t)
	ctx := context.Background()
	resources.RegisterKindOnce(testKind)
	pol := resources.PoliciesSpec{RetryBudget: 2, BackoffMaxSeconds: 60, FlapLimitPerHour: 2}
	e.Policies = func(context.Context) resources.PoliciesSpec { return pol }

	fix := func(context.Context) error { return nil }
	for i := 0; i < 2; i++ {
		if res, _ := e.Correct(ctx, resources.KindTenant, "aB3xQ9", "gateway.power", true, fix); !res.Corrected {
			t.Fatalf("correction %d: %+v", i+1, res)
		}
	}
	if res, _ := e.Correct(ctx, resources.KindTenant, "aB3xQ9", "gateway.power", true, fix); !res.Flapping || res.Corrected {
		t.Fatalf("third with flapLimitPerHour 2: %+v", res)
	}

	step := reconcile.Step{Type: "S1", InputsDigest: "d1",
		Check: func(context.Context) (bool, error) { return false, nil },
		Apply: func(context.Context) error { return reconcile.Transient("X", "boom") }}
	r := reconcile.StepRunner{E: e, Kind: testKind.Name, Name: "p", Generation: 1}
	// A long streak already: the next backoff is the 60 s ceiling, not 600 s.
	pol.RetryBudget = 20
	_ = e.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		return tx.PutStep(sqlite.StepState{Kind: testKind.Name, Name: "p", Step: "S1", FailStreak: 10})
	})
	if _, err := r.Run(ctx, []reconcile.Step{step}); err != nil {
		t.Fatal(err)
	}
	st, _ := getStep(e, "p")
	if d := time.Duration(st.NextAttemptAtMono) - e.Clock.Mono(); d <= 50*time.Second || d > 60*time.Second {
		t.Fatalf("backoff %v, want the 60 s ceiling", d)
	}
	// Budget 2: the second consecutive failure ends in Failed.
	pol.RetryBudget = 2
	_ = e.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		return tx.PutStep(sqlite.StepState{Kind: testKind.Name, Name: "p", Step: "S1", FailStreak: 1})
	})
	out, err := r.Run(ctx, []reconcile.Step{step})
	if err != nil || !out.Failed || out.Conditions[0].Reason != resources.ReasonRetryBudgetExhausted {
		t.Fatalf("with retryBudget 2: %+v %v", out, err)
	}
}
