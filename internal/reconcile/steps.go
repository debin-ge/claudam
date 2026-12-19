package reconcile

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
)

// Step is one step condition of a controller (01 §4.3).
type Step struct {
	Type         string
	InputsDigest string
	// Check observes, read-only, whether the target of this step is already
	// satisfied for the current inputs.
	Check func(ctx context.Context) (bool, error)
	// Apply makes progress towards the target. It may issue several PVE
	// writes through the Engine.
	Apply func(ctx context.Context) error
	// Details, when set, is attached to the condition once it is True.
	Details func() json.RawMessage
	// OnDone runs (outside any transaction) after the step becomes done.
	OnDone func(ctx context.Context)
}

// StepRunner evaluates steps of one resource in order.
type StepRunner struct {
	E          *Engine
	Kind, Name string
	Generation int64
	Budget     int           // consecutive failures before Failed; 0: policies.retryBudget
	MaxBackoff time.Duration // backoff ceiling; 0: policies.backoffMaxSeconds
	// Prev are the conditions currently published, to keep transition
	// times. A condition whose status changes takes the time it changed:
	// one pass can run several steps and wait on PVE tasks for minutes,
	// so the pass's start time would stamp them all alike (R14, 02 §7).
	Prev []resources.Condition
	// Independent evaluates every step even when an earlier one is not
	// done (HostConfig sections converge independently, 02 §5).
	Independent bool
	// DoneEvent, when set, is recorded once each time a step becomes done
	// for its current inputs; FailedEvent once when a step uses up its
	// retries or meets a Final error. Each goes in the same transaction as
	// the step state, so a crash neither loses nor repeats one (02 §8).
	DoneEvent, FailedEvent string
}

// Outcome is the result of one pass.
type Outcome struct {
	Conditions   []resources.Condition
	AllDone      bool
	Current      string // first step not done
	Blocked      *Error
	Failed       bool
	Paused       bool
	Global       error
	Progress     bool // something was done; requeue now
	RequeueAfter time.Duration
	LastError    string
	// Busy is the VM the current step waits on (04 §4.1), with BusyStep.
	Busy     *resources.VMBusy
	BusyStep string
}

const maxApplyPerPass = 4

// Run evaluates steps in order and acts on the first one not done.
//
// Once a step newly becomes done, the pass ends there (01 §6.2, 08 §7.22):
// the next step not done is reported InProgress, the rest NotEvaluated,
// and Progress asks for an immediate requeue. So the status is published
// after every step, a host action sees the resource busy, and maintenance
// or a new generation takes effect between steps, not after a run of them
// that can take minutes (R14). An Independent runner (HostConfig) still
// looks at every step in one pass.
func (r *StepRunner) Run(ctx context.Context, steps []Step) (Outcome, error) {
	var out Outcome
	states := map[string]sqlite.StepState{}
	if err := r.E.DB.View(ctx, func(tx *sqlite.Tx) error {
		var err error
		states, err = tx.ListSteps(r.Kind, r.Name)
		return err
	}); err != nil {
		return out, err
	}
	budget := r.Budget
	if budget <= 0 {
		budget = r.E.RetryBudget(ctx)
	}
	stopped, incomplete, ended := false, false, false
	for _, s := range steps {
		st := states[s.Type]
		st.Kind, st.Name, st.Step = r.Kind, r.Name, s.Type
		if st.Done && st.InputsDigest == s.InputsDigest {
			out.Conditions = append(out.Conditions, r.cond(s, resources.CondTrue, resources.ReasonDone, "", s.Details))
			continue
		}
		if stopped {
			// Not reached: Unknown, not False (02 §7).
			out.Conditions = append(out.Conditions, r.cond(s, resources.CondUnknown, resources.ReasonNotEvaluated, "", nil))
			continue
		}
		if ended {
			// The step after one done in this pass: it starts in the next
			// pass, queued at once.
			out.Conditions = append(out.Conditions, r.cond(s, resources.CondFalse, resources.ReasonInProgress, "starts in the next pass", nil))
			out.Current, out.Progress = s.Type, true
			stopped, incomplete = true, true
			continue
		}
		c, err := r.runOne(ctx, s, &st, budget, &out)
		if err != nil {
			return out, err
		}
		out.Conditions = append(out.Conditions, c)
		if c.Status != resources.CondTrue {
			stopped = !r.Independent
			if !incomplete {
				out.Current = s.Type
			}
			incomplete = true
			continue
		}
		ended = !r.Independent
	}
	out.AllDone = !incomplete
	return out, nil
}

