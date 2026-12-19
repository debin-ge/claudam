package agent_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"claudam/internal/agent"
	"claudam/internal/reconcile"
	"claudam/internal/store/sqlite"
)

func quotaDB(t *testing.T) *sqlite.DB {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "agent.db"), sqlite.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func guard(t *testing.T, db *sqlite.DB, clk reconcile.Clock) {
	t.Helper()
	if err := db.Tx(context.Background(), func(tx *sqlite.Tx) error {
		return tx.AddDeleteGuard(sqlite.DeleteGuardRow{AtMono: int64(clk.Mono()), At: clk.Now().UTC().Format(time.RFC3339),
			Run: clk.Run(), Tenant: "aB3xQ9", Kind: "reset"})
	}); err != nil {
		t.Fatal(err)
	}
}

func used(t *testing.T, db *sqlite.DB, clk reconcile.Clock) int {
	t.Helper()
	n := 0
	if err := db.Tx(context.Background(), func(tx *sqlite.Tx) error {
		var err error
		n, err = agent.DeleteQuotaUsed(tx, clk)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

// A row's monotonic time is compared only on the clock it was taken on
// (05 §3.4). R8 step 4: a reinstall ten hours earlier, recorded 20 minutes
// into an earlier agent process, counted again 20 to 80 minutes into the
// next one.
func TestDeleteQuotaAcrossRestart(t *testing.T) {
	db := quotaDB(t)
	clk := reconcile.NewFakeClock(time.Date(2026, 12, 10, 15, 38, 0, 0, time.UTC))
	clk.Advance(20 * time.Minute)
	guard(t, db, clk)
	if n := used(t, db, clk); n != 1 {
		t.Fatalf("used %d right after", n)
	}
	// Ten hours later the agent has restarted and run for 30 minutes.
	clk.Advance(10 * time.Hour)
	clk.Restart()
	clk.Advance(30 * time.Minute)
	if n := used(t, db, clk); n != 0 {
		t.Fatalf("a row from an earlier run counted on this run's clock: used %d", n)
	}
	// Within the hour on the wall clock a row from an earlier run still
	// counts (conservative after a restart).
	guard(t, db, clk)
	clk.Restart()
	clk.Advance(time.Minute)
	if n := used(t, db, clk); n != 1 {
		t.Fatalf("recent row from an earlier run: used %d", n)
	}
	// The wall clock set back does not hide a row taken on this clock.
	guard(t, db, clk)
	clk.SetWall(clk.Now().Add(-3 * time.Hour))
	if n := used(t, db, clk); n != 2 {
		t.Fatalf("after the wall clock went back: used %d", n)
	}
}

// Rows outside the window on both clocks are pruned; a row on this
// run's clock inside the window stays even if the wall clock jumped.
func TestDeleteQuotaPrune(t *testing.T) {
	db := quotaDB(t)
	clk := reconcile.NewFakeClock(time.Date(2026, 12, 10, 15, 38, 0, 0, time.UTC))
	guard(t, db, clk)
	clk.Advance(3 * time.Hour)
	clk.Restart()
	guard(t, db, clk)
	clk.SetWall(clk.Now().Add(5 * time.Hour))
	n := 0
	if err := db.Tx(context.Background(), func(tx *sqlite.Tx) error {
		if err := agent.PruneDeleteGuard(tx, clk); err != nil {
			return err
		}
		rows, err := tx.ListDeleteGuard()
		n = len(rows)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("%d rows left, want only the one on this run's clock", n)
	}
	if u := used(t, db, clk); u != 1 {
		t.Fatalf("used %d", u)
	}
}

// A grant made before a restart lapses even when the new process has
// run as long as the old one had when it was made.
func TestDeleteGrantAcrossRestart(t *testing.T) {
	clk := reconcile.NewFakeClock(time.Date(2026, 12, 10, 15, 38, 0, 0, time.UTC))
	clk.Advance(10 * time.Minute)
	g := agent.NewDeleteGrant(clk, 3600, 1, "")
	if !agent.DeleteGrantValid(g, clk) {
		t.Fatal("fresh grant not valid")
	}
	clk.Advance(time.Minute)
	clk.Restart()
	clk.Advance(15 * time.Minute)
	if agent.DeleteGrantValid(g, clk) {
		t.Fatal("grant from an earlier run valid again")
	}
}
