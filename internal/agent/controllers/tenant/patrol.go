package tenant

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"claudam/internal/guest/gwapi"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
)

// The patrol loop (04 §4.7): `claudam-gw status` every 5 minutes and the proxy
// selfcheck every 10 minutes are too slow for a reconcile pass, so a
// separate loop runs them tenant by tenant, stores what it saw and
// enqueues the tenant; the pass reads the result. The patrol only reads:
// it runs while paused, but not during a host action, and only for a
// settled tenant whose gateway runs.

// patrol is what the loop last saw of one tenant's gateway.
type patrol struct {
	// Epoch changes whenever a correction, a rebuild, a redone
	// GatewayConfigured or a ProxyVerified pass makes what the patrol saw
	// meaningless (04 §4.7); a read started under another epoch, status or
	// selfcheck, is dropped.
	Epoch      int64 `json:"epoch"`
	GatewayInc int64 `json:"gatewayInc"`
	// Stale asks for `claudam-gw status` on the next tick.
	Stale bool `json:"stale,omitempty"`
	// StatusRead: the fields below hold a `claudam-gw status` of GatewayInc.
	StatusRead   bool     `json:"statusRead,omitempty"`
	StatusErr    string   `json:"statusErr,omitempty"` // GatewayHealthy reason when the call failed
	StatusMsg    string   `json:"statusMsg,omitempty"`
	ConfigDigest string   `json:"configDigest,omitempty"`
	FilesIntact  bool     `json:"filesIntact,omitempty"`
	Down         []string `json:"down,omitempty"`
	// The selfcheck: last verdict and the run of proxy-side verdicts.
	Verdict     string `json:"verdict,omitempty"`
	Detail      string `json:"detail,omitempty"`
	EgressIP    string `json:"egressIP,omitempty"`
	ProxyStreak int    `json:"proxyStreak,omitempty"`
	ProxyReason string `json:"proxyReason,omitempty"`
}

func metaPatrol(name string) string { return "tenant_patrol:" + name }

// patrolDue is when the next checks of a tenant are due, on the process
// monotonic clock (not persisted: after a restart the status is read at
// once and the selfcheck after one interval).
type patrolDue struct{ status, selfcheck time.Duration }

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

// resetPatrol forgets the last `claudam-gw status` after a correction and asks
// for a new one on the next tick.
func (c *Controller) resetPatrol(ctx context.Context, name string) {
	_ = c.A.DB.Tx(ctx, func(tx *sqlite.Tx) error { return resetPatrolTx(tx, name, false) })
}

// markStale asks for `claudam-gw status` on the next tick and keeps what was
// read: unlike resetPatrol nothing was changed on the gateway.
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

// notePass records a ProxyVerified pass as the patrol's latest selfcheck
// (04 §4.7): the run of proxy-side verdicts restarts and the egress IP is
// the one just verified, so a swapped-in proxy does not inherit the old
// one's failures. The epoch changes, so a patrol read started before is
// dropped.
func (c *Controller) notePass(ctx context.Context, t *tn, egressIP string) error {
	return c.A.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		p, err := readPatrol(tx, t.name)
		if err != nil {
			return err
		}
		if inc := t.spec.Gateway.Incarnation; p.GatewayInc != inc {
			p = &patrol{Epoch: p.Epoch, GatewayInc: inc, Stale: true}
		}
		p.Epoch++
		p.Verdict, p.Detail, p.EgressIP = gwapi.VerdictPass, "", egressIP
		p.ProxyStreak, p.ProxyReason = 0, ""
		return writePatrol(tx, t.name, p)
	})
}

