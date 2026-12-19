package accesspoint

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"strconv"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"claudam/internal/agent/vault"
	"claudam/internal/control/tenants"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// External check results (03 §4.8).
const (
	ResultPass            = "Pass"
	ResultUnreachable     = "Unreachable"
	ResultHostKeyMismatch = "HostKeyMismatch"
	ResultInconclusive    = "Inconclusive"
)

// Check defaults (03 §3.2a).
const (
	CheckInterval = 10 * time.Minute
	CheckTimeout  = 10 * time.Second
	CheckAttempts = 2
	CheckParallel = 8
	// ReferencePort is dialled first: the firewall transaction's external
	// verification reaches it too (03 §3.3), so not reaching it means this
	// computer's own network is the problem.
	ReferencePort = 8006
)

// Checker tests every Active account's public port from this computer
// (03 §3.2a): an SSH key exchange that must present the tenant's own
// access point host key. Only the Run goroutine checks; Changed only
// queues a host.
type Checker struct {
	DB    *pg.DB
	Vault *vault.Vault
	Log   *slog.Logger
	// Interval, Timeout, Attempts and Parallel override the defaults.
	Interval time.Duration
	Timeout  time.Duration
	Attempts int
	Parallel int
	// HostKey reads the host key a port presents; Reference dials the
	// reference port. Tests replace both.
	HostKey   func(ctx context.Context, addr string, timeout time.Duration) (ssh.PublicKey, error)
	Reference func(ctx context.Context, addr string, timeout time.Duration) error
	Now       func() time.Time
	// Off is CLAUDAM_EXTERNAL_CHECKS=off (03 §3.2a): claudam-control runs
	// on the host, whose own connections never reach the port forwards,
	// so every port would look Unreachable. Nothing is probed and the
	// stored results are cleared.
	Off bool

	mu     sync.Mutex
	queued map[string]bool
	wake   chan struct{}
	last   map[string]map[string]string // host → tenant → last conclusive result
	seen   map[string]apSeen            // host → what the last look at the status found
}

// apSeen is what triggers a check outside the schedule: the forward
// becoming done and accounts becoming Active.
type apSeen struct {
	name      string
	forwarded bool
	active    map[string]bool
}

func (c *Checker) init() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.wake == nil {
		c.wake = make(chan struct{}, 1)
		c.queued = map[string]bool{}
		c.last = map[string]map[string]string{}
		c.seen = map[string]apSeen{}
	}
}

func (c *Checker) log() *slog.Logger {
	if c.Log != nil {
		return c.Log
	}
	return slog.Default()
}

func (c *Checker) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func orDefault[T int | time.Duration](v, def T) T {
	if v <= 0 {
		return def
	}
	return v
}

// Changed queues a host whose AccessPoint status changed (the status
// mirror's hook). It never blocks.
func (c *Checker) Changed(host string) {
	c.init()
	c.mu.Lock()
	c.queued[host] = true
	c.mu.Unlock()
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// Run checks every host now and every Interval, and the queued hosts as
// they come, until ctx ends. With the checks off it only clears the stored
// results and returns.
func (c *Checker) Run(ctx context.Context) {
	c.init()
	if c.Off {
		if err := c.ClearAll(ctx); err != nil && ctx.Err() == nil {
			c.log().Warn("access point external check: clearing the stored results failed", "err", err)
		}
		return
	}
	t := time.NewTicker(orDefault(c.Interval, CheckInterval))
	defer t.Stop()
	c.CheckAll(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.CheckAll(ctx)
		case <-c.wake:
			c.mu.Lock()
			hosts := c.queued
			c.queued = map[string]bool{}
			c.mu.Unlock()
			for h := range hosts {
				if err := c.OnChange(ctx, h); err != nil && ctx.Err() == nil {
					c.log().Warn("access point external check failed", "host", h, "err", err)
				}
			}
		}
	}
}

// ClearAll forgets every stored result: with the checks off the views
// show "never checked" (03 §3.2a), and no CP_ACCESS_* event is recorded.
func (c *Checker) ClearAll(ctx context.Context) error {
	c.init()
	c.mu.Lock()
	c.last = map[string]map[string]string{}
	c.mu.Unlock()
	tag, err := c.DB.Pool.Exec(ctx, `UPDATE hosts SET ap_external_check = NULL WHERE ap_external_check IS NOT NULL`)
	if err == nil && tag.RowsAffected() > 0 {
		c.log().Info("external checks are off; stored access point check results cleared", "hosts", tag.RowsAffected())
	}
	return err
}

// CheckAll checks every Active account of every host.
func (c *Checker) CheckAll(ctx context.Context) {
	c.init()
	if c.Off {
		return
	}
	hosts, err := c.DB.ListHosts(ctx)
	if err != nil {
		c.log().Warn("access point external check: listing hosts failed", "err", err)
		return
	}
	for _, h := range hosts {
		if ctx.Err() != nil {
			return
		}
		if err := c.CheckHost(ctx, h.Name, nil); err != nil && ctx.Err() == nil {
			c.log().Warn("access point external check failed", "host", h.Name, "err", err)
		}
	}
}

