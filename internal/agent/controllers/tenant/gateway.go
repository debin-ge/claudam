package tenant

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"

	guestexec "claudam/internal/agent/executors/guest"
	"claudam/internal/core"
	"claudam/internal/faults"
	"claudam/internal/guest/gwapi"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
)

// gwTool is the path of the gateway command in the tenant's current
// gateway VM: it follows the recipe version of the template the VM was
// cloned from (claudam-gw from recipe 2, ccgw before; 08 rule 3.5). That
// is the recorded template, or the declared one when nothing is recorded
// (a crash right after the clone, a rebuilt local store). A template that
// is not declared any more predates recipe 2: templates in use cannot be
// removed.
func (c *Controller) gwTool(ctx context.Context, t *tn) string {
	return gwapi.ToolPath(c.gwRecipe(ctx, t))
}

// gwRecipe is the recipe version of the template the tenant's current
// gateway VM was cloned from, found as gwTool describes.
func (c *Controller) gwRecipe(ctx context.Context, t *tn) int {
	name := t.spec.Templates.Gateway
	if inf, err := c.loadInfo(ctx, t.name); err == nil && inf.GatewayTemplate != "" {
		name = inf.GatewayTemplate
	}
	v := gwapi.LegacyRecipeVersion
	if spec, _, err := c.template(ctx, name); err == nil && spec != nil {
		v = spec.Recipe.Version
	}
	return v
}

// icmpEgress says whether the tenant's gateway lets the work VM ping out:
// one cloned from a recipe 3 template or later (08 rule 5.19). It decides
// the apply input's icmp, the VM firewall's rule 4 and the probe's ping
// check (04 §5.5, §6.2, §7.3).
func (c *Controller) icmpEgress(ctx context.Context, t *tn) bool {
	return c.gwCaps(ctx, t).ICMP
}

// gwCaps is what the tenant's current gateway can do.
func (c *Controller) gwCaps(ctx context.Context, t *tn) GatewayCaps {
	v := c.gwRecipe(ctx, t)
	return GatewayCaps{ICMP: gwapi.ICMPEgress(v), Services: gwapi.ServicePorts(v)}
}

// servicesRefused is not nil when the declaration opens service ports and
// the tenant's gateway cannot forward them (04 §6.2): its claudam-gw does
// not know the input. The control plane refuses such a request (03 §4.6),
// and trying again changes nothing before the gateway is rebuilt.
func (c *Controller) servicesRefused(ctx context.Context, t *tn) error {
	if len(t.spec.Gateway.ServicePorts()) == 0 {
		return nil
	}
	if v := c.gwRecipe(ctx, t); !gwapi.ServicePorts(v) {
		return reconcile.Final("ApplyRejected", "the gateway was cloned from a template of recipe %d, which cannot forward service ports; rebuild it from one of recipe %d or later",
			v, gwapi.ServicesRecipeVersion)
	}
	return nil
}

// ---------- GatewayConfigured (04 §6.2–6.4) ----------

// applyInput builds the `claudam-gw apply` input. withSecret fills the proxy
// credentials; without it the input only serves the digest, which never
// contains them (04 §6.4).
func (c *Controller) applyInput(ctx context.Context, t *tn, cfg map[string]string, withSecret bool) (gwapi.ApplyInput, error) {
	g := t.spec.Gateway
	work := hostIP(t.spec.Work.Address)
	udp := g.Proxy.UDP
	in := gwapi.ApplyInput{
		Schema: gwapi.Schema, Tenant: t.name,
		Egress: gwapi.Egress{MAC: netMAC(cfg["net0"]), Address: g.EgressAddress, Gateway: core.GwoutGateway(t.host)},
		Inner:  gwapi.Inner{MAC: netMAC(cfg["net1"]), Address: g.InnerAddress, WorkAddress: work},
		Proxy:  gwapi.Proxy{Address: g.Proxy.Address, Port: g.Proxy.Port, UDP: &udp, SecretVersion: g.Proxy.Credentials.Version},
		Relay:  gwapi.Relay{Port: g.Relay.Port, AllowFrom: g.Relay.AllowFrom, Target: net.JoinHostPort(work, "22")},
		Limits: gwapi.Limits{MaxConnections: g.Limits.MaxConnections, NewTCPPerSecond: g.Limits.NewTCPPerSecond, NewUDPPerSecond: g.Limits.NewUDPPerSecond},
		DNS:    gwapi.DNS{DoH: g.DNS.DoH},
	}
	caps := c.gwCaps(ctx, t)
	if caps.ICMP {
		in.ICMP = &gwapi.ICMP{HostAddress: c.A.Identity().PublicAddress}
	}
	if ports := g.ServicePorts(); caps.Services && len(ports) > 0 {
		in.Services = &gwapi.Services{AllowFrom: core.GwoutGateway(t.host), Ports: ports}
	}
	d, err := gwapi.ConfigDigest(in)
	if err != nil {
		return in, err
	}
	in.ConfigDigest = d
	if withSecret {
		var cred resources.ProxyCredentialsData
		if err := c.A.SecretData(ctx, g.Proxy.Credentials, &cred); err != nil {
			return in, reconcile.Transient("WaitingForSecret", "proxy credentials %s: %v", secretLabel(g.Proxy.Credentials), err)
		}
		in.Proxy.Username, in.Proxy.Password = cred.Username, cred.Password
	}
	return in, nil
}

