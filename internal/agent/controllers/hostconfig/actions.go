package hostconfig

import (
	"context"
	"encoding/json"
	"errors"

	"claudam/internal/agent"
	"claudam/internal/agent/actions"
	"claudam/internal/agent/fwtx"
	"claudam/internal/resources"
)

// RegisterActions installs FirewallApply and FirewallConfirm (02 §6.3,
// 04 §9.3) and the agent's firewall transaction hook (03 §2.6).
func (c *Controller) RegisterActions() {
	a := c.A
	c.registerHostActions()
	a.FirewallTx = func(ctx context.Context) (any, error) {
		v, err := c.FW.Transaction(ctx)
		if v == nil || err != nil {
			return nil, err
		}
		return v, nil
	}
	a.Actions.Register(resources.ActionFirewallApply, agent.FuncHandler{
		CheckFn: func(ctx context.Context, act resources.Action) (string, error) {
			var pre resources.FirewallApplyPre
			if err := errors.Join(actions.DecodeStrictRaw(act.Preconditions, &pre), actions.DecodeStrictRaw(act.Params, &resources.Empty{})); err != nil {
				return "", err
			}
			r, spec, err := c.load(ctx, act.Target.Name)
			if err != nil {
				return "", err
			}
			switch {
			case pre.Generation != r:
				return "generation: the declaration changed", nil
			case pre.RulesDigest != resources.FirewallDigest(spec):
				return "rulesDigest: does not match the current declaration", nil
			}
			return "", nil
		},
		RunFn: func(ctx context.Context, act resources.Action, _ func(any) error) (any, error) {
			_, spec, err := c.load(ctx, act.Target.Name)
			if err != nil {
				return nil, err
			}
			id, err := c.FW.Apply(ctx, act.ID, spec)
			if errors.Is(err, fwtx.ErrPending) {
				return nil, actions.Reject("a firewall transaction is already open")
			}
			a.Enqueue(resources.KindHostConfig, act.Target.Name)
			if err != nil {
				return nil, err
			}
			return map[string]any{"transactionId": id}, nil
		},
		// After a restart the transaction itself was recovered by fwtx: an
		// open one that this action started counts as started.
		RecoverFn: func(ctx context.Context, act resources.Action, _ json.RawMessage) (string, string, any) {
			r, err := c.FW.State(ctx)
			if err == nil && r.TxID != "" && c.FW.TxAction(r.TxID) == act.ID &&
				(r.State == resources.FirewallArmed || r.State == resources.FirewallPendingConfirm) {
				return resources.ActionSucceeded, "", map[string]any{"transactionId": r.TxID}
			}
			return resources.ActionFailed, actions.ReasonInterrupted, nil
		},
	})
	a.Actions.Register(resources.ActionFirewallConfirm, agent.FuncHandler{
		CheckFn: func(ctx context.Context, act resources.Action) (string, error) {
			var pre resources.FirewallConfirmPre
			if err := errors.Join(actions.DecodeStrictRaw(act.Preconditions, &pre), actions.DecodeStrictRaw(act.Params, &resources.Empty{})); err != nil {
				return "", err
			}
			return c.FW.Check(ctx, pre.TransactionID, pre.Nonce)
		},
		RunFn: func(ctx context.Context, act resources.Action, _ func(any) error) (any, error) {
			var pre resources.FirewallConfirmPre
			_ = actions.DecodeStrictRaw(act.Preconditions, &pre)
			baseline, err := c.FW.Confirm(ctx, pre.TransactionID, pre.Nonce)
			a.Enqueue(resources.KindHostConfig, act.Target.Name)
			if err != nil {
				return nil, err
			}
			return map[string]any{"baselineDigest": baseline}, nil
		},
	})
}

// load returns the stored generation and spec of the HostConfig.
func (c *Controller) load(ctx context.Context, name string) (int64, *resources.HostConfigSpec, error) {
	r, err := c.A.DB.GetResource(ctx, resources.KindHostConfig, name)
	if err != nil {
		return 0, nil, err
	}
	var spec resources.HostConfigSpec
	if err := json.Unmarshal(r.SpecBytes, &spec); err != nil {
		return 0, nil, err
	}
	return r.Generation, &spec, nil
}