// resetPatrolTx bumps the epoch; all also drops the selfcheck history (a
// rebuilt gateway).
func resetPatrolTx(tx *sqlite.Tx, name string, all bool) error {
	p, err := readPatrol(tx, name)
	if err != nil {
		return err
	}
	if all {
		p = &patrol{Epoch: p.Epoch, GatewayInc: p.GatewayInc}
	}
	p.Epoch++
	p.Stale, p.StatusRead, p.StatusErr, p.StatusMsg, p.Down = true, false, "", "", nil
	return writePatrol(tx, name, p)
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

// PatrolOnce runs the checks that are due, one tenant after the other,
// then AfterPatrol.
func (c *Controller) PatrolOnce(ctx context.Context) {
	var rs []sqlite.Resource
	if err := c.A.DB.View(ctx, func(tx *sqlite.Tx) error {
		var err error
		rs, err = tx.ListResources(kind)
		return err
	}); err != nil {
		c.A.Log().Warn("patrol: list tenants", "err", err)
		return
	}
	for _, r := range rs {
		if ctx.Err() != nil || c.A.InMaintenance(ctx) {
			return
		}
		if err := c.patrolTenant(ctx, r); err != nil {
			c.A.Log().Warn("patrol failed", "tenant", r.Name, "err", err)
		}
	}
	for _, f := range c.AfterPatrol {
		if ctx.Err() != nil || c.A.InMaintenance(ctx) {
			return
		}
		f(ctx)
	}
}

func (c *Controller) patrolTenant(ctx context.Context, r sqlite.Resource) error {
	a := c.A
	var spec resources.TenantSpec
	if err := json.Unmarshal(r.SpecBytes, &spec); err != nil || spec.State != resources.StatePresent {
		return err
	}
	digests, err := resources.StepDigests(kind, r.SpecBytes)
	if err != nil {
		return err
	}
	names, err := a.Names(ctx)
	if err != nil {
		return err
	}
	t := &tn{name: r.Name, gen: r.Generation, spec: spec, owner: reconcile.Owner{Kind: kind, Name: r.Name},
		host: a.Identity().HostNumber, names: names, digests: digests}
	if inc, err := c.incomplete(ctx, t); err != nil || inc {
		return err
	}
	vmid := spec.Gateway.VMID
	cfg, err := c.gatewayConfig(ctx, t)
	if err != nil || cfg == nil {
		return err
	}
	if busy, err := a.PVE.InProgress(ctx, vmid, cfg); err != nil || busy {
		return err
	}
	if st, err := a.PVE.VMStatus(ctx, vmid); err != nil || st.Status != "running" {
		return err
	}
	p, err := c.loadPatrol(ctx, t.name)
	if err != nil {
		return err
	}
	epoch, inc := p.Epoch, spec.Gateway.Incarnation
	mono := a.Clock().Mono()
	c.mu.Lock()
	d, seen := c.due[t.name]
	c.mu.Unlock()
	if !seen {
		d = patrolDue{status: mono, selfcheck: mono + c.SelfcheckInterval}
	}
	fresh := p.GatewayInc != inc
	var status *patrol
	if fresh || p.Stale || mono >= d.status {
		status = c.readStatus(ctx, t, p.Stale)
		d.status = a.Clock().Mono() + c.StatusInterval
	}
	var v *verdict
	if mono >= d.selfcheck {
		vv := c.selfcheck(ctx, t)
		v = &vv
		d.selfcheck = a.Clock().Mono() + c.SelfcheckInterval
	}
	c.mu.Lock()
	c.due[t.name] = d
	c.mu.Unlock()
	if status == nil && v == nil {
		return nil
	}
	err = a.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		cur, err := readPatrol(tx, t.name)
		if err != nil {
			return err
		}
		if cur.GatewayInc != inc {
			// A new gateway incarnation: the old selfcheck history goes.
			cur = &patrol{Epoch: cur.Epoch, GatewayInc: inc}
		}
		if status != nil && cur.Epoch == epoch {
			cur.Stale, cur.StatusRead, cur.StatusErr, cur.StatusMsg = false, true, status.StatusErr, status.StatusMsg
			cur.ConfigDigest, cur.FilesIntact, cur.Down = status.ConfigDigest, status.FilesIntact, status.Down
		}
		if v != nil && cur.Epoch == epoch {
			cur.Verdict, cur.Detail = v.Verdict, v.Detail
			switch {
			case v.Verdict == gwapi.VerdictPass:
				cur.ProxyStreak, cur.ProxyReason, cur.EgressIP = 0, "", v.EgressIP
			case proxySide(v.Verdict):
				cur.ProxyStreak++
				cur.ProxyReason = v.Verdict
			}
			// LocalFault, Inconclusive, HostNetworkFault: neutral.
		}
		return writePatrol(tx, t.name, cur)
	})
	if err != nil {
		return err
	}
	a.Enqueue(kind, t.name)
	return nil
}

// readStatus runs `claudam-gw status` once. After a start (stale) it first
// waits for the Guest Agent; the wait only reads.
func (c *Controller) readStatus(ctx context.Context, t *tn, afterStart bool) *patrol {
	vmid := t.spec.Gateway.VMID
	out := &patrol{}
	if afterStart && c.A.PVE.GuestPing(ctx, vmid) != nil {
		if err := c.G.WaitReady(ctx, vmid, c.GuestWaitGateway); err != nil {
			out.StatusErr, out.StatusMsg = "GuestAgentTimeout", firstLine(err.Error())
			return out
		}
	}
	st, err := c.gwStatus(ctx, t)
	if err != nil {
		out.StatusErr, out.StatusMsg = "ServiceDown", firstLine(err.Error())
		if reconcile.ReasonOf(err) == "GuestTimeout" || c.A.PVE.GuestPing(ctx, vmid) != nil {
			out.StatusErr = "GuestAgentTimeout"
		}
		return out
	}
	if st.ConfigDigest != nil {
		out.ConfigDigest = *st.ConfigDigest
	}
	out.FilesIntact = st.FilesIntact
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

func proxySide(verdict string) bool {
	for _, r := range resources.ProxySideReasons {
		if r == verdict {
			return true
		}
	}
	return false
}
