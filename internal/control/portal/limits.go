package portal

import (
	"sync"
	"time"
)

// The portal's rate limits (12 §5). They live in memory, on the monotonic
// clock, and are not shared with the web admin's: whatever happens on the
// public login page, the operator can still log in. There is no limit that
// stops everybody, which would hand that switch to anyone.
const (
	sourceRequests  = 300
	sessionRequests = 120

	// Failures in a row from one source lock its logins.
	freeFailures = 5
	lockFirst    = 60 * time.Second
	lockMax      = 15 * time.Minute

	// Failures for one address within an hour pause its password login.
	accountFailures = 10
	accountWindow   = time.Hour
	accountPause    = 15 * time.Minute

	forgetAfter = 24 * time.Hour
)

// windows counts events per key in fixed windows.
type windows struct {
	limit int
	per   time.Duration

	mu    sync.Mutex
	m     map[string]*window
	swept time.Duration
}

type window struct {
	start time.Duration
	n     int
}

func newWindows(limit int, per time.Duration) *windows {
	return &windows{limit: limit, per: per, m: map[string]*window{}}
}

// take counts one event of key and returns 0, or returns how long until
// the next is allowed and counts nothing.
func (w *windows) take(key string, mono time.Duration) time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	if wait := w.waitLocked(key, mono); wait > 0 {
		return wait
	}
	w.m[key].n++
	return 0
}

// wait returns how long until the next event of key is allowed, counting
// nothing.
func (w *windows) wait(key string, mono time.Duration) time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.waitLocked(key, mono)
}

func (w *windows) waitLocked(key string, mono time.Duration) time.Duration {
	if mono-w.swept >= w.per {
		for k, x := range w.m {
			if mono-x.start >= w.per {
				delete(w.m, k)
			}
		}
		w.swept = mono
	}
	x := w.m[key]
	if x == nil || mono-x.start >= w.per {
		x = &window{start: mono}
		w.m[key] = x
	}
	if x.n >= w.limit {
		return x.start + w.per - mono
	}
	return 0
}

// sourceLocks refuses a source after failures in a row, as the web admin
// does (03 §4.9), but without its pause for everyone.
type sourceLocks struct {
	mu sync.Mutex
	m  map[string]*sourceLock
}

type sourceLock struct {
	fails       int
	until, last time.Duration
}

func newSourceLocks() *sourceLocks { return &sourceLocks{m: map[string]*sourceLock{}} }

func (l *sourceLocks) wait(key string, mono time.Duration) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	if x := l.m[key]; x != nil {
		return max(x.until-mono, 0)
	}
	return 0
}

func (l *sourceLocks) fail(key string, mono time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for k, x := range l.m {
		if mono-x.last > forgetAfter {
			delete(l.m, k)
		}
	}
	x := l.m[key]
	if x == nil {
		x = &sourceLock{}
		l.m[key] = x
	}
	x.fails++
	x.last = mono
	if x.fails >= freeFailures {
		lock := lockFirst
		for i := freeFailures; i < x.fails && lock < lockMax; i++ {
			lock *= 2
		}
		x.until = mono + min(lock, lockMax)
	}
}

func (l *sourceLocks) succeed(key string) {
	l.mu.Lock()
	delete(l.m, key)
	l.mu.Unlock()
}

// accountLocks pauses the password login of an address after too many
// failures. It counts the address that was typed, whether or not it has an
// account: a different answer would tell which addresses do.
type accountLocks struct {
	mu sync.Mutex
	m  map[string]*accountLock
}

type accountLock struct {
	fails []time.Duration
	until time.Duration
}

func newAccountLocks() *accountLocks { return &accountLocks{m: map[string]*accountLock{}} }

func (l *accountLocks) wait(emailKey string, mono time.Duration) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	if x := l.m[emailKey]; x != nil {
		return max(x.until-mono, 0)
	}
	return 0
}

func (l *accountLocks) fail(emailKey string, mono time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for k, x := range l.m {
		if x.until <= mono && (len(x.fails) == 0 || mono-x.fails[len(x.fails)-1] >= accountWindow) {
			delete(l.m, k)
		}
	}
	x := l.m[emailKey]
	if x == nil {
		x = &accountLock{}
		l.m[emailKey] = x
	}
	i := 0
	for i < len(x.fails) && mono-x.fails[i] >= accountWindow {
		i++
	}
	x.fails = append(x.fails[i:], mono)
	if len(x.fails) >= accountFailures {
		x.until, x.fails = mono+accountPause, nil
	}
}

// clear forgets an address: its password was reset by mail, so whoever was
// guessing no longer keeps the user out (12 §5).
func (l *accountLocks) clear(emailKey string) {
	l.mu.Lock()
	delete(l.m, emailKey)
	l.mu.Unlock()
}

// The limits on mails with a link or a code (12 §5).
const (
	mailsPerSource     = 10  // an hour
	mailsPerAddress    = 3   // an hour
	mailsPerAddressDay = 10  // a day
	mailsPerSite       = 200 // a day
	// mailsPerForm of these are for mails anybody can set off: the rest is
	// left to people who have an account.
	mailsPerForm = 120
)

// mailClass says who can set a mail off.
type mailClass int

const (
	// mailForm: the registration form, for whatever address is typed.
	mailForm mailClass = iota
	// mailStranger: a password reset for an address without an account. It
	// counts with the form's, and is dropped without a word when they are
	// used up: the answer must not tell that there is no account.
	mailStranger
	// mailAccount: to someone who has an account.
	mailAccount
)

// mailLimits decides on each mail with a link or a code.
type mailLimits struct {
	mu                            sync.Mutex
	source, hour, day, site, form *windows
}

func newMailLimits() *mailLimits {
	const daily = 24 * time.Hour
	return &mailLimits{source: newWindows(mailsPerSource, time.Hour), hour: newWindows(mailsPerAddress, time.Hour),
		day: newWindows(mailsPerAddressDay, daily), site: newWindows(mailsPerSite, daily), form: newWindows(mailsPerForm, daily)}
}

// reachedLimit is a limit for the whole site that the last mail used up.
type reachedLimit struct {
	name  string
	count int
}

// admit decides on one request for a mail. wait: refuse it for so long, the
// same for every address. Otherwise it is accepted, and send says whether
// the mail goes out; wanted is false when there is nothing to send.
func (l *mailLimits) admit(source, emailKey string, class mailClass, wanted bool, mono time.Duration) (send bool, wait time.Duration, reached []reachedLimit) {
	l.mu.Lock()
	defer l.mu.Unlock()
	wait = l.site.wait("", mono)
	if class == mailForm {
		wait = max(wait, l.form.wait("", mono))
	}
	if wait > 0 {
		return false, wait, nil
	}
	if wait = l.source.take(source, mono); wait > 0 {
		return false, wait, nil
	}
	if !wanted || l.hour.wait(emailKey, mono) > 0 || l.day.wait(emailKey, mono) > 0 {
		return false, 0, nil
	}
	if class != mailAccount {
		if l.form.take("", mono) > 0 {
			return false, 0, nil
		}
		if l.form.wait("", mono) > 0 {
			reached = append(reached, reachedLimit{"registration", mailsPerForm})
		}
	}
	l.hour.take(emailKey, mono)
	l.day.take(emailKey, mono)
	l.site.take("", mono)
	if l.site.wait("", mono) > 0 {
		reached = append(reached, reachedLimit{"total", mailsPerSite})
	}
	return true, 0, reached
}
