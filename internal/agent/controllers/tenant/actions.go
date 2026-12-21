package tenant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"claudam/internal/agent"
	"claudam/internal/agent/actions"
	guestexec "claudam/internal/agent/executors/guest"
	"claudam/internal/core"
	"claudam/internal/guest"
	"claudam/internal/guest/gwapi"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
)

// VerifyResult is the result of a Verify action (02 §6.2, 04 §5.3). The
// work part is for reference only: it changes no condition (01 §5.5).
type VerifyResult struct {
	Verdict  string      `json:"verdict"`
	Detail   string      `json:"detail,omitempty"`
	EgressIP string      `json:"egressIP,omitempty"`
	Message  string      `json:"message,omitempty"`
	Work     *WorkResult `json:"work,omitempty"`
}

// WorkResult is the optional work VM probe. Only the booleans of the known
// checks are kept: the output comes from a VM the tenant controls.
type WorkResult struct {
	OK     bool            `json:"ok"`
	Checks map[string]bool `json:"checks,omitempty"`
	Error  string          `json:"error,omitempty"`
}

// RegisterActions installs Verify and RestartGatewayServices (02 §6.2,
// 04 §5.3). Both only read or restart services inside the gateway; neither
// writes to PVE. After a restart of the agent they are not run again.
func (c *Controller) RegisterActions() {
	a := c.A
	interrupted := func(context.Context, resources.Action, json.RawMessage) (string, string, any) {
		return resources.ActionFailed, actions.ReasonInterrupted, nil
	}
	a.Actions.Register(resources.ActionVerify, agent.FuncHandler{
		CheckFn: func(ctx context.Context, act resources.Action) (string, error) {
			var pre resources.GenerationPre
			if err := errors.Join(actions.DecodeStrictRaw(act.Preconditions, &pre), actions.DecodeStrictRaw(act.Params, &resources.VerifyParams{})); err != nil {
				return "", err
			}
			t, err := c.actionTenant(ctx, act.Target.Name)
			if err != nil {
				return "", err
			}
			if why := t.actionable(); why != "" {
				return why, nil
			}
			if t.gen != pre.Generation {
				return fmt.Sprintf("generation is %d, not %d", t.gen, pre.Generation), nil
			}
			return "", nil
		},
		RunFn: func(ctx context.Context, act resources.Action, _ func(any) error) (any, error) {
			var p resources.VerifyParams
			_ = actions.DecodeStrictRaw(act.Params, &p)
			t, err := c.actionTenant(ctx, act.Target.Name)
			if err != nil {
				return nil, err
			}
			if why := t.actionable(); why != "" {
				return nil, actions.Reject("%s", why)
			}
			v := c.selfcheck(ctx, t)
			res := VerifyResult{Verdict: v.Verdict, Detail: v.Detail, Message: v.Msg}
			if v.Verdict == gwapi.VerdictPass {
				res.EgressIP = v.EgressIP
			}
			if p.IncludeWork {
				res.Work = c.verifyWork(ctx, t)
			}
			return res, nil
		},
		RecoverFn: interrupted,
	})
	a.Actions.Register(resources.ActionRestartGatewayServices, agent.FuncHandler{
		CheckFn: func(ctx context.Context, act resources.Action) (string, error) {
			var pre resources.GatewayIncarnationPre
			if err := errors.Join(actions.DecodeStrictRaw(act.Preconditions, &pre), actions.DecodeStrictRaw(act.Params, &resources.Empty{})); err != nil {
				return "", err
			}
			t, err := c.actionTenant(ctx, act.Target.Name)
			if err != nil {
				return "", err
			}
			if why := t.actionable(); why != "" {
				return why, nil
			}
			if t.spec.Gateway.Incarnation != pre.GatewayIncarnation {
				return fmt.Sprintf("gateway incarnation is %d, not %d", t.spec.Gateway.Incarnation, pre.GatewayIncarnation), nil
			}
			return "", nil
		},
		RunFn: func(ctx context.Context, act resources.Action, _ func(any) error) (any, error) {
			t, err := c.actionTenant(ctx, act.Target.Name)
			if err != nil {
				return nil, err
			}
			if why := t.actionable(); why != "" {
				return nil, actions.Reject("%s", why)
			}
			return c.restartServices(ctx, t)
		},
		RecoverFn: interrupted,
	})
}

