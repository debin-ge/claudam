package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"claudam/internal/agent/actions"
	"claudam/internal/pki"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
)

// FuncHandler adapts functions to actions.Handler. Recover defaults to
// failing with Interrupted: an action that was running when the agent
// stopped is never executed a second time.
type FuncHandler struct {
	CheckFn   func(ctx context.Context, a resources.Action) (string, error)
	RunFn     func(ctx context.Context, a resources.Action, checkpoint func(any) error) (any, error)
	RecoverFn func(ctx context.Context, a resources.Action, cp json.RawMessage) (string, string, any)
}

// Check implements actions.Handler.
func (h FuncHandler) Check(ctx context.Context, a resources.Action) (string, error) {
	if h.CheckFn == nil {
		return "", nil
	}
	return h.CheckFn(ctx, a)
}

// Run implements actions.Handler.
func (h FuncHandler) Run(ctx context.Context, a resources.Action, cp func(any) error) (any, error) {
	return h.RunFn(ctx, a, cp)
}

// Recover implements actions.Handler.
func (h FuncHandler) Recover(ctx context.Context, a resources.Action, cp json.RawMessage) (string, string, any) {
	if h.RecoverFn == nil {
		return resources.ActionFailed, actions.ReasonInterrupted, nil
	}
	return h.RecoverFn(ctx, a, cp)
}

// Checker runs one inspection item for RunChecks (01 §6.5). Items are
// registered by controllers (HostConfig health items in M3, M6).
type Checker func(ctx context.Context) (ok bool, details map[string]any, err error)

// RegisterCheck adds an inspection item.
func (a *Agent) RegisterCheck(item string, c Checker) {
	a.checksMu.Lock()
	defer a.checksMu.Unlock()
	if a.checks == nil {
		a.checks = map[string]Checker{}
	}
	a.checks[item] = c
}

// RunChecks runs every registered inspection item now and records results.
func (a *Agent) RunChecks(ctx context.Context) (map[string]any, error) {
	a.checksMu.Lock()
	items := make(map[string]Checker, len(a.checks))
	for k, v := range a.checks {
		items[k] = v
	}
	a.checksMu.Unlock()
	out := map[string]any{}
	for item, c := range items {
		ok, details, err := c(ctx)
		if err != nil {
			if reconcile.ClassOf(err) == reconcile.ClassGlobal {
				return nil, err
			}
			ok, details = false, map[string]any{"error": err.Error()}
		}
		out[item] = map[string]any{"ok": ok, "details": details}
		b, _ := json.Marshal(details)
		if err := a.DB.Tx(ctx, func(tx *sqlite.Tx) error {
			return tx.AddCheck(item, resources.KindHostConfig, a.opt.Identity.Node, ok, b)
		}); err != nil {
			return nil, err
		}
	}
	if a.PVE != nil {
		if _, err := a.CollectFacts(ctx); err != nil {
			out["facts"] = map[string]any{"ok": false, "details": map[string]any{"error": err.Error()}}
		}
	}
	a.Enqueue(resources.KindHostConfig, a.opt.Identity.Node)
	return out, nil
}

func decodePre(a resources.Action, out any) error {
	if err := actions.DecodeStrictRaw(a.Preconditions, out); err != nil {
		return err
	}
	return nil
}

func decodeParams(a resources.Action, out any) error {
	return actions.DecodeStrictRaw(a.Params, out)
}

