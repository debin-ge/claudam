package resources

import "encoding/json"

// ---------- Secret (02 §6.1) ----------

const (
	SecretProxyCredentials = "ProxyCredentials"
	SecretPasswordHash     = "PasswordHash"
	// SecretSSHPrivateKey is a group's platform key (platkey-<id>) or its
	// host key on the access point (aphost-<id>).
	SecretSSHPrivateKey = "SSHPrivateKey"

	// SecretMaxBytes is the maximum serialized size of a secret.
	SecretMaxBytes = 4096
)

// Secret is write-only on the agent. Data is never logged, returned or
// included in events.
type Secret struct {
	Name    string          `json:"name"`
	Version int64           `json:"version"`
	Type    string          `json:"type"`
	Data    json.RawMessage `json:"data"`
}

type ProxyCredentialsData struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type PasswordHashData struct {
	Hash string `json:"hash"`
}

// SSHPrivateKeyData holds an OpenSSH private key (CheckSSHPrivateKey).
type SSHPrivateKeyData struct {
	PrivateKey string `json:"privateKey"`
}

// String never prints secret content.
func (s Secret) String() string { return s.Name + "/" + itoa64(s.Version) }

// SecretInfo is the only thing ever listed about a secret.
type SecretInfo struct {
	Name       string `json:"name"`
	Version    int64  `json:"version"`
	Type       string `json:"type"`
	Referenced bool   `json:"referenced"`
}

// ---------- Action (02 §6.2) ----------

const (
	ActionFirewallApply          = "FirewallApply"
	ActionFirewallConfirm        = "FirewallConfirm"
	ActionReboot                 = "Reboot"
	ActionUpgradePackages        = "UpgradePackages"
	ActionRunChecks              = "RunChecks"
	ActionAllowBulkDelete        = "AllowBulkDelete"
	ActionPause                  = "Pause"
	ActionResume                 = "Resume"
	ActionVerify                 = "Verify"
	ActionRestartGatewayServices = "RestartGatewayServices"
	ActionRetry                  = "Retry"
)

const (
	ActionAccepted  = "Accepted"
	ActionRunning   = "Running"
	ActionSucceeded = "Succeeded"
	ActionFailed    = "Failed"
	ActionRejected  = "Rejected"
	ActionExpired   = "Expired"
	// ActionLost is set by the control plane only, after an agent store reset.
	ActionLost = "Lost"
)

// Retry scopes.
const (
	RetryScopeSteps       = "Steps"
	RetryScopeFlapping    = "Flapping"
	RetryScopeDeleteQuota = "DeleteQuota"
)

type ActionTarget struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

type Action struct {
	ID            string          `json:"id"`
	Kind          string          `json:"kind"`
	Target        ActionTarget    `json:"target"`
	TTLSeconds    int             `json:"ttlSeconds"`
	Preconditions json.RawMessage `json:"preconditions"`
	Params        json.RawMessage `json:"params"`
}

type ActionStatus struct {
	State       string          `json:"state"`
	Reason      string          `json:"reason"`
	Result      json.RawMessage `json:"result"`
	AcceptedSeq int64           `json:"acceptedSeq"`
}

// ActionRecord is an action plus its status, as returned by the agent.
type ActionRecord struct {
	Action
	Status ActionStatus `json:"status"`
}

// ActionKindSpec describes which target an action kind applies to and its
// default TTL (02 §6.2).
type ActionKindSpec struct {
	Kind              string
	TargetKinds       []string // empty means any resource kind
	DefaultTTLSeconds int
	HostExclusive     bool // Reboot / UpgradePackages: invariant 11
}

var ActionKinds = map[string]ActionKindSpec{
	ActionFirewallApply:          {ActionFirewallApply, []string{KindHostConfig}, 300, false},
	ActionFirewallConfirm:        {ActionFirewallConfirm, []string{KindHostConfig}, 300, false},
	ActionReboot:                 {ActionReboot, []string{KindHostConfig}, 900, true},
	ActionUpgradePackages:        {ActionUpgradePackages, []string{KindHostConfig}, 900, true},
	ActionRunChecks:              {ActionRunChecks, []string{KindHostConfig}, 300, false},
	ActionAllowBulkDelete:        {ActionAllowBulkDelete, []string{KindHostConfig}, 300, false},
	ActionPause:                  {ActionPause, []string{KindHostConfig}, 300, false},
	ActionResume:                 {ActionResume, []string{KindHostConfig}, 300, false},
	ActionVerify:                 {ActionVerify, []string{KindTenant}, 900, false},
	ActionRestartGatewayServices: {ActionRestartGatewayServices, []string{KindTenant}, 900, false},
	ActionRetry:                  {ActionRetry, nil, 900, false},
}

// Preconditions and params per kind.

type FirewallApplyPre struct {
	RulesDigest string `json:"rulesDigest"`
	Generation  int64  `json:"generation"`
}
type FirewallConfirmPre struct {
	TransactionID string `json:"transactionId"`
	Nonce         string `json:"nonce"`
}
type BootPre struct {
	BootID string `json:"bootId"`
}
type GenerationPre struct {
	Generation int64 `json:"generation"`
}
type GatewayIncarnationPre struct {
	GatewayIncarnation int64 `json:"gatewayIncarnation"`
}
type AllowBulkDeleteParams struct {
	Count        int `json:"count"`
	ValidSeconds int `json:"validSeconds"`
}
type PauseParams struct {
	DurationSeconds int    `json:"durationSeconds"`
	Note            string `json:"note" claudam:"optional"`
}
type VerifyParams struct {
	IncludeWork bool `json:"includeWork" claudam:"optional"`
}
type RetryParams struct {
	Scope string `json:"scope"`
}
type Empty struct{}

// ---------- AgentRelease (02 §6.3) — schema frozen forever ----------

// AgentReleaseSchema is the release's schema; LegacyAgentReleaseSchema the
// one from before the rename to claudam (08 rule 3.5), accepted forever
// and sent to agents that do not list APIVersion (the stable channel,
// 03 §1.4).
const (
	AgentReleaseSchema       = "claudam.agent-release/1"
	LegacyAgentReleaseSchema = "cc.agent-release/1"
)

type AgentRelease struct {
	Schema    string `json:"schema"`
	Version   string `json:"version"`
	SHA256    string `json:"sha256"`
	Signature string `json:"signature"`
	Force     bool   `json:"force"`
}

// Agent upgrade states (HostConfig.status.agent.state).
const (
	AgentRunning     = "Running"
	AgentStaged      = "Staged"
	AgentDraining    = "Draining"
	AgentTrial       = "Trial"
	AgentRollingBack = "RollingBack"
)

func itoa64(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var b [20]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