func (r *StepRunner) runOne(ctx context.Context, s Step, st *sqlite.StepState, budget int, out *Outcome) (resources.Condition, error) {
	for attempt := 0; ; attempt++ {
		ok, err := s.Check(ctx)
		if err == nil && ok {
			wasFailed := st.FailStreak >= budget
			st.Done, st.InputsDigest, st.FailStreak, st.NextAttemptAtMono = true, s.InputsDigest, 0, 0
			st.LastError, st.LastErrorClass, st.LastDetails = "", "", ""
			if err := r.E.DB.Tx(ctx, func(tx *sqlite.Tx) error {
				if err := tx.PutStep(*st); err != nil {
					return err
				}
				return r.event(tx, r.DoneEvent, s.Type, "is done", "")
			}); err != nil {
				return resources.Condition{}, err
			}
			if s.OnDone != nil {
				s.OnDone(ctx)
			}
			if wasFailed || attempt > 0 {
				out.Progress = true
			}
			return r.cond(s, resources.CondTrue, resources.ReasonDone, "", s.Details), nil
		}
		if err == nil {
			// Not satisfied: decide whether to act.
			if st.Done {
				// Was done for other inputs or the object went away.
				st.Done = false
				if e := r.E.DB.Tx(ctx, func(tx *sqlite.Tx) error { return tx.PutStep(*st) }); e != nil {
					return resources.Condition{}, e
				}
			}
			if st.FailStreak >= budget {
				out.Failed = true
				return withDetails(r.cond(s, resources.CondFalse, failedReason(r, s.Type, st.LastErrorClass), st.LastError, nil), st.LastDetails), nil
			}
			if r.E.Paused != nil && r.E.Paused() {
				out.Paused = true
				return r.cond(s, resources.CondFalse, resources.ReasonPaused, "", nil), nil
			}
			if d, gerr := r.E.GlobalHold(); gerr != nil {
				out.Global = gerr
				out.RequeueAfter = max(d, time.Second)
				return r.cond(s, resources.CondFalse, resources.ReasonWaitingForHost, gerr.Error(), nil), nil
			}
			if wait := time.Duration(st.NextAttemptAtMono) - r.E.Clock.Mono(); st.NextAttemptAtMono > 0 && wait > 0 {
				out.RequeueAfter = wait
				_, reason, _ := strings.Cut(st.LastErrorClass, ":")
				return withDetails(r.cond(s, resources.CondFalse, r.reasonFor(s.Type, st.LastErrorClass, reason), st.LastError, nil), st.LastDetails), nil
			}
			if attempt >= maxApplyPerPass {
				// Applied without error, yet the observation still does
				// not hold: a step failure with backoff and budget, never
				// an immediate retry (01 §7; R3 re-applied SDN every 2 s).
				return r.failure(ctx, s, st, budget,
					Transient("", "applied %d times without error but the step is still not satisfied", attempt), out)
			}
			err = s.Apply(ctx)
			// Apply may have reset this step's failure count
			// (ResetStepStreak); the stored row is the truth.
			if e := r.E.DB.View(ctx, func(tx *sqlite.Tx) error {
				cur, gerr := tx.GetStep(r.Kind, r.Name, s.Type)
				st.FailStreak, st.NextAttemptAtMono = cur.FailStreak, cur.NextAttemptAtMono
				return gerr
			}); e != nil {
				return resources.Condition{}, e
			}
			if err == nil {
				r.E.ClearGlobal()
				continue
			}
		}
		return r.failure(ctx, s, st, budget, err, out)
	}
}

