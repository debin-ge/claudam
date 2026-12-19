package pve_test

import (
	"context"
	"strings"
	"testing"

	"claudam/internal/agent/executors/pve"
	"claudam/internal/reconcile"
	"claudam/test/fakepve"
)

// TestBusy follows 04 §4.1 and 07 §2.15: an in-progress VM says what it
// waits on; the agent's own tasks (its API token) are told apart from
// someone else's, and a console is called out.
func TestBusy(t *testing.T) {
	srv, c := setup(t)
	ctx := context.Background()
	srv.AddVM(fakepve.VM{VMID: 11003, Name: "w", Status: "stopped"})

	if b, err := c.Busy(ctx, 11003, map[string]string{}); err != nil || b != nil {
		t.Fatalf("idle VM: %+v %v", b, err)
	}

	// The agent's own task.
	srv.HoldTasks("qmstart:11003")
	if _, err := c.Start(ctx, 11003); err != nil {
		t.Fatal(err)
	}
	b, err := c.Busy(ctx, 11003, nil)
	if err != nil || b == nil || b.Foreign || len(b.Tasks) != 1 || !b.Tasks[0].Own ||
		b.Tasks[0].Type != "qmstart" || b.Tasks[0].User != "claudam-agent@pve!agent" {
		t.Fatalf("own task: %+v %v", b, err)
	}
	srv.ReleaseTasks("qmstart:11003")

	// Someone's console.
	upid := srv.OpenConsole(11003)
	b, err = c.Busy(ctx, 11003, nil)
	if err != nil || b == nil || !b.Foreign || len(b.Tasks) != 1 || b.Tasks[0].Own || b.Tasks[0].User != "root@pam" {
		t.Fatalf("console: %+v %v", b, err)
	}
	if m := b.Message(); !strings.Contains(m, "VM 11003 has an active task vncproxy by root@pam since ") || !strings.Contains(m, "a console is open") {
		t.Fatalf("message %q", m)
	}
	e := pve.BusyError(b)
	if got, ok := reconcile.BusyOf(e); !ok || got.VMID != 11003 || reconcile.ClassOf(e) != reconcile.ClassInProgress || e.Msg != b.Message() {
		t.Fatalf("busy error %+v", e)
	}
	srv.CloseConsole(upid)

	// A lock nobody of ours holds.
	b, err = c.Busy(ctx, 11003, map[string]string{"lock": "backup"})
	if err != nil || b == nil || !b.Foreign || b.Lock != "backup" || b.Message() != "VM 11003 is locked (backup)" {
		t.Fatalf("lock: %+v %v", b, err)
	}
	if busy, err := c.InProgress(ctx, 11003, map[string]string{}); err != nil || busy {
		t.Fatalf("after the console closed: %v %v", busy, err)
	}
}
