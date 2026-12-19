package reconcile

import (
	"context"
	"sync"
	"time"
)

// Queue is a de-duplicating work queue: a key is handed to at most one
// worker at a time; a key added while being processed is re-delivered after
// Done. Delayed adds use the monotonic clock.
type Queue struct {
	clock Clock

	mu         sync.Mutex
	cond       chan struct{}
	order      []string
	queued     map[string]bool
	processing map[string]bool
	dirty      map[string]bool
	delayed    map[string]time.Duration // key -> due mono
	closed     bool
}

// NewQueue builds a queue.
func NewQueue(clock Clock) *Queue {
	return &Queue{
		clock: clock, cond: make(chan struct{}, 1),
		queued: map[string]bool{}, processing: map[string]bool{}, dirty: map[string]bool{},
		delayed: map[string]time.Duration{},
	}
}

func (q *Queue) signal() {
	select {
	case q.cond <- struct{}{}:
	default:
	}
}

// Add enqueues key now.
func (q *Queue) Add(key string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.delayed, key)
	q.addLocked(key)
}

func (q *Queue) addLocked(key string) {
	if q.processing[key] {
		q.dirty[key] = true
		return
	}
	if q.queued[key] {
		return
	}
	q.queued[key] = true
	q.order = append(q.order, key)
	q.signal()
}

// AddAfter enqueues key after d. An earlier pending deadline wins.
func (q *Queue) AddAfter(key string, d time.Duration) {
	if d <= 0 {
		q.Add(key)
		return
	}
	q.mu.Lock()
	due := q.clock.Mono() + d
	if cur, ok := q.delayed[key]; !ok || due < cur {
		q.delayed[key] = due
	}
	q.mu.Unlock()
	go func() {
		<-q.clock.After(d)
		q.mu.Lock()
		if cur, ok := q.delayed[key]; ok && cur <= q.clock.Mono() {
			delete(q.delayed, key)
			q.addLocked(key)
		}
		q.mu.Unlock()
	}()
}

// Get blocks until a key is available or ctx ends.
func (q *Queue) Get(ctx context.Context) (string, bool) {
	for {
		q.mu.Lock()
		if q.closed {
			q.mu.Unlock()
			return "", false
		}
		if len(q.order) > 0 {
			k := q.order[0]
			q.order = q.order[1:]
			delete(q.queued, k)
			q.processing[k] = true
			if len(q.order) > 0 {
				q.signal()
			}
			q.mu.Unlock()
			return k, true
		}
		q.mu.Unlock()
		select {
		case <-ctx.Done():
			return "", false
		case <-q.cond:
		}
	}
}

// Done marks key processed.
func (q *Queue) Done(key string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.processing, key)
	if q.dirty[key] {
		delete(q.dirty, key)
		q.addLocked(key)
	}
}

// Close stops the queue.
func (q *Queue) Close() {
	q.mu.Lock()
	q.closed = true
	q.mu.Unlock()
	q.signal()
}

// Len returns the number of queued keys.
func (q *Queue) Len() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.order)
}
