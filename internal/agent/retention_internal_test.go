package agent

import (
	"context"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"claudam/internal/reconcile"
	"claudam/internal/store/sqlite"
)

// The retention loop prunes at start and then every RetentionInterval on
// the monotonic clock.
func TestRetentionLoop(t *testing.T) {
	clk := reconcile.NewFakeClock(time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC))
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "agent.db"), sqlite.Options{Now: clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	a := &Agent{DB: db, clock: clk, log: slog.Default()}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	t.Cleanup(func() { cancel(); <-done })

	addOld := func() {
		t.Helper()
		old := clk.Now().Add(-31 * 24 * time.Hour).UTC().Format(time.RFC3339)
		if err := db.Tx(ctx, func(tx *sqlite.Tx) error {
			_, err := tx.AppendEvent(sqlite.EventRow{Time: old, Level: "Info", Code: "OLD"})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	count := func() int {
		t.Helper()
		var n int
		if err := db.View(ctx, func(tx *sqlite.Tx) error {
			return tx.QueryRow(`SELECT count(*) FROM events`).Scan(&n)
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	waitEmpty := func(advance bool) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for count() != 0 {
			if time.Now().After(deadline) {
				t.Fatal("old event not pruned")
			}
			if advance {
				clk.Advance(24 * time.Hour)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}

	addOld()
	go func() { defer close(done); a.retentionLoop(ctx) }()
	waitEmpty(false) // at start, without the clock moving
	addOld()
	time.Sleep(50 * time.Millisecond)
	if count() != 1 {
		t.Fatal("pruned again before the interval")
	}
	waitEmpty(true)
}