// actionTenant loads a tenant for an action.
func (c *Controller) actionTenant(ctx context.Context, name string) (*tn, error) {
	r, err := c.A.DB.GetResource(ctx, kind, name)
	if errors.Is(err, sqlite.ErrNotFound) {
		return nil, resources.Errf(resources.CodeActionNotAllowed, "tenant %s does not exist", name)
	}
	if err != nil {
		return nil, err
	}
	var spec resources.TenantSpec
	if err := json.Unmarshal(r.SpecBytes, &spec); err != nil {
		return nil, err
	}
	names, err := c.A.Names(ctx)
	if err != nil {
		return nil, err
	}
	t := &tn{name: name, gen: r.Generation, spec: spec, host: c.A.Identity().HostNumber, names: names}
	t.owner.Kind, t.owner.Name = kind, name
	return t, nil
}

// actionable says why an action cannot run on the tenant now ("" = it can).
func (t *tn) actionable() string {
	if t.spec.State == resources.StateAbsent {
		return "the tenant is being deleted"
	}
	return ""
}

// gatewayOurs checks that the gateway VM is ours at the declared
// incarnation and not locked or busy.
func (c *Controller) gatewayOurs(ctx context.Context, t *tn) error {
	_, own, _, err := c.classify(ctx, t, t.spec.Gateway.VMID, core.MarkerRoleGateway, t.spec.Gateway.Incarnation)
	if err != nil {
		return actions.Reject("%v", err)
	}
	if own != vmOurs {
		return actions.Reject("the gateway VM is not at the declared incarnation")
	}
	return nil
}

// restartServices runs `claudam-gw restart-services` (04 §6.6, 60 s).
func (c *Controller) restartServices(ctx context.Context, t *tn) (any, error) {
	if err := c.gatewayOurs(ctx, t); err != nil {
		return nil, err
	}
	res, err := c.G.Run(ctx, guestexec.Call{VMID: t.spec.Gateway.VMID, Kind: resources.GuestCallGWRestartServices,
		Argv: []string{c.gwTool(ctx, t), "restart-services"}})
	if err != nil {
		return nil, err
	}
	var out gwapi.RestartOutput
	if res.Truncated || json.Unmarshal(res.Stdout, &out) != nil || out.Schema != gwapi.Schema {
		return nil, fmt.Errorf("claudam-gw restart-services output unparseable (exit %d)", res.ExitCode)
	}
	if !out.OK {
		return nil, fmt.Errorf("claudam-gw restart-services: %s", limit(out.Error, 200))
	}
	// The services' health is re-read on the next resync.
	c.A.Enqueue(kind, t.name)
	return map[string]any{"services": out.Services}, nil
}

// verifyWork runs the work probe once more on explicit request (04 §7.4):
// same timeout and limit, output parsed as untrusted data, result only in
// the action's result.
func (c *Controller) verifyWork(ctx context.Context, t *tn) *WorkResult {
	inf, err := c.loadInfo(ctx, t.name)
	if err != nil {
		return &WorkResult{Error: err.Error()}
	}
	if inf.EgressIP == "" {
		return &WorkResult{Error: "the gateway's egress IP is not known"}
	}
	pingAllowed := c.icmpEgress(ctx, t)
	script, err := guest.WorkProbe(guest.WorkProbeParams{ExpectIP: inf.EgressIP, GwoutGW: core.GwoutGateway(t.host),
		PlatGW: core.PlatGateway(t.host), RelayPort: t.spec.Gateway.Relay.Port, PingAllowed: pingAllowed})
	if err != nil {
		return &WorkResult{Error: err.Error()}
	}
	res, err := c.G.Run(ctx, guestexec.Call{VMID: t.spec.Work.VMID, Kind: resources.GuestCallWorkProbe, Argv: []string{"/bin/sh", "-s"},
		Stdin: script, DeliveredWork: inf.WorkDeliveredInc >= t.spec.Work.Incarnation, Explicit: true})
	if err != nil {
		return &WorkResult{Error: limit(err.Error(), 200)}
	}
	if res.Truncated {
		return &WorkResult{Error: "probe output over the limit"}
	}
	r, ok, perr := guest.ParseWorkProbe(res.Stdout, pingAllowed)
	if perr != nil {
		return &WorkResult{Error: limit(perr.Error(), 200)}
	}
	out := &WorkResult{OK: ok, Checks: map[string]bool{}}
	for _, ch := range r.Required {
		out.Checks[ch] = r.Checks[ch].OK
	}
	return out
}

func limit(s string, n int) string {
	s = strings.ToValidUTF8(s, "?")
	if len(s) > n {
		return s[:n]
	}
	return s
}
