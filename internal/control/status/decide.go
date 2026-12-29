// Package status derives the control plane's view of tenants and hosts
// from the mirrored agent status (01 §5.1, §5.6). Every transition requires
// the reported observedGeneration — and for proxy decisions the
// ProxyVerified condition's own generation — to equal the current
// generation (01 §4.2), so a delayed report never triggers a second swap.
package status

import (
	"encoding/json"

	"claudam/internal/control/tenants"
	"claudam/internal/guest/gwapi"
	"claudam/internal/resources"
)

// Input is everything one decision looks at.
type Input struct {
	Phase  string // control-plane phase
	Reason string // control-plane phase reason
	// Generation is the current spec generation; Delivered the one the
	// agent acknowledged.
	Generation, Delivered int64
	Absent                bool // spec.state is Absent

	MeridianVerified bool
	HasStatus        bool
	Observed         int64 // status.observedGeneration
	AgentPhase       string
	AgentEverReady   bool
	BlockedReason    string
	FailReason       string
	// DegradedReason is the first false health condition as
	// "<type>/<reason>" (01 §5.6).
	DegradedReason string
	ProxyVerified  *resources.Condition

	CurrentProxy string // "address:port" of the assigned proxy
	EverReady    bool   // tenants.ever_ready
}

// DeleteReasonPrefix starts phase_reason of a Deleting tenant whose delete
// is stuck: out of retries or held by the delete quota (01 §5.6).
const DeleteReasonPrefix = "Delete/"

// Decision is the outcome. To == "" means no change.
type Decision struct {
	To, Reason string
	// ProxyFailure asks the caller to handle a proxy-side failure of the
	// current proxy (01 §8.3): mark it, count it, swap or stop.
	ProxyFailure bool
	// Counted: the failure was already marked and counted (re-evaluation
	// of a tenant held by the breaker or an empty pool).
	Counted bool
	Verdict string
}

// ProxySide are the verdicts that blame the proxy (01 §8.3).
var ProxySide = map[string]bool{
	gwapi.VerdictProxyUnreachable: true, gwapi.VerdictProxyAuthFailed: true, gwapi.VerdictProxyNoUDP: true,
	gwapi.VerdictProxyDNSFailed: true, gwapi.VerdictEgressDuplicate: true,
}

type pvDetails struct {
	Proxy    string `json:"proxy"`
	EgressIP string `json:"egressIP"`
}

func details(c *resources.Condition) pvDetails {
	var d pvDetails
	if c != nil && len(c.Details) > 0 {
		_ = json.Unmarshal(c.Details, &d)
	}
	return d
}

// versionsMatch is the precondition of every status-driven transition.
func (in Input) versionsMatch() bool { return in.HasStatus && in.Observed == in.Generation }

// proxyFailed reports a proxy-side failure of the current proxy, judged
// on the current generation.
func (in Input) proxyFailed() bool {
	c := in.ProxyVerified
	return in.versionsMatch() && c != nil && c.Status == resources.CondFalse && c.ObservedGeneration == in.Generation &&
		ProxySide[c.Reason] && details(c).Proxy == in.CurrentProxy && in.CurrentProxy != ""
}

// Passed reports a pass of the current proxy on the current generation;
// it returns the egress IP.
func (in Input) Passed() (string, bool) {
	c := in.ProxyVerified
	if !in.versionsMatch() || c == nil || !c.IsTrue() || c.ObservedGeneration != in.Generation {
		return "", false
	}
	d := details(c)
	if d.Proxy != in.CurrentProxy || in.CurrentProxy == "" || d.EgressIP == "" {
		return "", false
	}
	return d.EgressIP, true
}

// Decide applies 01 §5.6 to one tenant. It is pure; the caller applies
// the decision and calls it again until it returns no change.
func Decide(in Input) Decision {
	switch in.Phase {
	case tenants.Requested, tenants.Unschedulable, tenants.PendingDeletion, tenants.Purged, tenants.Deleted:
		return Decision{}
	case tenants.Scheduled, tenants.ProxySwapping:
		// Waiting for the agent to take the new generation.
		if in.Delivered >= in.Generation {
			return Decision{To: tenants.Declared}
		}
		return Decision{}
	case tenants.Updating:
		if in.Delivered >= in.Generation {
			return Decision{To: tenants.Converging}
		}
		return Decision{}
	}
	if !in.versionsMatch() {
		return Decision{}
	}
	if in.Phase == tenants.Declared {
		return Decision{To: tenants.Converging}
	}
	if in.Phase == tenants.Deleting {
		switch in.AgentPhase {
		case resources.TenantDeleted:
			return Decision{To: tenants.Deleted}
		// Stuck deletes stay Deleting with a Delete/ reason, which
		// counts as needs-attention (01 §5.6, 03 §4.6).
		case resources.TenantBlocked:
			return Decision{To: tenants.Deleting, Reason: DeleteReasonPrefix + in.BlockedReason}
		case resources.TenantFailed:
			r := in.FailReason
			if r == "" {
				r = resources.ReasonDeleteFailed // an agent that does not report status.failed
			}
			return Decision{To: tenants.Deleting, Reason: DeleteReasonPrefix + r}
		}
		return Decision{To: tenants.Deleting, Reason: ""}
	}
	if in.Absent {
		return Decision{}
	}
	everReady := in.EverReady || in.AgentEverReady
	if in.proxyFailed() && !everReady {
		v := in.ProxyVerified.Reason
		switch {
		case in.Phase == tenants.Converging:
			return Decision{ProxyFailure: true, Verdict: v}
		case in.Phase == tenants.Blocked && in.Reason == resources.BlockedProxyCheckFailed:
			// Mirrored before the verdict arrived (an agent that kept the
			// previous proxy's Blocked across a swap, R7): still swap.
			return Decision{ProxyFailure: true, Verdict: v}
		case in.Phase == tenants.Blocked && (in.Reason == tenants.ReasonProxySwapSuspended || in.Reason == tenants.ReasonNoFreeProxy):
			return Decision{ProxyFailure: true, Counted: true, Verdict: v}
		case in.Phase == tenants.Failed && in.Reason == tenants.ReasonProxySwapLimit:
			return Decision{}
		}
	}
	if in.Phase == tenants.Failed {
		// Only a Retry gets a Failed tenant going again (01 §5.6).
		switch in.AgentPhase {
		case resources.TenantPending, resources.TenantProvisioning, resources.TenantUpdating:
			return Decision{To: tenants.Converging}
		case resources.TenantReady:
			return Decision{To: tenants.Ready}
		case resources.TenantDegraded:
			return Decision{To: tenants.Degraded, Reason: in.DegradedReason}
		case resources.TenantFailed:
			if in.Reason == tenants.ReasonProxySwapLimit || hasPrefix(in.Reason, tenants.ReasonRejectedPrefix) {
				return Decision{}
			}
			return Decision{To: tenants.Failed, Reason: in.FailReason}
		}
		return Decision{}
	}
	switch in.AgentPhase {
	case resources.TenantReady:
		return Decision{To: tenants.Ready}
	case resources.TenantDegraded:
		return Decision{To: tenants.Degraded, Reason: in.DegradedReason}
	case resources.TenantBlocked:
		return Decision{To: tenants.Blocked, Reason: in.BlockedReason}
	case resources.TenantFailed:
		return Decision{To: tenants.Failed, Reason: in.FailReason}
	case resources.TenantPending, resources.TenantProvisioning, resources.TenantUpdating:
		return Decision{To: tenants.Converging}
	}
	return Decision{}
}

func hasPrefix(s, p string) bool { return len(s) >= len(p) && s[:len(p)] == p }
