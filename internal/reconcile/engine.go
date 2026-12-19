package reconcile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"claudam/internal/faults"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
)

// TaskState is the observed state of a PVE task.
type TaskState struct {
	Running    bool
	ExitStatus string // "OK" or an error string once stopped
	NotFound   bool   // the task record no longer exists in PVE
}

// TaskClient reads PVE task status.
type TaskClient interface {
	TaskStatus(ctx context.Context, upid string) (TaskState, error)
}

// Engine holds the shared machinery used by all controllers.
type Engine struct {
	DB    *sqlite.DB
	Clock Clock
	Tasks TaskClient
	// Paused reports whether the host pause switch is on (01 §6.6).
	Paused func() bool
	// Policies returns the host's accepted spec.policies (02 §1.3): retry
	// budget, backoff ceiling and flap limit. Nil means the defaults.
	Policies func(ctx context.Context) resources.PoliciesSpec
	// TaskPoll is the PVE task polling interval.
	TaskPoll time.Duration
	// TaskTimeout bounds a single wait for a task (the task keeps running
	// in PVE; the next pass resumes waiting on the same UPID).
	TaskTimeout time.Duration

	serial sync.Mutex  // the single mutation queue (01 §6.1)
	hold   atomic.Bool // agent upgrade: Draining or Trial (04 §11)
	halt   atomic.Pointer[Error]

	gmu         sync.Mutex
	globalUntil time.Duration
	globalErr   error
	globalN     int
}

// Owner identifies the resource on whose behalf an operation runs.
type Owner struct {
	Kind string
	Name string
}

// Op is one PVE write following the fixed flow of 04 §4.1.
type Op struct {
	Name        string // operation name, e.g. tenant.gw.clone
	Owner       Owner
	ObjectType  string // vm, vnet, storage, volume, pool, host
	ObjectID    string
	Incarnation *int64
	// Send issues the request. It returns the task UPID, or "" for
	// synchronous endpoints.
	Send func(ctx context.Context) (string, error)
	// NoIntent skips the intent record for operations that create no
	// object needing ownership evidence (e.g. a config update, power).
	NoIntent bool
}

// ErrTaskFailed is wrapped by Do when a PVE task ends with a non-OK status.
var ErrTaskFailed = errors.New("pve task failed")

// Mutate runs fn holding the serial mutation lock. It refuses while paused
// or while an agent upgrade holds mutations.
func (e *Engine) Mutate(ctx context.Context, fn func(ctx context.Context) error) error {
	if err := e.halted(); err != nil {
		return err
	}
	if e.held() {
		return ErrPaused
	}
	e.serial.Lock()
	defer e.serial.Unlock()
	if err := e.halted(); err != nil {
		return err
	}
	if e.held() {
		return ErrPaused
	}
	return fn(ctx)
}

// Halt refuses every mutation with a Blocked error carrying reason until
// Unhalt (04 §4.2: the WAN bridge changed after an SDN apply). The state is
// derived from observation and not persisted.
func (e *Engine) Halt(reason, msg string) {
	e.halt.Store(&Error{Class: ClassBlocked, Reason: reason, Msg: msg})
}

// Unhalt lets mutations run again.
func (e *Engine) Unhalt() { e.halt.Store(nil) }

// Halted returns the halt error, or nil.
func (e *Engine) Halted() error {
	if err := e.halted(); err != nil {
		return err
	}
	return nil
}

func (e *Engine) halted() *Error { return e.halt.Load() }

func (e *Engine) held() bool {
	return e.hold.Load() || (e.Paused != nil && e.Paused())
}

// Hold stops new mutations (true) or lets them run again (false).
func (e *Engine) Hold(on bool) { e.hold.Store(on) }

// Holding reports whether mutations are held.
func (e *Engine) Holding() bool { return e.hold.Load() }

// Drain holds mutations and waits until the one in flight, if any, has
// finished (04 §11 Draining). On timeout the hold stays and an error is
// returned; the caller decides whether to release it.
func (e *Engine) Drain(ctx context.Context, timeout time.Duration) error {
	e.hold.Store(true)
	start := e.Clock.Mono()
	for {
		if e.serial.TryLock() {
			e.serial.Unlock()
			return nil
		}
		if e.Clock.Mono()-start >= timeout {
			return fmt.Errorf("a mutation is still running after %s", timeout)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-e.Clock.After(100 * time.Millisecond):
		}
	}
}

// Do executes op: intent → send → persist UPID → wait → (caller observes and
// updates conditions). Fault points <op>:pre/:sent/:tracked/:done.
func (e *Engine) Do(ctx context.Context, op Op) error {
	return e.Mutate(ctx, func(ctx context.Context) error { return e.doLocked(ctx, op) })
}

