package resources

// Event levels and codes (02 §8). Messages and details never carry secrets.
const (
	LevelInfo     = "Info"
	LevelWarning  = "Warning"
	LevelCritical = "Critical"
)

const (
	EvHostStepDone                  = "HOST_STEP_DONE"
	EvHostStepFailed                = "HOST_STEP_FAILED"
	EvHostDriftCorrected            = "HOST_DRIFT_CORRECTED"
	EvHostFirewallTxStarted         = "HOST_FIREWALL_TX_STARTED"
	EvHostFirewallConfirmed         = "HOST_FIREWALL_CONFIRMED"
	EvHostFirewallReverted          = "HOST_FIREWALL_REVERTED"
	EvHostFirewallDisabledExt       = "HOST_FIREWALL_DISABLED_EXTERNALLY"
	EvHostFirewallReenabled         = "HOST_FIREWALL_REENABLED"
	EvHostFirewallDrifted           = "HOST_FIREWALL_DRIFTED"
	EvHostPVEUnreachable            = "HOST_PVE_UNREACHABLE"
	EvHostPVERecovered              = "HOST_PVE_RECOVERED"
	EvHostRebooted                  = "HOST_REBOOTED"
	EvHostPackagesUpgraded          = "HOST_PACKAGES_UPGRADED"
	EvHostPVEVersionUntested        = "HOST_PVE_VERSION_UNTESTED"
	EvHostRootNoSecondFactor        = "HOST_ROOT_NO_SECOND_FACTOR"
	EvHostDiskWearHigh              = "HOST_DISK_WEAR_HIGH"
	EvHostStorageLow                = "HOST_STORAGE_LOW"
	EvHostTimeUnsynced              = "HOST_TIME_UNSYNCED"
	EvHostCertExpiring              = "HOST_CERT_EXPIRING"
	EvHostPendingNetworkChanges     = "HOST_PENDING_NETWORK_CHANGES"
	EvHostUplinkChanged             = "HOST_UPLINK_CHANGED"
	EvHostPaused                    = "HOST_PAUSED"
	EvHostResumed                   = "HOST_RESUMED"
	EvTemplateReady                 = "TEMPLATE_READY"
	EvTemplateFailed                = "TEMPLATE_FAILED"
	EvTenantStepDone                = "TENANT_STEP_DONE"
	EvTenantStepFailed              = "TENANT_STEP_FAILED"
	EvTenantReady                   = "TENANT_READY"
	EvTenantDeleted                 = "TENANT_DELETED"
	EvTenantBlocked                 = "TENANT_BLOCKED"
	EvTenantProxyCheckFailed        = "TENANT_PROXY_CHECK_FAILED"
	EvTenantProxyUnhealthy          = "TENANT_PROXY_UNHEALTHY"
	EvTenantProxyRecovered          = "TENANT_PROXY_RECOVERED"
	EvTenantGatewayRestarted        = "TENANT_GATEWAY_RESTARTED"
	EvTenantGatewayRecreated        = "TENANT_GATEWAY_RECREATED"
	EvTenantGatewayReconfigured     = "TENANT_GATEWAY_RECONFIGURED"
	EvTenantWorkMissing             = "TENANT_WORK_MISSING"
	EvTenantGatewayDirectNotBlocked = "TENANT_GATEWAY_DIRECT_NOT_BLOCKED"
	EvTenantConfigDrift             = "TENANT_CONFIG_DRIFT"
	EvTenantVMBusy                  = "TENANT_VM_BUSY"
	EvTenantVMBusyCleared           = "TENANT_VM_BUSY_CLEARED"

	// Platform access point (02 §8).
	EvAccessPointReady          = "ACCESS_POINT_READY"
	EvAccessPointFailed         = "ACCESS_POINT_FAILED"
	EvAccessPointRestarted      = "ACCESS_POINT_RESTARTED"
	EvAccessPointRecreated      = "ACCESS_POINT_RECREATED"
	EvAccessPointReconfigured   = "ACCESS_POINT_RECONFIGURED"
	EvAccessForwardRestored     = "ACCESS_FORWARD_RESTORED"
	EvAccessUnreachable         = "ACCESS_UNREACHABLE"
	EvAccessReachable           = "ACCESS_REACHABLE"
	EvAccessAccountApplied      = "ACCESS_ACCOUNT_APPLIED"
	EvAccessAccountRemoved      = "ACCESS_ACCOUNT_REMOVED"
	EvAccessRelayCheckFailed    = "ACCESS_RELAY_CHECK_FAILED"
	EvDriftFlapping             = "DRIFT_FLAPPING"
	EvDriftFlappingCleared      = "DRIFT_FLAPPING_CLEARED"
	EvOrphanVMFound             = "ORPHAN_VM_FOUND"
	EvOrphanVNetFound           = "ORPHAN_VNET_FOUND"
	EvDeleteQuotaExceeded       = "DELETE_QUOTA_EXCEEDED"
	EvDeleteQuotaGranted        = "DELETE_QUOTA_GRANTED"
	EvActionAccepted            = "ACTION_ACCEPTED"
	EvActionSucceeded           = "ACTION_SUCCEEDED"
	EvActionFailed              = "ACTION_FAILED"
	EvActionRejected            = "ACTION_REJECTED"
	EvActionExpired             = "ACTION_EXPIRED"
	EvAgentStarted              = "AGENT_STARTED"
	EvAgentUpgradeStaged        = "AGENT_UPGRADE_STAGED"
	EvAgentUpgradeConfirmed     = "AGENT_UPGRADE_CONFIRMED"
	EvAgentUpgradeRolledBack    = "AGENT_UPGRADE_ROLLED_BACK"
	EvAgentStoreCreated         = "AGENT_STORE_CREATED"
	EvControllerStaleRejected   = "CONTROLLER_STALE_REJECTED"
	EvControllerUnknownRejected = "CONTROLLER_UNKNOWN_REJECTED"
	EvControllerTakeover        = "CONTROLLER_TAKEOVER"
	EvResourceRejected          = "RESOURCE_REJECTED"
	EvInvariantViolation        = "INVARIANT_VIOLATION"

	// Control plane events.
	EvCPHostOffline         = "CP_HOST_OFFLINE"
	EvCPHostOnline          = "CP_HOST_ONLINE"
	EvCPReconcileConflict   = "CP_RECONCILE_CONFLICT"
	EvCPProxyMarkedBad      = "CP_PROXY_MARKED_BAD"
	EvCPProxySwapSuspended  = "CP_PROXY_SWAP_SUSPENDED"
	EvCPTenantUnschedulable = "CP_TENANT_UNSCHEDULABLE"
	// EvCPTenantSoftwareSkipped: a tenant was scheduled without the install
	// items it chose that were deleted while it waited. No longer recorded
	// (08 rule 5.24); older events stay in the log.
	EvCPTenantSoftwareSkipped = "CP_TENANT_SOFTWARE_SKIPPED"
	EvCPBackupDone            = "CP_BACKUP_DONE"
	EvCPBackupFailed          = "CP_BACKUP_FAILED"
	EvCPBackupUploaded        = "CP_BACKUP_UPLOADED"
	EvCPBackupUploadFailed    = "CP_BACKUP_UPLOAD_FAILED"
	EvCPEpochMismatch         = "CP_EPOCH_MISMATCH"
	EvCPAgentStoreChanged     = "CP_AGENT_STORE_CHANGED"
	EvCPCertRenewed           = "CP_CERT_RENEWED"
	EvCPHostEnrolled          = "CP_HOST_ENROLLED"
	EvCPHostEnrollFailed      = "CP_HOST_ENROLL_FAILED"
	EvCPAgentReinstalled      = "CP_AGENT_REINSTALLED"
	EvCPFirewallVerifyFail    = "CP_FIREWALL_VERIFY_FAILED"
	EvCPFirewallGaveUp        = "CP_FIREWALL_GAVE_UP"
	EvCPTakeoverDone          = "CP_TAKEOVER_DONE"
	EvCPHostTakenOver         = "CP_HOST_TAKEN_OVER"
	EvCPAgentUpgraded         = "CP_AGENT_UPGRADED"
	EvCPAgentUpgradeFailed    = "CP_AGENT_UPGRADE_FAILED"
	EvCPProbeTrialDone        = "CP_PROBE_TRIAL_DONE"
	EvCPProbeTrialFailed      = "CP_PROBE_TRIAL_FAILED"
	EvCPAccessUnreachable     = "CP_ACCESS_UNREACHABLE"
	EvCPAccessReachable       = "CP_ACCESS_REACHABLE"
	EvCPLoginFailed           = "CP_LOGIN_FAILED"
	// EvCPLoginPaused: 50 failed logins and reauthentications in an hour
	// pause every source for 15 minutes (03 §4.9).
	EvCPLoginPaused = "CP_LOGIN_PAUSED"
	// EvCPFirewallConfirmedLocally: with CLAUDAM_EXTERNAL_CHECKS=off a
	// firewall transaction was confirmed from the host itself (03 §3.3).
	EvCPFirewallConfirmedLocally = "CP_FIREWALL_CONFIRMED_LOCALLY"
	// EvCPLoginOTPChanged: whether the login wants a one-time code was
	// turned on or off (03 §4.9, 08 rule 8.11).
	EvCPLoginOTPChanged = "CP_LOGIN_OTP_CHANGED"
	// EvCPEnvironmentRequested: a user of the portal asked for an
	// environment (12 §6).
	EvCPEnvironmentRequested = "CP_ENVIRONMENT_REQUESTED"
	// EvCPMailFailed: a mail to a user of the portal was not sent; only the
	// first of failures in a row (12 §4).
	EvCPMailFailed = "CP_MAIL_FAILED"
	// EvCPMailLimitReached: the day's mails with a link or a code reached a
	// limit for the whole site (12 §5).
	EvCPMailLimitReached = "CP_MAIL_LIMIT_REACHED"
	// EvCPCleanupDisarmed: the deletion of expired tenants turned itself
	// off and stays off until the operator turns it on again (14 §3).
	EvCPCleanupDisarmed = "CP_CLEANUP_DISARMED"
	// EvCPPaymentUnmatched: the provider reported a payment that belongs to
	// no order (14 §2).
	EvCPPaymentUnmatched = "CP_PAYMENT_UNMATCHED"
)

