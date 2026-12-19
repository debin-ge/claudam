// Package reconcile is the agent's reconciliation framework (01 §6): work
// queue, backoff, error classes, step state, intents, PVE task tracking, the
// serial mutation executor and the pause switch.
package reconcile

import (
	"crypto/rand"
	"encoding/hex"
	"strconv"
	"sync"
	"time"
)

// Clock separates wall time (display, retention) from the monotonic clock
// that every safety timeout uses (01 §6, CLAUDE.md).
type Clock interface {
	// Now is wall-clock time, for timestamps only.
	Now() time.Time
	// Mono is the time elapsed on the process monotonic clock.
	Mono() time.Duration
	// After fires after d on the monotonic clock.
	After(d time.Duration) <-chan time.Time
	// Run identifies this monotonic clock. Mono values recorded under
	// another run (an earlier agent process) are not comparable with Mono.
	Run() string
}

// RealClock is the production clock.
type RealClock struct {
	start time.Time
	run   string
}

// NewRealClock starts a monotonic clock now.
func NewRealClock() *RealClock { return &RealClock{start: time.Now(), run: newRun()} }

func newRun() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (c *RealClock) Now() time.Time                         { return time.Now() }
func (c *RealClock) Mono() time.Duration                    { return time.Since(c.start) }
func (c *RealClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

// Run is "" for a zero RealClock (not started with NewRealClock): its
// Mono values are never trusted across records.
func (c *RealClock) Run() string { return c.run }

// FakeClock is a manually advanced clock for tests. Wall time can be moved
// independently of the monotonic clock to simulate clock jumps.
type FakeClock struct {
	mu      sync.Mutex
	wall    time.Time
	mono    time.Duration
	runs    int
	waiters []fakeWaiter
}

type fakeWaiter struct {
	at time.Duration
	ch chan time.Time
}

// NewFakeClock returns a fake clock at the given wall time.
func NewFakeClock(wall time.Time) *FakeClock { return &FakeClock{wall: wall} }

func (c *FakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.wall
}

func (c *FakeClock) Mono() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.mono
}

func (c *FakeClock) Run() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return "fake-" + strconv.Itoa(c.runs)
}

// Restart simulates a new process: the monotonic clock starts again at
// zero under a new run; wall time is unchanged; pending timers are dropped.
func (c *FakeClock) Restart() {
	c.mu.Lock()
	c.mono, c.runs, c.waiters = 0, c.runs+1, nil
	c.mu.Unlock()
}

func (c *FakeClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := make(chan time.Time, 1)
	if d <= 0 {
		ch <- c.wall
		return ch
	}
	c.waiters = append(c.waiters, fakeWaiter{at: c.mono + d, ch: ch})
	return ch
}

// Advance moves both clocks forward by d and fires due timers.
func (c *FakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.mono += d
	c.wall = c.wall.Add(d)
	var keep []fakeWaiter
	for _, w := range c.waiters {
		if w.at <= c.mono {
			w.ch <- c.wall
		} else {
			keep = append(keep, w)
		}
	}
	c.waiters = keep
	c.mu.Unlock()
}

// SetWall moves only the wall clock (simulates an administrator changing
// the system time); monotonic timeouts must not be affected.
func (c *FakeClock) SetWall(t time.Time) {
	c.mu.Lock()
	c.wall = t
	c.mu.Unlock()
}
