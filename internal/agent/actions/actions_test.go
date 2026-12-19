package actions

import (
	"context"
	"encoding/json"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"claudam/internal/faults"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
)

type countHandler struct {
	runs    atomic.Int32
	reject  string
	recover string
}

func (h *countHandler) Check(context.Context, resources.Action) (string, error) { return h.reject, nil }
func (h *countHandler) Run(_ context.Context, _ resources.Action, cp func(any) error) (any, error) {
	h.runs.Add(1)
	_ = cp(map[string]any{"step": "before-irreversible"})
	return map[string]any{"ok": true}, nil
}
func (h *countHandler) Recover(context.Context, resources.Action, json.RawMessage) (string, string, any) {
	if h.recover != "" {
		return h.recover, "", nil
	}
	return resources.ActionFailed, ReasonInterrupted, nil
}

func setup(t *testing.T) (*Runner, *reconcile.FakeClock, *countHandler, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "agent.db")
	db, err := sqlite.Open(path, sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	clk := reconcile.NewFakeClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	clk.Advance(time.Hour) // mono > 0
	r := NewRunner(db, clk)
	h := &countHandler{}
	r.Register(resources.ActionRunChecks, h)
	r.TargetExists = func(context.Context, string, string) bool { return true }
	return r, clk, h, path
}

func body(id string, ttl int) []byte {
	b, _ := json.Marshal(map[string]any{"id": id, "kind": resources.ActionRunChecks,
		"target":     map[string]any{"kind": resources.KindHostConfig, "name": "pve01"},
		"ttlSeconds": ttl, "preconditions": map[string]any{}, "params": map[string]any{}})
	return b
}

func TestSubmitTwiceRunsOnce(t *testing.T) {
	r, _, h, _ := setup(t)
	ctx := context.Background()
	id := ulid.Make().String()
	rec, existed, err := r.Submit(ctx, body(id, 300))
	if err != nil || existed || rec.Status.State != resources.ActionAccepted {
		t.Fatalf("submit: %+v %v %v", rec, existed, err)
	}
	r.RunPending(ctx)
	rec, existed, err = r.Submit(ctx, body(id, 300))
	if err != nil || !existed || rec.Status.State != resources.ActionSucceeded {
		t.Fatalf("resubmit: %+v %v %v", rec, existed, err)
	}
	r.RunPending(ctx)
	if n := h.runs.Load(); n != 1 {
		t.Fatalf("ran %d times", n)
	}
}

func TestTTLElapsedUsesMonotonicClock(t *testing.T) {
	r, clk, h, _ := setup(t)
	ctx := context.Background()
	id := ulid.Make().String()
	if _, _, err := r.Submit(ctx, body(id, 60)); err != nil {
		t.Fatal(err)
	}
	// Moving the wall clock back an hour changes nothing.
	clk.SetWall(clk.Now().Add(-time.Hour))
	clk.Advance(61 * time.Second)
	r.RunPending(ctx)
	rec, _ := r.Get(ctx, id)
	if rec.Status.State != resources.ActionExpired || rec.Status.Reason != ReasonTTLElapsed || h.runs.Load() != 0 {
		t.Fatalf("got %+v runs %d", rec.Status, h.runs.Load())
	}
}

func TestPreconditionRejected(t *testing.T) {
	r, _, h, _ := setup(t)
	h.reject = "boot id differs"
	rec, _, err := r.Submit(context.Background(), body(ulid.Make().String(), 300))
	if err != nil || rec.Status.State != resources.ActionRejected {
		t.Fatalf("%+v %v", rec, err)
	}
	r.RunPending(context.Background())
	if h.runs.Load() != 0 {
		t.Fatal("rejected action ran")
	}
}

func TestMutualExclusionAndValidation(t *testing.T) {
	r, _, _, _ := setup(t)
	ctx := context.Background()
	if _, _, err := r.Submit(ctx, body(ulid.Make().String(), 300)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.Submit(ctx, body(ulid.Make().String(), 300)); resources.CodeOf(err) != resources.CodeActionInProgress {
		t.Fatalf("second concurrent action: %v", err)
	}
	if _, _, err := r.Submit(ctx, body("not-a-ulid", 300)); resources.CodeOf(err) != resources.CodeSchemaInvalidValue {
		t.Fatalf("bad id: %v", err)
	}
	if _, _, err := r.Submit(ctx, body(ulid.Make().String(), 0)); resources.CodeOf(err) != resources.CodeSchemaInvalidValue {
		t.Fatalf("bad ttl: %v", err)
	}
	b, _ := json.Marshal(map[string]any{"id": ulid.Make().String(), "kind": resources.ActionRunChecks,
		"target": map[string]any{"kind": resources.KindTenant, "name": "x"}, "ttlSeconds": 60, "preconditions": map[string]any{}, "params": map[string]any{}})
	if _, _, err := r.Submit(ctx, b); resources.CodeOf(err) != resources.CodeActionNotAllowed {
		t.Fatalf("wrong target kind: %v", err)
	}
}

func TestRecoverAfterRestart(t *testing.T) {
	r, clk, h, path := setup(t)
	ctx := context.Background()
	accepted := ulid.Make().String()
	if _, _, err := r.Submit(ctx, body(accepted, 300)); err != nil {
		t.Fatal(err)
	}
	// Simulate an action that was Running when the process died: crash at
	// action:pre-result after Run returned.
	running := ulid.Make().String()
	r.Handlers[resources.ActionReboot] = h
	b, _ := json.Marshal(map[string]any{"id": running, "kind": resources.ActionReboot,
		"target":     map[string]any{"kind": resources.KindHostConfig, "name": "pve01"},
		"ttlSeconds": 300, "preconditions": map[string]any{}, "params": map[string]any{}})
	if _, _, err := r.Submit(ctx, b); err != nil {
		t.Fatal(err)
	}
	restore := faults.Set(faults.CrashAt("action:pre-result", 1))
	func() {
		defer func() {
			if v := recover(); v == nil {
				t.Fatal("expected injected crash")
			}
		}()
		r.RunPending(ctx)
	}()
	restore()
	ranBefore := h.runs.Load()

	// New process: same database, new runner.
	r2 := NewRunner(r.DB, clk)
	r2.Register(resources.ActionRunChecks, h)
	r2.Register(resources.ActionReboot, h)
	if err := r2.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	r2.RunPending(ctx)
	if h.runs.Load() != ranBefore || ranBefore != 1 {
		t.Fatalf("runs before %d after %d: an action ran again after restart", ranBefore, h.runs.Load())
	}
	// The one that was Running is Failed (Interrupted); the one still
	// Accepted is Expired (AgentRestarted).
	got := map[string]string{}
	for _, id := range []string{accepted, running} {
		rec, _ := r2.Get(ctx, id)
		got[rec.Status.State] = rec.Status.Reason
	}
	if got[resources.ActionFailed] != ReasonInterrupted || got[resources.ActionExpired] != ReasonAgentRestarted {
		t.Fatalf("states after restart: %v", got)
	}
	_ = path
}