func (r *StepRunner) failure(ctx context.Context, s Step, st *sqlite.StepState, budget int, err error, out *Outcome) (resources.Condition, error) {
	msg := redact(err.Error())
	out.LastError = msg
	switch ClassOf(err) {
	case ClassGlobal:
		r.E.ReportGlobal(err)
		out.Global = err
		d, _ := r.E.GlobalHold()
		out.RequeueAfter = max(d, time.Second)
		// A step-specific reason (HostNetworkFault on ProxyVerified)
		// is kept; otherwise WaitingForHost.
		reason := resources.ReasonWaitingForHost
		if rs := ReasonOf(err); rs != "" && resources.ReasonAllowed(r.Kind, s.Type, resources.CondFalse, rs) {
			reason = rs
		}
		return r.cond(s, resources.CondFalse, reason, msg, nil), nil
	case ClassPaused:
		out.Paused = true
		return r.cond(s, resources.CondFalse, resources.ReasonPaused, "", nil), nil
	case ClassBlocked:
		var e *Error
		e, _ = err.(*Error)
		if e == nil {
			e = &Error{Class: ClassBlocked, Reason: ReasonOf(err), Msg: msg}
		}
		out.Blocked = e
		c := r.cond(s, resources.CondFalse, r.reasonFor(s.Type, string(ClassBlocked), e.Reason), msg, nil)
		if len(e.Details) > 0 {
			c.Details, _ = json.Marshal(e.Details)
		}
		return c, nil
	case ClassInProgress:
		out.RequeueAfter = 5 * time.Second
		c := r.cond(s, resources.CondFalse, resources.ReasonInProgress, msg, nil)
		var e *Error
		if errors.As(err, &e) && e.Msg != "" && e.Err == nil {
			c.Message = redact(e.Msg)
		}
		if b, ok := BusyOf(err); ok {
			c.Details, _ = json.Marshal(map[string]any{"busy": b})
			out.Busy, out.BusyStep = &b, s.Type
		}
		return c, nil
	}
	if ctx.Err() != nil {
		return resources.Condition{}, ctx.Err()
	}
	st.LastDetails = detailsOf(err)
	if IsFinal(err) {
		st.FailStreak, st.NextAttemptAtMono, st.Done = budget, 0, false
		st.LastErrorClass, st.LastError = finalClassPrefix+ReasonOf(err), msg
		if e := r.E.DB.Tx(ctx, func(tx *sqlite.Tx) error {
			if err := tx.PutStep(*st); err != nil {
				return err
			}
			return r.event(tx, r.FailedEvent, s.Type, "failed", failedReason(r, s.Type, st.LastErrorClass))
		}); e != nil {
			return resources.Condition{}, e
		}
		out.Failed = true
		return withDetails(r.cond(s, resources.CondFalse, failedReason(r, s.Type, st.LastErrorClass), msg, nil), st.LastDetails), nil
	}
	st.FailStreak++
	maxBackoff := r.MaxBackoff
	if maxBackoff <= 0 {
		maxBackoff = r.E.BackoffMax(ctx)
	}
	backoff := resources.StepBackoff(st.FailStreak, maxBackoff)
	st.NextAttemptAtMono = int64(r.E.Clock.Mono() + backoff)
	// The reason is kept with the class so passes waiting out the backoff
	// keep reporting it.
	st.LastErrorClass, st.LastError = string(ClassTransient), msg
	if reason := ReasonOf(err); reason != "" {
		st.LastErrorClass += ":" + reason
	}
	st.Done = false
	if e := r.E.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		if err := tx.PutStep(*st); err != nil {
			return err
		}
		if st.FailStreak != budget {
			return nil
		}
		// The failure that uses up the budget: once.
		return r.event(tx, r.FailedEvent, s.Type, "failed", resources.ReasonRetryBudgetExhausted)
	}); e != nil {
		return resources.Condition{}, e
	}
	if st.FailStreak >= budget {
		out.Failed = true
		return withDetails(r.cond(s, resources.CondFalse, resources.ReasonRetryBudgetExhausted, msg, nil), st.LastDetails), nil
	}
	out.RequeueAfter = backoff
	return withDetails(r.cond(s, resources.CondFalse, r.reasonFor(s.Type, string(ClassTransient), ReasonOf(err)), msg, nil), st.LastDetails), nil
}

// detailsOf serializes the details a step failure carries ("" for none).
// They are stored with the error and stay on the condition while the step
// backs off or is Failed (02 §7.2).
func detailsOf(err error) string {
	var e *Error
	if !errors.As(err, &e) || len(e.Details) == 0 {
		return ""
	}
	b, merr := json.Marshal(e.Details)
	if merr != nil {
		return ""
	}
	return string(b)
}

func withDetails(c resources.Condition, raw string) resources.Condition {
	if raw != "" {
		c.Details = json.RawMessage(raw)
	}
	return c
}

