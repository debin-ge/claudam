package accesspoint

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"claudam/internal/agent/invariants"
	"claudam/internal/core"
	"claudam/internal/guest/apapi"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
)

// acctBackoff is the run of failed writes of one group's account (04
// §14.7): 5 s doubling to 600 s, in memory only.
type acctBackoff struct {
	streak int
	next   time.Duration // monotonic
	err    string
}

// tenantView is what the accounts need of one group's own Tenant.
type tenantView struct {
	spec      *resources.TenantSpec
	phase     string
	everReady bool
	workPower string
}

// acctView is one declared account with its group's Tenant.
type acctView struct {
	acc    resources.AccessAccount
	tenant tenantView
	// inactive is the Inactive reason (02 §10.1); "" when it is to be
	// written.
	inactive string
	digest   string
	port     int
}

// accountViews reads the Tenant of every declared account and decides
// which are to be written (02 §10.1).
func (c *Controller) accountViews(ctx context.Context, p *ap) ([]acctView, error) {
	out := make([]acctView, 0, len(p.spec.Accounts))
	for _, acc := range p.spec.Accounts {
		v := acctView{acc: acc}
		tv, err := c.tenantView(ctx, acc.Tenant)
		if err != nil {
			return nil, err
		}
		switch {
		case tv == nil:
			v.inactive = "TenantNotFound"
		case tv.spec.State != resources.StatePresent, tv.phase == resources.TenantDeleting, tv.phase == resources.TenantDeleted:
			v.inactive = "TenantDeleting"
		case !tv.everReady:
			v.inactive = "TenantNotDelivered"
		case tv.spec.Work.Incarnation != acc.WorkIncarnation:
			v.inactive = "WorkIncarnationMismatch"
		}
		if tv != nil {
			v.tenant = *tv
			if tv.spec.Slot >= core.MinSlot && tv.spec.Slot <= core.MaxSlot {
				v.port = core.AccessPort(p.spec.Exposure.BasePort, tv.spec.Slot)
			}
		}
		if v.inactive == "" {
			if v.digest, err = apapi.AccountDigestFor(p.spec.Exposure.BasePort, acc, tv.spec); err != nil {
				// A Tenant that cannot carry an account is not delivered.
				v.inactive = "TenantNotDelivered"
			}
		}
		out = append(out, v)
	}
	return out, nil
}

