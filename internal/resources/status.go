package resources

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// Condition classes and statuses (02 §1.4).
const (
	ClassStep   = "Step"
	ClassHealth = "Health"

	CondTrue    = "True"
	CondFalse   = "False"
	CondUnknown = "Unknown"
)

// Condition is one entry of status.conditions.
type Condition struct {
	Type               string          `json:"type"`
	Class              string          `json:"class"`
	Status             string          `json:"status"`
	Reason             string          `json:"reason"`
	Message            string          `json:"message"`
	ObservedGeneration int64           `json:"observedGeneration"`
	InputsDigest       string          `json:"inputsDigest,omitempty"`
	LastTransitionTime string          `json:"lastTransitionTime,omitempty"`
	Details            json.RawMessage `json:"details,omitempty"`
}

// IsTrue reports whether the condition holds.
func (c Condition) IsTrue() bool { return c.Status == CondTrue }

// LastAction records the latest action targeting a resource.
type LastAction struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	State string `json:"state"`
}

// CommonStatus is shared by all resource statuses.
type CommonStatus struct {
	ObservedGeneration int64       `json:"observedGeneration"`
	Phase              string      `json:"phase"`
	Conditions         []Condition `json:"conditions"`
	LastAction         *LastAction `json:"lastAction,omitempty"`
}

// Cond finds a condition by type.
func (s *CommonStatus) Cond(t string) (Condition, bool) {
	for _, c := range s.Conditions {
		if c.Type == t {
			return c, true
		}
	}
	return Condition{}, false
}

// SetCond replaces or appends a condition, keeping the existing
// LastTransitionTime when status does not change.
func (s *CommonStatus) SetCond(c Condition, now string) {
	for i, old := range s.Conditions {
		if old.Type == c.Type {
			if old.Status == c.Status && c.LastTransitionTime == "" {
				c.LastTransitionTime = old.LastTransitionTime
			}
			if c.LastTransitionTime == "" {
				c.LastTransitionTime = now
			}
			s.Conditions[i] = c
			return
		}
	}
	if c.LastTransitionTime == "" {
		c.LastTransitionTime = now
	}
	s.Conditions = append(s.Conditions, c)
}

// ---------- HostConfig status (02 §2.2) ----------

type HostConfigStatus struct {
	CommonStatus
	Firewall    FirewallStatus  `json:"firewall"`
	Agent       AgentStatus     `json:"agent"`
	Boot        BootStatus      `json:"boot"`
	Paused      PausedStatus    `json:"paused"`
	Capacity    json.RawMessage `json:"capacity,omitempty"`
	DeleteQuota DeleteQuota     `json:"deleteQuota"`
}

const (
	FirewallDisabled       = "Disabled"
	FirewallArmed          = "Armed"
	FirewallPendingConfirm = "PendingConfirm"
	FirewallConfirmed      = "Confirmed"
	FirewallDrifted        = "Drifted"

	TxConfirmed = "Confirmed"
	TxReverted  = "Reverted"
	TxAborted   = "Aborted"
)

// CapacityReport is HostConfig status.capacity (02 §2.2): the admission
// limits and the footprint of the VMs that exist, per dimension.
type CapacityReport struct {
	CPU     CapacityCPU                `json:"cpu"`
	Memory  CapacityMemory             `json:"memory"`
	Storage map[string]CapacityStorage `json:"storage"`
}

type CapacityCPU struct {
	LimitCores int64 `json:"limitCores"`
	UsedCores  int64 `json:"usedCores"`
}

type CapacityMemory struct {
	LimitMiB int64 `json:"limitMiB"`
	UsedMiB  int64 `json:"usedMiB"`
}

type CapacityStorage struct {
	LimitGiB int64 `json:"limitGiB"`
	UsedGiB  int64 `json:"usedGiB"`
}

type FirewallStatus struct {
	State           string             `json:"state"`
	PendingChange   bool               `json:"pendingChange"`
	BaselineDigest  string             `json:"baselineDigest"`
	Transaction     *FirewallTxInfo    `json:"transaction"`
	LastTransaction *FirewallTxOutcome `json:"lastTransaction"`
}

type FirewallTxInfo struct {
	ID          string `json:"id"`
	State       string `json:"state,omitempty"`
	Nonce       string `json:"nonce"`
	CanaryPort  int    `json:"canaryPort"`
	RulesDigest string `json:"rulesDigest"`
	FirstEnable bool   `json:"firstEnable"`
}

type FirewallTxOutcome struct {
	ID     string `json:"id"`
	Result string `json:"result"`
	Reason string `json:"reason"`
}

type AgentStatus struct {
	Version        string        `json:"version"`
	SchemaRevision int           `json:"schemaRevision"`
	State          string        `json:"state"`
	LastConfirmed  string        `json:"lastConfirmed"`
	Target         string        `json:"target,omitempty"`
	LastFailure    *AgentFailure `json:"lastFailure,omitempty"`
}

// UpgradeConfirmed: the agent is running and its version is the last
// confirmed one, so it cannot be rolled back to an older one (03 §3.2). An
// empty section (no status yet) is not confirmed.
func (a AgentStatus) UpgradeConfirmed() bool {
	return a.State == AgentRunning && a.Version != "" && a.Version == a.LastConfirmed
}