// gwStatus runs `claudam-gw status` (15 s).
func (c *Controller) gwStatus(ctx context.Context, t *tn) (*gwapi.StatusOutput, error) {
	res, err := c.G.Run(ctx, guestexec.Call{VMID: t.spec.Gateway.VMID, Kind: resources.GuestCallGWStatus, Argv: []string{c.gwTool(ctx, t), "status"}})
	if err != nil {
		return nil, err
	}
	if res.ExitCode != 0 || res.Truncated {
		return nil, fmt.Errorf("claudam-gw status exited %d", res.ExitCode)
	}
	var st gwapi.StatusOutput
	if err := json.Unmarshal(res.Stdout, &st); err != nil {
		return nil, fmt.Errorf("claudam-gw status output: %v", err)
	}
	return &st, nil
}

// gatewayConfig reads our gateway's config (nil when it is not there).
func (c *Controller) gatewayConfig(ctx context.Context, t *tn) (map[string]string, error) {
	cfg, ok, err := c.A.PVE.VMConfig(ctx, t.spec.Gateway.VMID)
	if err != nil || !ok {
		return nil, err
	}
	if m, ok := parseOwner(cfg); !ok || m.Tenant != t.name || m.Incarnation != t.spec.Gateway.Incarnation {
		return nil, nil
	}
	return cfg, nil
}

func (c *Controller) checkConfigured(ctx context.Context, t *tn) (bool, error) {
	cfg, err := c.gatewayConfig(ctx, t)
	if err != nil || cfg == nil {
		return false, err
	}
	if c.servicesRefused(ctx, t) != nil {
		return false, nil // Apply reports it
	}
	vmid := t.spec.Gateway.VMID
	if st, err := c.A.PVE.VMStatus(ctx, vmid); err != nil || st.Status != "running" {
		return false, err
	}
	if c.A.PVE.GuestPing(ctx, vmid) != nil {
		return false, nil
	}
	want, err := c.applyInput(ctx, t, cfg, false)
	if err != nil {
		return false, err
	}
	st, err := c.gwStatus(ctx, t)
	if err != nil {
		return false, nil // Apply waits for the Guest Agent and reports
	}
	if st.ConfigDigest == nil || *st.ConfigDigest != want.ConfigDigest || !st.FilesIntact {
		return false, nil
	}
	return true, c.updateInfo(ctx, t.name, func(inf *info) {
		inf.ConfigDigest, inf.SecretVersion = want.ConfigDigest, want.Proxy.SecretVersion
	})
}

func (c *Controller) applyConfigured(ctx context.Context, t *tn) error {
	if err := c.configure(ctx, t, opGwStart, opGwApply); err != nil {
		return err
	}
	// What the patrol read belongs to the config before this step: a
	// proxy swap or a limits change keeps the incarnation, so the health
	// check would take the old digest for drift (04 §4.7; R7, 07 §2.12).
	c.resetPatrol(ctx, t.name)
	return nil
}