func (c *Controller) tenantView(ctx context.Context, id string) (*tenantView, error) {
	r, err := c.A.DB.GetResource(ctx, resources.KindTenant, id)
	if errors.Is(err, sqlite.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var spec resources.TenantSpec
	if err := json.Unmarshal(r.SpecBytes, &spec); err != nil {
		return nil, err
	}
	tv := &tenantView{spec: &spec}
	if st, err := c.A.DB.GetStatus(ctx, resources.KindTenant, id); err == nil {
		var ts resources.TenantStatus
		if json.Unmarshal(st.Body, &ts) == nil {
			tv.phase, tv.everReady = ts.Phase, ts.EverReady
			if ts.Work != nil {
				tv.workPower = ts.Work.Power
			}
		}
	} else if !errors.Is(err, sqlite.ErrNotFound) {
		return nil, err
	}
	return tv, nil
}

// accounts aligns the accounts on the access point when ready (04 §14.7)
// and reports their states. The condition is nil when the accounts were
// not aligned this pass: AccountsInSync then keeps its previous value.
func (c *Controller) accounts(ctx context.Context, p *ap, prev *resources.AccessPointStatus, ready bool) ([]resources.AccessAccountState, *resources.Condition) {
	a := c.A
	views, err := c.accountViews(ctx, p)
	if err != nil {
		a.Log().Warn("accounts: reading tenants", "accessPoint", p.name, "err", err)
		return keepAccounts(prev), nil
	}
	pat, err := c.loadPatrol(ctx, p.name)
	if err != nil {
		a.Log().Warn("accounts: reading the patrol", "accessPoint", p.name, "err", err)
		return keepAccounts(prev), nil
	}
	if !ready || a.Paused() || a.Engine.Halted() != nil || a.InMaintenance(ctx) {
		return c.accountStates(p, views, pat, nil, false), nil
	}
	// The latest `claudam-ap status` of this incarnation, or one read now (the
	// patrol has not read since the access point was (re)configured).
	inc := p.spec.Incarnation
	var cur *reading
	if pat.Inc == inc && pat.StatusRead && pat.StatusErr == "" {
		r := pat.reading
		cur = &r
	} else {
		st, err := c.apStatus(ctx, p)
		if err != nil {
			a.Log().Info("accounts: claudam-ap status", "accessPoint", p.name, "err", err)
			return c.accountStates(p, views, pat, nil, false), nil
		}
		cur = toReading(st)
		if err := c.storeReading(ctx, p.name, pat.Epoch, inc, cur); err != nil {
			return c.accountStates(p, views, pat, nil, false), nil
		}
	}
	want := map[string]acctView{}
	for _, v := range views {
		if v.inactive == "" {
			want[v.acc.Tenant] = v
		}
	}
	waiting := map[string]bool{}
	changed := false
	stopped := false
	// Deletes first: a slot taken over by another group frees its port.
	ids := make([]string, 0, len(cur.Accounts))
	for id := range cur.Accounts {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if _, keep := want[id]; keep || stopped {
			continue
		}
		if c.inBackoff(p.name, id) {
			continue
		}
		err := c.deleteAccount(ctx, p, id, cur.Accounts[id].Digest)
		if errors.Is(err, reconcile.ErrPaused) || reconcile.ClassOf(err) == reconcile.ClassBlocked {
			stopped = true
			continue
		}
		changed = true
		if err != nil {
			c.failed(p.name, id, err)
			continue
		}
		c.cleared(p.name, id)
	}
	for _, v := range views {
		id := v.acc.Tenant
		if v.inactive != "" || stopped {
			continue
		}
		if s, ok := cur.Accounts[id]; ok && s.Digest == v.digest {
			continue
		}
		if !a.HasSecret(ctx, v.acc.PlatformKey) || !a.HasSecret(ctx, v.acc.HostKey) {
			waiting[id] = true
			continue
		}
		if c.inBackoff(p.name, id) {
			continue
		}
		err := c.putAccount(ctx, p, v)
		if errors.Is(err, reconcile.ErrPaused) || reconcile.ClassOf(err) == reconcile.ClassBlocked {
			stopped = true
			continue
		}
		changed = true
		if err != nil {
			c.failed(p.name, id, err)
			continue
		}
		c.cleared(p.name, id)
		// The relay check right after the write; not when the work VM
		// is off (its result stays).
		if v.tenant.workPower == "running" {
			if res, err := c.relayCheck(ctx, p, id, v.digest); err == nil {
				c.noteRelay(ctx, p, id, res)
			}
		}
	}
	if changed {
		if st, err := c.apStatus(ctx, p); err == nil {
			cur = toReading(st)
			pat2, _ := c.loadPatrol(ctx, p.name)
			if pat2 != nil {
				_ = c.storeReading(ctx, p.name, pat2.Epoch, inc, cur)
			}
		}
	}
	if pat2, err := c.loadPatrol(ctx, p.name); err == nil {
		pat = pat2
	}
	c.pruneBackoff(p.name, want, cur)
	states := c.accountStates(p, views, pat, cur, true)
	for i := range states {
		if waiting[states[i].Tenant] && states[i].State != resources.AccountActive {
			states[i].State, states[i].Reason = resources.AccountPending, "WaitingForSecret"
		}
	}
	if stopped {
		return states, nil
	}
	return states, c.accountsCond(p, prev)
}

// keepAccounts carries the previous account states over.
func keepAccounts(prev *resources.AccessPointStatus) []resources.AccessAccountState {
	if prev.Accounts == nil {
		return []resources.AccessAccountState{}
	}
	return prev.Accounts
}

// accountsCond is AccountsInSync of an aligning pass: false while any
// account write is in its backoff.
func (c *Controller) accountsCond(p *ap, prev *resources.AccessPointStatus) *resources.Condition {
	c.mu.Lock()
	var bad []string
	for id := range c.backoff[p.name] {
		bad = append(bad, id)
	}
	c.mu.Unlock()
	sort.Strings(bad)
	cd := resources.Condition{Type: resources.CondAccountsInSync, Class: resources.ClassHealth, ObservedGeneration: p.gen,
		Status: resources.CondTrue, Reason: resources.ReasonHealthy}
	if len(bad) > 0 {
		cd.Status, cd.Reason = resources.CondFalse, "ApplyFailed"
		cd.Message = fmt.Sprintf("accounts not written: %v", bad)
		cd.Details = rawJSON(map[string]any{"tenants": bad})
	}
	cd = withTransition(cd, prev.Conditions, c.now())
	return &cd
}

// accountStates builds status.accounts (02 §10.2, 04 §14.7). cur is the
// `claudam-ap status` of this pass (nil: the last one the patrol kept); ready:
// the accounts were aligned this pass.
func (c *Controller) accountStates(p *ap, views []acctView, pat *patrol, cur *reading, ready bool) []resources.AccessAccountState {
	if cur == nil && pat.Inc == p.spec.Incarnation && pat.StatusRead && pat.StatusErr == "" {
		r := pat.reading
		cur = &r
	}
	out := make([]resources.AccessAccountState, 0, len(views))
	for _, v := range views {
		id := v.acc.Tenant
		s := resources.AccessAccountState{Tenant: id, Port: v.port, HostKeyVersion: v.acc.HostKey.Version, AccountDigest: v.digest}
		var have apapi.AccountState
		written := false
		if cur != nil {
			have, written = cur.Accounts[id]
			s.SSHD = cur.Services["sshd."+id]
			s.HostKeyFingerprint = have.HostKeyFingerprint
		}
		if r, ok := pat.Relay[id]; ok {
			s.Relay = &resources.RelayCheck{Result: r.Result, At: r.At}
		}
		b := c.backoffOf(p.name, id)
		switch {
		case v.inactive != "":
			s.State, s.Reason = resources.AccountInactive, v.inactive
		case !ready:
			s.State, s.Reason = resources.AccountPending, "AccessPointNotReady"
		case b != nil:
			s.State, s.Reason = resources.AccountFailed, "ApplyFailed"
		case !written || have.Digest != v.digest:
			s.State = resources.AccountPending
		case s.Relay == nil:
			s.State = resources.AccountPending
		case s.Relay.Result == apapi.CheckPass:
			s.State = resources.AccountActive
		default:
			s.State, s.Reason = resources.AccountFailed, s.Relay.Result
		}
		out = append(out, s)
	}
	return out
}

// noteRelay keeps a relay check of the account pass and records
// ACCESS_RELAY_CHECK_FAILED on a change from Pass.
func (c *Controller) noteRelay(ctx context.Context, p *ap, id string, res relayResult) {
	inc := p.spec.Incarnation
	_ = c.A.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		cur, err := readPatrol(tx, p.name)
		if err != nil {
			return err
		}
		if cur.Inc != inc {
			cur = &patrol{Epoch: cur.Epoch, Inc: inc}
		}
		last, had := cur.Relay[id]
		if cur.Relay == nil {
			cur.Relay = map[string]relayResult{}
		}
		cur.Relay[id] = res
		if had && last.Result == apapi.CheckPass && res.Result != apapi.CheckPass {
			if err := reconcile.AppendEvent(tx, resources.EvAccessRelayCheckFailed, kind, p.name,
				"the relay check of "+id+" failed: "+res.Result, map[string]any{"tenant": id, "result": res.Result}); err != nil {
				return err
			}
		}
		return writePatrol(tx, p.name, cur)
	})
}

