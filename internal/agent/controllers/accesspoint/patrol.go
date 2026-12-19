package accesspoint

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"sort"
	"strconv"
	"time"

	"claudam/internal/guest/apapi"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
)

// The patrol (04 §14.6, §14.7): `claudam-ap status` every 5 minutes, the
// host-side SSH probe of every written account every 5 minutes and the
// relay check `claudam-ap check` every 30 minutes run in the tenants' slow patrol
// loop after the tenants, one access point after the other. The patrol
// only reads: it runs while paused, not during a host action, and only for
// an access point whose first three steps are done and that runs. What it
// saw is kept in meta ap_patrol:<name>; the pass reads it.

// reading is one `claudam-ap status` as the pass needs it.
type reading struct {
	// StatusErr is the AccessPointHealthy reason when the call failed.
	StatusErr    string                        `json:"statusErr,omitempty"`
	StatusMsg    string                        `json:"statusMsg,omitempty"`
	ConfigDigest string                        `json:"configDigest,omitempty"`
	FilesIntact  bool                          `json:"filesIntact,omitempty"`
	Down         []string                      `json:"down,omitempty"`
	Services     map[string]string             `json:"services,omitempty"`
	Accounts     map[string]apapi.AccountState `json:"accounts,omitempty"`
}

// probe is the run of failed host-side probes of one group's sshd.
type probe struct {
	Fails  int    `json:"fails"`
	Reason string `json:"reason,omitempty"` // Unreachable | HostKeyMismatch
}

// relayResult is the last `claudam-ap check` of one account.
type relayResult struct {
	Result string `json:"result"`
	At     string `json:"at"`
	// Digest is the account digest the check ran against.
	Digest string `json:"digest"`
}

// patrol is what the patrol and the account passes last saw of one access
// point.
type patrol struct {
	// Epoch changes whenever a correction, a rebuild or a redone
	// AccessPointConfigured makes what was read meaningless; a read started
	// under another epoch is dropped (as for the gateway, 04 §4.7).
	Epoch int64 `json:"epoch"`
	Inc   int64 `json:"inc"`
	// Stale asks for `claudam-ap status` on the next tick.
	Stale bool `json:"stale,omitempty"`
	// StatusRead: the reading holds a `claudam-ap status` of Inc.
	StatusRead bool `json:"statusRead,omitempty"`
	reading
	Probes map[string]probe       `json:"probes,omitempty"`
	Relay  map[string]relayResult `json:"relay,omitempty"`
}

func metaPatrol(name string) string { return "ap_patrol:" + name }

// patrolDue is when the next checks of an access point are due, on the
// process monotonic clock (not persisted: after a restart the status is
// read at once, probes and relay checks after one interval).
type patrolDue struct{ status, probe, relay time.Duration }

func readPatrol(tx *sqlite.Tx, name string) (*patrol, error) {
	p := &patrol{}
	raw, err := tx.Meta(metaPatrol(name))
	if err != nil || raw == "" {
		return p, err
	}
	return p, json.Unmarshal([]byte(raw), p)
}

func writePatrol(tx *sqlite.Tx, name string, p *patrol) error {
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return tx.SetMeta(metaPatrol(name), string(b))
}

func (c *Controller) loadPatrol(ctx context.Context, name string) (*patrol, error) {
	var p *patrol
	err := c.A.DB.View(ctx, func(tx *sqlite.Tx) error {
		var err error
		p, err = readPatrol(tx, name)
		return err
	})
	return p, err
}

// resetPatrol forgets the last `claudam-ap status` after a change on the access
// point and asks for a new one on the next tick.
func (c *Controller) resetPatrol(ctx context.Context, name string) {
	_ = c.A.DB.Tx(ctx, func(tx *sqlite.Tx) error { return resetPatrolTx(tx, name, false) })
}

