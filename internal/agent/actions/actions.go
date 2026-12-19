// Package actions executes one-off actions (01 §4.4, 02 §6.2, M1-09):
// accept with a TTL on the monotonic clock, check preconditions, execute at
// most once, enforce mutual exclusion, and decide Running actions after a
// restart without executing them a second time.
package actions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/oklog/ulid/v2"

	"claudam/internal/faults"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
)

// Handler implements one action kind.
type Handler interface {
	// Check decides preconditions at acceptance. A non-empty reject reason
	// stores a Rejected record; an error is returned to the caller as an
	// HTTP error and leaves no record.
	Check(ctx context.Context, a resources.Action) (reject string, err error)
	// Run executes the action once. checkpoint persists progress markers
	// before irreversible steps (e.g. the boot id before a reboot).
	Run(ctx context.Context, a resources.Action, checkpoint func(v any) error) (result any, err error)
	// Recover decides an action found Running after a restart. It must not
	// execute the action again.
	Recover(ctx context.Context, a resources.Action, checkpoint json.RawMessage) (state, reason string, result any)
}

// Runner owns action records.
type Runner struct {
	DB       *sqlite.DB
	Clock    reconcile.Clock
	Handlers map[string]Handler
	// TargetExists reports whether a resource exists locally.
	TargetExists func(ctx context.Context, kind, name string) bool
	// OnFinish runs after an action reaches a final state.
	OnFinish func(a resources.Action, state string)

	mu   sync.Mutex
	wake chan struct{}
}

// NewRunner builds a runner.
func NewRunner(db *sqlite.DB, clock reconcile.Clock) *Runner {
	return &Runner{DB: db, Clock: clock, Handlers: map[string]Handler{}, wake: make(chan struct{}, 1)}
}

// Register adds a handler.
func (r *Runner) Register(kind string, h Handler) { r.Handlers[kind] = h }

// Rejection is returned by Run when a precondition that can only be
// decided at execution time does not hold (e.g. FirewallConfirm's checks
// under the transaction lock): the action ends Rejected, not Failed.
type Rejection struct{ Reason string }

func (r *Rejection) Error() string { return ReasonPreconditionFailed + ": " + r.Reason }

// Reject builds a Rejection.
func Reject(format string, args ...any) error {
	return &Rejection{Reason: fmt.Sprintf(format, args...)}
}

// Rejection reasons.
const (
	ReasonPreconditionFailed = "PreconditionFailed"
	ReasonAgentRestarted     = "AgentRestarted"
	ReasonTTLElapsed         = "TTLElapsed"
	ReasonInterrupted        = "Interrupted"
)

func toRecord(row sqlite.ActionRow) (resources.ActionRecord, error) {
	var a resources.Action
	if err := json.Unmarshal(row.Body, &a); err != nil {
		return resources.ActionRecord{}, err
	}
	rec := resources.ActionRecord{Action: a, Status: resources.ActionStatus{State: row.State, Reason: row.Reason}}
	if len(row.Result) > 0 {
		rec.Status.Result = json.RawMessage(row.Result)
	} else {
		rec.Status.Result = json.RawMessage(`{}`)
	}
	var cp struct {
		AcceptedSeq int64 `json:"acceptedSeq"`
	}
	_ = json.Unmarshal(row.Checkpoint, &cp)
	rec.Status.AcceptedSeq = cp.AcceptedSeq
	return rec, nil
}

