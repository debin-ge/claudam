// Package version carries the build version, set with -ldflags.
package version

// Version is overwritten at build time.
var Version = "dev"

// SchemaRevision is the revision of the declarations the agent knows
// (01 §7.6: one more for every field or kind added). 2: AccessPoint and
// the template role Access (M8-05). 3: Tenant.spec.work.software, which
// this agent installs before delivery (M10-05). 4: the claudam names
// (08 rule 3.5): envelope version claudam/v1 and the Claudam- headers
// besides the legacy ones, HostConfig in either naming family, and the
// gateway and access point recipes 2. 5: the HostConfig generation that
// moves a host from the cc family to the claudam family, and the
// migration of its PVE objects (04 §15.4). 6: the gateway recipe 3 (08 rule
// 5.19). 7: Tenant.spec.gateway.services and the gateway recipe 4 (08 rule
// 5.20). 8: work.meridian and MeridianKey secrets.
const SchemaRevision = 8