// markStale asks for `claudam-ap status` on the next tick and keeps what was
// read.
func (c *Controller) markStale(ctx context.Context, name string) {
	_ = c.A.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		p, err := readPatrol(tx, name)
		if err != nil || p.Stale {
			return err
		}
		p.Stale = true
		return writePatrol(tx, name, p)
	})
}

// resetPatrolTx bumps the epoch and drops the reading; all also drops the
// probe and relay history (a rebuilt access point).
func resetPatrolTx(tx *sqlite.Tx, name string, all bool) error {
	p, err := readPatrol(tx, name)
	if err != nil {
		return err
	}
	if all {
		p = &patrol{Epoch: p.Epoch, Inc: p.Inc}
	}
	p.Epoch++
	p.Stale, p.StatusRead, p.reading = true, false, reading{}
	return writePatrol(tx, name, p)
}

// storeReading keeps a `claudam-ap status` read under epoch for incarnation inc.
func (c *Controller) storeReading(ctx context.Context, name string, epoch, inc int64, r *reading) error {
	return c.A.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		cur, err := readPatrol(tx, name)
		if err != nil {
			return err
		}
		if cur.Inc != inc {
			cur = &patrol{Epoch: cur.Epoch, Inc: inc}
		}
		if cur.Epoch != epoch {
			return nil
		}
		cur.Stale, cur.StatusRead, cur.reading = false, true, *r
		return writePatrol(tx, name, cur)
	})
}

func (c *Controller) patrolLoop(ctx context.Context) {
	tick := c.PatrolTick
	if tick <= 0 {
		tick = resources.PatrolTick
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.A.Clock().After(tick):
		}
		c.PatrolOnce(ctx)
	}
}

// PatrolOnce runs the checks that are due, one access point after the
// other. The tenant controller calls it at the end of its own patrol.
func (c *Controller) PatrolOnce(ctx context.Context) {
	var rs []sqlite.Resource
	if err := c.A.DB.View(ctx, func(tx *sqlite.Tx) error {
		var err error
		rs, err = tx.ListResources(kind)
		return err
	}); err != nil {
		c.A.Log().Warn("patrol: list access points", "err", err)
		return
	}
	for _, r := range rs {
		if ctx.Err() != nil || c.A.InMaintenance(ctx) {
			return
		}
		if err := c.patrolOne(ctx, r); err != nil {
			c.A.Log().Warn("patrol failed", "accessPoint", r.Name, "err", err)
		}
	}
}