// configure starts the gateway and runs `claudam-gw apply` unless the digest
// already matches, with the operation names of the caller.
func (c *Controller) configure(ctx context.Context, t *tn, startOp, applyOp string) error {
	a := c.A
	vmid := t.spec.Gateway.VMID
	cfg, err := c.gatewayConfig(ctx, t)
	if err != nil {
		return err
	}
	if cfg == nil {
		return reconcile.InProgress("gateway VM %d is not there yet", vmid)
	}
	if err := c.servicesRefused(ctx, t); err != nil {
		return err
	}
	if err := c.start(ctx, t, startOp, vmid); err != nil {
		return err
	}
	// Waiting for the Guest Agent is a read-only wait: not in the queue.
	if err := c.G.WaitReady(ctx, vmid, c.GuestWaitGateway); err != nil {
		return guestTimeout(err)
	}
	if st, err := c.gwStatus(ctx, t); err == nil && st.ConfigDigest != nil {
		if want, err := c.applyInput(ctx, t, cfg, false); err == nil && *st.ConfigDigest == want.ConfigDigest && st.FilesIntact {
			return nil
		}
	}
	in, err := c.applyInput(ctx, t, cfg, true)
	if err != nil {
		return err
	}
	stdin, err := gwapi.MarshalInput(in)
	in.Proxy.Password = ""
	if err != nil {
		return err
	}
	var res guestexec.Result
	tool := c.gwTool(ctx, t)
	err = a.Engine.Do(ctx, reconcile.Op{Name: applyOp, Owner: t.owner, ObjectType: "vm", ObjectID: strconv.Itoa(vmid), NoIntent: true,
		Send: func(ctx context.Context) (string, error) {
			var err error
			res, err = c.G.Run(ctx, guestexec.Call{VMID: vmid, Kind: resources.GuestCallGWApply, Argv: []string{tool, "apply"}, Stdin: stdin})
			return "", err
		}})
	clear(stdin)
	if err != nil {
		return guestTimeout(err)
	}
	var out gwapi.ApplyOutput
	_ = json.Unmarshal(res.Stdout, &out)
	// claudam-gw never prints credentials; the error is cut to one short line.
	msg := firstLine(out.Error)
	switch res.ExitCode {
	case gwapi.ExitOK:
		return nil
	case gwapi.ExitInvalid, gwapi.ExitSchema, gwapi.ExitUsage:
		return reconcile.Final("ApplyRejected", "claudam-gw apply rejected the input (exit %d, stage %s): %s", res.ExitCode, out.Stage, msg)
	case gwapi.ExitPrecheck:
		return reconcile.Transient("ApplyRejected", "claudam-gw apply precheck failed: %s", msg)
	case gwapi.ExitNetwork, gwapi.ExitNftables, gwapi.ExitSingBox:
		return reconcile.Transient("ServiceFailed", "claudam-gw apply: %s did not start (restored): %s", out.Stage, msg)
	}
	return reconcile.Transient("ServiceFailed", "claudam-gw apply exited %d: %s", res.ExitCode, msg)
}

