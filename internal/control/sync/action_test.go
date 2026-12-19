package sync

import (
	"encoding/json"
	"io"
	"log/slog"
	"testing"
	"time"

	"claudam/internal/control/ctltest"
	"claudam/internal/resources"
	"claudam/internal/store/pg"

	"github.com/jackc/pgx/v5"
)

// 03 §2.5: one host's agent never changes another host's action. A
// lastAction naming metal-b's action, reported on metal-a's session, is
// ignored before anything asks the agent; the database update also needs
// the action's host.
func TestActionOfAnotherHostIgnored(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	e.AddHost("metal-a", 1, ctltest.Capacity{Cores: 300, MemMiB: 512000, DiskGiB: 10000})
	e.AddHost("metal-b", 2, ctltest.Capacity{Cores: 300, MemMiB: 512000, DiskGiB: 10000})
	const id = "01JACTIONOFMETALB0000000000"
	if err := e.DB.Tx(e.Ctx, func(tx pgx.Tx) error {
		return pg.InsertAction(e.Ctx, tx, pg.Action{ID: id, Host: "metal-b", Kind: "FirewallApply", TargetKind: resources.KindHostConfig,
			TargetName: "metal-b", Body: json.RawMessage(`{}`), ExpiresAt: time.Now().Add(time.Hour)}, nil)
	}); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	h := &hostSync{s: New(Config{DB: e.DB, Log: log}), name: "metal-a", log: log}
	// A nil client: reaching the agent would panic.
	if err := h.syncAction(e.Ctx, nil, resources.LastAction{ID: id, Kind: "FirewallApply", State: resources.ActionSucceeded}); err != nil {
		t.Fatal(err)
	}
	if err := e.DB.UpdateActionState(e.Ctx, "metal-a", id, resources.ActionSucceeded, "", nil); err != nil {
		t.Fatal(err)
	}
	a, _, err := e.DB.GetAction(e.Ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if a.State != "Pending" {
		t.Fatalf("metal-b's action changed through metal-a: %s", a.State)
	}
	if err := e.DB.UpdateActionState(e.Ctx, "metal-b", id, resources.ActionSucceeded, "", nil); err != nil {
		t.Fatal(err)
	}
	if a, _, _ := e.DB.GetAction(e.Ctx, id); a.State != resources.ActionSucceeded {
		t.Fatalf("its own host's report not taken: %s", a.State)
	}
}
