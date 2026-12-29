package resources

import (
	"encoding/json"

	"claudam/internal/core"
)

// Schema revisions a declaration needs from the agent (01 §7.6, 03 §3.2a):
// the control plane stores it as resources.min_schema_revision and does
// not send a declaration, or a secret, to an agent that reports less.
const (
	// RevisionBase covers HostConfig, Template (Gateway, Work), Tenant and
	// the ProxyCredentials and PasswordHash secrets.
	RevisionBase = 1
	// RevisionAccessPoint adds AccessPoint, the template role Access and
	// the SSHPrivateKey secret (M8-05).
	RevisionAccessPoint = 2
	// RevisionWorkSoftware adds Tenant.spec.work.software (M10, 02 §4.3).
	// Only a tenant that carries it needs this revision.
	RevisionWorkSoftware = 3
	// RevisionClaudamNames adds the claudam naming family (08 rule 3.5):
	// a HostConfig whose sdn.zone is not the legacy one, and the gateway
	// and access point template recipes 2.
	RevisionClaudamNames = 4
	// RevisionObjectMigration: the agent takes the generation that moves
	// a HostConfig from the cc family to the claudam family and migrates
	// the PVE objects (04 §15.4). That generation by itself only needs
	// RevisionClaudamNames, so it is not a min_schema_revision: the
	// migrate-objects endpoint checks this one (03 §4.3, 01 §7.6).
	RevisionObjectMigration = 5
	// RevisionICMPEgress adds the gateway template recipe 3, whose gateways
	// let the work VM ping out (08 rule 5.19).
	RevisionICMPEgress = 6
	// RevisionServicePorts adds Tenant.spec.gateway.services (02 §4.4) and
	// the gateway template recipe 4, whose gateways forward the open ports
	// (08 rule 5.20). Only a tenant that has a port open needs it.
	RevisionServicePorts = 7
	RevisionMeridian     = 8
)

// MinSchemaRevision is the revision an agent must report before spec (the
// canonical bytes of a kind's spec) may be sent to it.
func MinSchemaRevision(kind string, spec []byte) int {
	switch kind {
	case KindAccessPoint:
		return RevisionAccessPoint
	case KindHostConfig:
		var h struct {
			SDN struct {
				Zone string `json:"zone"`
			} `json:"sdn"`
		}
		if json.Unmarshal(spec, &h) == nil && !core.FamilyOfZone(h.SDN.Zone).Legacy {
			return RevisionClaudamNames
		}
	case KindTemplate:
		var t struct {
			Role   string `json:"role"`
			Recipe struct {
				Version int `json:"version"`
			} `json:"recipe"`
		}
		if json.Unmarshal(spec, &t) == nil {
			if t.Role == RoleGateway && t.Recipe.Version >= 4 {
				return RevisionServicePorts
			}
			if t.Role == RoleGateway && t.Recipe.Version >= 3 {
				return RevisionICMPEgress
			}
			if (t.Role == RoleGateway || t.Role == RoleAccess) && t.Recipe.Version >= 2 {
				return RevisionClaudamNames
			}
			if t.Role == RoleAccess {
				return RevisionAccessPoint
			}
		}
	case KindTenant:
		var t struct {
			Gateway struct {
				Services struct {
					Ports []json.RawMessage `json:"ports"`
				} `json:"services"`
			} `json:"gateway"`
			Work struct {
				MeridianPorts []int             `json:"meridianPorts"`
				Meridian      *MeridianSpec     `json:"meridian"`
				Software      []json.RawMessage `json:"software"`
			} `json:"work"`
		}
		if json.Unmarshal(spec, &t) == nil {
			if t.Work.Meridian != nil || len(t.Work.MeridianPorts) > 0 {
				return RevisionMeridian
			}
			if len(t.Gateway.Services.Ports) > 0 {
				return RevisionServicePorts
			}
			if len(t.Work.Software) > 0 {
				return RevisionWorkSoftware
			}
		}
	}
	return RevisionBase
}

// SecretMinSchemaRevision is the revision an agent must report before a
// secret of type typ may be sent to it.
func SecretMinSchemaRevision(typ string) int {
	if typ == SecretMeridianKey {
		return RevisionMeridian
	}
	if typ == SecretSSHPrivateKey {
		return RevisionAccessPoint
	}
	return RevisionBase
}
