package resources

import (
	"encoding/json"
	"slices"

	"claudam/internal/core"
)

// APIVersion is the envelope version. LegacyAPIVersion is the one from
// before the rename to claudam (08 rule 3.5): agents accept both forever,
// agents of schema revision 3 and below only the legacy one, so the
// control plane sends it until an agent lists APIVersion in /v1/info.
const (
	APIVersion       = "claudam/v1"
	LegacyAPIVersion = "cc/v1"
)

// APIVersions lists the envelope versions an agent accepts.
func APIVersions() []string { return []string{APIVersion, LegacyAPIVersion} }

// Kinds of reconciled resources.
const (
	KindHostConfig  = "HostConfig"
	KindTemplate    = "Template"
	KindTenant      = "Tenant"
	KindAccessPoint = "AccessPoint"
)

// Kinds lists the resource kinds in reconcile-priority order.
var Kinds = []string{KindHostConfig, KindTemplate, KindTenant, KindAccessPoint}

// Metadata is the envelope metadata (02 §1.1).
type Metadata struct {
	Name       string `json:"name"`
	Host       string `json:"host"`
	Generation int64  `json:"generation"`
}

// Envelope is a resource as sent by the control plane. Spec keeps the exact
// bytes the control plane produced: the agent never re-serializes them.
type Envelope struct {
	APIVersion string          `json:"apiVersion"`
	Kind       string          `json:"kind"`
	Metadata   Metadata        `json:"metadata"`
	Spec       json.RawMessage `json:"spec"`
}

// ---------- HostConfig ----------

type HostConfigSpec struct {
	Identity HostIdentity `json:"identity"`
	SSH      SSHSpec      `json:"ssh"`
	Kernel   KernelSpec   `json:"kernel"`
	Services ServicesSpec `json:"services"`
	Storage  StorageSpec  `json:"storage"`
	Firewall FirewallSpec `json:"firewall"`
	SDN      SDNSpec      `json:"sdn"`
	Pools    []string     `json:"pools"`
	Capacity CapacitySpec `json:"capacity"`
	Policies PoliciesSpec `json:"policies"`
}

type HostIdentity struct {
	Node          string `json:"node"`
	HostNumber    int    `json:"hostNumber"`
	WANBridge     string `json:"wanBridge"`
	PublicAddress string `json:"publicAddress"`
}

type SSHSpec struct {
	Exposure               string `json:"exposure"`
	PasswordAuthentication bool   `json:"passwordAuthentication"`
	MaxAuthTries           int    `json:"maxAuthTries"`
}

type KernelSpec struct {
	SMT                 string `json:"smt"`
	IPv6DefaultDisabled bool   `json:"ipv6DefaultDisabled"`
	KSM                 string `json:"ksm"`
}

type ServicesSpec struct {
	Rpcbind string `json:"rpcbind"`
}

type StorageSpec struct {
	Local     LocalStorageSpec `json:"local"`
	DataDisks []DataDiskSpec   `json:"dataDisks"`
}

type LocalStorageSpec struct {
	Content []string `json:"content"`
}

type DataDiskSpec struct {
	Name       string   `json:"name"`
	DeviceByID string   `json:"deviceById"`
	SizeBytes  int64    `json:"sizeBytes"`
	Filesystem string   `json:"filesystem"`
	Content    []string `json:"content"`
}

type FirewallSpec struct {
	Enabled      bool           `json:"enabled"`
	LocalNetwork string         `json:"localNetwork"`
	ExtraRules   []FirewallRule `json:"extraRules"`
}

// FirewallRule is an inbound accept rule. Source, ports and ICMP type are
// optional because they depend on the protocol.
type FirewallRule struct {
	Iface    string `json:"iface"`
	Proto    string `json:"proto"`
	Source   string `json:"source,omitempty" claudam:"optional"`
	Sport    int    `json:"sport,omitempty" claudam:"optional"`
	Dport    int    `json:"dport,omitempty" claudam:"optional"`
	ICMPType string `json:"icmpType,omitempty" claudam:"optional"`
	Comment  string `json:"comment"`
}

type SDNSpec struct {
	Zone  string   `json:"zone"`
	VNets SDNVNets `json:"vnets"`
}

// SDNVNets: the platform VNet is "plat" in the claudam naming family and
// "ccplat" in the cc family (08 rule 3.5); exactly one is set, the one of
// the zone's family. Use Platform.
type SDNVNets struct {
	Gwout  VNetSpec  `json:"gwout"`
	Plat   *VNetSpec `json:"plat,omitempty" claudam:"optional"`
	Ccplat *VNetSpec `json:"ccplat,omitempty" claudam:"optional"`
}

// Names is the host's naming family, read off sdn.zone.
func (s *HostConfigSpec) Names() core.Names { return core.FamilyOfZone(s.SDN.Zone) }

