package api

import (
	"context"
	"sync"
	"time"

	"claudam/internal/resources"
)

// Login rate limits (03 §4.9, 11 §3.6). Every duration is on the monotonic
// clock: moving the wall clock never ends a lock early.
const (
	// loginFreeFailures failures in a row from one source lock it.
	loginFreeFailures = 5
	loginLockFirst    = 60 * time.Second
	loginLockMax      = 15 * time.Minute
	// globalFailures within globalWindow pause every source.
	globalFailures = 50
	globalWindow   = time.Hour
	globalPause    = 15 * time.Minute
)

// limiter counts the failed logins and reauthentications, per source and
// all together. It lives in memory only: a restart clears it (03 §4.9).
type limiter struct {
	mu  sync.Mutex
	per map[string]*sourceFails
	// recent holds the monotonic times of the failures in the last hour.
	recent      []time.Duration
	pausedUntil time.Duration
}

type sourceFails struct {
	fails     int
	lockUntil time.Duration
	last      time.Duration
}

// forgetAfter drops the count of a source quiet this long: the map does
// not grow with every address that ever failed once.
const forgetAfter = 24 * time.Hour

func newLimiter() *limiter { return &limiter{per: map[string]*sourceFails{}} }

// wait returns how long key is still refused at mono: the longer of its
// own lock and the global pause; 0 when it may try.
func (l *limiter) wait(key string, mono time.Duration) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	w := l.pausedUntil - mono
	if f := l.per[key]; f != nil {
		w = max(w, f.lockUntil-mono)
	}
	return max(w, 0)
}

// limitEvent is an event the caller records once the lock is released.
type limitEvent struct {
	level, code, msg string
	details          map[string]any
}

// fail counts one failure of key at mono. From the fifth in a row the
// source is locked for 60 s, doubling with each further one up to 15
// minutes; the first lock records CP_LOGIN_FAILED. A failure that leaves
// 50 in the last hour pauses every source for 15 minutes, recorded as
// CP_LOGIN_PAUSED (03 §4.9).
func (l *limiter) fail(key string, mono time.Duration) []limitEvent {
	l.mu.Lock()
	defer l.mu.Unlock()
	var evs []limitEvent
	f := l.per[key]
	if f == nil {
		f = &sourceFails{}
		l.per[key] = f
	}
	f.fails++
	f.last = mono
	if f.fails >= loginFreeFailures {
		lock := loginLockFirst
		for i := loginFreeFailures; i < f.fails && lock < loginLockMax; i++ {
			lock *= 2
		}
		lock = min(lock, loginLockMax)
		f.lockUntil = mono + lock
		if f.fails == loginFreeFailures {
			evs = append(evs, limitEvent{resources.LevelWarning, resources.EvCPLoginFailed,
				"logins and reauthentications from " + key + " are refused for a while",
				map[string]any{"source": key, "consecutiveFailures": f.fails, "lockSeconds": int64(lock / time.Second)}})
		}
	}
	l.recent = append(l.recent, mono)
	l.prune(mono)
	if len(l.recent) >= globalFailures {
		if l.pausedUntil <= mono {
			evs = append(evs, limitEvent{resources.LevelCritical, resources.EvCPLoginPaused,
				"every login and reauthentication is paused: too many failures in the last hour",
				map[string]any{"failuresLastHour": len(l.recent), "pauseSeconds": int64(globalPause / time.Second)}})
		}
		l.pausedUntil = mono + globalPause
	}
	return evs
}

// prune drops failures older than the window, and the counts of sources
// that have not failed for a day and are not locked.
func (l *limiter) prune(mono time.Duration) {
	i := 0
	for i < len(l.recent) && mono-l.recent[i] >= globalWindow {
		i++
	}
	l.recent = l.recent[i:]
	for k, f := range l.per {
		if mono-f.last > forgetAfter && mono >= f.lockUntil {
			delete(l.per, k)
		}
	}
}

// succeed clears the count of key.
func (l *limiter) succeed(key string) {
	l.mu.Lock()
	delete(l.per, key)
	l.mu.Unlock()
}

// limitFailed counts a failure and records the events it calls for.
func (s *Server) limitFailed(ctx context.Context, key string) {
	for _, e := range s.limits.fail(key, s.Mono()) {
		if err := s.DB.AddEvent(context.WithoutCancel(ctx), nil, e.level, e.code, "", "", e.msg, e.details); err != nil {
			s.Log.Error("event write failed", "code", e.code, "err", err)
		}
	}
}
