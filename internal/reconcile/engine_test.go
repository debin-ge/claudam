package reconcile_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"claudam/internal/agent/executors/pve"
	"claudam/internal/faults"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
	"claudam/test/fakepve"
)

func env(t *testing.T) (*reconcile.Engine, *pve.Client, *fakepve.Server) {
	t.Helper()
	srv := fakepve.New("pve01", "")
	url, fp := srv.Start()
	t.Cleanup(srv.Close)
	c := pve.New(pve.Config{Endpoint: url, Node: "pve01", CertFingerprint: fp, Poll: 10 * time.Millisecond})
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "agent.db"), sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return &reconcile.Engine{DB: db, Clock: reconcile.NewRealClock(), Tasks: c, TaskPoll: 10 * time.Millisecond}, c, srv
}

func create(c *pve.Client, vmid int) func(ctx context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		return c.CreateVM(ctx, pve.Params{"vmid": vmid, "name": "t" + strconv.Itoa(vmid), "memory": 128})
	}
}

func TestDoRecordsIntentAndTask(t *testing.T) {
	e, c, srv := env(t)
	ctx := context.Background()
	owner := reconcile.Owner{Kind: "Fake", Name: "x"}
	var seen []string
	restore := faults.Set(func(p string) { seen = append(seen, p) })
	defer restore()
	if err := e.Do(ctx, reconcile.Op{Name: "t.create", Owner: owner, ObjectType: "vm", ObjectID: "500", Send: create(c, 500)}); err != nil {
		t.Fatal(err)
	}
	want := []string{"t.create:pre", "t.create:sent", "t.create:tracked", "t.create:done"}
	for i, p := range want {
		if i >= len(seen) || seen[i] != p {
			t.Fatalf("fault points %v, want %v first", seen, want)
		}
	}
	if vm, ok := srv.GetVM(500); !ok || vm.Lock != "" {
		t.Fatalf("vm %+v %v", vm, ok)
	}
	_ = e.DB.View(ctx, func(tx *sqlite.Tx) error {
		in, owned, err := tx.OwnsObject("vm", "500")
		if err != nil || !owned || in.State != sqlite.IntentCommitted {
			t.Fatalf("intent %+v %v %v", in, owned, err)
		}
		tasks, _ := tx.TasksForIntent(in.ID)
		if len(tasks) != 1 || tasks[0].State != sqlite.TaskOK {
			t.Fatalf("tasks %+v", tasks)
		}
		return nil
	})
}

func TestTaskFailureIsTransient(t *testing.T) {
	e, c, _ := env(t)
	ctx := context.Background()
	if err := e.Do(ctx, reconcile.Op{Name: "t.create", Owner: reconcile.Owner{Kind: "Fake", Name: "x"}, ObjectType: "vm", ObjectID: "501", Send: create(c, 501)}); err != nil {
		t.Fatal(err)
	}
	// Creating the same VMID again fails synchronously (config exists).
	err := e.Do(ctx, reconcile.Op{Name: "t.create", Owner: reconcile.Owner{Kind: "Fake", Name: "x"}, ObjectType: "vm", ObjectID: "501", Send: create(c, 501)})
	if reconcile.ClassOf(err) != reconcile.ClassTransient {
		t.Fatalf("class %v err %v", reconcile.ClassOf(err), err)
	}
}

func TestGlobalErrorsAndPause(t *testing.T) {
	e, c, srv := env(t)
	ctx := context.Background()
	srv.SetUnreachable(true)
	err := e.Do(ctx, reconcile.Op{Name: "t.create", Owner: reconcile.Owner{Kind: "Fake", Name: "x"}, ObjectType: "vm", ObjectID: "502", Send: create(c, 502)})
	if reconcile.ClassOf(err) != reconcile.ClassGlobal {
		t.Fatalf("unreachable: %v", err)
	}
	srv.SetUnreachable(false)
	e.Paused = func() bool { return true }
	if err := e.Do(ctx, reconcile.Op{Name: "t.create", Owner: reconcile.Owner{Kind: "Fake", Name: "x"}, ObjectType: "vm", ObjectID: "502", Send: create(c, 502)}); !errors.Is(err, reconcile.ErrPaused) {
		t.Fatalf("paused: %v", err)
	}
	if _, ok := srv.GetVM(502); ok {
		t.Fatal("VM created while paused")
	}
}