// Platform returns the platform VNet's name and spec; ok is false when
// the key of the zone's family is missing.
func (s *HostConfigSpec) Platform() (name string, v VNetSpec, ok bool) {
	n := s.Names()
	p := s.SDN.VNets.Plat
	if n.Legacy {
		p = s.SDN.VNets.Ccplat
	}
	if p == nil {
		return n.PlatVNet(), VNetSpec{}, false
	}
	return n.PlatVNet(), *p, true
}

// InFamily returns a copy of s moved to naming family n (08 rule 3.5): the
// zone, the platform VNet's key and the family's three pools; everything
// else, other pools included, is kept.
func (s HostConfigSpec) InFamily(n core.Names) HostConfigSpec {
	from := s.Names()
	_, pv, ok := s.Platform()
	s.SDN.Zone = n.Zone()
	s.SDN.VNets.Plat, s.SDN.VNets.Ccplat = nil, nil
	if ok {
		v := pv
		if n.Legacy {
			s.SDN.VNets.Ccplat = &v
		} else {
			s.SDN.VNets.Plat = &v
		}
	}
	pools := make([]string, 0, len(s.Pools))
	for _, p := range s.Pools {
		if !slices.Contains(from.Pools(), p) && !slices.Contains(n.Pools(), p) {
			pools = append(pools, p)
		}
	}
	pools = append(pools, n.Pools()...)
	slices.Sort(pools)
	s.Pools = pools
	return s
}

type VNetSpec struct {
	Subnet       string `json:"subnet"`
	Gateway      string `json:"gateway"`
	SNAT         bool   `json:"snat"`
	IsolatePorts bool   `json:"isolatePorts"`
}

type CapacitySpec struct {
	CPURatioPercent     int                 `json:"cpuRatioPercent"`
	MemoryReserveMiB    int64               `json:"memoryReserveMiB"`
	MemoryMarginPercent int                 `json:"memoryMarginPercent"`
	VMOverheadMiB       int64               `json:"vmOverheadMiB"`
	DiskReserveGiB      map[string]int64    `json:"diskReserveGiB"`
	PlatformReserve     PlatformReserveSpec `json:"platformReserve"`
}

type PlatformReserveSpec struct {
	Cores     int    `json:"cores"`
	MemoryMiB int64  `json:"memoryMiB"`
	DiskGiB   int64  `json:"diskGiB"`
	Storage   string `json:"storage"`
}

type PoliciesSpec struct {
	RetryBudget        int `json:"retryBudget"`
	BackoffMaxSeconds  int `json:"backoffMaxSeconds"`
	DeleteQuotaPerHour int `json:"deleteQuotaPerHour"`
	FlapLimitPerHour   int `json:"flapLimitPerHour"`
}

// ---------- Template ----------

type TemplateSpec struct {
	State        string     `json:"state"`
	Role         string     `json:"role"`
	VMID         int        `json:"vmid"`
	Storage      string     `json:"storage"`
	BuildAddress string     `json:"buildAddress"`
	Image        ImageSpec  `json:"image"`
	Recipe       RecipeSpec `json:"recipe"`
	Sizes        Sizes      `json:"sizes"`
}

type ImageSpec struct {
	URL      string `json:"url"`
	Checksum string `json:"checksum"`
	Filename string `json:"filename"`
}

type RecipeSpec struct {
	Version int          `json:"version"`
	SingBox *ArtifactRef `json:"singBox,omitempty" claudam:"optional"`
}

type ArtifactRef struct {
	URL      string `json:"url"`
	Checksum string `json:"checksum"`
}

type Sizes struct {
	Cores     int   `json:"cores"`
	MemoryMiB int64 `json:"memoryMiB"`
	DiskGiB   int64 `json:"diskGiB"`
}

// ---------- Tenant ----------

type TenantSpec struct {
	State     string          `json:"state"`
	Slot      int             `json:"slot"`
	Storage   string          `json:"storage"`
	Templates TenantTemplates `json:"templates"`
	Network   TenantNetwork   `json:"network"`
	Gateway   GatewaySpec     `json:"gateway"`
	Work      WorkSpec        `json:"work"`
}

type TenantTemplates struct {
	Gateway string `json:"gateway"`
	Work    string `json:"work"`
}

type TenantNetwork struct {
	VNet string `json:"vnet"`
}

type GatewaySpec struct {
	VMID          int        `json:"vmid"`
	Incarnation   int64      `json:"incarnation"`
	Sizes         Sizes      `json:"sizes"`
	EgressAddress string     `json:"egressAddress"`
	InnerAddress  string     `json:"innerAddress"`
	Proxy         ProxySpec  `json:"proxy"`
	Limits        LimitsSpec `json:"limits"`
	Relay         RelaySpec  `json:"relay"`
	DNS           DNSSpec    `json:"dns"`
	// Services lists the work VM ports open to the outside (02 §4.4). The
	// field is left out when there are none, so the declaration bytes, step
	// inputs and digests of such a tenant are what they were before the
	// field existed; an explicit empty list is rejected.
	Services *TenantServicesSpec `json:"services,omitempty" claudam:"optional"`
}