func (c *Controller) patrolOne(ctx context.Context, r sqlite.Resource) error {
	a := c.A
	p, err := c.load(ctx, r)
	if err != nil || p.spec.State != resources.StatePresent {
		return err
	}
	states, err := c.stepStates(ctx, p.name)
	if err != nil {
		return err
	}
	for _, s := range []string{resources.CondAccessPointCreated, resources.CondAccessPointFirewalled, resources.CondAccessPointConfigured} {
		if !p.done(states, s) {
			return nil
		}
	}
	vmid := p.spec.VMID
	cfg, err := c.ours(ctx, p)
	if err != nil || cfg == nil {
		return err
	}
	if busy, err := a.PVE.InProgress(ctx, vmid, cfg); err != nil || busy {
		return err
	}
	if st, err := a.PVE.VMStatus(ctx, vmid); err != nil || st.Status != "running" {
		return err
	}
	pat, err := c.loadPatrol(ctx, p.name)
	if err != nil {
		return err
	}
	epoch, inc := pat.Epoch, p.spec.Incarnation
	mono := a.Clock().Mono()
	c.mu.Lock()
	d, seen := c.due[p.name]
	c.mu.Unlock()
	if !seen {
		d = patrolDue{status: mono, probe: mono + c.ProbeInterval, relay: mono + c.RelayInterval}
	}
	fresh := pat.Inc != inc
	var rd *reading
	if fresh || pat.Stale || mono >= d.status {
		rd = c.readStatus(ctx, p, pat.Stale)
		d.status = a.Clock().Mono() + c.StatusInterval
	}
	// What is written now: this read, or the last one of this incarnation.
	written := map[string]apapi.AccountState{}
	switch {
	case rd != nil && rd.StatusErr == "":
		written = rd.Accounts
	case !fresh && pat.StatusRead && pat.StatusErr == "":
		written = pat.Accounts
	}
	var accs []acctView
	if mono >= d.probe || mono >= d.relay || len(written) > 0 {
		if accs, err = c.accountViews(ctx, p); err != nil {
			return err
		}
	}
	var probes map[string]probe
	if mono >= d.probe {
		probes = c.probeAll(ctx, p, accs, written, pat.Probes)
		d.probe = a.Clock().Mono() + c.ProbeInterval
	}
	relayDue := mono >= d.relay
	relay := map[string]relayResult{}
	var relayFailed []string
	for _, v := range accs {
		s, ok := written[v.acc.Tenant]
		if !ok || v.inactive != "" || s.Digest != v.digest || v.tenant.workPower != "running" {
			continue
		}
		last, had := pat.Relay[v.acc.Tenant]
		if !relayDue && had && last.Digest == v.digest {
			continue
		}
		res, err := c.relayCheck(ctx, p, v.acc.Tenant, v.digest)
		if err != nil {
			a.Log().Warn("relay check failed to run", "accessPoint", p.name, "tenant", v.acc.Tenant, "err", err)
			continue
		}
		relay[v.acc.Tenant] = res
		if res.Result != apapi.CheckPass && had && last.Result == apapi.CheckPass {
			relayFailed = append(relayFailed, v.acc.Tenant)
		}
	}
	if relayDue {
		d.relay = a.Clock().Mono() + c.RelayInterval
	}
	c.mu.Lock()
	c.due[p.name] = d
	c.mu.Unlock()
	if rd == nil && probes == nil && len(relay) == 0 {
		return nil
	}
	err = a.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		cur, err := readPatrol(tx, p.name)
		if err != nil {
			return err
		}
		if cur.Inc != inc {
			// A new incarnation: the old probe and relay history goes.
			cur = &patrol{Epoch: cur.Epoch, Inc: inc}
		}
		if cur.Epoch == epoch {
			if rd != nil {
				cur.Stale, cur.StatusRead, cur.reading = false, true, *rd
			}
			if probes != nil {
				cur.Probes = probes
			}
		}
		if len(relay) > 0 {
			if cur.Relay == nil {
				cur.Relay = map[string]relayResult{}
			}
			for id, r := range relay {
				cur.Relay[id] = r
			}
		}
		for _, id := range relayFailed {
			if err := reconcile.AppendEvent(tx, resources.EvAccessRelayCheckFailed, kind, p.name,
				"the relay check of "+id+" failed: "+relay[id].Result, map[string]any{"tenant": id, "result": relay[id].Result}); err != nil {
				return err
			}
		}
		return writePatrol(tx, p.name, cur)
	})
	if err != nil {
		return err
	}
	a.Enqueue(kind, p.name)
	return nil
}

// readStatus runs `claudam-ap status` once. After a start (stale) it first waits
// for the Guest Agent; the wait only reads.
func (c *Controller) readStatus(ctx context.Context, p *ap, afterStart bool) *reading {
	vmid := p.spec.VMID
	out := &reading{}
	if afterStart && c.A.PVE.GuestPing(ctx, vmid) != nil {
		if err := c.G.WaitReady(ctx, vmid, c.GuestWait); err != nil {
			out.StatusErr, out.StatusMsg = "GuestAgentTimeout", firstLine(err.Error())
			return out
		}
	}
	st, err := c.apStatus(ctx, p)
	if err != nil {
		out.StatusErr, out.StatusMsg = "ServiceDown", firstLine(err.Error())
		if reconcile.ReasonOf(err) == "GuestTimeout" || c.A.PVE.GuestPing(ctx, vmid) != nil {
			out.StatusErr = "GuestAgentTimeout"
		}
		return out
	}
	return toReading(st)
}