type AgentFailure struct {
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
	Reason  string `json:"reason"`
}

type BootStatus struct {
	ID   string `json:"id"`
	Time string `json:"time"`
}

type PausedStatus struct {
	Active bool    `json:"active"`
	Until  *string `json:"until"`
	Source string  `json:"source,omitempty"`
}

type DeleteQuota struct {
	UsedInWindow   int `json:"usedInWindow"`
	GrantRemaining int `json:"grantRemaining"`
}

// ---------- Template status (02 §3.2) ----------

type TemplateStatus struct {
	CommonStatus
	Manifest     *TemplateManifest `json:"manifest,omitempty"`
	ReferencedBy int               `json:"referencedBy"`
}

type TemplateManifest struct {
	ImageChecksum string        `json:"imageChecksum"`
	RecipeVersion int           `json:"recipeVersion"`
	SingBox       *VersionedSum `json:"singBox,omitempty"`
	GWVersion     string        `json:"gwVersion,omitempty"`
	APVersion     string        `json:"apVersion,omitempty"`
	Packages      []string      `json:"packages"`
}

type VersionedSum struct {
	Version  string `json:"version"`
	Checksum string `json:"checksum"`
}

// ---------- Tenant status (02 §4.2) ----------

type TenantStatus struct {
	CommonStatus
	EverReady bool           `json:"everReady"`
	Blocked   *BlockedInfo   `json:"blocked"`
	Failed    *FailedInfo    `json:"failed,omitempty"`
	Gateway   *GatewayStatus `json:"gateway,omitempty"`
	Work      *WorkStatus    `json:"work,omitempty"`
	EgressIP  string         `json:"egressIP,omitempty"`
	// Waiting says what the tenant waits on while a VM is locked or has an
	// active task (04 §4.1); absent otherwise.
	Waiting *WaitingInfo `json:"waiting,omitempty"`
}

// VMBusy is why a VM counts as in progress (04 §4.1, 07 §2.15).
type VMBusy struct {
	VMID  int           `json:"vmid"`
	Lock  string        `json:"lock,omitempty"`
	Tasks []WaitingTask `json:"tasks,omitempty"`
	// Foreign: some task is not the agent's own, or there is a lock and no
	// own task holds it.
	Foreign bool `json:"foreign"`
}

// WaitingTask is an active PVE task on a VM.
type WaitingTask struct {
	Type  string `json:"type"`
	User  string `json:"user"`
	Since string `json:"since"`
	Own   bool   `json:"own,omitempty"`
}

// ConsoleTaskType is the task PVE runs while a VM's web console is open
// (07 §2.15).
const ConsoleTaskType = "vncproxy"

// Message is the sentence shown to people.
func (b VMBusy) Message() string {
	var parts []string
	if b.Lock != "" {
		parts = append(parts, fmt.Sprintf("is locked (%s)", b.Lock))
	}
	for _, t := range b.Tasks {
		p := fmt.Sprintf("has an active task %s by %s", t.Type, t.User)
		if ts, err := time.Parse(time.RFC3339, t.Since); err == nil {
			p += " since " + ts.UTC().Format("15:04:05Z")
		}
		switch {
		case t.Own:
			p += " (the agent's own)"
		case t.Type == ConsoleTaskType:
			p += " (a console is open; close it)"
		}
		parts = append(parts, p)
	}
	if len(parts) == 0 {
		parts = append(parts, "is locked or has an active task")
	}
	return fmt.Sprintf("VM %d %s", b.VMID, strings.Join(parts, " and "))
}

// WaitingInfo is TenantStatus.waiting (02 §4.2).
type WaitingInfo struct {
	Step string `json:"step"`
	VMBusy
	// Since is when the wait was first seen (wall clock, display only).
	Since string `json:"since"`
	// Overdue: waited on a foreign task or lock for WaitOverdue.
	Overdue bool   `json:"overdue,omitempty"`
	Message string `json:"message"`
}

// Waiting steps that are not step conditions.
const (
	WaitingDelete = "Delete"
	WaitingHealth = "Health"
)

// WaitOverdue is how long a wait on someone else's task or lock may last
// before it is reported (04 §4.1).
const WaitOverdue = 5 * time.Minute

type BlockedInfo struct {
	Reason string `json:"reason"`
	Step   string `json:"step"`
	Since  string `json:"since"`
}

// FailedInfo is status.failed: why a delete ran out of retries (02 §4.2).
// Present only while the phase is Failed with spec.state Absent.
type FailedInfo struct {
	Step    string `json:"step"`
	Reason  string `json:"reason"`
	Message string `json:"message"`
	Since   string `json:"since"`
}

// Delete failure reasons beyond the SDN ones (02 §7.2).
const (
	ReasonNICsAttached = "NICsAttached" // a NIC is still on the tenant's VNet (04 §4.6 step 7)
	ReasonDeleteFailed = "DeleteFailed" // the error carried no reason code
)

// FailedMessageMax bounds status.failed.message in bytes (02 §4.2).
const FailedMessageMax = 300