// DoLocked is Do for callers already holding the mutation lock via Mutate
// (multi-request transactions such as SDN).
func (e *Engine) DoLocked(ctx context.Context, op Op) error { return e.doLocked(ctx, op) }

func (e *Engine) doLocked(ctx context.Context, op Op) error {
	var intentID int64
	err := e.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		if !op.NoIntent {
			var err error
			intentID, err = tx.AddIntent(sqlite.Intent{OwnerKind: op.Owner.Kind, OwnerName: op.Owner.Name, Op: op.Name,
				ObjectType: op.ObjectType, ObjectID: op.ObjectID, Incarnation: op.Incarnation})
			if err != nil {
				return err
			}
		}
		return tx.Journal(op.Owner.Kind, op.Owner.Name, op.Name, "start", true, 0, "", op.ObjectType+":"+op.ObjectID)
	})
	if err != nil {
		return err
	}
	faults.Point(op.Name + ":pre")
	start := e.Clock.Mono()
	upid, err := op.Send(ctx)
	if err != nil {
		e.journalEnd(op, false, start, "", err)
		return err
	}
	faults.Point(op.Name + ":sent")
	if upid != "" {
		if intentID == 0 {
			// Tasks must reference an intent; record a resolved one.
			if err := e.DB.Tx(ctx, func(tx *sqlite.Tx) error {
				var err error
				intentID, err = tx.AddIntent(sqlite.Intent{OwnerKind: op.Owner.Kind, OwnerName: op.Owner.Name, Op: op.Name,
					ObjectType: op.ObjectType, ObjectID: op.ObjectID, Incarnation: op.Incarnation})
				if err != nil {
					return err
				}
				return tx.AddTask(upid, intentID)
			}); err != nil {
				return err
			}
		} else if err := e.DB.Tx(ctx, func(tx *sqlite.Tx) error { return tx.AddTask(upid, intentID) }); err != nil {
			return err
		}
		faults.Point(op.Name + ":tracked")
		st, err := e.WaitTask(ctx, upid)
		if err != nil {
			e.journalEnd(op, false, start, upid, err)
			return err
		}
		if st != "OK" {
			e.journalEnd(op, false, start, upid, errors.New(st))
			return Wrap(ClassTransient, "", fmt.Errorf("%w: %s: %s", ErrTaskFailed, op.Name, st))
		}
	}
	faults.Point(op.Name + ":done")
	if intentID != 0 {
		state := sqlite.IntentCommitted
		if op.NoIntent {
			state = sqlite.IntentAborted // bookkeeping-only intent: nothing to own
		}
		if err := e.DB.Tx(ctx, func(tx *sqlite.Tx) error { return tx.ResolveIntent(intentID, state) }); err != nil {
			return err
		}
	}
	e.journalEnd(op, true, start, upid, nil)
	return nil
}

func (e *Engine) journalEnd(op Op, ok bool, start time.Duration, upid string, err error) {
	summary := ""
	if err != nil {
		summary = redact(err.Error())
	}
	_ = e.DB.Tx(context.Background(), func(tx *sqlite.Tx) error {
		return tx.Journal(op.Owner.Kind, op.Owner.Name, op.Name, "end", ok, e.Clock.Mono()-start, upid, summary)
	})
}

// redact bounds error text stored in the journal. Secrets never reach error
// messages in the first place (CLAUDE.md rule 6); this only limits size.
func redact(s string) string {
	if len(s) > 512 {
		return s[:512]
	}
	return s
}

// WaitTask polls a task until it stops; it records the result. It returns
// the exit status ("OK" on success). A missing task is recorded Unknown and
// returned as "unknown".
func (e *Engine) WaitTask(ctx context.Context, upid string) (string, error) {
	poll := e.TaskPoll
	if poll <= 0 {
		poll = time.Second
	}
	limit := e.TaskTimeout
	if limit <= 0 {
		limit = 30 * time.Minute
	}
	deadline := e.Clock.Mono() + limit
	for {
		st, err := e.Tasks.TaskStatus(ctx, upid)
		if err != nil {
			return "", err
		}
		if st.NotFound {
			_ = e.DB.Tx(ctx, func(tx *sqlite.Tx) error { return tx.FinishTask(upid, sqlite.TaskUnknown, "") })
			return "unknown", nil
		}
		if !st.Running {
			state := sqlite.TaskOK
			if st.ExitStatus != "OK" {
				state = sqlite.TaskFailed
			}
			if err := e.DB.Tx(ctx, func(tx *sqlite.Tx) error { return tx.FinishTask(upid, state, st.ExitStatus) }); err != nil {
				return "", err
			}
			return st.ExitStatus, nil
		}
		if e.Clock.Mono() > deadline {
			return "", InProgress("task %s still running", upid)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-e.Clock.After(poll):
		}
	}
}

// Resolution decides the fate of a Pending intent after a restart.
type Resolution int

