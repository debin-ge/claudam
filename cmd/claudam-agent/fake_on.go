//go:build fakeresource

package main

import (
	"claudam/internal/agent"
	"claudam/internal/agent/fakekind"
	_ "claudam/internal/faults" // env-driven fault points in test builds
)

func init() {
	extraControllers = append(extraControllers, func(a *agent.Agent) { fakekind.Register(a) })
}
