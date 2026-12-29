// Package meridian reads which subscriptions the Meridian in a work VM is
// logged in to and how much of them is used (docs/13 §6). What it answers is
// the work VM's word: whoever has the VM can make it say anything, so it is
// kept short, shown and nothing else. Nothing is stored or logged.
package meridian

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"claudam/internal/resources"
)

const (
	maxBody    = 64 << 10
	maxHeader  = 16 << 10
	maxItems   = 50
	maxText    = 64
	defaultAll = 10 * time.Second
	// fresh is how long an answer, or that there was none, is given again.
	fresh = 10 * time.Second
	// old is the age from which on a ratio says nothing any more.
	old = 5 * time.Minute
)

// ErrUnreadable: the Meridian did not answer, or not with what is known of
// it.
var ErrUnreadable = errors.New("the Meridian cannot be read")

// Subscriptions is what a Meridian said.
type Subscriptions struct {
	// ObservedAt is when the oldest of the numbers was fetched.
	ObservedAt time.Time
	Items      []Subscription
}

// Subscription is one Claude subscription.
type Subscription struct {
	// ID tells the items of one answer apart, nothing more.
	ID      string
	Name    string
	Current bool
	// Plan and Account are empty while unknown; the address in Account and
	// Name is masked.
	Plan, Account string
	Connected     bool
	FiveHour      *Window
	SevenDay      *Window
}

// Window is one of the limits. Utilization is 0 to 1.
type Window struct {
	Utilization *float64
	ResetsAt    *time.Time
}

// Reader reads Meridians. The zero value is ready to use.
type Reader struct {
	// Now and Timeout are for tests.
	Now     func() time.Time
	Timeout time.Duration

	mu    sync.Mutex
	reads map[string]*read
}

type read struct {
	done chan struct{}
	// Set before done is closed.
	at  time.Time
	out Subscriptions
	err error
}

func (r *Reader) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// Read reads the Meridian at an address. Calls for the same key within ten
// seconds get one answer, and only one read is under way for it.
func (r *Reader) Read(ctx context.Context, key string, at netip.AddrPort) (Subscriptions, error) {
	return r.ReadWithKey(ctx, key, at, resources.MeridianKeyData{})
}

// ReadWithKey uses a cache key scoped to the tenant and work incarnation.
func (r *Reader) ReadWithKey(ctx context.Context, key string, at netip.AddrPort, origin resources.MeridianKeyData) (Subscriptions, error) {
	if origin != (resources.MeridianKeyData{}) && !origin.Valid() {
		return Subscriptions{}, ErrUnreadable
	}
	key += " " + at.String() + " " + origin.Name
	r.mu.Lock()
	for k, x := range r.reads {
		select {
		case <-x.done:
			if age := r.now().Sub(x.at); age >= fresh || age < 0 {
				delete(r.reads, k)
			}
		default:
		}
	}
	x := r.reads[key]
	if x == nil {
		if r.reads == nil {
			r.reads = map[string]*read{}
		}
		x = &read{done: make(chan struct{})}
		r.reads[key] = x
		timeout := r.Timeout
		if timeout == 0 {
			timeout = defaultAll
		}
		// Not cut short by the first who asked: others wait for it too.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
		go func() {
			defer cancel()
			x.out, x.err = r.read(ctx, at, origin)
			r.mu.Lock()
			x.at = r.now()
			r.mu.Unlock()
			close(x.done)
		}()
	}
	r.mu.Unlock()
	select {
	case <-x.done:
		return x.out, x.err
	case <-ctx.Done():
		return Subscriptions{}, ctx.Err()
	}
}

// The answers, as far as they are used (07 §2.39).
type (
	profile struct {
		ID               string `json:"id"`
		Type             string `json:"type"`
		Provider         string `json:"provider"`
		Email            string `json:"email"`
		LoggedIn         bool   `json:"loggedIn"`
		PlanLabel        string `json:"planLabel"`
		PlanName         string `json:"planName"`
		SubscriptionType string `json:"subscriptionType"`
	}
	usage struct {
		ID      string `json:"id"`
		Windows []struct {
			Type        string   `json:"type"`
			Utilization *float64 `json:"utilization"`
			ResetsAt    *float64 `json:"resetsAt"`
		} `json:"windows"`
		FetchedAt *float64 `json:"fetchedAt"`
	}
)

