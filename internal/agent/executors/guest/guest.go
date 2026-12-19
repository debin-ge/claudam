// Package guest is the Guest Agent executor (04 §4.4; 01 §6.8 invariant
// 12): agent/exec with the input on stdin, polling for the result, a hard
// timeout per call kind and an output limit. The input is never logged.
package guest

import (
	"context"
	"time"

	"claudam/internal/agent/executors/pve"
	"claudam/internal/agent/invariants"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
)

// Executor runs guest commands.
type Executor struct {
	PVE   *pve.Client
	Clock reconcile.Clock
	// Timeout overrides the call kind's timeout when shorter (tests).
	Timeout func(kind string) time.Duration
}

// Call is one guest command.
type Call struct {
	VMID  int
	Kind  string // resources.GuestCall*
	Argv  []string
	Stdin []byte
	// DeliveredWork marks a work VM that was delivered; Explicit marks a
	// call the operator asked for (Verify includeWork).
	DeliveredWork, Explicit bool
}

// Result of a finished command. Output beyond the limit is cut and
// Truncated set; callers parsing it treat that as unparseable.
type Result struct {
	ExitCode  int
	Stdout    []byte
	Stderr    string
	Truncated bool
}

func (x *Executor) timeout(kind string) time.Duration {
	d := resources.GuestCallTimeout(kind)
	if x.Timeout != nil {
		if o := x.Timeout(kind); o > 0 && o < d {
			d = o
		}
	}
	return d
}

// Run executes c and waits for it within the kind's hard timeout.
func (x *Executor) Run(ctx context.Context, c Call) (Result, error) {
	timeout := x.timeout(c.Kind)
	if err := invariants.Inv12GuestCall(c.Kind, timeout, invariants.GuestOutputLimit, len(c.Stdin), c.DeliveredWork, c.Explicit); err != nil {
		return Result{}, err
	}
	var stdin []byte
	if len(c.Stdin) > 0 {
		stdin = c.Stdin
	}
	st, err := x.PVE.Exec(ctx, x.Clock, c.VMID, c.Argv, stdin, timeout, invariants.GuestOutputLimit)
	if err != nil {
		return Result{}, err
	}
	return Result{ExitCode: st.ExitCode, Stdout: []byte(st.Stdout), Stderr: st.Stderr, Truncated: st.Truncated}, nil
}

// WaitReady waits for the Guest Agent to answer (02 §9: gateway 180 s,
// work and build VMs 300 s).
func (x *Executor) WaitReady(ctx context.Context, vmid int, timeout time.Duration) error {
	return x.PVE.WaitGuest(ctx, x.Clock, vmid, timeout)
}