func toReading(st *apapi.StatusOutput) *reading {
	out := &reading{FilesIntact: st.FilesIntact, Services: st.Services, Accounts: st.Accounts}
	if st.ConfigDigest != nil {
		out.ConfigDigest = *st.ConfigDigest
	}
	if out.Accounts == nil {
		out.Accounts = map[string]apapi.AccountState{}
	}
	for name, s := range st.Services {
		if s != "started" {
			out.Down = append(out.Down, name)
		}
	}
	for port, up := range st.Listeners {
		if !up {
			out.Down = append(out.Down, fmt.Sprintf("listener %s", port))
		}
	}
	sort.Strings(out.Down)
	return out
}

// probeAll probes the sshd of every account whose digest matches, from
// the host (04 §14.7 SSHReachable). A group not probed loses its history.
func (c *Controller) probeAll(ctx context.Context, p *ap, accs []acctView, written map[string]apapi.AccountState, last map[string]probe) map[string]probe {
	out := map[string]probe{}
	addr := p.spec.Address
	if ip, _, err := net.ParseCIDR(addr); err == nil {
		addr = ip.String()
	}
	for _, v := range accs {
		s, ok := written[v.acc.Tenant]
		if !ok || v.inactive != "" || s.Digest != v.digest {
			continue
		}
		want, err := c.hostKeyFingerprint(ctx, v.acc.HostKey)
		if err != nil {
			continue // no host key: nothing to compare with
		}
		pr := last[v.acc.Tenant]
		pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		got, err := c.Probe(pctx, net.JoinHostPort(addr, strconv.Itoa(v.port)))
		cancel()
		switch {
		case err != nil:
			pr.Fails++
			pr.Reason = "Unreachable"
		case got != want:
			pr.Fails++
			pr.Reason = "HostKeyMismatch"
		default:
			pr = probe{}
		}
		out[v.acc.Tenant] = pr
	}
	return out
}

// hostKeyFingerprint derives the fingerprint of a group's access point
// host key from its secret; cached by name and version (the fingerprint is
// public).
func (c *Controller) hostKeyFingerprint(ctx context.Context, ref resources.SecretRef) (string, error) {
	key := ref.Name + "/" + strconv.FormatInt(ref.Version, 10)
	c.mu.Lock()
	fp, ok := c.fps[key]
	c.mu.Unlock()
	if ok {
		return fp, nil
	}
	var d resources.SSHPrivateKeyData
	if err := c.A.SecretData(ctx, ref, &d); err != nil {
		return "", err
	}
	fp, err := apapi.HostKeyFingerprint(d.PrivateKey)
	if err != nil {
		return "", fmt.Errorf("host key %s is unusable", key)
	}
	c.mu.Lock()
	c.fps[key] = fp
	c.mu.Unlock()
	return fp, nil
}

// relayCheck runs `claudam-ap check` for one account. It only reads: no queue.
func (c *Controller) relayCheck(ctx context.Context, p *ap, tenant, digest string) (relayResult, error) {
	stdin, err := apapi.MarshalInput(apapi.TenantInput{Schema: apapi.Schema, Tenant: tenant})
	if err != nil {
		return relayResult{}, err
	}
	var out apapi.CheckOutput
	res, err := c.apTool(ctx, p, resources.GuestCallAPCheck, []string{"check"}, stdin, &out)
	if err != nil {
		return relayResult{}, err
	}
	if res.ExitCode != 0 || res.Truncated || out.Schema != apapi.Schema || out.Result == "" {
		return relayResult{}, fmt.Errorf("claudam-ap check exited %d: %s", res.ExitCode, firstLine(out.Error))
	}
	switch out.Result {
	case apapi.CheckPass, apapi.CheckHostKeyMismatch, apapi.CheckRelayUnreachable:
	default:
		return relayResult{}, fmt.Errorf("claudam-ap check: unknown result %q", out.Result)
	}
	return relayResult{Result: out.Result, At: c.now(), Digest: digest}, nil
}
