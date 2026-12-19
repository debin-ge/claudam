package resources

import "time"

// Built-in defaults (02 §9). Kept in one place so they can be checked
// against the document line by line.
const (
	StepBackoffInitial    = 5 * time.Second
	StepBackoffMaxDefault = 600 * time.Second
	RetryBudgetDefault    = 8
	RetryBudgetHardMax    = 20 // invariant 10
	GlobalBackoffInitial  = 5 * time.Second
	GlobalBackoffMax      = 60 * time.Second
	ResyncTenant          = 60 * time.Second
	// ResyncTenantSettled is the resync of a tenant whose steps are all done
	// (health, 01 §9.4 「本平台的 VM」 30 s).
	ResyncTenantSettled    = 30 * time.Second
	ResyncHostConfig       = 60 * time.Second
	ResyncTemplateNotReady = 30 * time.Second
	FlapLimitDefault       = 5
	FlapWindow             = time.Hour
	FlapQuietToRecover     = time.Hour
	DeleteQuotaDefault     = 3
	DeleteQuotaHardMax     = 10 // invariant 10
	DeleteQuotaWindow      = time.Hour
	DestroyRetention       = 24 * time.Hour

	FirewallTxTimeout        = 300 * time.Second
	FirewallApplyWriteBudget = 60 * time.Second
	FirewallCanaryPort       = 9444

	UpgradeTrial      = 600 * time.Second
	UpgradeDrainLimit = 300 * time.Second

	ProxySwapMaxPerTenant  = 3
	ProxyCircuitBreakerRun = 4
	ProxySelfcheckRounds   = 2
	ProxySelfcheckGap      = 30 * time.Second
	ProxyHealthInterval    = 10 * time.Minute
	// GatewayStatusInterval is the `claudam-gw status` patrol (01 §9.4).
	GatewayStatusInterval = 5 * time.Minute
	// GatewayServicesGrace: services found down while the gateway has run
	// for less than this are not corrected (04 §4.7).
	GatewayServicesGrace = 2 * time.Minute
	// GuestsBootWait: after a host boot, power is not corrected until PVE's
	// own startall is done, at most this long after the boot (04 §4.7).
	GuestsBootWait = 10 * time.Minute
	// PatrolTick is how often the tenant patrol loop looks for due checks.
	PatrolTick                 = 30 * time.Second
	ProxyHealthFailuresToFalse = 3

	CapacityRecheck = 5 * time.Minute

	// The platform access point (02 §9; 04 §14.6, §14.7).
	GuestReadyAccess = 180 * time.Second
	// ResyncAccessPointSettled is the resync of an access point whose
	// steps are all done: the port forward is read on every pass.
	ResyncAccessPointSettled = time.Minute
	AccessStatusInterval     = 5 * time.Minute
	AccessProbeInterval      = 5 * time.Minute
	AccessProbeFailsToFalse  = 2
	AccessRelayCheckInterval = 30 * time.Minute
	// ForwardingRecheck: the forwarding switches are read again this
	// often while AccessPointForwarded waits for them (04 §14.4).
	ForwardingRecheck = 5 * time.Minute
	// Account writes back off like steps, without a budget (04 §14.7).
	AccountBackoffInitial = 5 * time.Second
	AccountBackoffMax     = 600 * time.Second

	GuestReadyGateway = 180 * time.Second
	GuestReadyWork    = 300 * time.Second
	GuestReadyBuildVM = 300 * time.Second
	GuestOutputLimit  = 64 * 1024

	HostRebootMinInterval  = 30 * time.Minute
	HostUpgradeMinInterval = 60 * time.Minute

	CertValidity    = 2 * 365 * 24 * time.Hour
	CAValidity      = 10 * 365 * 24 * time.Hour
	EventRetention  = 30 * 24 * time.Hour
	ActionRetention = 90 * 24 * time.Hour
	// JournalRetention keeps the agent's execution log (05 §3.4).
	JournalRetention = 90 * 24 * time.Hour
	// RetentionInterval is how often the agent prunes, on the monotonic
	// clock; it also prunes once at start.
	RetentionInterval = 24 * time.Hour
	// ControlEventRetention keeps control-plane events (05 §2.5).
	ControlEventRetention = 180 * 24 * time.Hour

	ConnStaleAfter   = time.Minute
	ConnOfflineAfter = 10 * time.Minute
	FullReconcile    = 10 * time.Minute
)