// ServicePorts returns the open service ports, nil when there are none.
func (g GatewaySpec) ServicePorts() []int {
	if g.Services == nil {
		return nil
	}
	return g.Services.Ports
}

// TenantServicesSpec is gateway.services (02 §4.4): only the port numbers. The
// target is always work.address on the same port and the allowed source
// always the host's gwout address (invariant 15), so neither is declared.
type TenantServicesSpec struct {
	Ports []int `json:"ports"` // ascending, no duplicates
}

type ProxySpec struct {
	Address     string    `json:"address"`
	Port        int       `json:"port"`
	UDP         bool      `json:"udp"`
	Credentials SecretRef `json:"credentials"`
}

// SecretRef points at an immutable (name, version) secret.
type SecretRef struct {
	Name    string `json:"name"`
	Version int64  `json:"version"`
}

type LimitsSpec struct {
	MaxConnections  int `json:"maxConnections"`
	NewTCPPerSecond int `json:"newTcpPerSecond"`
	NewUDPPerSecond int `json:"newUdpPerSecond"`
}

type RelaySpec struct {
	Port      int    `json:"port"`
	AllowFrom string `json:"allowFrom"`
}

type DNSSpec struct {
	DoH string `json:"doh"`
}

type MeridianSpec struct {
	Issue string    `json:"issue"`
	Port  int       `json:"port"`
	Key   SecretRef `json:"key"`
}

type WorkSpec struct {
	MeridianPorts     []int          `json:"meridianPorts,omitempty" claudam:"optional"`
	Meridian          *MeridianSpec  `json:"meridian,omitempty" claudam:"optional"`
	VMID              int            `json:"vmid"`
	Incarnation       int64          `json:"incarnation"`
	Sizes             Sizes          `json:"sizes"`
	Address           string         `json:"address"`
	Power             string         `json:"power"`
	RootPasswordHash  SecretRef      `json:"rootPasswordHash"`
	PlatformPublicKey string         `json:"platformPublicKey"`
	DiskLimits        DiskLimitsSpec `json:"diskLimits"`
	// Software is what to install before delivery (02 §4.3). The control
	// plane leaves the field out when there is nothing to install, so the
	// declaration bytes of such a tenant are what they were before the
	// field existed; an explicit empty list is rejected.
	Software []SoftwareItem `json:"software,omitempty" claudam:"optional"`
}

// SoftwareItem is one install item as copied into a declaration (02 §4.3).
// The description stays in the control plane.
type SoftwareItem struct {
	Name           string `json:"name"`
	Revision       int64  `json:"revision"`
	Script         string `json:"script"`
	Verify         string `json:"verify"`
	TimeoutSeconds int    `json:"timeoutSeconds"`
}

type DiskLimitsSpec struct {
	IOPSRead       int `json:"iopsRead"`
	IOPSWrite      int `json:"iopsWrite"`
	MBpsRead       int `json:"mbpsRead"`
	MBpsWrite      int `json:"mbpsWrite"`
	BurstIOPSRead  int `json:"burstIopsRead"`
	BurstIOPSWrite int `json:"burstIopsWrite"`
	BurstMBpsRead  int `json:"burstMbpsRead"`
	BurstMBpsWrite int `json:"burstMbpsWrite"`
	BurstSeconds   int `json:"burstSeconds"`
}

// Enumerations.
const (
	StatePresent = "Present"
	StateAbsent  = "Absent"

	RoleGateway = "Gateway"
	RoleWork    = "Work"
	RoleAccess  = "Access"

	PowerUnmanaged = "Unmanaged"
	PowerRunning   = "Running"
	PowerStopped   = "Stopped"
)

// ---------- AccessPoint (02 §10) ----------

type AccessPointSpec struct {
	State       string          `json:"state"`
	VMID        int             `json:"vmid"`
	Incarnation int64           `json:"incarnation"`
	Template    string          `json:"template"`
	Storage     string          `json:"storage"`
	Sizes       Sizes           `json:"sizes"`
	Address     string          `json:"address"`
	Exposure    ExposureSpec    `json:"exposure"`
	Accounts    []AccessAccount `json:"accounts"`
}

// ExposureSpec: the group in slot n is reachable on basePort + n
// (core.AccessPort).
type ExposureSpec struct {
	BasePort int `json:"basePort"`
}

// AccessAccount is one group's account on the access point. It carries no
// relay address and no port: both come from the group's own Tenant
// declaration (invariant 14).
type AccessAccount struct {
	Tenant          string    `json:"tenant"`
	WorkIncarnation int64     `json:"workIncarnation"`
	WorkHostKey     string    `json:"workHostKey"`
	AuthorizedKeys  []string  `json:"authorizedKeys"`
	PlatformKey     SecretRef `json:"platformKey"`
	HostKey         SecretRef `json:"hostKey"`
}

// Account returns the account of a tenant, if declared.
func (s *AccessPointSpec) Account(tenant string) (AccessAccount, bool) {
	for _, a := range s.Accounts {
		if a.Tenant == tenant {
			return a, true
		}
	}
	return AccessAccount{}, false
}