// FailedMessage is the first line of msg as status.failed.message. Every
// occurrence of a secret value is replaced by "***" before anything is cut,
// so no part of one survives: the value, the value without surrounding
// whitespace, and each line of a multi-line value (a private key quoted
// in part or with its newlines escaped), except PEM armor lines and lines
// under 8 bytes. Then at most FailedMessageMax bytes, without a broken
// UTF-8 tail.
func FailedMessage(msg string, secrets ...string) string {
	var vals []string
	for _, v := range secrets {
		vals = append(vals, v, strings.TrimSpace(v))
		if strings.Contains(v, "\n") {
			for _, l := range strings.Split(v, "\n") {
				if l = strings.TrimSpace(l); len(l) >= 8 && !strings.HasPrefix(l, "-----") {
					vals = append(vals, l)
				}
			}
		}
	}
	sort.Slice(vals, func(i, j int) bool { return len(vals[i]) > len(vals[j]) })
	for _, v := range vals {
		if v != "" {
			msg = strings.ReplaceAll(msg, v, "***")
		}
	}
	msg, _, _ = strings.Cut(strings.TrimSpace(msg), "\n")
	msg = strings.TrimSpace(msg)
	if len(msg) > FailedMessageMax {
		msg = msg[:FailedMessageMax]
		for len(msg) > 0 && !utf8.ValidString(msg) {
			msg = msg[:len(msg)-1]
		}
	}
	return msg
}

type GatewayStatus struct {
	VMID          int    `json:"vmid"`
	Incarnation   int64  `json:"incarnation"`
	Power         string `json:"power"`
	Template      string `json:"template"`
	ConfigDigest  string `json:"configDigest"`
	SecretVersion int64  `json:"secretVersion"`
}

type WorkStatus struct {
	VMID        int      `json:"vmid"`
	Incarnation int64    `json:"incarnation"`
	Power       string   `json:"power"`
	Template    string   `json:"template"`
	SSHHostKeys []string `json:"sshHostKeys,omitempty"`
	// Software is the progress of each install item in this work VM, in
	// declaration order (02 §4.2). Recorded before delivery only.
	Software []SoftwareProgress `json:"software,omitempty"`
}

// SoftwareProgress is one install item's state in status.work.software.
type SoftwareProgress struct {
	Name     string `json:"name"`
	Revision int64  `json:"revision"`
	State    string `json:"state"`
	// Seconds is spent so far or in total; absent while Pending.
	Seconds *int64 `json:"seconds,omitempty"`
}

// States of an install item (02 §4.2).
const (
	SoftwarePending = "Pending"
	SoftwareRunning = "Running"
	SoftwareDone    = "Done"
	SoftwareFailed  = "Failed"
)

// ---------- AccessPoint status (02 §10.2) ----------

type AccessPointStatus struct {
	CommonStatus
	EverReady bool                 `json:"everReady"`
	Blocked   *BlockedInfo         `json:"blocked"`
	Failed    *FailedInfo          `json:"failed,omitempty"`
	Waiting   *WaitingInfo         `json:"waiting,omitempty"`
	VM        *AccessPointVM       `json:"vm,omitempty"`
	Forward   *AccessForward       `json:"forward,omitempty"`
	Accounts  []AccessAccountState `json:"accounts"`
}

type AccessPointVM struct {
	VMID         int    `json:"vmid"`
	Incarnation  int64  `json:"incarnation"`
	Power        string `json:"power"`
	Template     string `json:"template"`
	ConfigDigest string `json:"configDigest"`
}

// AccessForward shows the forwarded range as "lo:hi".
type AccessForward struct {
	Ports  string `json:"ports"`
	InSync bool   `json:"inSync"`
}

// AccessAccountState is one entry of AccessPointStatus.accounts.
type AccessAccountState struct {
	Tenant             string      `json:"tenant"`
	State              string      `json:"state"`
	Reason             string      `json:"reason"`
	AccountDigest      string      `json:"accountDigest"`
	Port               int         `json:"port"`
	SSHD               string      `json:"sshd"`
	HostKeyVersion     int64       `json:"hostKeyVersion"`
	HostKeyFingerprint string      `json:"hostKeyFingerprint"`
	Relay              *RelayCheck `json:"relay,omitempty"`
}

// RelayCheck is the last relay check of an account (04 §14.7); At is for
// display only.
type RelayCheck struct {
	Result string `json:"result"`
	At     string `json:"at"`
}

// Account states (02 §10.2).
const (
	AccountActive   = "Active"
	AccountPending  = "Pending"
	AccountFailed   = "Failed"
	AccountInactive = "Inactive"
)

// AccountStateReasons lists the reasons each account state may carry; ""
// is no reason.
var AccountStateReasons = map[string][]string{
	AccountActive:   {""},
	AccountPending:  {"", "AccessPointNotReady", "WaitingForSecret"},
	AccountFailed:   {"ApplyFailed", "RelayUnreachable", "HostKeyMismatch"},
	AccountInactive: {"TenantNotFound", "TenantNotDelivered", "TenantDeleting", "WorkIncarnationMismatch"},
}
