package resources

// Reasons of the family migration (02 §7.1, 04 §15.4).
const (
	// ReasonLegacyZoneUnsupported: the cc zone or one of its subnets has
	// options the migration does not carry (IPAM, DHCP, a dedicated VRF).
	ReasonLegacyZoneUnsupported = "LegacyZoneUnsupported"
	// ReasonLegacyPoolNotEmpty: a cc pool still holds storage, network
	// resources or pools after its VMs moved.
	ReasonLegacyPoolNotEmpty = "LegacyPoolNotEmpty"
)

// Fixed reasons (02 §7).
const (
	ReasonDone                 = "Done"
	ReasonHealthy              = "Healthy"
	ReasonNotEvaluated         = "NotEvaluated"
	ReasonInProgress           = "InProgress"
	ReasonRetryBudgetExhausted = "RetryBudgetExhausted"
	ReasonPaused               = "Paused"
	ReasonWaitingForHost       = "WaitingForHost"
	ReasonFlapping             = "Flapping"
)

// CondDef describes one condition type and the reason codes it may carry
// when False.
type CondDef struct {
	Type    string
	Class   string
	Reasons []string
}

// HostConfig conditions (02 §7.1), in first-convergence order.
const (
	CondSSHHardened        = "SSHHardened"
	CondKernelConfigured   = "KernelConfigured"
	CondServicesConfigured = "ServicesConfigured"
	CondLocalStorageReady  = "LocalStorageReady"
	CondDataDiskReady      = "DataDiskReady"
	CondFirewallConfirmed  = "FirewallConfirmed"
	CondSDNReady           = "SDNReady"
	CondPoolsReady         = "PoolsReady"
	// CondObjectsMigrated: the VMs carry the host family's markers, names
	// and tags (04 §15.4.3); always true on a cc host.
	CondObjectsMigrated     = "ObjectsMigrated"
	CondPVEHealthy          = "PVEHealthy"
	CondFirewallEnforced    = "FirewallEnforced"
	CondHostSettingsInSync  = "HostSettingsInSync"
	CondTimeSynced          = "TimeSynced"
	CondDisksHealthy        = "DisksHealthy"
	CondStorageSpaceOK      = "StorageSpaceOK"
	CondCertificateValid    = "CertificateValid"
	CondRootLoginProtected  = "RootLoginProtected"
	CondNoOrphans           = "NoOrphans"
	CondPVEVersionSupported = "PVEVersionSupported"
)

var HostConfigConditions = []CondDef{
	{CondSSHHardened, ClassStep, []string{"NoAuthorizedKey", "DropInNotIncluded", "SyntaxCheckFailed", "PasswordStillAccepted", "PasswordAuthAllowed", ReasonRetryBudgetExhausted}},
	{CondKernelConfigured, ClassStep, []string{"SMTControlUnavailable", "SysctlFailed", ReasonRetryBudgetExhausted}},
	{CondServicesConfigured, ClassStep, []string{ReasonRetryBudgetExhausted}},
	{CondLocalStorageReady, ClassStep, []string{"StorageMissing", ReasonRetryBudgetExhausted}},
	{CondDataDiskReady, ClassStep, []string{"DiskNotFound", "DiskSizeMismatch", "DiskNotBlank", "DiskIsSystemDisk", "WrongDeviceMounted", ReasonRetryBudgetExhausted}},
	{CondFirewallConfirmed, ClassStep, []string{"NotApplied", "TransactionPending", "Reverted", "Drifted", "Disabled"}},
	{CondSDNReady, ClassStep, []string{"PendingNetworkChanges", "ForeignPendingSDNChanges", "ApplyFailed", "BridgeMissing", "UplinkChanged",
		BlockedOwnershipConflict, ReasonLegacyZoneUnsupported, ReasonRetryBudgetExhausted}},
	{CondPoolsReady, ClassStep, []string{ReasonLegacyPoolNotEmpty, ReasonRetryBudgetExhausted}},
	{CondObjectsMigrated, ClassStep, []string{BlockedBridgeNotRemoved, "PendingNetworkChanges", "ForeignPendingSDNChanges", "ApplyFailed", "UplinkChanged",
		ReasonRetryBudgetExhausted}},
	{CondPVEHealthy, ClassHealth, []string{"APIUnreachable", "ConfigFSReadOnly", "FirewallServiceDown", "TokenInvalid", ReasonFlapping}},
	{CondFirewallEnforced, ClassHealth, []string{"DisabledExternally", ReasonFlapping}},
	{CondHostSettingsInSync, ClassHealth, []string{"SMTEnabled", "PasswordAuthEnabled", "RpcbindRunning", "SysctlDrifted", ReasonFlapping}},
	{CondTimeSynced, ClassHealth, []string{"NotSynchronized"}},
	{CondDisksHealthy, ClassHealth, []string{"WearHigh", "SmartFailing", "Unreadable"}},
	{CondStorageSpaceOK, ClassHealth, []string{"LowSpace"}},
	{CondCertificateValid, ClassHealth, []string{"ExpiringSoon", "Expired"}},
	{CondRootLoginProtected, ClassHealth, []string{"NoSecondFactor"}},
	{CondNoOrphans, ClassHealth, []string{"OrphansFound"}},
	{CondPVEVersionSupported, ClassHealth, []string{"Untested"}},
}