const (
	// KeepPending: the outcome is not yet known (object locked or an
	// active task targets it).
	KeepPending Resolution = iota
	// Commit: the object was observed.
	Commit
	// Abort: there is certainly no object.
	Abort
)

// ResolvePending finishes Pending intents of owner: tracked tasks still
// running are waited for; the rest are resolved with observe. It returns an
// InProgress error when something is still in flight.
func (e *Engine) ResolvePending(ctx context.Context, owner Owner, observe func(in sqlite.Intent) (Resolution, error)) error {
	var pending []sqlite.Intent
	if err := e.DB.View(ctx, func(tx *sqlite.Tx) error {
		var err error
		pending, err = tx.PendingIntents(owner.Kind, owner.Name)
		return err
	}); err != nil {
		return err
	}
	inFlight := false
	for _, in := range pending {
		var tasks []sqlite.PVETask
		if err := e.DB.View(ctx, func(tx *sqlite.Tx) error {
			var err error
			tasks, err = tx.TasksForIntent(in.ID)
			return err
		}); err != nil {
			return err
		}
		for _, t := range tasks {
			if t.State == sqlite.TaskRunning {
				if _, err := e.WaitTask(ctx, t.UPID); err != nil {
					if ClassOf(err) == ClassInProgress {
						inFlight = true
						continue
					}
					return err
				}
			}
		}
		res, err := observe(in)
		if err != nil {
			return err
		}
		switch res {
		case Commit:
			err = e.DB.Tx(ctx, func(tx *sqlite.Tx) error { return tx.ResolveIntent(in.ID, sqlite.IntentCommitted) })
		case Abort:
			err = e.DB.Tx(ctx, func(tx *sqlite.Tx) error { return tx.ResolveIntent(in.ID, sqlite.IntentAborted) })
		default:
			inFlight = true
		}
		if err != nil {
			return err
		}
	}
	if inFlight {
		return InProgress("an earlier operation of %s/%s is still in progress", owner.Kind, owner.Name)
	}
	return nil
}

// ---------- global backoff ----------

// ReportGlobal records a global transient error; all controllers hold off
// with exponential backoff (5 s → 60 s), doubled per failed attempt after
// a backoff elapsed.
func (e *Engine) ReportGlobal(err error) {
	e.gmu.Lock()
	defer e.gmu.Unlock()
	if e.globalErr != nil && e.globalUntil > e.Clock.Mono() {
		// Still within the backoff: a read that failed meanwhile is not a
		// new attempt.
		e.globalErr = err
		return
	}
	e.globalN++
	d := resources.GlobalBackoffInitial
	for i := 1; i < e.globalN && d < resources.GlobalBackoffMax; i++ {
		d *= 2
	}
	if d > resources.GlobalBackoffMax {
		d = resources.GlobalBackoffMax
	}
	e.globalUntil = e.Clock.Mono() + d
	e.globalErr = err
}

// ClearGlobal resets the global backoff after a successful PVE call.
func (e *Engine) ClearGlobal() {
	e.gmu.Lock()
	e.globalN, e.globalErr, e.globalUntil = 0, nil, 0
	e.gmu.Unlock()
}

// GlobalHold returns how long controllers must wait, and the cause. Once
// the backoff has elapsed the next attempt goes ahead; the error count is
// kept until a call succeeds, so a new failure backs off longer.
func (e *Engine) GlobalHold() (time.Duration, error) {
	e.gmu.Lock()
	defer e.gmu.Unlock()
	if e.globalErr == nil {
		return 0, nil
	}
	d := e.globalUntil - e.Clock.Mono()
	if d <= 0 {
		return 0, nil
	}
	return d, e.globalErr
}

// GlobalCause returns the last global error until a call succeeds
// (ClearGlobal), whether or not its backoff has elapsed; PVEHealthy
// reports it (02 §7.1).
func (e *Engine) GlobalCause() error {
	e.gmu.Lock()
	defer e.gmu.Unlock()
	return e.globalErr
}

// ---------- events ----------

// Event appends an event in its own transaction.
func (e *Engine) Event(ctx context.Context, code string, kind, name, msg string, details map[string]any) {
	_ = e.DB.Tx(ctx, func(tx *sqlite.Tx) error { return AppendEvent(tx, code, kind, name, msg, details) })
}

// AppendEvent appends an event inside a transaction, using the level of
// the event code table (02 §8).
func AppendEvent(tx *sqlite.Tx, code, kind, name, msg string, details map[string]any) error {
	lvl := resources.EventLevels[code]
	if lvl == "" {
		lvl = "Info"
	}
	var d json.RawMessage
	if details != nil {
		d, _ = json.Marshal(details)
	}
	_, err := tx.AppendEvent(sqlite.EventRow{Level: lvl, Code: code, ResourceKind: kind, ResourceName: name, Message: msg, Details: d})
	return err
}