// registerBaseActions installs the actions owned by the runtime itself:
// RunChecks, AllowBulkDelete, Pause, Resume, Retry. Others are registered by
// their controllers.
func (a *Agent) registerBaseActions() {
	a.Actions.Register(resources.ActionRunChecks, FuncHandler{
		CheckFn: func(ctx context.Context, act resources.Action) (string, error) {
			return "", errors.Join(decodePre(act, &resources.Empty{}), decodeParams(act, &resources.Empty{}))
		},
		RunFn: func(ctx context.Context, act resources.Action, _ func(any) error) (any, error) {
			return a.RunChecks(ctx)
		},
		// Checks only observe: running them again after a restart is safe,
		// but the action itself is still not executed twice.
	})

	a.Actions.Register(resources.ActionAllowBulkDelete, FuncHandler{
		CheckFn: func(ctx context.Context, act resources.Action) (string, error) {
			var p resources.AllowBulkDeleteParams
			if err := errors.Join(decodePre(act, &resources.Empty{}), decodeParams(act, &p)); err != nil {
				return "", err
			}
			if p.Count < 1 || p.Count > 240 {
				return "", resources.Errf(resources.CodeSchemaInvalidValue, "count must be 1 to 240").WithDetail("field", "params.count")
			}
			if p.ValidSeconds < 1 || p.ValidSeconds > 3600 {
				return "", resources.Errf(resources.CodeSchemaInvalidValue, "validSeconds must be 1 to 3600").WithDetail("field", "params.validSeconds")
			}
			return "", nil
		},
		RunFn: func(ctx context.Context, act resources.Action, _ func(any) error) (any, error) {
			var p resources.AllowBulkDeleteParams
			_ = decodeParams(act, &p)
			err := a.DB.Tx(ctx, func(tx *sqlite.Tx) error {
				if err := tx.AddDeleteGrant(NewDeleteGrant(a.clock, int64(p.ValidSeconds), int64(p.Count), "")); err != nil {
					return err
				}
				return reconcile.AppendEvent(tx, resources.EvDeleteQuotaGranted, resources.KindHostConfig, act.Target.Name,
					fmt.Sprintf("bulk delete allowed: %d within %ds", p.Count, p.ValidSeconds), map[string]any{"count": p.Count, "validSeconds": p.ValidSeconds})
			})
			if err != nil {
				return nil, err
			}
			a.EnqueueKind(resources.KindTenant)
			return map[string]any{"count": p.Count, "validSeconds": p.ValidSeconds}, nil
		},
	})

	a.Actions.Register(resources.ActionPause, FuncHandler{
		CheckFn: func(ctx context.Context, act resources.Action) (string, error) {
			var p resources.PauseParams
			if err := errors.Join(decodePre(act, &resources.Empty{}), decodeParams(act, &p)); err != nil {
				return "", err
			}
			if p.DurationSeconds < 1 || p.DurationSeconds > 86400 {
				return "", resources.Errf(resources.CodeSchemaInvalidValue, "durationSeconds must be 1 to 86400").WithDetail("field", "params.durationSeconds")
			}
			if len(p.Note) > 256 {
				return "", resources.Errf(resources.CodeSchemaInvalidValue, "note must be at most 256 bytes").WithDetail("field", "params.note")
			}
			return "", nil
		},
		RunFn: func(ctx context.Context, act resources.Action, _ func(any) error) (any, error) {
			var p resources.PauseParams
			_ = decodeParams(act, &p)
			until := a.clock.Now().Add(time.Duration(p.DurationSeconds) * time.Second).UTC().Format(time.RFC3339)
			if err := pki.WriteFileAtomic(a.opt.Paths.Pause(), []byte("until="+until+"\n"), 0o644); err != nil {
				return nil, err
			}
			a.InvalidatePauseCache()
			// HOST_PAUSED is recorded when the HostConfig status shows the
			// switch on, as for a pause file created on the host (02 §8).
			a.Enqueue(resources.KindHostConfig, act.Target.Name)
			return map[string]any{"until": until}, nil
		},
		RecoverFn: func(ctx context.Context, act resources.Action, _ json.RawMessage) (string, string, any) {
			if a.Paused() {
				return resources.ActionSucceeded, "", map[string]any{}
			}
			return resources.ActionFailed, actions.ReasonInterrupted, nil
		},
	})

	a.Actions.Register(resources.ActionResume, FuncHandler{
		CheckFn: func(ctx context.Context, act resources.Action) (string, error) {
			return "", errors.Join(decodePre(act, &resources.Empty{}), decodeParams(act, &resources.Empty{}))
		},
		RunFn: func(ctx context.Context, act resources.Action, _ func(any) error) (any, error) {
			if err := os.Remove(a.opt.Paths.Pause()); err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
			a.InvalidatePauseCache()
			// HOST_RESUMED is recorded with the HostConfig status (02 §8).
			a.EnqueueAllNow(ctx)
			return map[string]any{}, nil
		},
		RecoverFn: func(ctx context.Context, act resources.Action, _ json.RawMessage) (string, string, any) {
			if !a.Paused() {
				return resources.ActionSucceeded, "", map[string]any{}
			}
			return resources.ActionFailed, actions.ReasonInterrupted, nil
		},
	})

	a.Actions.Register(resources.ActionRetry, FuncHandler{
		CheckFn: func(ctx context.Context, act resources.Action) (string, error) {
			var pre resources.GenerationPre
			var p resources.RetryParams
			if err := errors.Join(decodePre(act, &pre), decodeParams(act, &p)); err != nil {
				return "", err
			}
			switch p.Scope {
			case resources.RetryScopeSteps, resources.RetryScopeFlapping, resources.RetryScopeDeleteQuota:
			default:
				return "", resources.Errf(resources.CodeSchemaInvalidValue, "unknown scope %q", p.Scope).WithDetail("field", "params.scope")
			}
			r, err := a.DB.GetResource(ctx, act.Target.Kind, act.Target.Name)
			if err != nil {
				return "", err
			}
			if r.Generation != pre.Generation {
				return fmt.Sprintf("generation is %d, not %d", r.Generation, pre.Generation), nil
			}
			return "", nil
		},
		RunFn: func(ctx context.Context, act resources.Action, _ func(any) error) (any, error) {
			var p resources.RetryParams
			_ = decodeParams(act, &p)
			err := a.DB.Tx(ctx, func(tx *sqlite.Tx) error {
				switch p.Scope {
				case resources.RetryScopeSteps:
					if act.Target.Kind == resources.KindTenant {
						// Install items count their own failures (04 §7.3a).
						if err := tx.ClearWorkInstallFailures(act.Target.Name); err != nil {
							return err
						}
					}
					return a.Engine.ClearFailures(ctx, tx, act.Target.Kind, act.Target.Name)
				case resources.RetryScopeFlapping:
					hs, err := tx.ListHealth(act.Target.Kind, act.Target.Name)
					if err != nil {
						return err
					}
					for _, h := range hs {
						if h.FlappingSince == "" && len(h.Corrections) == 0 {
							continue
						}
						h.FlappingSince, h.Corrections = "", nil
						if err := tx.PutHealth(h); err != nil {
							return err
						}
						if err := reconcile.AppendEvent(tx, resources.EvDriftFlappingCleared, act.Target.Kind, act.Target.Name, "correction resumed: "+h.Item, map[string]any{"item": h.Item}); err != nil {
							return err
						}
					}
				case resources.RetryScopeDeleteQuota:
					// A one-off grant of one destructive operation for the
					// target only (05 §3.4); the Tenant controller consumes
					// it when its delete is blocked by the quota (01 §6.3).
					// A Retry on the HostConfig grants one for any tenant.
					tenant := ""
					if act.Target.Kind == resources.KindTenant {
						tenant = act.Target.Name
					}
					if err := tx.AddDeleteGrant(NewDeleteGrant(a.clock, 3600, 1, tenant)); err != nil {
						return err
					}
					return reconcile.AppendEvent(tx, resources.EvDeleteQuotaGranted, act.Target.Kind, act.Target.Name, "delete quota bypass for one operation", map[string]any{"count": 1})
				}
				return nil
			})
			if err != nil {
				return nil, err
			}
			a.Enqueue(act.Target.Kind, act.Target.Name)
			return map[string]any{"scope": p.Scope}, nil
		},
	})
}

