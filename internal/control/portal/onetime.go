package portal

import (
	"crypto/rand"
	"crypto/subtle"
	"fmt"
	"math/big"
	"sync"
	"time"
)

// What a mailed link or code stands for is kept in memory only, by the
// SHA-256 of the secret and on the monotonic clock (12 §3.2). A restart
// forgets it all; the user asks again.
const (
	linkLife = 30 * time.Minute
	codeLife = 10 * time.Minute
	// codeTries wrong answers end a code.
	codeTries = 5
	// oneTimeMax entries per kind. Beyond it the source with the most of
	// them loses its oldest, so that nobody can push out everyone else's.
	oneTimeMax = 1000
)

// oneTime holds the open links of one purpose. All live equally long.
type oneTime[T any] struct {
	life time.Duration

	mu sync.Mutex
	m  map[string]oneTimeItem[T]
}

type oneTimeItem[T any] struct {
	value  T
	source string
	until  time.Duration
}

func newOneTime[T any](life time.Duration) *oneTime[T] {
	return &oneTime[T]{life: life, m: map[string]oneTimeItem[T]{}}
}

func (o *oneTime[T]) put(secret string, v T, source string, mono time.Duration) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.sweepLocked(mono)
	if len(o.m) >= oneTimeMax {
		n := map[string]int{}
		for _, x := range o.m {
			n[x.source]++
		}
		victim, found := "", false
		for k, x := range o.m {
			v := o.m[victim]
			if !found || n[x.source] > n[v.source] || (n[x.source] == n[v.source] && x.until < v.until) {
				victim, found = k, true
			}
		}
		delete(o.m, victim)
	}
	o.m[string(digest(secret))] = oneTimeItem[T]{value: v, source: source, until: mono + o.life}
}

// peek looks without using it up.
func (o *oneTime[T]) peek(secret string, mono time.Duration) (T, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	x, ok := o.m[string(digest(secret))]
	if !ok || mono >= x.until {
		var none T
		return none, false
	}
	return x.value, true
}

// take uses it up: of several requests with the same secret, one gets it.
func (o *oneTime[T]) take(secret string, mono time.Duration) (T, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	k := string(digest(secret))
	x, ok := o.m[k]
	delete(o.m, k)
	if !ok || mono >= x.until {
		var none T
		return none, false
	}
	return x.value, true
}

// drop forgets every entry the function picks.
func (o *oneTime[T]) drop(pick func(T) bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for k, x := range o.m {
		if pick(x.value) {
			delete(o.m, k)
		}
	}
}

func (o *oneTime[T]) sweep(mono time.Duration) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.sweepLocked(mono)
}

func (o *oneTime[T]) sweepLocked(mono time.Duration) {
	for k, x := range o.m {
		if mono >= x.until {
			delete(o.m, k)
		}
	}
}

// codes holds mailed six-digit codes, one for each key: what it is for and
// whose it is.
type codes struct {
	mu sync.Mutex
	m  map[string]*code
}

type code struct {
	sum   []byte
	tries int
	until time.Duration
}

func newCodes() *codes { return &codes{m: map[string]*code{}} }

// issue makes the code for key, good for life; an earlier one stops
// working.
func (x *codes) issue(key string, life, mono time.Duration) (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", err
	}
	v := fmt.Sprintf("%06d", n)
	x.mu.Lock()
	defer x.mu.Unlock()
	x.sweepLocked(mono)
	if _, again := x.m[key]; !again && len(x.m) >= oneTimeMax {
		oldest := ""
		for k, c := range x.m {
			if oldest == "" || c.until < x.m[oldest].until {
				oldest = k
			}
		}
		delete(x.m, oldest)
	}
	x.m[key] = &code{sum: digest(key + "\n" + v), until: mono + life}
	return v, nil
}

// check uses the code up when it is right, and after codeTries wrong
// answers.
func (x *codes) check(key, v string, mono time.Duration) bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	c := x.m[key]
	if c == nil || mono >= c.until {
		delete(x.m, key)
		return false
	}
	if subtle.ConstantTimeCompare(c.sum, digest(key+"\n"+v)) == 1 {
		delete(x.m, key)
		return true
	}
	if c.tries++; c.tries >= codeTries {
		delete(x.m, key)
	}
	return false
}

func (x *codes) sweep(mono time.Duration) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.sweepLocked(mono)
}

func (x *codes) sweepLocked(mono time.Duration) {
	for k, c := range x.m {
		if mono >= c.until {
			delete(x.m, k)
		}
	}
}