// guestTimeout maps a Guest Agent wait or call timeout to the step's
// GuestAgentTimeout reason.
func guestTimeout(err error) error {
	if reconcile.ReasonOf(err) == "GuestTimeout" {
		return reconcile.Transient("GuestAgentTimeout", "%v", err)
	}
	return err
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// ---------- ProxyVerified (04 §6.5; 01 §8.3) ----------

// held reads a proxy-side verdict this controller holds for the current
// inputs (it is not tested again until the inputs change or Retry).
func (c *Controller) held(ctx context.Context, t *tn) (*reconcile.Error, error) {
	var st sqlite.StepState
	if err := c.A.DB.View(ctx, func(tx *sqlite.Tx) error {
		var err error
		st, err = tx.GetStep(kind, t.name, resources.CondProxyVerified)
		return err
	}); err != nil {
		return nil, err
	}
	verdict, ok := strings.CutPrefix(st.LastErrorClass, reconcile.HeldClassPrefix)
	if !ok || st.InputsDigest != t.digests[resources.CondProxyVerified] {
		return nil, nil
	}
	e := reconcile.Blocked(verdict, "proxy check failed: %s", verdict)
	var d map[string]any
	if json.Unmarshal([]byte(st.LastError), &d) == nil {
		e.Details = d
	}
	return e, nil
}

// verifiedKey identifies what a passed selfcheck was run against: its own
// inputs and those of every step whose redo also redoes ProxyVerified (02
// §5). A pass from before the gateway was rebuilt or configured again says
// nothing about the gateway of now.
func verifiedKey(t *tn) string {
	var b strings.Builder
	for _, s := range resources.StepTable(kind) {
		if s.Step == resources.CondProxyVerified || slices.Contains(s.Cascade, resources.CondProxyVerified) {
			b.WriteString(t.digests[s.Step] + " ")
		}
	}
	return b.String()
}

func (c *Controller) checkVerified(ctx context.Context, t *tn) (bool, error) {
	if e, err := c.held(ctx, t); err != nil || e != nil {
		if e != nil {
			return false, e
		}
		return false, err
	}
	c.mu.Lock()
	ok := c.verified[t.name] == verifiedKey(t)
	c.mu.Unlock()
	return ok, nil
}

// verdict is the final verdict of one check with what the control plane
// needs to decide a swap.
type verdict struct {
	Verdict  string
	Detail   string
	EgressIP string
	Rounds   int
	Msg      string
}

func (c *Controller) applyVerified(ctx context.Context, t *tn) error {
	vmid := t.spec.Gateway.VMID
	if cfg, err := c.gatewayConfig(ctx, t); err != nil {
		return err
	} else if cfg == nil {
		return reconcile.InProgress("gateway VM %d is not there yet", vmid)
	}
	if err := c.G.WaitReady(ctx, vmid, c.GuestWaitGateway); err != nil {
		return reconcile.Transient(gwapi.VerdictLocalFault, "gateway Guest Agent: %v", err)
	}
	// The selfcheck is a read-only wait of up to 150 s: it does not hold
	// the mutation queue (04 §4.1), so the fault points are marked here.
	faults.Point(opSelfcheck + ":pre")
	v := c.selfcheck(ctx, t)
	faults.Point(opSelfcheck + ":done")
	g := t.spec.Gateway
	details := map[string]any{"proxy": net.JoinHostPort(g.Proxy.Address, strconv.Itoa(g.Proxy.Port)),
		"secretVersion": g.Proxy.Credentials.Version, "verdict": v.Verdict, "egressIP": v.EgressIP, "rounds": v.Rounds}
	if v.Detail != "" {
		details["detail"] = v.Detail
	}
	switch v.Verdict {
	case gwapi.VerdictPass:
		// The details first: the step is not done before they are stored,
		// so a True condition always has them (passDetails).
		raw := rawJSON(details)
		if err := c.updateInfo(ctx, t.name, func(inf *info) { inf.EgressIP, inf.Proxy = v.EgressIP, raw }); err != nil {
			return err
		}
		if err := c.notePass(ctx, t, v.EgressIP); err != nil {
			return err
		}
		c.mu.Lock()
		c.verified[t.name] = verifiedKey(t)
		c.mu.Unlock()
		return nil
	case gwapi.VerdictHostNetworkFault:
		e := reconcile.Global(v.Verdict, "host network fault: %s", v.Msg)
		e.Details = details
		return e
	case gwapi.VerdictLocalFault, gwapi.VerdictInconclusive:
		e := reconcile.Transient(v.Verdict, "proxy check %s: %s", v.Verdict, v.Msg)
		e.Details = details
		return e
	}
	// A proxy-side verdict: hold it and wait for the control plane to
	// swap the proxy (01 §8.3).
	b, _ := json.Marshal(details)
	err := c.A.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		st, err := tx.GetStep(kind, t.name, resources.CondProxyVerified)
		if err != nil {
			return err
		}
		st.Kind, st.Name, st.Step = kind, t.name, resources.CondProxyVerified
		st.Done, st.InputsDigest = false, t.digests[resources.CondProxyVerified]
		st.LastErrorClass, st.LastError = reconcile.HeldClassPrefix+v.Verdict, string(b)
		st.FailStreak, st.NextAttemptAtMono = 0, 0
		if err := tx.PutStep(st); err != nil {
			return err
		}
		return reconcile.AppendEvent(tx, resources.EvTenantProxyCheckFailed, kind, t.name,
			fmt.Sprintf("proxy check of %s failed: %s", t.name, v.Verdict), details)
	})
	if err != nil {
		return err
	}
	e := reconcile.Blocked(v.Verdict, "proxy check failed: %s %s", v.Verdict, v.Msg)
	e.Details = details
	return e
}

// passDetails is the details of a True ProxyVerified (02 §7.2): those of
// the last pass, when it was for the current proxy and credentials
// version. Anything else (no pass stored, a read error, a pass for another
// proxy) gives none: the control plane then records no pass rather than a
// wrong one.
func (c *Controller) passDetails(ctx context.Context, t *tn) json.RawMessage {
	inf, err := c.loadInfo(ctx, t.name)
	if err != nil || len(inf.Proxy) == 0 {
		return nil
	}
	var d struct {
		Proxy         string `json:"proxy"`
		SecretVersion int64  `json:"secretVersion"`
		EgressIP      string `json:"egressIP"`
	}
	p := t.spec.Gateway.Proxy
	if json.Unmarshal(inf.Proxy, &d) != nil || d.EgressIP == "" ||
		d.Proxy != net.JoinHostPort(p.Address, strconv.Itoa(p.Port)) || d.SecretVersion != p.Credentials.Version {
		return nil
	}
	return inf.Proxy
}