func (r *Reader) read(ctx context.Context, at netip.AddrPort, origin resources.MeridianKeyData) (Subscriptions, error) {
	t := &http.Transport{Proxy: nil, DisableKeepAlives: true, DisableCompression: true, MaxResponseHeaderBytes: maxHeader,
		DialContext: (&net.Dialer{Timeout: 3 * time.Second}).DialContext}
	defer t.CloseIdleConnections()
	c := &http.Client{Transport: t, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	base := "http://" + at.String()
	credential := origin.Key
	if credential != "" {
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM([]byte(origin.CA)) {
			return Subscriptions{}, ErrUnreadable
		}
		t.TLSClientConfig = &tls.Config{RootCAs: roots, ServerName: origin.Name, MinVersion: tls.VersionTLS13}
		base = "https://" + at.String()
	}

	var list struct {
		Profiles []profile `json:"profiles"`
		Active   string    `json:"activeProfile"`
	}
	if err := get(ctx, c, credential, base+"/profiles/list", &list, http.StatusOK); err != nil {
		return Subscriptions{}, err
	}
	if list.Profiles == nil {
		return Subscriptions{}, fmt.Errorf("%w: /profiles/list has no list", ErrUnreadable)
	}
	configured, others := false, false
	for _, p := range list.Profiles {
		if p.chatGPT() {
			others = true
		} else {
			configured = true
		}
	}
	if !configured {
		// Nothing configured: `claude login` alone, which goes by "default".
		p, err := loggedIn(ctx, c, credential, base, others)
		if err != nil {
			return Subscriptions{}, err
		}
		list.Profiles, list.Active = nil, "default"
		if p.LoggedIn {
			list.Profiles = []profile{p}
		}
	}
	var quota struct {
		Profiles []json.RawMessage `json:"profiles"`
	}
	if len(list.Profiles) > 0 {
		if err := get(ctx, c, credential, base+"/v1/usage/quota/all", &quota, http.StatusOK); err != nil {
			return Subscriptions{}, err
		}
	}

	now := r.now().UTC()
	out := Subscriptions{Items: []Subscription{}}
	for _, p := range list.Profiles {
		if !p.subscription() {
			continue
		}
		if len(out.Items) == maxItems {
			break
		}
		s := Subscription{ID: "s" + strconv.Itoa(len(out.Items)+1), Name: short(mask(p.ID)), Current: p.ID == list.Active,
			Plan: short(first(p.PlanLabel, p.PlanName, p.SubscriptionType)), Account: short(mask(p.Email)), Connected: p.LoggedIn}
		for _, raw := range quota.Profiles {
			// An entry of another kind does not spoil the rest.
			var u usage
			if !p.LoggedIn || json.Unmarshal(raw, &u) != nil || u.ID != p.ID {
				continue
			}
			fetched := when(u.FetchedAt)
			known := fetched != nil && now.Sub(*fetched) < old && fetched.Sub(now) < old
			if known {
				if fetched.After(now) { // the VM's clock is a little ahead
					fetched = &now
				}
				if out.ObservedAt.IsZero() || fetched.Before(out.ObservedAt) {
					out.ObservedAt = *fetched
				}
			}
			for _, w := range u.Windows {
				x := Window{ResetsAt: when(w.ResetsAt)}
				if w.Utilization != nil && *w.Utilization >= 0 && known && (x.ResetsAt == nil || x.ResetsAt.After(now)) {
					v := min(*w.Utilization, 1)
					x.Utilization = &v
				}
				switch w.Type {
				case "five_hour":
					s.FiveHour = &x
				case "seven_day":
					s.SevenDay = &x
				}
			}
			break
		}
		out.Items = append(out.Items, s)
	}
	if out.ObservedAt.IsZero() {
		out.ObservedAt = now
	}
	return out, nil
}

func (p profile) chatGPT() bool { return p.Provider == "chatgpt" || p.Type == "chatgpt" }

// subscription: logged in to Claude with an account, not with an API key.
func (p profile) subscription() bool {
	if p.chatGPT() {
		return false
	}
	switch p.Type {
	case "", "claude-max", "oauth-token":
		return true
	}
	return false
}

// loggedIn asks /health who `claude login` logged in; it answers 503 when
// nobody is. others: Meridian serves accounts that are not Claude's, and
// then may have nothing to say about one.
func loggedIn(ctx context.Context, c *http.Client, credential, base string, others bool) (profile, error) {
	var h struct {
		Auth *profile `json:"auth"`
	}
	if err := get(ctx, c, credential, base+"/health", &h, http.StatusOK, http.StatusServiceUnavailable); err != nil {
		return profile{}, err
	}
	switch {
	case h.Auth != nil:
		p := *h.Auth
		p.ID, p.Type, p.Provider = "default", "", ""
		return p, nil
	case others:
		return profile{}, nil
	}
	return profile{}, fmt.Errorf("%w: /health says nothing about the login", ErrUnreadable)
}

func get(ctx context.Context, c *http.Client, credential, url string, v any, statuses ...int) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "claudam")
	if credential != "" {
		req.Header.Set("X-Api-Key", credential)
	}
	res, err := c.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnreadable, err)
	}
	defer res.Body.Close()
	ok := false
	for _, s := range statuses {
		ok = ok || res.StatusCode == s
	}
	if !ok {
		return fmt.Errorf("%w: %s answered %d", ErrUnreadable, req.URL.Path, res.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnreadable, err)
	}
	if len(b) > maxBody {
		return fmt.Errorf("%w: %s answered more than %d bytes", ErrUnreadable, req.URL.Path, maxBody)
	}
	// Not the decoder's words: they can hold what was sent.
	if json.Unmarshal(b, v) != nil {
		return fmt.Errorf("%w: %s did not answer with the JSON that is known of it", ErrUnreadable, req.URL.Path)
	}
	return nil
}

func first(list ...string) string {
	for _, s := range list {
		if strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

// when turns milliseconds into a time; nil for what cannot be one.
func when(ms *float64) *time.Time {
	if ms == nil || *ms <= 0 || *ms > 4e12 {
		return nil
	}
	t := time.UnixMilli(int64(*ms)).UTC()
	return &t
}

var address = regexp.MustCompile(`([^\s@])[^\s@]*@`)

// mask leaves the first character of what stands before an @, and the
// domain.
func mask(s string) string { return address.ReplaceAllString(s, "$1***@") }

// short takes out what does not print and cuts a text to what a page has
// room for.
func short(s string) string {
	r := []rune(strings.TrimSpace(strings.Map(func(c rune) rune {
		if !unicode.IsPrint(c) {
			return -1
		}
		return c
	}, s)))
	if len(r) > maxText {
		r = append(r[:maxText-1], '…')
	}
	return string(r)
}