// ---------- the writes ----------

// putAccount writes one account (04 §14.7): invariant 14 first, then the
// keys from the vault, then `claudam-ap account put` under the serial lock.
func (c *Controller) putAccount(ctx context.Context, p *ap, v acctView) error {
	a := c.A
	id := v.acc.Tenant
	peer := invariants.Peer{Name: id, Spec: v.tenant.spec}
	relay := v.tenant.spec.Gateway.EgressAddress
	if i := strings.IndexByte(relay, '/'); i > 0 {
		relay = relay[:i]
	}
	if err := invariants.Inv14Account(p.id, &p.spec, peer, invariants.APAccountWrite{Tenant: id, Port: v.port,
		RelayAddress: relay, RelayPort: v.tenant.spec.Gateway.Relay.Port,
		PlatformKey: v.acc.PlatformKey, HostKey: v.acc.HostKey}); err != nil {
		return err
	}
	var plat, hostKey resources.SSHPrivateKeyData
	if err := a.SecretData(ctx, v.acc.PlatformKey, &plat); err != nil {
		return fmt.Errorf("platform key of %s is unreadable", id)
	}
	if err := a.SecretData(ctx, v.acc.HostKey, &hostKey); err != nil {
		return fmt.Errorf("host key of %s is unreadable", id)
	}
	in, err := apapi.NewAccountPut(p.spec.Exposure.BasePort, v.acc, v.tenant.spec, plat.PrivateKey, hostKey.PrivateKey)
	if err != nil {
		// The builder's errors name fields, never key material.
		return fmt.Errorf("account input of %s: %v", id, err)
	}
	if in.AccountDigest != v.digest {
		return fmt.Errorf("account digest of %s changed while writing", id)
	}
	stdin, err := apapi.MarshalInput(in)
	if err != nil {
		return fmt.Errorf("account input of %s does not encode", id)
	}
	var out apapi.AccountPutOutput
	err = a.Engine.Mutate(ctx, func(ctx context.Context) error {
		res, err := c.apTool(ctx, p, resources.GuestCallAPAccountPut, []string{"account", "put"}, stdin, &out)
		if err != nil {
			return err
		}
		if res.ExitCode != 0 || !out.OK {
			return fmt.Errorf("claudam-ap account put %s exited %d (stage %s): %s", id, res.ExitCode, out.Stage, firstLine(out.Error))
		}
		return nil
	})
	if err != nil {
		return err
	}
	return c.event(ctx, resources.EvAccessAccountApplied, p.name, "the account of "+id+" was written",
		map[string]any{"tenant": id, "port": v.port, "accountDigest": in.AccountDigest, "changed": out.Changed})
}

