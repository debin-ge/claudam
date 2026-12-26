package credential

import (
	"context"
	"errors"
	"time"
)

// Limits of a Gate (03 §4.9, 12 §5). One hash takes 64 MiB and
// claudam-control has 512 MiB in all, while the login rate limits only
// count failures that were already computed: without a gate a burst of
// logins would run them all at once.
const (
	GateRunning = 2
	GateWaiting = 8
	GateWait    = 5 * time.Second
)

// ErrBusy means a hash was not computed: too many wait already, or the
// wait was over. It says nothing about the password.
var ErrBusy = errors.New("too many password computations at once")

// Gate bounds how many argon2 computations run and wait at a time. The
// web admin and the user portal each have their own, so that neither can
// keep the other from logging in.
type Gate struct {
	slots chan struct{} // held while computing
	queue chan struct{} // held while computing or waiting
	wait  time.Duration
}

// NewGate returns a gate with the limits above.
func NewGate() *Gate { return newGate(GateRunning, GateWaiting, GateWait) }

func newGate(running, waiting int, wait time.Duration) *Gate {
	return &Gate{slots: make(chan struct{}, running), queue: make(chan struct{}, running+waiting), wait: wait}
}

// Do runs fn when a slot is free, waiting for one at most the gate's wait.
// It returns ErrBusy without running fn when the queue is full or the wait
// is over, and ctx's error when that ends first.
func (g *Gate) Do(ctx context.Context, fn func()) error {
	select {
	case g.queue <- struct{}{}:
	default:
		return ErrBusy
	}
	defer func() { <-g.queue }()
	t := time.NewTimer(g.wait)
	defer t.Stop()
	select {
	case g.slots <- struct{}{}:
	case <-t.C:
		return ErrBusy
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-g.slots }()
	fn()
	return nil
}