// TestStepBudgetAndGlobal: transient failures count towards the budget
// and end in Failed; global failures never count.
func TestStepBudgetAndGlobal(t *testing.T) {
	e, _, _ := env(t)
	ctx := context.Background()
	resources.RegisterKindOnce(testKind)
	calls := 0
	step := func(err func() error) reconcile.Step {
		return reconcile.Step{Type: "S1", InputsDigest: "d1",
			Check: func(context.Context) (bool, error) { return false, nil },
			Apply: func(context.Context) error { calls++; return err() }}
	}
	r := reconcile.StepRunner{E: e, Kind: testKind.Name, Name: "a", Generation: 1, Budget: 3, MaxBackoff: time.Millisecond}

	// Global: many passes, no budget used.
	for i := 0; i < 10; i++ {
		e.ClearGlobal()
		out, err := r.Run(ctx, []reconcile.Step{step(func() error { return reconcile.Global("APIUnreachable", "down") })})
		if err != nil || out.Global == nil || out.Failed {
			t.Fatalf("global pass %d: %+v %v", i, out, err)
		}
		if out.Conditions[0].Reason != resources.ReasonWaitingForHost {
			t.Fatalf("reason %s", out.Conditions[0].Reason)
		}
	}
	e.ClearGlobal()
	st, _ := getStep(e, "a")
	if st.FailStreak != 0 {
		t.Fatalf("global errors counted: %d", st.FailStreak)
	}
	// Transient: budget 3 then Failed.
	var out reconcile.Outcome
	for i := 0; i < 3; i++ {
		time.Sleep(5 * time.Millisecond)
		out, _ = r.Run(ctx, []reconcile.Step{step(func() error { return reconcile.Transient("", "boom") })})
	}
	if !out.Failed || out.Conditions[0].Reason != resources.ReasonRetryBudgetExhausted {
		t.Fatalf("after budget: %+v", out)
	}
	before := calls
	out, _ = r.Run(ctx, []reconcile.Step{step(func() error { return nil })})
	if calls != before || !out.Failed {
		t.Fatal("Failed step was applied again")
	}
	// Retry (ClearFailures) lets it run again.
	_ = e.DB.Tx(ctx, func(tx *sqlite.Tx) error { return e.ClearFailures(ctx, tx, testKind.Name, "a") })
	done := false
	out, _ = r.Run(ctx, []reconcile.Step{{Type: "S1", InputsDigest: "d1",
		Check: func(context.Context) (bool, error) { return done, nil },
		Apply: func(context.Context) error { done = true; return nil }}})
	if !out.AllDone || out.Conditions[0].Status != resources.CondTrue {
		t.Fatalf("after retry: %+v", out)
	}
	// Blocked: no budget, reason kept.
	r2 := reconcile.StepRunner{E: e, Kind: testKind.Name, Name: "b", Generation: 1, Budget: 2}
	for i := 0; i < 5; i++ {
		out, _ = r2.Run(ctx, []reconcile.Step{step(func() error {
			return reconcile.Blocked(resources.BlockedOwnershipConflict, "not ours")
		})})
	}
	if out.Blocked == nil || out.Failed || out.Conditions[0].Reason != resources.BlockedOwnershipConflict {
		t.Fatalf("blocked: %+v", out)
	}
	// Final: Failed at the first failure, keeping its reason on later
	// passes; Retry clears it.
	r3 := reconcile.StepRunner{E: e, Kind: testKind.Name, Name: "c", Generation: 1, Budget: 8}
	final := step(func() error { return reconcile.Final("ChecksumMismatch", "checksum differs") })
	for i := 0; i < 2; i++ {
		before := calls
		out, _ = r3.Run(ctx, []reconcile.Step{final})
		if !out.Failed || out.Conditions[0].Reason != "ChecksumMismatch" {
			t.Fatalf("final pass %d: %+v", i, out.Conditions[0])
		}
		if i == 1 && calls != before {
			t.Fatal("a Final failure was applied again")
		}
	}
	_ = e.DB.Tx(ctx, func(tx *sqlite.Tx) error { return e.ClearFailures(ctx, tx, testKind.Name, "c") })
	out, _ = r3.Run(ctx, []reconcile.Step{step(func() error { return nil })})
	if out.Failed {
		t.Fatal("Retry did not clear a Final failure")
	}
}

