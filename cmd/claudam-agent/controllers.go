package main

// Controllers that only talk to PVE run in every build: test builds drive
// them against test/fakepve.

import (
	"claudam/internal/agent"
	"claudam/internal/agent/controllers/template"
)

func init() {
	controllers = append(controllers, func(a *agent.Agent) { template.Register(a, &template.Controller{}) })
}