// look reads the host's live access point and its Active accounts with
// the port the agent reports for each.
func (c *Checker) look(ctx context.Context, host string) (apSeen, map[string]int, bool, error) {
	ap, err := tenants.LiveAccessPoint(ctx, c.DB.Pool, host)
	if errors.Is(err, pg.ErrNotFound) {
		return apSeen{}, nil, false, nil
	}
	if err != nil || ap.Spec.State != resources.StatePresent {
		return apSeen{}, nil, false, err
	}
	s := apSeen{name: ap.Name, active: map[string]bool{}}
	ports := map[string]int{}
	st, err := c.DB.GetStatus(ctx, host, resources.KindAccessPoint, ap.Name)
	if errors.Is(err, pg.ErrNotFound) {
		return s, ports, true, nil
	}
	if err != nil {
		return s, ports, true, err
	}
	var as resources.AccessPointStatus
	if json.Unmarshal(st.Status, &as) != nil {
		return s, ports, true, nil
	}
	for _, cond := range as.Conditions {
		if cond.Type == resources.CondAccessPointForwarded && cond.IsTrue() {
			s.forwarded = true
		}
	}
	for _, a := range as.Accounts {
		if a.State == resources.AccountActive && a.Port > 0 {
			s.active[a.Tenant] = true
			ports[a.Tenant] = a.Port
		}
	}
	return s, ports, true, nil
}

// OnChange checks what a status change calls for: every Active account
// when AccessPointForwarded has just become done, otherwise the accounts
// that have just become Active (03 §3.2a).
func (c *Checker) OnChange(ctx context.Context, host string) error {
	c.init()
	if c.Off {
		return nil
	}
	now, _, ok, err := c.look(ctx, host)
	if err != nil || !ok {
		return err
	}
	c.mu.Lock()
	prev := c.seen[host]
	c.mu.Unlock()
	if prev.name != now.name {
		prev = apSeen{} // never looked, or a new access point: everything is new
	}
	var only map[string]bool // nil: all of them
	if !now.forwarded || prev.forwarded {
		only = map[string]bool{}
		for id := range now.active {
			if !prev.active[id] {
				only[id] = true
			}
		}
		if len(only) == 0 {
			c.remember(host, now)
			return nil
		}
	}
	return c.CheckHost(ctx, host, only)
}

func (c *Checker) remember(host string, s apSeen) {
	c.mu.Lock()
	c.seen[host] = s
	c.mu.Unlock()
}

// CheckHost runs one round on a host: every Active account, or only those
// in only. Results go to hosts.ap_external_check; a change between passing
// and failing is an event.
func (c *Checker) CheckHost(ctx context.Context, host string, only map[string]bool) error {
	c.init()
	if c.Off {
		return nil
	}
	seen, ports, ok, err := c.look(ctx, host)
	if err != nil {
		return err
	}
	if !ok {
		c.mu.Lock()
		delete(c.seen, host)
		delete(c.last, host)
		c.mu.Unlock()
		_, err := c.DB.Pool.Exec(ctx, `UPDATE hosts SET ap_external_check = NULL WHERE name = $1 AND ap_external_check IS NOT NULL`, host)
		return err
	}
	c.remember(host, seen)
	h, err := c.DB.GetHost(ctx, host)
	if err != nil {
		return err
	}
	old, err := tenants.GetExternalCheck(ctx, c.DB.Pool, host)
	if err != nil {
		return err
	}
	c.seed(host, old)
	todo := map[string]int{}
	for id, p := range ports {
		if only == nil || only[id] {
			todo[id] = p
		}
	}
	results := c.measure(ctx, host, h.Address, todo)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	merged := map[string]string{}
	if only != nil && old != nil {
		for id, r := range old.Accounts {
			if seen.active[id] {
				merged[id] = r
			}
		}
	}
	for id, r := range results {
		merged[id] = r
	}
	b, err := json.Marshal(tenants.ExternalCheck{At: c.now().UTC(), Accounts: merged})
	if err != nil {
		return err
	}
	if _, err := c.DB.Pool.Exec(ctx, `UPDATE hosts SET ap_external_check = $2 WHERE name = $1`, host, b); err != nil {
		return err
	}
	c.events(ctx, host, seen.name, ports, results)
	return nil
}

// seed loads the last conclusive results of a host once.
func (c *Checker) seed(host string, old *tenants.ExternalCheck) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.last[host] != nil {
		return
	}
	m := map[string]string{}
	if old != nil {
		for id, r := range old.Accounts {
			if r != ResultInconclusive {
				m[id] = r
			}
		}
	}
	c.last[host] = m
}