// 01 §7: an Apply that succeeds while the Check never holds is a step
// failure: backoff, budget, then Failed; never an immediate re-apply (R3:
// SDN was re-applied every 2 s on the real host).
func TestAppliedButNotObservedBacksOff(t *testing.T) {
	e, _, _ := env(t)
	ctx := context.Background()
	resources.RegisterKindOnce(testKind)
	calls := 0
	step := reconcile.Step{Type: "S1", InputsDigest: "d1",
		Check: func(context.Context) (bool, error) { return false, nil },
		Apply: func(context.Context) error { calls++; return nil }}
	r := reconcile.StepRunner{E: e, Kind: testKind.Name, Name: "d", Generation: 1, Budget: 3, MaxBackoff: time.Hour}
	out, err := r.Run(ctx, []reconcile.Step{step})
	if err != nil || out.Progress || out.RequeueAfter <= 0 || out.Conditions[0].Status != resources.CondFalse {
		t.Fatalf("first pass: %+v %v", out, err)
	}
	first := calls
	if first == 0 || first > 4 {
		t.Fatalf("%d applies in one pass", first)
	}
	st, _ := getStep(e, "d")
	if st.FailStreak != 1 {
		t.Fatalf("fail streak %d", st.FailStreak)
	}
	// Within the backoff: nothing is applied.
	for i := 0; i < 5; i++ {
		if out, _ = r.Run(ctx, []reconcile.Step{step}); out.Progress {
			t.Fatal("asked for an immediate requeue")
		}
	}
	if calls != first {
		t.Fatalf("applied during the backoff: %d -> %d", first, calls)
	}
	// With the backoff gone, each pass is one more failure until Failed.
	r.MaxBackoff = time.Nanosecond
	_ = e.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		st, _ := tx.GetStep(testKind.Name, "d", "S1")
		st.NextAttemptAtMono = 0
		return tx.PutStep(st)
	})
	for i := 0; i < 4 && !out.Failed; i++ {
		time.Sleep(2 * time.Millisecond)
		out, _ = r.Run(ctx, []reconcile.Step{step})
	}
	if !out.Failed || out.Conditions[0].Reason != resources.ReasonRetryBudgetExhausted {
		t.Fatalf("after the budget: %+v", out.Conditions[0])
	}
}

func getStep(e *reconcile.Engine, name string) (sqlite.StepState, error) {
	var st sqlite.StepState
	err := e.DB.View(context.Background(), func(tx *sqlite.Tx) error {
		var err error
		st, err = tx.GetStep(testKind.Name, name, "S1")
		return err
	})
	return st, err
}

var testKind = resources.ExtraKind{Name: "EngineTest", NameRe: func(string) bool { return true },
	Decode:     func([]byte) (any, error) { return nil, nil },
	Steps:      []resources.StepInputs{{Step: "S1"}},
	Conditions: []resources.CondDef{{Type: "S1", Class: resources.ClassStep, Reasons: []string{resources.BlockedOwnershipConflict, "ChecksumMismatch"}}}}