// Submit accepts an action (POST /v1/actions). existed is true when the id
// was already known; the stored record is returned unchanged.
func (r *Runner) Submit(ctx context.Context, body []byte) (resources.ActionRecord, bool, error) {
	var a resources.Action
	if err := resources.DecodeStrict(body, &a); err != nil {
		return resources.ActionRecord{}, false, err
	}
	if _, err := ulid.ParseStrict(a.ID); err != nil {
		return resources.ActionRecord{}, false, resources.Errf(resources.CodeSchemaInvalidValue, "id must be a ULID").WithDetail("field", "id")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var existing sqlite.ActionRow
	err := r.DB.View(ctx, func(tx *sqlite.Tx) error {
		var e error
		existing, e = tx.GetAction(a.ID)
		return e
	})
	if err == nil {
		rec, err := toRecord(existing)
		return rec, true, err
	}
	if !errors.Is(err, sqlite.ErrNotFound) {
		return resources.ActionRecord{}, false, err
	}
	spec, ok := resources.ActionKinds[a.Kind]
	h := r.Handlers[a.Kind]
	if !ok || h == nil {
		return resources.ActionRecord{}, false, resources.Errf(resources.CodeActionNotAllowed, "action kind %q is not supported", a.Kind)
	}
	if len(spec.TargetKinds) > 0 && !contains(spec.TargetKinds, a.Target.Kind) {
		return resources.ActionRecord{}, false, resources.Errf(resources.CodeActionNotAllowed, "%s does not apply to %s", a.Kind, a.Target.Kind)
	}
	if a.TTLSeconds <= 0 || a.TTLSeconds > 86400 {
		return resources.ActionRecord{}, false, resources.Errf(resources.CodeSchemaInvalidValue, "ttlSeconds out of range").WithDetail("field", "ttlSeconds")
	}
	if r.TargetExists != nil && !r.TargetExists(ctx, a.Target.Kind, a.Target.Name) {
		return resources.ActionRecord{}, false, resources.Errf(resources.CodeActionNotAllowed, "target %s/%s does not exist", a.Target.Kind, a.Target.Name)
	}
	// Mutual exclusion: one Accepted/Running action per target and kind.
	var busy bool
	if err := r.DB.View(ctx, func(tx *sqlite.Tx) error {
		for _, st := range []string{resources.ActionAccepted, resources.ActionRunning} {
			l, err := tx.ListActions(st, a.Target.Name)
			if err != nil {
				return err
			}
			for _, x := range l {
				if x.Kind == a.Kind && x.TargetKind == a.Target.Kind {
					busy = true
				}
			}
		}
		return nil
	}); err != nil {
		return resources.ActionRecord{}, false, err
	}
	if busy {
		return resources.ActionRecord{}, false, resources.Errf(resources.CodeActionInProgress, "a %s action on %s is already in progress", a.Kind, a.Target.Name)
	}
	reject, err := h.Check(ctx, a)
	if err != nil {
		return resources.ActionRecord{}, false, err
	}
	stored, _ := json.Marshal(a)
	row := sqlite.ActionRow{ID: a.ID, Kind: a.Kind, TargetKind: a.Target.Kind, TargetName: a.Target.Name, Body: stored,
		AcceptedAtMono: int64(r.Clock.Mono()), TTLSeconds: a.TTLSeconds}
	if reject != "" {
		row.State, row.Reason, row.FinishedAt = resources.ActionRejected, ReasonPreconditionFailed+": "+reject, r.Clock.Now().UTC().Format(time.RFC3339)
	} else {
		row.State = resources.ActionAccepted
	}
	err = r.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		seq, err := tx.MetaInt(sqlite.MetaStatusSeq)
		if err != nil {
			return err
		}
		row.Checkpoint, _ = json.Marshal(map[string]any{"acceptedSeq": seq})
		if err := tx.InsertAction(row); err != nil {
			return err
		}
		code := resources.EvActionAccepted
		if reject != "" {
			code = resources.EvActionRejected
		}
		if err := reconcile.AppendEvent(tx, code, a.Target.Kind, a.Target.Name, a.Kind+" "+a.ID, map[string]any{"action": a.ID, "reason": row.Reason}); err != nil {
			return err
		}
		return reconcile.RepublishLastAction(tx, a.Target.Kind, a.Target.Name)
	})
	if err != nil {
		return resources.ActionRecord{}, false, err
	}
	if reject == "" {
		faults.Point("action:accepted")
		r.poke()
	}
	rec, err := toRecord(row)
	return rec, false, err
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func (r *Runner) poke() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// Get returns an action record.
func (r *Runner) Get(ctx context.Context, id string) (resources.ActionRecord, error) {
	var row sqlite.ActionRow
	err := r.DB.View(ctx, func(tx *sqlite.Tx) error {
		var e error
		row, e = tx.GetAction(id)
		return e
	})
	if err != nil {
		return resources.ActionRecord{}, err
	}
	return toRecord(row)
}

