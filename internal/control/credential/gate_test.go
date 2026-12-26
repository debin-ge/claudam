package credential

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestGateLimits is 06 M14 "密码计算的并发": of 20 at once at most 2 run, 8
// wait and the rest are turned away at once; everything works afterwards.
func TestGateLimits(t *testing.T) {
	g := NewGate()
	g.wait = time.Minute // the waiting ones stay until they are let go
	release := make(chan struct{})
	var running, peak, ran, busy atomic.Int64
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			err := g.Do(context.Background(), func() {
				n := running.Add(1)
				for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
				}
				<-release
				running.Add(-1)
				ran.Add(1)
			})
			if errors.Is(err, ErrBusy) {
				busy.Add(1)
			} else if err != nil {
				t.Error(err)
			}
		})
	}
	deadline := time.Now().Add(10 * time.Second)
	for busy.Load() < 20-GateRunning-GateWaiting && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	close(release)
	wg.Wait()
	if peak.Load() != GateRunning || ran.Load() != GateRunning+GateWaiting || busy.Load() != 20-GateRunning-GateWaiting {
		t.Fatalf("peak %d, ran %d, busy %d", peak.Load(), ran.Load(), busy.Load())
	}
	if err := g.Do(context.Background(), func() {}); err != nil {
		t.Fatalf("afterwards: %v", err)
	}
}

// TestGateWaitEnds: the wait is bounded, and a client that left does not
// keep its place.
func TestGateWaitEnds(t *testing.T) {
	g := newGate(1, 1, 20*time.Millisecond)
	hold, held := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- g.Do(context.Background(), func() { close(held); <-hold }) }()
	<-held
	if err := g.Do(context.Background(), func() { t.Error("ran") }); !errors.Is(err, ErrBusy) {
		t.Fatalf("after the wait: %v", err)
	}
	g.wait = time.Minute
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := g.Do(ctx, func() { t.Error("ran") }); !errors.Is(err, context.Canceled) {
		t.Fatalf("a client that left: %v", err)
	}
	close(hold)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := g.Do(context.Background(), func() {}); err != nil {
		t.Fatalf("afterwards: %v", err)
	}
}