// The end of a layout migration (04 §15.5, 02 §8).
const (
	EvCPHostLayoutMigrated        = "CP_HOST_LAYOUT_MIGRATED"
	EvCPHostLayoutMigrationFailed = "CP_HOST_LAYOUT_MIGRATION_FAILED"
)

// EventLevels maps each agent event code to its default level.
var EventLevels = map[string]string{
	EvHostStepDone: LevelInfo, EvHostStepFailed: LevelWarning, EvHostDriftCorrected: LevelWarning,
	EvHostFirewallTxStarted: LevelInfo, EvHostFirewallConfirmed: LevelInfo, EvHostFirewallReverted: LevelCritical,
	EvHostFirewallDisabledExt: LevelCritical, EvHostFirewallReenabled: LevelWarning, EvHostFirewallDrifted: LevelCritical,
	EvHostPVEUnreachable: LevelCritical, EvHostPVERecovered: LevelInfo, EvHostRebooted: LevelInfo,
	EvHostPackagesUpgraded: LevelInfo, EvHostPVEVersionUntested: LevelWarning, EvHostRootNoSecondFactor: LevelWarning,
	EvHostDiskWearHigh: LevelWarning, EvHostStorageLow: LevelWarning, EvHostTimeUnsynced: LevelWarning, EvHostCertExpiring: LevelWarning,
	EvHostPendingNetworkChanges: LevelCritical, EvHostUplinkChanged: LevelCritical, EvHostPaused: LevelWarning, EvHostResumed: LevelInfo,
	EvTemplateReady: LevelInfo, EvTemplateFailed: LevelWarning,
	EvTenantStepDone: LevelInfo, EvTenantStepFailed: LevelWarning, EvTenantReady: LevelInfo, EvTenantDeleted: LevelInfo,
	EvTenantBlocked: LevelWarning, EvTenantProxyCheckFailed: LevelWarning, EvTenantProxyUnhealthy: LevelWarning, EvTenantProxyRecovered: LevelInfo,
	EvTenantGatewayRestarted: LevelWarning, EvTenantGatewayRecreated: LevelWarning, EvTenantGatewayReconfigured: LevelWarning,
	EvTenantWorkMissing: LevelCritical, EvTenantGatewayDirectNotBlocked: LevelCritical, EvTenantConfigDrift: LevelWarning,
	EvTenantVMBusy: LevelWarning, EvTenantVMBusyCleared: LevelInfo,
	EvAccessPointReady: LevelInfo, EvAccessPointFailed: LevelWarning,
	EvAccessPointRestarted: LevelWarning, EvAccessPointRecreated: LevelWarning, EvAccessPointReconfigured: LevelWarning,
	EvAccessForwardRestored: LevelWarning, EvAccessUnreachable: LevelWarning, EvAccessReachable: LevelInfo,
	EvAccessAccountApplied: LevelInfo, EvAccessAccountRemoved: LevelInfo, EvAccessRelayCheckFailed: LevelWarning,
	EvDriftFlapping: LevelCritical, EvDriftFlappingCleared: LevelInfo, EvOrphanVMFound: LevelWarning, EvOrphanVNetFound: LevelWarning,
	EvDeleteQuotaExceeded: LevelCritical, EvDeleteQuotaGranted: LevelWarning,
	EvActionAccepted: LevelInfo, EvActionSucceeded: LevelInfo, EvActionFailed: LevelWarning, EvActionRejected: LevelWarning, EvActionExpired: LevelWarning,
	EvAgentStarted: LevelInfo, EvAgentUpgradeStaged: LevelInfo, EvAgentUpgradeConfirmed: LevelInfo, EvAgentUpgradeRolledBack: LevelCritical,
	EvAgentStoreCreated: LevelCritical, EvControllerStaleRejected: LevelCritical, EvControllerUnknownRejected: LevelCritical,
	EvControllerTakeover: LevelCritical, EvResourceRejected: LevelWarning, EvInvariantViolation: LevelCritical,
	EvCPHostOffline: LevelWarning, EvCPHostOnline: LevelInfo, EvCPReconcileConflict: LevelCritical, EvCPProxyMarkedBad: LevelWarning,
	EvCPProxySwapSuspended: LevelCritical, EvCPTenantUnschedulable: LevelWarning, EvCPTenantSoftwareSkipped: LevelWarning, EvCPBackupDone: LevelInfo, EvCPBackupFailed: LevelCritical,
	EvCPBackupUploaded: LevelInfo, EvCPBackupUploadFailed: LevelCritical,
	EvCPEpochMismatch: LevelCritical, EvCPAgentStoreChanged: LevelCritical, EvCPCertRenewed: LevelInfo,
	EvCPHostEnrolled: LevelInfo, EvCPHostEnrollFailed: LevelWarning, EvCPAgentReinstalled: LevelInfo,
	EvCPHostLayoutMigrated: LevelInfo, EvCPHostLayoutMigrationFailed: LevelWarning,
	EvCPFirewallVerifyFail: LevelWarning, EvCPFirewallGaveUp: LevelCritical,
	EvCPTakeoverDone: LevelWarning, EvCPHostTakenOver: LevelInfo,
	EvCPAgentUpgraded: LevelInfo, EvCPAgentUpgradeFailed: LevelCritical,
	EvCPProbeTrialDone: LevelInfo, EvCPProbeTrialFailed: LevelWarning,
	EvCPAccessUnreachable: LevelWarning, EvCPAccessReachable: LevelInfo,
	EvCPLoginFailed: LevelWarning, EvCPLoginPaused: LevelCritical, EvCPFirewallConfirmedLocally: LevelWarning,
	EvCPLoginOTPChanged:      LevelWarning,
	EvCPEnvironmentRequested: LevelInfo, EvCPMailFailed: LevelWarning, EvCPMailLimitReached: LevelWarning,
	EvCPCleanupDisarmed: LevelWarning, EvCPPaymentUnmatched: LevelCritical,
}

// EventResource identifies the subject of an event.
type EventResource struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// Event is one entry of the event stream.
type Event struct {
	Seq      int64          `json:"seq"`
	Time     string         `json:"time"`
	Level    string         `json:"level"`
	Code     string         `json:"code"`
	Resource *EventResource `json:"resource,omitempty"`
	Message  string         `json:"message"`
	Details  map[string]any `json:"details,omitempty"`
}