// deleteAccount removes one account (04 §14.7) under the serial lock.
func (c *Controller) deleteAccount(ctx context.Context, p *ap, id, digest string) error {
	a := c.A
	stdin, err := apapi.MarshalInput(apapi.TenantInput{Schema: apapi.Schema, Tenant: id})
	if err != nil {
		return err
	}
	var out apapi.AccountDeleteOutput
	err = a.Engine.Mutate(ctx, func(ctx context.Context) error {
		res, err := c.apTool(ctx, p, resources.GuestCallAPAccountDelete, []string{"account", "delete"}, stdin, &out)
		if err != nil {
			return err
		}
		if res.ExitCode != 0 || !out.OK {
			return fmt.Errorf("claudam-ap account delete %s exited %d (stage %s): %s", id, res.ExitCode, out.Stage, firstLine(out.Error))
		}
		return nil
	})
	if err != nil {
		return err
	}
	return c.event(ctx, resources.EvAccessAccountRemoved, p.name, "the account of "+id+" was removed",
		map[string]any{"tenant": id, "accountDigest": digest, "existed": out.Existed})
}

// ---------- the backoff ----------

func (c *Controller) backoffOf(name, id string) *acctBackoff {
	c.mu.Lock()
	defer c.mu.Unlock()
	if b := c.backoff[name][id]; b != nil {
		cp := *b
		return &cp
	}
	return nil
}

func (c *Controller) inBackoff(name, id string) bool {
	b := c.backoffOf(name, id)
	return b != nil && c.A.Clock().Mono() < b.next
}

func (c *Controller) failed(name, id string, err error) {
	c.A.Log().Warn("account write failed", "accessPoint", name, "tenant", id, "err", err)
	c.mu.Lock()
	defer c.mu.Unlock()
	m := c.backoff[name]
	if m == nil {
		m = map[string]*acctBackoff{}
		c.backoff[name] = m
	}
	b := m[id]
	if b == nil {
		b = &acctBackoff{}
		m[id] = b
	}
	b.streak++
	d := resources.AccountBackoffInitial
	for i := 1; i < b.streak && d < resources.AccountBackoffMax; i++ {
		d *= 2
	}
	if d > resources.AccountBackoffMax {
		d = resources.AccountBackoffMax
	}
	b.next, b.err = c.A.Clock().Mono()+d, firstLine(err.Error())
}

func (c *Controller) cleared(name, id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.backoff[name], id)
	if len(c.backoff[name]) == 0 {
		delete(c.backoff, name)
	}
}

// pruneBackoff drops the backoff of accounts that no longer need a write:
// written since, no longer to be written, or gone from the access point.
func (c *Controller) pruneBackoff(name string, want map[string]acctView, cur *reading) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for id := range c.backoff[name] {
		v, wanted := want[id]
		s, there := cur.Accounts[id]
		if (wanted && there && s.Digest == v.digest) || (!wanted && !there) {
			delete(c.backoff[name], id)
		}
	}
	if len(c.backoff[name]) == 0 {
		delete(c.backoff, name)
	}
}