func TestQueueDedupAndDelay(t *testing.T) {
	clk := reconcile.NewFakeClock(time.Now())
	q := reconcile.NewQueue(clk)
	q.Add("a")
	q.Add("a")
	if q.Len() != 1 {
		t.Fatalf("len %d", q.Len())
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	k, ok := q.Get(ctx)
	if !ok || k != "a" {
		t.Fatal(k, ok)
	}
	q.Add("a") // while processing: re-queued after Done
	q.Done("a")
	if k, _ := q.Get(ctx); k != "a" {
		t.Fatal("re-add during processing lost")
	}
	q.Done("a")
	q.AddAfter("b", time.Minute)
	time.Sleep(20 * time.Millisecond)
	if q.Len() != 0 {
		t.Fatal("delayed item visible early")
	}
	clk.Advance(time.Minute)
	if k, ok := q.Get(ctx); !ok || k != "b" {
		t.Fatalf("delayed item: %q %v", k, ok)
	}
	q.Close()
}

// A global error holds every step for its backoff, then lets the next
// attempt through; repeated failures back off longer, a success clears it.
func TestGlobalHoldExpires(t *testing.T) {
	clk := reconcile.NewFakeClock(time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC))
	e := &reconcile.Engine{Clock: clk}
	e.ReportGlobal(reconcile.Wrap(reconcile.ClassGlobal, "APIUnreachable", errors.New("down")))
	if d, err := e.GlobalHold(); err == nil || d != resources.GlobalBackoffInitial {
		t.Fatalf("hold %s %v", d, err)
	}
	e.ReportGlobal(reconcile.Wrap(reconcile.ClassGlobal, "APIUnreachable", errors.New("down again")))
	if d, _ := e.GlobalHold(); d != resources.GlobalBackoffInitial {
		t.Fatalf("a failure within the backoff extended it to %s", d)
	}
	clk.Advance(resources.GlobalBackoffInitial)
	if _, err := e.GlobalHold(); err != nil {
		t.Fatalf("still held after the backoff: %v", err)
	}
	e.ReportGlobal(reconcile.Wrap(reconcile.ClassGlobal, "APIUnreachable", errors.New("down")))
	if d, _ := e.GlobalHold(); d != 2*resources.GlobalBackoffInitial {
		t.Fatalf("second backoff %s", d)
	}
	// The wall clock going back changes nothing (monotonic).
	clk.SetWall(clk.Now().Add(-time.Hour))
	if d, _ := e.GlobalHold(); d != 2*resources.GlobalBackoffInitial {
		t.Fatalf("backoff after a wall clock jump %s", d)
	}
	e.ClearGlobal()
	if _, err := e.GlobalHold(); err != nil {
		t.Fatal(err)
	}
}