// HostReportOnlyConditions never make the HostConfig phase Degraded.
var HostReportOnlyConditions = map[string]bool{
	CondRootLoginProtected:  true,
	CondNoOrphans:           true,
	CondPVEVersionSupported: true,
}

// Tenant conditions (02 §7.2), step conditions in execution order.
const (
	CondAdmitted          = "Admitted"
	CondNetworkReady      = "NetworkReady"
	CondGatewayCreated    = "GatewayCreated"
	CondGatewayFirewalled = "GatewayFirewalled"
	CondGatewayConfigured = "GatewayConfigured"
	CondProxyVerified     = "ProxyVerified"
	CondWorkCreated       = "WorkCreated"
	CondWorkBooted        = "WorkBooted"
	CondWorkVerified      = "WorkVerified"
	// CondWorkSoftwareInstalled is the tenth step (M10, 02 §4.3).
	CondWorkSoftwareInstalled = "WorkSoftwareInstalled"
	CondGatewayRunning        = "GatewayRunning"
	CondGatewayHealthy        = "GatewayHealthy"
	CondProxyHealthy          = "ProxyHealthy"
	CondWorkPower             = "WorkPower"
	CondConfigInSync          = "ConfigInSync"
)

// Reasons of WorkSoftwareInstalled (02 §7.2).
const (
	ReasonInstallFailed          = "InstallFailed"
	ReasonInstallTimeout         = "InstallTimeout"
	ReasonPostInstallCheckFailed = "PostInstallCheckFailed"
)

// Values of details.stage on InstallFailed (02 §7.2).
const (
	InstallStageScript      = "script"
	InstallStageVerify      = "verify"
	InstallStageInterrupted = "interrupted"
	InstallStageOutput      = "output"
)

// ProxySideReasons are the proxy-side failure classes (01 §8.3): only these
// can trigger an automatic proxy swap during provisioning.
var ProxySideReasons = []string{"ProxyUnreachable", "ProxyAuthFailed", "ProxyNoUDP", "ProxyDNSFailed", "EgressDuplicate"}

var proxyVerifiedReasons = append([]string{"LocalFault", "HostNetworkFault", "Inconclusive"}, ProxySideReasons...)

