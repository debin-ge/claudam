package reconcile

import (
	"context"
	"time"

	"claudam/internal/resources"
)

// The host's spec.policies (02 §1.3) as the engine applies them. A missing
// HostConfig or a zero field means the built-in default.

func (e *Engine) policies(ctx context.Context) resources.PoliciesSpec {
	if e.Policies == nil {
		return resources.PoliciesSpec{}
	}
	return e.Policies(ctx)
}

// RetryBudget is policies.retryBudget, capped at the hard maximum
// (invariant 10).
func (e *Engine) RetryBudget(ctx context.Context) int {
	n := e.policies(ctx).RetryBudget
	if n <= 0 {
		n = resources.RetryBudgetDefault
	}
	return min(n, resources.RetryBudgetHardMax)
}

// BackoffMax is policies.backoffMaxSeconds.
func (e *Engine) BackoffMax(ctx context.Context) time.Duration {
	if s := e.policies(ctx).BackoffMaxSeconds; s > 0 {
		return time.Duration(s) * time.Second
	}
	return resources.StepBackoffMaxDefault
}

// FlapLimit is policies.flapLimitPerHour.
func (e *Engine) FlapLimit(ctx context.Context) int {
	if n := e.policies(ctx).FlapLimitPerHour; n > 0 {
		return n
	}
	return resources.FlapLimitDefault
}
