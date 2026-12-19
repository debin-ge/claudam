package reconcile

import (
	"errors"
	"fmt"
	"time"

	"claudam/internal/resources"
)

// Class is the error classification of 01 §6.4.
type Class string

const (
	// ClassGlobal: local PVE unreachable, /etc/pve read-only, storage
	// offline. All controllers back off together; no step budget is used.
	ClassGlobal Class = "Global"
	// ClassTransient: one step failed; retried with backoff and counted.
	ClassTransient Class = "Transient"
	// ClassBlocked: waiting for an external change; not retried, not counted.
	ClassBlocked Class = "Blocked"
	// ClassInProgress: the object is locked or has an active task; requeue
	// without counting (04 §4.1).
	ClassInProgress Class = "InProgress"
	// ClassPaused: the host pause switch is on.
	ClassPaused Class = "Paused"
)

// Error carries a class and a reason code from 02.
type Error struct {
	Class  Class
	Reason string
	Msg    string
	Err    error
	// Details are copied into the condition details.
	Details map[string]any
	// Final marks a step failure a retry cannot fix (01 §6.4): the step
	// goes to Failed at once and keeps Reason.
	Final bool
}

func (e *Error) Error() string {
	s := string(e.Class)
	if e.Reason != "" {
		s += " " + e.Reason
	}
	if e.Msg != "" {
		s += ": " + e.Msg
	}
	if e.Err != nil {
		s += ": " + e.Err.Error()
	}
	return s
}

func (e *Error) Unwrap() error { return e.Err }

func mk(c Class, reason, format string, args []any) *Error {
	return &Error{Class: c, Reason: reason, Msg: fmt.Sprintf(format, args...)}
}

// Global builds a global transient error.
func Global(reason, format string, args ...any) *Error { return mk(ClassGlobal, reason, format, args) }

// Transient builds a step-transient error.
func Transient(reason, format string, args ...any) *Error {
	return mk(ClassTransient, reason, format, args)
}

// Final builds a step failure that is not retried (01 §6.4), such as an
// artifact checksum mismatch.
func Final(reason, format string, args ...any) *Error {
	e := mk(ClassTransient, reason, format, args)
	e.Final = true
	return e
}

// IsFinal reports whether err is a Final failure.
func IsFinal(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Final
}

// Blocked builds a blocked error with a reason code.
func Blocked(reason, format string, args ...any) *Error {
	return mk(ClassBlocked, reason, format, args)
}

// InProgress builds an in-progress error.
func InProgress(format string, args ...any) *Error {
	return mk(ClassInProgress, "InProgress", format, args)
}

// BusyOf extracts the busy VM from an in-progress error (04 §4.1); the
// PVE executor puts it into Details["busy"].
func BusyOf(err error) (resources.VMBusy, bool) {
	var e *Error
	if !errors.As(err, &e) || e.Class != ClassInProgress {
		return resources.VMBusy{}, false
	}
	b, ok := e.Details["busy"].(resources.VMBusy)
	return b, ok
}

// ErrPaused is returned by the executor while the host is paused.
var ErrPaused = &Error{Class: ClassPaused, Reason: "Paused", Msg: "host is paused"}

// Wrap classifies an underlying error.
func Wrap(c Class, reason string, err error) *Error {
	return &Error{Class: c, Reason: reason, Err: err}
}

// ClassOf returns the class of err; unclassified errors are transient.
func ClassOf(err error) Class {
	var e *Error
	if errors.As(err, &e) {
		return e.Class
	}
	return ClassTransient
}

// ReasonOf returns the reason code of err, or "".
func ReasonOf(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Reason
	}
	return ""
}

// Result tells the worker what to do with a key after a reconcile.
type Result struct {
	// Requeue immediately (progress was made).
	Requeue bool
	// RequeueAfter schedules another pass.
	RequeueAfter time.Duration
}
