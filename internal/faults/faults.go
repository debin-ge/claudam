// Package faults provides named fault-injection points (06 §4).
//
// Production code calls Point at each documented location. In production
// builds no hook is installed and Point is a no-op. Tests install a hook with
// Set; test builds of the binaries (build tag fakeresource) also read the
// CLAUDAM_FAULT_POINT environment variable and exit the process at that point,
// which is how the crash-injection runner kills the agent.
package faults

import (
	"sync"
	"sync/atomic"
)

// Crash is the panic value used by in-process hooks to simulate a crash.
type Crash struct{ Point string }

func (c Crash) Error() string { return "injected crash at " + c.Point }

var (
	mu   sync.RWMutex
	hook func(point string)
	seen sync.Map // point -> *atomic.Int64, hit counts for tests
)

// Point marks a fault-injection location.
func Point(name string) {
	v, _ := seen.LoadOrStore(name, new(atomic.Int64))
	v.(*atomic.Int64).Add(1)
	mu.RLock()
	h := hook
	mu.RUnlock()
	if h != nil {
		h(name)
	}
}

// Set installs a hook and returns a function restoring the previous one.
func Set(h func(point string)) (restore func()) {
	mu.Lock()
	prev := hook
	hook = h
	mu.Unlock()
	return func() {
		mu.Lock()
		hook = prev
		mu.Unlock()
	}
}

// CrashAt returns a hook that panics with Crash at the n-th hit (1-based) of
// the given point.
func CrashAt(point string, n int64) func(string) {
	var hits atomic.Int64
	return func(p string) {
		if p != point {
			return
		}
		if hits.Add(1) == n {
			panic(Crash{Point: p})
		}
	}
}

// Hits reports how many times a point has been reached in this process.
func Hits(name string) int64 {
	v, ok := seen.Load(name)
	if !ok {
		return 0
	}
	return v.(*atomic.Int64).Load()
}

// Seen lists every point reached so far in this process.
func Seen() []string {
	var out []string
	seen.Range(func(k, _ any) bool {
		out = append(out, k.(string))
		return true
	})
	return out
}
