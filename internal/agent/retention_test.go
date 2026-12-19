package agent_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"claudam/internal/agent"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
)

// Prune keeps the retention periods of 02 §9 and 05 §3.4: events 30 days,
// the execution log 90 days, finished actions 90 days after they finished;
// an action still Accepted or Running stays whatever its age.
func TestPruneRetention(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	wall := now
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "agent.db"), sqlite.Options{Now: func() time.Time { return wall }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	ctx := context.Background()
	days := func(n int) time.Time { return now.Add(-time.Duration(n) * 24 * time.Hour) }
	ts := func(t time.Time) string { return t.UTC().Format(time.RFC3339) }

	if err := db.Tx(ctx, func(tx *sqlite.Tx) error {
		for _, ev := range []struct {
			at   time.Time
			code string
		}{{days(31), "OLD"}, {days(29), "KEEP"}} {
			if _, err := tx.AppendEvent(sqlite.EventRow{Time: ts(ev.at), Level: "Info", Code: ev.code}); err != nil {
				return err
			}
		}
		for _, at := range []time.Time{days(91), days(89)} {
			wall = at
			if err := tx.Journal("Tenant", "aB3xQ9", "op-"+ts(at), "end", true, time.Second, "", ""); err != nil {
				return err
			}
		}
		wall = now
		for _, a := range []sqlite.ActionRow{
			{ID: "succeeded-old", State: resources.ActionSucceeded, AcceptedAt: ts(days(100)), FinishedAt: ts(days(91))},
			{ID: "failed-old", State: resources.ActionFailed, AcceptedAt: ts(days(100)), FinishedAt: ts(days(95))},
			{ID: "rejected-old", State: resources.ActionRejected, AcceptedAt: ts(days(100)), FinishedAt: ts(days(100))},
			{ID: "expired-old", State: resources.ActionExpired, AcceptedAt: ts(days(100)), FinishedAt: ts(days(99))},
			{ID: "succeeded-recent", State: resources.ActionSucceeded, AcceptedAt: ts(days(100)), FinishedAt: ts(days(89))},
			// Accepted long ago but finished recently: kept, counted from the end.
			{ID: "long-running-done", State: resources.ActionSucceeded, AcceptedAt: ts(days(200)), FinishedAt: ts(days(1))},
			{ID: "running-old", State: resources.ActionRunning, AcceptedAt: ts(days(200))},
			{ID: "accepted-old", State: resources.ActionAccepted, AcceptedAt: ts(days(200))},
		} {
			a.Kind, a.TargetKind, a.TargetName, a.Body, a.TTLSeconds = resources.ActionRunChecks, resources.KindHostConfig, "metal-a", []byte(`{}`), 300
			if err := tx.InsertAction(a); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := agent.Prune(ctx, db, now); err != nil {
		t.Fatal(err)
	}

	var events []sqlite.EventRow
	var minSeq int64
	var actions []sqlite.ActionRow
	var journal int
	if err := db.View(ctx, func(tx *sqlite.Tx) error {
		var err error
		if events, minSeq, err = tx.EventsAfter(0, 100); err != nil {
			return err
		}
		if actions, err = tx.ListActions("", ""); err != nil {
			return err
		}
		return tx.QueryRow(`SELECT count(*) FROM journal`).Scan(&journal)
	}); err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Code != "KEEP" {
		t.Fatalf("events: %+v", events)
	}
	// The control plane learns that events after its cursor were dropped
	// (03 §2.3): the smallest kept sequence is past 1.
	if minSeq != 2 {
		t.Fatalf("smallest kept event seq %d, want 2", minSeq)
	}
	if journal != 1 {
		t.Fatalf("journal rows %d, want 1", journal)
	}
	got := map[string]bool{}
	for _, a := range actions {
		got[a.ID] = true
	}
	want := []string{"succeeded-recent", "long-running-done", "running-old", "accepted-old"}
	if len(got) != len(want) {
		t.Fatalf("actions kept: %v, want %v", got, want)
	}
	for _, id := range want {
		if !got[id] {
			t.Fatalf("actions kept: %v, want %v", got, want)
		}
	}

	// Pruning again changes nothing.
	if err := agent.Prune(ctx, db, now); err != nil {
		t.Fatal(err)
	}
}