// stepEvents lists the step events recorded for a name: code, step and
// reason, in order.
func stepEvents(t *testing.T, e *reconcile.Engine, name string) []string {
	t.Helper()
	var out []string
	err := e.DB.View(context.Background(), func(tx *sqlite.Tx) error {
		evs, _, err := tx.EventsAfter(0, 1000)
		for _, ev := range evs {
			if ev.ResourceName != name {
				continue
			}
			var d struct {
				Step       string `json:"step"`
				Reason     string `json:"reason"`
				Generation int64  `json:"generation"`
			}
			_ = json.Unmarshal(ev.Details, &d)
			out = append(out, ev.Code+" "+d.Step+" "+d.Reason+" g"+strconv.FormatInt(d.Generation, 10))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// Step events (02 §8): one when a step becomes done for its current
// inputs, none while it stays done; one when the budget runs out or the
// error is Final, none on the passes that stay Failed; none without codes.
func TestStepEvents(t *testing.T) {
	e, _, _ := env(t)
	ctx := context.Background()
	resources.RegisterKindOnce(testKind)
	done := resources.EvHostStepDone
	failed := resources.EvHostStepFailed
	ok := func(digest string) reconcile.Step {
		return reconcile.Step{Type: "S1", InputsDigest: digest,
			Check: func(context.Context) (bool, error) { return true, nil },
			Apply: func(context.Context) error { return nil }}
	}
	r := reconcile.StepRunner{E: e, Kind: testKind.Name, Name: "ev", Generation: 4, DoneEvent: done, FailedEvent: failed}
	for i := 0; i < 3; i++ {
		if _, err := r.Run(ctx, []reconcile.Step{ok("d1")}); err != nil {
			t.Fatal(err)
		}
	}
	if got := stepEvents(t, e, "ev"); !slices.Equal(got, []string{done + " S1  g4"}) {
		t.Fatalf("after three passes: %v", got)
	}
	// New inputs: done again for them.
	r.Generation = 5
	_, _ = r.Run(ctx, []reconcile.Step{ok("d2")})
	if got := stepEvents(t, e, "ev"); len(got) != 2 || got[1] != done+" S1  g5" {
		t.Fatalf("after new inputs: %v", got)
	}

	// Transient failures: the event only with the one that uses up the
	// budget.
	never := func(err error) reconcile.Step {
		return reconcile.Step{Type: "S1", InputsDigest: "d1",
			Check: func(context.Context) (bool, error) { return false, nil },
			Apply: func(context.Context) error { return err }}
	}
	rf := reconcile.StepRunner{E: e, Kind: testKind.Name, Name: "tr", Generation: 1, Budget: 3, MaxBackoff: time.Millisecond,
		DoneEvent: done, FailedEvent: failed}
	for i := 0; i < 6; i++ {
		time.Sleep(5 * time.Millisecond)
		_, _ = rf.Run(ctx, []reconcile.Step{never(reconcile.Transient("", "boom"))})
		if want := 0; i < 2 && len(stepEvents(t, e, "tr")) != want {
			t.Fatalf("event before the budget ran out (pass %d): %v", i, stepEvents(t, e, "tr"))
		}
	}
	if got := stepEvents(t, e, "tr"); !slices.Equal(got, []string{failed + " S1 " + resources.ReasonRetryBudgetExhausted + " g1"}) {
		t.Fatalf("budget: %v", got)
	}
	// Retry, then done: one done event.
	_ = e.DB.Tx(ctx, func(tx *sqlite.Tx) error { return e.ClearFailures(ctx, tx, testKind.Name, "tr") })
	_, _ = rf.Run(ctx, []reconcile.Step{ok("d1")})
	if got := stepEvents(t, e, "tr"); len(got) != 2 || got[1] != done+" S1  g1" {
		t.Fatalf("after retry: %v", got)
	}

	// Final: once, with its reason.
	rfin := reconcile.StepRunner{E: e, Kind: testKind.Name, Name: "fin", Generation: 1, Budget: 8, DoneEvent: done, FailedEvent: failed}
	for i := 0; i < 3; i++ {
		_, _ = rfin.Run(ctx, []reconcile.Step{never(reconcile.Final("Broken", "broken for good"))})
	}
	if got := stepEvents(t, e, "fin"); len(got) != 1 || !strings.HasPrefix(got[0], failed+" S1 ") {
		t.Fatalf("final: %v", got)
	}

	// Blocked and in-progress are not failures; no codes, no events.
	rb := reconcile.StepRunner{E: e, Kind: testKind.Name, Name: "bl", Generation: 1, Budget: 1, DoneEvent: done, FailedEvent: failed}
	_, _ = rb.Run(ctx, []reconcile.Step{never(reconcile.Blocked(resources.BlockedOwnershipConflict, "not ours"))})
	_, _ = rb.Run(ctx, []reconcile.Step{never(reconcile.InProgress("busy"))})
	rn := reconcile.StepRunner{E: e, Kind: testKind.Name, Name: "none", Generation: 1, Budget: 1}
	_, _ = rn.Run(ctx, []reconcile.Step{ok("d1")})
	_, _ = rn.Run(ctx, []reconcile.Step{{Type: "S2", InputsDigest: "d1",
		Check: func(context.Context) (bool, error) { return false, nil },
		Apply: func(context.Context) error { return reconcile.Transient("", "boom") }}})
	if got := append(stepEvents(t, e, "bl"), stepEvents(t, e, "none")...); len(got) != 0 {
		t.Fatalf("unexpected events: %v", got)
	}
}

// 02 §7.2: a failure's details stay on the condition while the step backs
// off and once it is Failed; the next result replaces them, done clears
// them. ResetStepStreak from Apply is seen by the runner.
func TestStepFailureDetailsKept(t *testing.T) {
	e, _, _ := env(t)
	ctx := context.Background()
	resources.RegisterKindOnce(testKind)
	var next error
	ok := false
	step := reconcile.Step{Type: "S1", InputsDigest: "d1",
		Check: func(context.Context) (bool, error) { return ok, nil },
		Apply: func(context.Context) error { return next }}
	r := reconcile.StepRunner{E: e, Kind: testKind.Name, Name: "det", Generation: 1, Budget: 3, MaxBackoff: time.Hour}
	details := func(out reconcile.Outcome) string { return string(out.Conditions[0].Details) }
	skip := func() {
		_ = e.DB.Tx(ctx, func(tx *sqlite.Tx) error {
			st, _ := tx.GetStep(testKind.Name, "det", "S1")
			st.NextAttemptAtMono = 0
			return tx.PutStep(st)
		})
	}

	fail := reconcile.Transient("ChecksumMismatch", "bad")
	fail.Details = map[string]any{"item": "a"}
	next = fail
	out, err := r.Run(ctx, []reconcile.Step{step})
	if err != nil || details(out) != `{"item":"a"}` || out.Conditions[0].Reason != "ChecksumMismatch" {
		t.Fatalf("first failure %+v %v", out.Conditions[0], err)
	}
	// Waiting out the backoff: the same details, from the store.
	if out, _ = r.Run(ctx, []reconcile.Step{step}); details(out) != `{"item":"a"}` || out.Conditions[0].Reason != "ChecksumMismatch" {
		t.Fatalf("during the backoff %+v", out.Conditions[0])
	}
	// The next failure replaces them; one without details clears them.
	skip()
	next = reconcile.Transient("ChecksumMismatch", "bad again")
	if out, _ = r.Run(ctx, []reconcile.Step{step}); details(out) != "" {
		t.Fatalf("details of an earlier failure kept: %s", details(out))
	}
	// Apply resets the count (one unit done) and fails again: one failure,
	// not three.
	skip()
	next = reconcile.Transient("ChecksumMismatch", "after progress")
	step.Apply = func(ctx context.Context) error {
		if err := e.DB.Tx(ctx, func(tx *sqlite.Tx) error {
			return reconcile.ResetStepStreak(tx, testKind.Name, "det", "S1")
		}); err != nil {
			return err
		}
		return next
	}
	out, _ = r.Run(ctx, []reconcile.Step{step})
	if st, _ := getStep(e, "det"); st.FailStreak != 1 || out.Failed {
		t.Fatalf("fail streak %d after a reset, failed %v", st.FailStreak, out.Failed)
	}
	// Final: Failed with its details, kept on later passes.
	skip()
	final := reconcile.Final("ChecksumMismatch", "never")
	final.Details = map[string]any{"item": "b"}
	step.Apply = func(context.Context) error { return final }
	if out, _ = r.Run(ctx, []reconcile.Step{step}); !out.Failed || details(out) != `{"item":"b"}` {
		t.Fatalf("final %+v", out.Conditions[0])
	}
	if out, _ = r.Run(ctx, []reconcile.Step{step}); !out.Failed || details(out) != `{"item":"b"}` {
		t.Fatalf("failed, next pass %+v", out.Conditions[0])
	}
	// Done clears them.
	ok = true
	if out, _ = r.Run(ctx, []reconcile.Step{step}); out.Conditions[0].Status != resources.CondTrue || details(out) != "" {
		t.Fatalf("done %+v", out.Conditions[0])
	}
	if st, _ := getStep(e, "det"); st.LastDetails != "" {
		t.Fatalf("stored details after done: %q", st.LastDetails)
	}
}

// 02 §1: a condition's lastTransitionTime is when its status changed, not
// when the pass began (R14: nine steps of one tenant showed the same
// second). A later pass keeps the times.
func TestStepTransitionTimes(t *testing.T) {
	e, _, _ := env(t)
	clk := reconcile.NewFakeClock(time.Date(2026, 12, 18, 5, 45, 56, 0, time.UTC))
	e.Clock = clk
	ctx := context.Background()
	resources.RegisterKindOnce(testKind)
	done := map[string]bool{}
	step := func(name string, takes time.Duration) reconcile.Step {
		return reconcile.Step{Type: name, InputsDigest: "d",
			Check: func(context.Context) (bool, error) { return done[name], nil },
			Apply: func(context.Context) error { clk.SetWall(clk.Now().Add(takes)); done[name] = true; return nil }}
	}
	steps := []reconcile.Step{step("S1", 3*time.Second), step("S2", 2*time.Minute)}
	r := reconcile.StepRunner{E: e, Kind: testKind.Name, Name: "tt", Generation: 1, Budget: 3}
	var out reconcile.Outcome
	for pass := 0; pass < 3 && !out.AllDone; pass++ {
		var err error
		if out, err = r.Run(ctx, steps); err != nil {
			t.Fatal(err)
		}
		r.Prev = out.Conditions
	}
	want := []string{"2026-12-18T05:45:59Z", "2026-12-18T05:47:59Z"}
	for i, c := range out.Conditions {
		if !out.AllDone || c.LastTransitionTime != want[i] {
			t.Fatalf("%s at %s, want %s (%+v)", c.Type, c.LastTransitionTime, want[i], out)
		}
	}
	clk.SetWall(clk.Now().Add(time.Hour))
	if out, err := r.Run(ctx, steps); err != nil {
		t.Fatal(err)
	} else {
		for i, c := range out.Conditions {
			if c.LastTransitionTime != want[i] {
				t.Fatalf("a later pass moved %s to %s", c.Type, c.LastTransitionTime)
			}
		}
	}
}

// 01 §6.2, 08 §7.22: a pass ends once a step newly becomes done, so the
// status is published after every step. The next step is InProgress and
// was not touched; steps done before the pass do not end it; an
// Independent runner (HostConfig) still looks at every step.
func TestPassEndsAfterAStep(t *testing.T) {
	e, _, _ := env(t)
	ctx := context.Background()
	resources.RegisterKindOnce(testKind)
	done := map[string]bool{}
	applied := map[string]int{}
	step := func(name string) reconcile.Step {
		return reconcile.Step{Type: name, InputsDigest: "d",
			Check: func(context.Context) (bool, error) { return done[name], nil },
			Apply: func(context.Context) error { applied[name]++; done[name] = true; return nil }}
	}
	steps := []reconcile.Step{step("S1"), step("S2"), step("S3")}
	r := reconcile.StepRunner{E: e, Kind: testKind.Name, Name: "pe", Generation: 1, Budget: 3}
	type want struct {
		status, reason string
	}
	check := func(out reconcile.Outcome, current string, progress, allDone bool, ws ...want) {
		t.Helper()
		if out.Current != current || out.Progress != progress || out.AllDone != allDone || len(out.Conditions) != len(ws) {
			t.Fatalf("outcome %+v", out)
		}
		for i, w := range ws {
			if c := out.Conditions[i]; c.Status != w.status || c.Reason != w.reason {
				t.Fatalf("%s: %s/%s, want %s/%s", c.Type, c.Status, c.Reason, w.status, w.reason)
			}
		}
	}
	done1 := want{resources.CondTrue, resources.ReasonDone}
	next := want{resources.CondFalse, resources.ReasonInProgress}
	notYet := want{resources.CondUnknown, resources.ReasonNotEvaluated}

	out, err := r.Run(ctx, steps)
	if err != nil {
		t.Fatal(err)
	}
	check(out, "S2", true, false, done1, next, notYet)
	if applied["S2"] != 0 {
		t.Fatal("the next step was applied in the same pass")
	}
	out, _ = r.Run(ctx, steps)
	check(out, "S3", true, false, done1, done1, next)
	out, _ = r.Run(ctx, steps)
	check(out, "", true, true, done1, done1, done1) // Progress: S3 was applied
	out, _ = r.Run(ctx, steps)
	check(out, "", false, true, done1, done1, done1)

	// Already satisfied, not yet recorded: still one step per pass.
	r2 := reconcile.StepRunner{E: e, Kind: testKind.Name, Name: "pe2", Generation: 1, Budget: 3}
	out, _ = r2.Run(ctx, steps)
	check(out, "S2", true, false, done1, next, notYet)

	// Independent: every step in one pass.
	done = map[string]bool{}
	r3 := reconcile.StepRunner{E: e, Kind: testKind.Name, Name: "pe3", Generation: 1, Budget: 3, Independent: true}
	out, _ = r3.Run(ctx, steps)
	check(out, "", true, true, done1, done1, done1)
}