// List returns action records filtered by state and target name.
func (r *Runner) List(ctx context.Context, state, target string) ([]resources.ActionRecord, error) {
	var rows []sqlite.ActionRow
	if err := r.DB.View(ctx, func(tx *sqlite.Tx) error {
		var e error
		rows, e = tx.ListActions(state, target)
		return e
	}); err != nil {
		return nil, err
	}
	out := make([]resources.ActionRecord, 0, len(rows))
	for _, row := range rows {
		rec, err := toRecord(row)
		if err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, nil
}

// Recover runs once at startup, before serving: Accepted actions expire
// (their TTL clock restarted with the process); Running actions are
// decided by their handler without being executed again.
func (r *Runner) Recover(ctx context.Context) error {
	var rows []sqlite.ActionRow
	if err := r.DB.View(ctx, func(tx *sqlite.Tx) error {
		var e error
		rows, e = tx.ListActions("", "")
		return e
	}); err != nil {
		return err
	}
	for _, row := range rows {
		switch row.State {
		case resources.ActionAccepted:
			row.State, row.Reason = resources.ActionExpired, ReasonAgentRestarted
			if err := r.finish(ctx, row, nil); err != nil {
				return err
			}
		case resources.ActionRunning:
			var a resources.Action
			if err := json.Unmarshal(row.Body, &a); err != nil {
				return err
			}
			state, reason, result := resources.ActionFailed, ReasonInterrupted, any(nil)
			if h := r.Handlers[row.Kind]; h != nil {
				state, reason, result = h.Recover(ctx, a, row.Checkpoint)
			}
			if state == resources.ActionRunning {
				continue // handler keeps tracking it (e.g. a systemd unit)
			}
			row.State, row.Reason = state, reason
			if err := r.finish(ctx, row, result); err != nil {
				return err
			}
		}
	}
	return nil
}

// Run executes accepted actions one at a time until ctx ends.
func (r *Runner) Run(ctx context.Context) {
	for {
		for r.runOne(ctx) {
		}
		select {
		case <-ctx.Done():
			return
		case <-r.wake:
		case <-r.Clock.After(time.Second):
		}
	}
}

// RunPending executes all currently accepted actions (tests).
func (r *Runner) RunPending(ctx context.Context) {
	for r.runOne(ctx) {
	}
}

func (r *Runner) runOne(ctx context.Context) bool {
	var rows []sqlite.ActionRow
	if err := r.DB.View(ctx, func(tx *sqlite.Tx) error {
		var e error
		rows, e = tx.ListActions(resources.ActionAccepted, "")
		return e
	}); err != nil || len(rows) == 0 {
		return false
	}
	row := rows[0]
	var a resources.Action
	if err := json.Unmarshal(row.Body, &a); err != nil {
		return false
	}
	// TTL on the monotonic clock: never compare wall-clock times.
	if time.Duration(r.Clock.Mono()-time.Duration(row.AcceptedAtMono)) > time.Duration(row.TTLSeconds)*time.Second {
		row.State, row.Reason = resources.ActionExpired, ReasonTTLElapsed
		_ = r.finish(ctx, row, nil)
		return true
	}
	row.State = resources.ActionRunning
	if err := r.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		if err := tx.UpdateAction(row); err != nil {
			return err
		}
		return reconcile.RepublishLastAction(tx, row.TargetKind, row.TargetName)
	}); err != nil {
		return false
	}
	faults.Point("action:running")
	h := r.Handlers[row.Kind]
	checkpoint := func(v any) error {
		cp := map[string]any{}
		_ = json.Unmarshal(row.Checkpoint, &cp)
		b, _ := json.Marshal(v)
		var add map[string]any
		_ = json.Unmarshal(b, &add)
		for k, x := range add {
			cp[k] = x
		}
		row.Checkpoint, _ = json.Marshal(cp)
		return r.DB.Tx(ctx, func(tx *sqlite.Tx) error { return tx.UpdateAction(row) })
	}
	result, err := h.Run(ctx, a, checkpoint)
	faults.Point("action:pre-result")
	var rj *Rejection
	switch {
	case errors.As(err, &rj):
		row.State, row.Reason = resources.ActionRejected, rj.Error()
	case err != nil:
		row.State, row.Reason = resources.ActionFailed, err.Error()
	default:
		row.State, row.Reason = resources.ActionSucceeded, ""
	}
	_ = r.finish(ctx, row, result)
	return true
}

func (r *Runner) finish(ctx context.Context, row sqlite.ActionRow, result any) error {
	if result != nil {
		b, err := json.Marshal(result)
		if err != nil {
			return err
		}
		row.Result = b
	}
	row.FinishedAt = r.Clock.Now().UTC().Format(time.RFC3339)
	code := map[string]string{resources.ActionSucceeded: resources.EvActionSucceeded, resources.ActionFailed: resources.EvActionFailed,
		resources.ActionExpired: resources.EvActionExpired, resources.ActionRejected: resources.EvActionRejected}[row.State]
	err := r.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		if err := tx.UpdateAction(row); err != nil {
			return err
		}
		if code != "" {
			if err := reconcile.AppendEvent(tx, code, row.TargetKind, row.TargetName, row.Kind+" "+row.ID, map[string]any{"action": row.ID, "reason": row.Reason}); err != nil {
				return err
			}
		}
		return reconcile.RepublishLastAction(tx, row.TargetKind, row.TargetName)
	})
	if err == nil && r.OnFinish != nil {
		var a resources.Action
		_ = json.Unmarshal(row.Body, &a)
		r.OnFinish(a, row.State)
	}
	return err
}

// DecodeStrictRaw decodes preconditions or params strictly; empty input is
// treated as {}.
func DecodeStrictRaw(raw json.RawMessage, out any) error {
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = json.RawMessage(`{}`)
	}
	if err := resources.DecodeStrict(raw, out); err != nil {
		return fmt.Errorf("%w", err)
	}
	return nil
}

// Complete finishes an action still Running whose handler tracked it past
// a restart (Recover returned Running). It does nothing for an action in
// another state.
func (r *Runner) Complete(ctx context.Context, id, state, reason string, result any) error {
	var row sqlite.ActionRow
	if err := r.DB.View(ctx, func(tx *sqlite.Tx) error {
		var e error
		row, e = tx.GetAction(id)
		return e
	}); err != nil {
		return err
	}
	if row.State != resources.ActionRunning {
		return nil
	}
	row.State, row.Reason = state, reason
	return r.finish(ctx, row, result)
}