var TenantConditions = []CondDef{
	{CondAdmitted, ClassStep, []string{"InsufficientCPU", "InsufficientMemory", "InsufficientDisk"}},
	{CondNetworkReady, ClassStep, []string{"PendingNetworkChanges", "ForeignPendingSDNChanges", "ApplyFailed", "BridgeMissing"}},
	{CondGatewayCreated, ClassStep, []string{"OwnershipConflict", "TemplateNotReady", "CloneFailed", "Rebuilding"}},
	{CondGatewayFirewalled, ClassStep, []string{"ApplyFailed"}},
	{CondGatewayConfigured, ClassStep, []string{"WaitingForSecret", "GuestAgentTimeout", "ApplyRejected", "ServiceFailed"}},
	{CondProxyVerified, ClassStep, proxyVerifiedReasons},
	{CondWorkCreated, ClassStep, []string{"OwnershipConflict", "TemplateNotReady", "WaitingForSecret", "CloneFailed", "Rebuilding"}},
	{CondWorkBooted, ClassStep, []string{"StartFailed", "GuestAgentTimeout"}},
	{CondWorkVerified, ClassStep, []string{"ProbeFailed", "ProbeTimeout", "EgressMismatch"}},
	{CondWorkSoftwareInstalled, ClassStep, []string{"WaitingForSecret", ReasonInstallFailed, ReasonInstallTimeout, ReasonPostInstallCheckFailed, "GuestAgentTimeout"}},
	{CondGatewayRunning, ClassHealth, []string{"Stopped", "Missing", ReasonFlapping}},
	{CondGatewayHealthy, ClassHealth, []string{"ServiceDown", "ConfigDrifted", "FilesModified", "GuestAgentTimeout", ReasonFlapping}},
	{CondProxyHealthy, ClassHealth, ProxySideReasons},
	{CondWorkPower, ClassHealth, []string{"ShouldBeRunning", "ShouldBeStopped", "Missing"}},
	{CondConfigInSync, ClassHealth, []string{"SizesChanged", "FirewallRulesChanged", "DiskLimitsDiffer", "MarkerMissing"}},
}

// Template conditions (02 §7.3): all step conditions.
const (
	CondImageDownloaded = "ImageDownloaded"
	CondBuildVMCreated  = "BuildVMCreated"
	CondInstalled       = "Installed"
	CondSealed          = "Sealed"
)

// ReasonRecipeRetired: the template's recipe version is retired; a template
// of it already built stays in use, none is built again (02 §7.3).
const ReasonRecipeRetired = "RecipeRetired"

var TemplateConditions = []CondDef{
	{CondImageDownloaded, ClassStep, []string{"ChecksumMismatch", "DownloadFailed", ReasonRecipeRetired, ReasonRetryBudgetExhausted}},
	{CondBuildVMCreated, ClassStep, []string{"OwnershipConflict", "ImportFailed", ReasonRecipeRetired, ReasonRetryBudgetExhausted}},
	{CondInstalled, ClassStep, []string{"GuestAgentTimeout", "InstallFailed", "ArtifactChecksumMismatch", "SelfTestFailed", ReasonRecipeRetired, ReasonRetryBudgetExhausted}},
	{CondSealed, ClassStep, []string{"ConvertFailed", ReasonRetryBudgetExhausted}},
}

// AccessPoint conditions (02 §10.4), step conditions in execution order.
// ConfigInSync is spelled as the Tenant one (CondConfigInSync) with its own
// reasons.
const (
	CondAccessPointCreated    = "AccessPointCreated"
	CondAccessPointFirewalled = "AccessPointFirewalled"
	CondAccessPointConfigured = "AccessPointConfigured"
	CondAccessPointForwarded  = "AccessPointForwarded"
	CondAccessPointRunning    = "AccessPointRunning"
	CondAccessPointHealthy    = "AccessPointHealthy"
	CondPortForwardInSync     = "PortForwardInSync"
	CondSSHReachable          = "SSHReachable"
	CondAccountsInSync        = "AccountsInSync"
)

// ReasonForwardingDisabled does not count against the retry budget
// (02 §10.4, 04 §14.4).
const ReasonForwardingDisabled = "ForwardingDisabled"