// Guest Agent call kinds and their hard timeouts (02 §9).
const (
	GuestCallGWStatus          = "claudam-gw-status"
	GuestCallGWRestartServices = "claudam-gw-restart-services"
	GuestCallGWApply           = "claudam-gw-apply"
	GuestCallWorkProbe         = "work-probe"
	GuestCallGWSelfcheck       = "claudam-gw-selfcheck"
	GuestCallCloudInitWait     = "cloud-init-wait"
	GuestCallTemplateInstall   = "template-install"
	GuestCallAPApply           = "claudam-ap-apply"
	GuestCallAPStatus          = "claudam-ap-status"
	GuestCallAPAccountPut      = "claudam-ap-account-put"
	GuestCallAPAccountDelete   = "claudam-ap-account-delete"
	GuestCallAPCheck           = "claudam-ap-check"
	GuestCallAPRestartServices = "claudam-ap-restart-services"
	// Installing work software (04 §7.3a): start one item in the
	// background, then read its state.
	GuestCallWorkInstallStart  = "work-install-start"
	GuestCallWorkInstallStatus = "work-install-status"
)

var guestTimeouts = map[string]time.Duration{
	GuestCallGWStatus:          15 * time.Second,
	GuestCallGWRestartServices: 60 * time.Second,
	GuestCallGWApply:           120 * time.Second,
	GuestCallWorkProbe:         120 * time.Second,
	GuestCallGWSelfcheck:       150 * time.Second,
	GuestCallCloudInitWait:     300 * time.Second,
	GuestCallTemplateInstall:   300 * time.Second,
	GuestCallAPApply:           120 * time.Second,
	GuestCallAPStatus:          15 * time.Second,
	GuestCallAPAccountPut:      30 * time.Second,
	GuestCallAPAccountDelete:   30 * time.Second,
	GuestCallAPCheck:           30 * time.Second,
	GuestCallAPRestartServices: 60 * time.Second,
	GuestCallWorkInstallStart:  30 * time.Second,
	GuestCallWorkInstallStatus: 15 * time.Second,
}

// Installing work software (02 §7.2, §9; 04 §7.3a).
const (
	// InstallVerifyTimeout bounds an item's verify command in the VM.
	InstallVerifyTimeout = 60 * time.Second
	// InstallTimeoutSlack is added to an item's timeoutSeconds for the
	// agent's own monotonic backstop; the VM's timeout(1) normally fires
	// first.
	InstallTimeoutSlack = 90 * time.Second
	// InstallFailLimit: the same item failing this many times in a row
	// stops the tenant in Failed, instead of the retry budget.
	InstallFailLimit = 3
	// InstallLogTailBytes is how much of an item's log comes back.
	InstallLogTailBytes = 1024
)

// GuestCallTimeoutDefault applies to call kinds not listed above.
const GuestCallTimeoutDefault = 120 * time.Second

// GuestCallTimeout returns the hard timeout for a Guest Agent call kind.
func GuestCallTimeout(kind string) time.Duration {
	if d, ok := guestTimeouts[kind]; ok {
		return d
	}
	return GuestCallTimeoutDefault
}

// StepBackoff returns the delay after n consecutive failures (n >= 1).
func StepBackoff(n int, max time.Duration) time.Duration {
	if max <= 0 {
		max = StepBackoffMaxDefault
	}
	d := StepBackoffInitial
	for i := 1; i < n; i++ {
		d *= 2
		if d >= max {
			return max
		}
	}
	if d > max {
		return max
	}
	return d
}
