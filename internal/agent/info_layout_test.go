package agent_test

import (
	"context"
	"testing"

	"claudam/internal/agent"
	"claudam/internal/agent/config"
)

// /v1/info reports the layout the agent was started in (03 §2.1): the
// control plane checks it after a layout migration (04 §15.5).
func TestInfoReportsLayout(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		paths := config.Paths{Root: t.TempDir(), Legacy: legacy}
		if err := config.WriteController(paths.ControllerJSON(), config.Controller{ControllerID: "ctl-test", Epoch: 1, Pins: []string{"pin"}}); err != nil {
			t.Fatal(err)
		}
		a, err := agent.New(context.Background(), agent.Options{Paths: paths, Identity: &config.AgentYAML{Node: "pve01", HostNumber: 1}})
		if err != nil {
			t.Fatal(err)
		}
		info, err := a.Info(context.Background())
		a.Close()
		if err != nil {
			t.Fatal(err)
		}
		want := map[bool]string{false: "claudam-agent", true: "cc-agent"}[legacy]
		if got := info.(map[string]any)["layout"]; got != want {
			t.Fatalf("legacy=%v: layout %v, want %s", legacy, got, want)
		}
	}
}