// EnqueueKind schedules every resource of a kind.
func (a *Agent) EnqueueKind(kind string) {
	_ = a.DB.View(context.Background(), func(tx *sqlite.Tx) error {
		l, err := tx.ListResources(kind)
		for _, r := range l {
			a.Enqueue(r.Kind, r.Name)
		}
		return err
	})
}

// EnqueueAllNow schedules everything (after resume).
func (a *Agent) EnqueueAllNow(ctx context.Context) { a.EnqueueAll(ctx) }

// SubmitAction implements POST /v1/actions. The second result selects
// HTTP 200 instead of 202: a repeated id, or a record Rejected at acceptance
// (a failed precondition is not an HTTP error, 03 §2.5).
func (a *Agent) SubmitAction(ctx context.Context, body []byte) (any, bool, error) {
	rec, existed, err := a.Actions.Submit(ctx, body)
	if err != nil {
		return nil, false, err
	}
	return rec, existed || rec.Status.State == resources.ActionRejected, nil
}

// GetAction implements GET /v1/actions/{id}.
func (a *Agent) GetAction(ctx context.Context, id string) (any, error) {
	rec, err := a.Actions.Get(ctx, id)
	if errors.Is(err, sqlite.ErrNotFound) {
		return nil, fmt.Errorf("action %s: %w", id, sqlite.ErrNotFound)
	}
	return rec, err
}

// ListActions implements GET /v1/actions.
func (a *Agent) ListActions(ctx context.Context, state, target string) (any, error) {
	l, err := a.Actions.List(ctx, state, target)
	if l == nil {
		l = []resources.ActionRecord{}
	}
	return l, err
}
