package agent_test

import (
	"testing"
	"time"

	"claudam/internal/agent"
	"claudam/internal/reconcile"
)

// The host clock is set back an hour (06 §4.3): a delete grant keeps its
// validity on the monotonic clock; it is neither extended nor cut short.
func TestDeleteGrantClockRollback(t *testing.T) {
	clk := reconcile.NewFakeClock(time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC))
	clk.Advance(time.Hour)
	g := agent.NewDeleteGrant(clk, 600, 1, "")
	clk.SetWall(clk.Now().Add(-time.Hour))
	clk.Advance(599 * time.Second)
	if !agent.DeleteGrantValid(g, clk) {
		t.Fatal("grant cut short by the rollback")
	}
	clk.Advance(2 * time.Second)
	if agent.DeleteGrantValid(g, clk) {
		t.Fatal("grant extended by the rollback")
	}
}