// selfcheck runs `claudam-gw selfcheck` and adds the agent's part of the
// verdict: the triangle check and the egress duplicate check (04 §6.5).
func (c *Controller) selfcheck(ctx context.Context, t *tn) verdict {
	vmid := t.spec.Gateway.VMID
	argv := append([]string{c.gwTool(ctx, t), "selfcheck"}, c.SelfcheckArgs...)
	res, err := c.G.Run(ctx, guestexec.Call{VMID: vmid, Kind: resources.GuestCallGWSelfcheck, Argv: argv})
	if err != nil {
		return verdict{Verdict: gwapi.VerdictLocalFault, Msg: "selfcheck did not finish: " + err.Error()}
	}
	var out gwapi.SelfcheckOutput
	if res.Truncated || json.Unmarshal(res.Stdout, &out) != nil || out.Schema != gwapi.Schema {
		return verdict{Verdict: gwapi.VerdictLocalFault, Msg: fmt.Sprintf("selfcheck output unparseable (exit %d)", res.ExitCode)}
	}
	v := verdict{Verdict: out.Verdict, EgressIP: out.EgressIP, Rounds: out.Rounds}
	if out.Detail != nil {
		v.Detail = *out.Detail
		v.Msg = v.Detail
	}
	switch {
	case out.Verdict == gwapi.VerdictLocalFault && v.Detail == gwapi.DetailDirectNotBlocked:
		_ = c.A.DB.Tx(ctx, func(tx *sqlite.Tx) error {
			return reconcile.AppendEvent(tx, resources.EvTenantGatewayDirectNotBlocked, kind, t.name,
				"gateway of "+t.name+" reached the internet without the proxy", map[string]any{"vmid": vmid})
		})
	case out.Verdict == gwapi.VerdictProxyUnreachable && v.Detail == gwapi.DetailConnectFailed:
		v = c.triangle(ctx, t, v)
	case out.Verdict == gwapi.VerdictPass:
		if other, err := c.egressTakenBy(ctx, t.name, out.EgressIP); err != nil {
			return verdict{Verdict: gwapi.VerdictLocalFault, Msg: err.Error()}
		} else if other != "" {
			v.Verdict, v.Msg = gwapi.VerdictEgressDuplicate, "egress IP "+out.EgressIP+" is also used by "+other
		}
	case out.Verdict == "":
		v.Verdict = gwapi.VerdictLocalFault
	}
	return v
}

// triangle decides a ConnectFailed from the host (04 §6.5): the host
// reaches the proxy → the gateway's fault; the anchors but not the proxy →
// the proxy; nothing → the host's network.
func (c *Controller) triangle(ctx context.Context, t *tn, v verdict) verdict {
	p := t.spec.Gateway.Proxy
	if c.Dial(ctx, net.JoinHostPort(p.Address, strconv.Itoa(p.Port))) == nil {
		v.Verdict, v.Msg = gwapi.VerdictLocalFault, "the host reaches the proxy, the gateway does not"
		return v
	}
	for _, a := range c.Anchors {
		if c.Dial(ctx, a) == nil {
			v.Msg = "neither the gateway nor the host reaches the proxy"
			return v
		}
	}
	v.Verdict, v.Msg = gwapi.VerdictHostNetworkFault, "the host reaches neither the proxy nor the public anchors"
	return v
}

// egressTakenBy returns another Present tenant on this host whose last
// verified egress IP is ip.
func (c *Controller) egressTakenBy(ctx context.Context, self, ip string) (string, error) {
	if ip == "" {
		return "", nil
	}
	var other string
	err := c.A.DB.View(ctx, func(tx *sqlite.Tx) error {
		rs, err := tx.ListResources(kind)
		if err != nil {
			return err
		}
		for _, r := range rs {
			if r.Name == self {
				continue
			}
			var s resources.TenantSpec
			if json.Unmarshal(r.SpecBytes, &s) != nil || s.State != resources.StatePresent {
				continue
			}
			raw, err := tx.Meta(metaInfo(r.Name))
			if err != nil {
				return err
			}
			var inf info
			if raw != "" && json.Unmarshal([]byte(raw), &inf) == nil && inf.EgressIP == ip {
				other = r.Name
				return nil
			}
		}
		return nil
	})
	return other, err
}