var AccessPointConditions = []CondDef{
	{CondAccessPointCreated, ClassStep, []string{"OwnershipConflict", "TemplateNotReady", "CloneFailed", "Rebuilding"}},
	{CondAccessPointFirewalled, ClassStep, []string{"ApplyFailed"}},
	{CondAccessPointConfigured, ClassStep, []string{"GuestAgentTimeout", "ApplyRejected", "ServiceFailed"}},
	{CondAccessPointForwarded, ClassStep, []string{"ApplyFailed", ReasonForwardingDisabled}},
	{CondAccessPointRunning, ClassHealth, []string{"Stopped", "Missing", ReasonFlapping}},
	{CondAccessPointHealthy, ClassHealth, []string{"ServiceDown", "ConfigDrifted", "FilesModified", "GuestAgentTimeout", ReasonFlapping}},
	{CondPortForwardInSync, ClassHealth, []string{"Missing", "Modified", ReasonFlapping}},
	{CondSSHReachable, ClassHealth, []string{"Unreachable", "HostKeyMismatch"}},
	{CondAccountsInSync, ClassHealth, []string{"ApplyFailed"}},
	{CondConfigInSync, ClassHealth, []string{"SizesChanged", "FirewallRulesChanged", "MarkerMissing"}},
}

// AccessPointBlockedReasons: an access point is only ever blocked by an
// ownership conflict on its VMID (02 §10.4).
var AccessPointBlockedReasons = []string{BlockedOwnershipConflict}

// GenericStepReasons may appear on any step condition.
var GenericStepReasons = []string{ReasonRetryBudgetExhausted, ReasonPaused, ReasonWaitingForHost, ReasonInProgress}

// Blocked reasons for Tenant.status.blocked.reason.
const (
	BlockedProxyCheckFailed         = "ProxyCheckFailed"
	BlockedInsufficientCapacity     = "InsufficientCapacity"
	BlockedDeleteQuotaExceeded      = "DeleteQuotaExceeded"
	BlockedOwnershipConflict        = "OwnershipConflict"
	BlockedPendingNetworkChanges    = "PendingNetworkChanges"
	BlockedForeignPendingSDNChanges = "ForeignPendingSDNChanges"
	// BlockedBridgeNotRemoved: a deleted VNet's bridge stays in the
	// kernel with ports on it (04 §4.2, §4.6, 07 §2.31).
	BlockedBridgeNotRemoved = "BridgeNotRemoved"
)

var BlockedReasons = []string{
	BlockedProxyCheckFailed, BlockedInsufficientCapacity, BlockedDeleteQuotaExceeded,
	BlockedOwnershipConflict, BlockedPendingNetworkChanges, BlockedForeignPendingSDNChanges, BlockedBridgeNotRemoved,
}

// ConditionsFor returns the condition table for a kind.
func ConditionsFor(kind string) []CondDef {
	switch kind {
	case KindHostConfig:
		return HostConfigConditions
	case KindTemplate:
		return TemplateConditions
	case KindTenant:
		return TenantConditions
	case KindAccessPoint:
		return AccessPointConditions
	}
	if ek, ok := Extra(kind); ok {
		return ek.Conditions
	}
	return nil
}

// CondDefOf looks up a condition definition.
func CondDefOf(kind, typ string) (CondDef, bool) {
	for _, d := range ConditionsFor(kind) {
		if d.Type == typ {
			return d, true
		}
	}
	return CondDef{}, false
}

// ReasonAllowed reports whether reason is valid for a condition of kind/typ
// in the given status.
func ReasonAllowed(kind, typ, status, reason string) bool {
	d, ok := CondDefOf(kind, typ)
	if !ok {
		return false
	}
	switch status {
	case CondTrue:
		if d.Class == ClassStep {
			return reason == ReasonDone
		}
		return reason == ReasonHealthy
	case CondUnknown:
		return reason == ReasonNotEvaluated || reason == ReasonInProgress
	}
	for _, r := range d.Reasons {
		if r == reason {
			return true
		}
	}
	if d.Class == ClassStep {
		for _, r := range GenericStepReasons {
			if r == reason {
				return true
			}
		}
	}
	return false
}