// measure checks the ports in todo (tenant → port) on address.
func (c *Checker) measure(ctx context.Context, host, address string, todo map[string]int) map[string]string {
	out := make(map[string]string, len(todo))
	if len(todo) == 0 {
		return out
	}
	timeout := orDefault(c.Timeout, CheckTimeout)
	ref := c.Reference
	if ref == nil {
		ref = DialReference
	}
	if err := ref(ctx, net.JoinHostPort(address, strconv.Itoa(ReferencePort)), timeout); err != nil {
		for id := range todo {
			out[id] = ResultInconclusive
		}
		return out
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, orDefault(c.Parallel, CheckParallel))
	for id, port := range todo {
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()
			r := c.checkOne(ctx, host, id, net.JoinHostPort(address, strconv.Itoa(port)), timeout)
			mu.Lock()
			out[id] = r
			mu.Unlock()
		}()
	}
	wg.Wait()
	return out
}

func (c *Checker) checkOne(ctx context.Context, host, id, addr string, timeout time.Duration) string {
	want, err := tenants.AccessHostPublicKey(ctx, c.DB.Pool, c.Vault, id)
	if err != nil || want == "" {
		c.log().Warn("access point external check: no host key for tenant", "host", host, "tenant", id)
		return ResultInconclusive
	}
	wk, _, _, _, err := ssh.ParseAuthorizedKey([]byte(want))
	if err != nil {
		return ResultInconclusive
	}
	read := c.HostKey
	if read == nil {
		read = ReadHostKey
	}
	result := ResultUnreachable
	for range orDefault(c.Attempts, CheckAttempts) {
		got, err := read(ctx, addr, timeout)
		if err != nil {
			if ctx.Err() != nil {
				return ResultInconclusive
			}
			continue
		}
		if bytes.Equal(got.Marshal(), wk.Marshal()) {
			return ResultPass
		}
		result = ResultHostKeyMismatch
		break
	}
	return result
}

func failing(r string) bool { return r == ResultUnreachable || r == ResultHostKeyMismatch }

// events records CP_ACCESS_UNREACHABLE and CP_ACCESS_REACHABLE against the
// last conclusive result; an account without one counts as passing.
func (c *Checker) events(ctx context.Context, host, apName string, ports map[string]int, results map[string]string) {
	type ev struct {
		code, id, result string
	}
	var evs []ev
	c.mu.Lock()
	last := c.last[host]
	for id, r := range results {
		if r == ResultInconclusive {
			continue
		}
		prev, had := last[id]
		if !had {
			prev = ResultPass
		}
		switch {
		case !failing(prev) && failing(r):
			evs = append(evs, ev{resources.EvCPAccessUnreachable, id, r})
		case failing(prev) && r == ResultPass:
			evs = append(evs, ev{resources.EvCPAccessReachable, id, r})
		}
		last[id] = r
	}
	// Accounts no longer Active start over when they come back.
	for id := range last {
		if _, ok := ports[id]; !ok {
			delete(last, id)
		}
	}
	c.mu.Unlock()
	for _, e := range evs {
		msg := "access port of tenant " + e.id + " is reachable from outside again"
		if e.code == resources.EvCPAccessUnreachable {
			msg = "access port of tenant " + e.id + " is not reachable from outside: " + e.result
		}
		h := host
		details := map[string]any{"host": host, "tenant": e.id, "port": ports[e.id], "result": e.result}
		if err := c.DB.AddEvent(ctx, &h, resources.EventLevels[e.code], e.code, resources.KindAccessPoint, apName, msg, details); err != nil {
			c.log().Warn("recording event failed", "code", e.code, "err", err)
		}
	}
}

var errHostKeyRead = errors.New("host key read")

// ReadHostKey connects to addr and runs the SSH key exchange far enough to
// read the ed25519 host key; it never authenticates.
func ReadHostKey(ctx context.Context, addr string, timeout time.Duration) (ssh.PublicKey, error) {
	d := net.Dialer{Timeout: timeout}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))
	var got ssh.PublicKey
	cfg := &ssh.ClientConfig{
		User: "claudam-check",
		HostKeyCallback: func(_ string, _ net.Addr, k ssh.PublicKey) error {
			got = k
			return errHostKeyRead
		},
		HostKeyAlgorithms: []string{ssh.KeyAlgoED25519},
		Timeout:           timeout,
	}
	_, _, _, err = ssh.NewClientConn(conn, addr, cfg)
	if got != nil {
		return got, nil
	}
	if err == nil {
		err = errors.New("no host key")
	}
	return nil, err
}

// DialReference opens a TCP connection to addr and closes it.
func DialReference(ctx context.Context, addr string, timeout time.Duration) error {
	d := net.Dialer{Timeout: timeout}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	return conn.Close()
}
