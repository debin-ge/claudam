package resources

// ---------- Tenant phases (01 §4.3) ----------

const (
	TenantPending      = "Pending"
	TenantProvisioning = "Provisioning"
	TenantReady        = "Ready"
	TenantDegraded     = "Degraded"
	TenantUpdating     = "Updating"
	TenantBlocked      = "Blocked"
	TenantFailed       = "Failed"
	TenantDeleting     = "Deleting"
	TenantDeleted      = "Deleted"
)

// TenantPhaseInput is what the Tenant controller knows when deriving the
// phase. All fields refer to the current step selection.
type TenantPhaseInput struct {
	Absent          bool // spec.state == Absent
	DeleteDone      bool // all delete steps done
	Blocked         bool // current step waits for an external decision
	Failed          bool // current step exceeded its retry budget
	PrereqMissing   bool // HostConfig conditions, templates or secrets missing
	StepsIncomplete bool
	HealthFalse     bool
	EverReady       bool
}

// TenantPhase applies the priority table top to bottom. Once Absent, only
// the delete steps count.
func TenantPhase(in TenantPhaseInput) string {
	if in.Absent {
		switch {
		case in.DeleteDone:
			return TenantDeleted
		case in.Blocked:
			return TenantBlocked
		case in.Failed:
			return TenantFailed
		default:
			return TenantDeleting
		}
	}
	switch {
	case in.Blocked:
		return TenantBlocked
	case in.Failed:
		return TenantFailed
	case in.PrereqMissing:
		return TenantPending
	case in.StepsIncomplete && !in.EverReady:
		return TenantProvisioning
	case in.StepsIncomplete:
		return TenantUpdating
	case in.HealthFalse:
		return TenantDegraded
	default:
		return TenantReady
	}
}

// ---------- HostConfig phases (02 §7.1) ----------

const (
	HostConverging  = "Converging"
	HostReady       = "Ready"
	HostDegraded    = "Degraded"
	HostMaintenance = "Maintenance"
	HostPaused      = "Paused"
)

type HostPhaseInput struct {
	Maintenance bool
	Paused      bool
	Conditions  []Condition
}

// HostConfigPhase derives the HostConfig phase from its conditions.
func HostConfigPhase(in HostPhaseInput) string {
	if in.Maintenance {
		return HostMaintenance
	}
	if in.Paused {
		return HostPaused
	}
	stepTypes := map[string]bool{}
	for _, d := range HostConfigConditions {
		if d.Class == ClassStep {
			stepTypes[d.Type] = true
		}
	}
	seen := map[string]Condition{}
	for _, c := range in.Conditions {
		seen[c.Type] = c
	}
	for t := range stepTypes {
		if c, ok := seen[t]; !ok || !c.IsTrue() {
			return HostConverging
		}
	}
	for _, c := range in.Conditions {
		if c.Class == ClassHealth && c.Status == CondFalse && !HostReportOnlyConditions[c.Type] {
			return HostDegraded
		}
	}
	return HostReady
}

// ---------- Template phases (02 §3.2, §7.3) ----------

const (
	TemplatePending     = "Pending"
	TemplateDownloading = "Downloading"
	TemplateBuilding    = "Building"
	TemplateInstalling  = "Installing"
	TemplateSealing     = "Sealing"
	TemplateReady       = "Ready"
	TemplateFailed      = "Failed"
	TemplateRetired     = "Retired"
)

var templateStepPhase = []struct{ cond, phase string }{
	{CondImageDownloaded, TemplateDownloading},
	{CondBuildVMCreated, TemplateBuilding},
	{CondInstalled, TemplateInstalling},
	{CondSealed, TemplateSealing},
}

type TemplatePhaseInput struct {
	Retired       bool
	Failed        bool
	PrereqMissing bool // SDNReady, LocalStorageReady, PoolsReady
	Conditions    []Condition
}

func TemplatePhase(in TemplatePhaseInput) string {
	if in.Retired {
		return TemplateRetired
	}
	if in.Failed {
		return TemplateFailed
	}
	if in.PrereqMissing {
		return TemplatePending
	}
	seen := map[string]Condition{}
	for _, c := range in.Conditions {
		seen[c.Type] = c
	}
	for _, sp := range templateStepPhase {
		if c, ok := seen[sp.cond]; !ok || !c.IsTrue() {
			return sp.phase
		}
	}
	return TemplateReady
}

// ---------- AccessPoint phases (02 §10.4) ----------

// AccessPoint phases are spelled like the Tenant ones: Pending,
// Provisioning, Ready, Degraded, Updating, Blocked, Failed, Deleting,
// Deleted.

// AccessPointPhaseInput is what the AccessPoint controller knows when
// deriving the phase.
type AccessPointPhaseInput struct {
	Absent          bool // spec.state == Absent
	DeleteDone      bool
	Blocked         bool // status.blocked is set (OwnershipConflict)
	Failed          bool // a step exhausted its retry budget
	PrereqMissing   bool // HostConfig conditions or the template not ready
	StepsIncomplete bool
	HealthFalse     bool
	EverReady       bool
}

// AccessPointPhase applies 02 §10.4. Unlike a Tenant, a missing
// prerequisite only shows as Pending before the first Ready; afterwards
// unfinished steps are Updating whatever they wait for. Once Absent only
// the delete steps count, as for a Tenant (01 §4.3).
func AccessPointPhase(in AccessPointPhaseInput) string {
	if in.Absent {
		switch {
		case in.DeleteDone:
			return TenantDeleted
		case in.Blocked:
			return TenantBlocked
		case in.Failed:
			return TenantFailed
		default:
			return TenantDeleting
		}
	}
	switch {
	case in.Blocked:
		return TenantBlocked
	case in.Failed:
		return TenantFailed
	case in.StepsIncomplete && in.EverReady:
		return TenantUpdating
	case in.StepsIncomplete && in.PrereqMissing:
		return TenantPending
	case in.StepsIncomplete:
		return TenantProvisioning
	case in.HealthFalse:
		return TenantDegraded
	default:
		return TenantReady
	}
}

// TenantPhases, HostConfigPhases, TemplatePhases and AccessPointPhases
// list every status.phase of each kind (02 §7, §10.4; 01 §4.3). The web
// admin reads them from GET /api/v1/meta (03 §4.9).
var (
	TenantPhases = []string{TenantPending, TenantProvisioning, TenantReady, TenantDegraded, TenantUpdating,
		TenantBlocked, TenantFailed, TenantDeleting, TenantDeleted}
	HostConfigPhases = []string{HostConverging, HostReady, HostDegraded, HostMaintenance, HostPaused}
	TemplatePhases   = []string{TemplatePending, TemplateDownloading, TemplateBuilding, TemplateInstalling,
		TemplateSealing, TemplateReady, TemplateFailed, TemplateRetired}
	AccessPointPhases = TenantPhases
)

// PhasesFor returns the status.phase values of a kind.
func PhasesFor(kind string) []string {
	switch kind {
	case KindTenant:
		return TenantPhases
	case KindHostConfig:
		return HostConfigPhases
	case KindTemplate:
		return TemplatePhases
	case KindAccessPoint:
		return AccessPointPhases
	}
	return nil
}