// event records a step event (02 §8) when the runner has a code for it.
// The reason, not the error message, goes in the details.
func (r *StepRunner) event(tx *sqlite.Tx, code, step, what, reason string) error {
	if code == "" {
		return nil
	}
	details := map[string]any{"step": step, "generation": r.Generation}
	if reason != "" {
		details["reason"] = reason
	}
	return AppendEvent(tx, code, r.Kind, r.Name, "step "+step+" of "+r.Name+" "+what, details)
}

// HeldClassPrefix marks, in the stored error class, a step result a
// controller holds until the step's inputs change or Retry (a proxy check
// that blamed the proxy is not repeated on every pass). Retry with scope
// Steps clears it.
const HeldClassPrefix = "Held:"

// finalClassPrefix marks, in the stored error class, a Final failure and
// its reason, so later passes keep reporting that reason.
const finalClassPrefix = "Final:"

// failedReason is the reason of a step in Failed: a Final failure keeps
// its own reason, otherwise RetryBudgetExhausted.
func failedReason(r *StepRunner, condType, class string) string {
	if reason, ok := strings.CutPrefix(class, finalClassPrefix); ok && resources.ReasonAllowed(r.Kind, condType, resources.CondFalse, reason) {
		return reason
	}
	return resources.ReasonRetryBudgetExhausted
}

// reasonFor picks a reason code allowed for the condition (02 §7).
func (r *StepRunner) reasonFor(condType, class, reason string) string {
	if reason != "" && resources.ReasonAllowed(r.Kind, condType, resources.CondFalse, reason) {
		return reason
	}
	return resources.ReasonInProgress
}

func (r *StepRunner) cond(s Step, status, reason, msg string, details func() json.RawMessage) resources.Condition {
	c := resources.Condition{Type: s.Type, Class: resources.ClassStep, Status: status, Reason: reason, Message: msg,
		ObservedGeneration: r.Generation, InputsDigest: s.InputsDigest}
	if details != nil && status == resources.CondTrue {
		c.Details = details()
	}
	for _, p := range r.Prev {
		if p.Type == c.Type && p.Status == c.Status {
			c.LastTransitionTime = p.LastTransitionTime
		}
	}
	if c.LastTransitionTime == "" {
		c.LastTransitionTime = r.E.Clock.Now().UTC().Format(time.RFC3339)
	}
	return c
}

// Invalidate marks steps not done (object vanished, incarnation changed).
func (e *Engine) Invalidate(ctx context.Context, kind, name string, steps ...string) error {
	return e.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		for _, s := range steps {
			st, err := tx.GetStep(kind, name, s)
			if err != nil {
				return err
			}
			if !st.Done {
				continue
			}
			st.Done = false
			if err := tx.PutStep(st); err != nil {
				return err
			}
		}
		return nil
	})
}

// ResetStepStreak resets a step's consecutive failure count, for a step
// that counts its failures in finer units (WorkSoftwareInstalled resets it
// each time an item is installed, 04 §7.3a). The runner rereads the row
// after Apply.
func ResetStepStreak(tx *sqlite.Tx, kind, name, step string) error {
	st, err := tx.GetStep(kind, name, step)
	if err != nil || st.FailStreak == 0 {
		return err
	}
	st.FailStreak = 0
	return tx.PutStep(st)
}

// ClearFailures resets the consecutive failure counters of a resource
// (Retry action with scope Steps).
func (e *Engine) ClearFailures(ctx context.Context, tx *sqlite.Tx, kind, name string) error {
	steps, err := tx.ListSteps(kind, name)
	if err != nil {
		return err
	}
	for _, st := range steps {
		held := strings.HasPrefix(st.LastErrorClass, HeldClassPrefix)
		if st.FailStreak == 0 && st.NextAttemptAtMono == 0 && !held {
			continue
		}
		st.FailStreak, st.NextAttemptAtMono = 0, 0
		if held {
			st.LastErrorClass, st.LastError = "", ""
		}
		if err := tx.PutStep(st); err != nil {
			return err
		}
	}
	return nil
}

// WriteStatus serializes a status value and stores it with the
// same-bytes-no-write rule.
func WriteStatus(tx *sqlite.Tx, kind, name string, observedGeneration int64, phase string, status any) (bool, error) {
	b, err := json.Marshal(status)
	if err != nil {
		return false, err
	}
	wrote, _, err := tx.WriteStatus(kind, name, observedGeneration, phase, b)
	return wrote, err
}
