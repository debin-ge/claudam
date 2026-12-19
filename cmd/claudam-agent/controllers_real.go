//go:build !fakeresource

// The HostConfig controller runs host commands (systemctl, sysctl, sshd,
// pve-firewall). Test builds of the binary run on developer machines, so it
// is only registered in real builds; it is exercised in-process against
// test/fakehost instead (internal/agent/controllers/hostconfig tests). The
// Tenant controller shares its SDN transaction manager, so it is wired
// here too (tested in-process: internal/agent/controllers/tenant). The
// AccessPoint controller writes the host nat table (iptables) and runs its
// patrol in the Tenant controller's loop (tested in-process:
// internal/agent/controllers/accesspoint).

package main

import (
	"context"

	"claudam/internal/agent"
	"claudam/internal/agent/controllers/accesspoint"
	"claudam/internal/agent/controllers/hostconfig"
	"claudam/internal/agent/controllers/tenant"
)

func init() {
	controllers = append(controllers, func(a *agent.Agent) {
		hc := hostconfig.Setup(a, hostconfig.Options{})
		ap := accesspoint.Register(a, &accesspoint.Controller{SharedPatrol: true})
		tenant.Register(a, &tenant.Controller{SDN: hc.SDN, AfterPatrol: []func(context.Context){ap.PatrolOnce}})
	})
}
