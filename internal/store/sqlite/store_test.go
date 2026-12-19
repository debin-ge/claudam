package sqlite

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"

	"claudam/internal/faults"
)

func open(t *testing.T) *DB {
	t.Helper()
	db, err := Open(filepath.Join(t.TempDir(), "agent.db"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestOpenCreatesStoreIdentity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.db")
	db, err := Open(path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !db.Created() || db.StoreID() == "" {
		t.Fatalf("created=%v id=%q", db.Created(), db.StoreID())
	}
	id := db.StoreID()
	db.Close()
	db, err = Open(path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if db.Created() || db.StoreID() != id {
		t.Fatalf("reopen changed identity: %v %q", db.Created(), db.StoreID())
	}
	// pragmas
	var fk, sync int
	var mode string
	_ = db.SQL().QueryRow(`PRAGMA foreign_keys`).Scan(&fk)
	_ = db.SQL().QueryRow(`PRAGMA synchronous`).Scan(&sync)
	_ = db.SQL().QueryRow(`PRAGMA journal_mode`).Scan(&mode)
	if fk != 1 || sync != 2 || mode != "wal" {
		t.Fatalf("pragmas fk=%d sync=%d mode=%s", fk, sync, mode)
	}
}

func TestCorruptStoreIsSetAside(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.db")
	if err := os.WriteFile(path, []byte("this is not a database, just garbage bytes padding padding padding padding padding padding padding padding"), 0o600); err != nil {
		t.Fatal(err)
	}
	db, created, aside, err := OpenOrRecreate(path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if !created || aside == "" {
		t.Fatalf("created=%v aside=%q", created, aside)
	}
	if _, err := os.Stat(aside); err != nil {
		t.Fatalf("aside file missing: %v", err)
	}
}

func TestStatusSameBytesNoWrite(t *testing.T) {
	db := open(t)
	ctx := context.Background()
	write := func(body string) (bool, int64) {
		var wrote bool
		var seq int64
		if err := db.Tx(ctx, func(tx *Tx) error {
			var err error
			wrote, seq, err = tx.WriteStatus("Tenant", "aB3xQ9", 1, "Provisioning", []byte(body))
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return wrote, seq
	}
	w, s1 := write(`{"a":1}`)
	if !w || s1 != 1 {
		t.Fatalf("first write: %v %d", w, s1)
	}
	w, s2 := write(`{"a":1}`)
	if w || s2 != 1 {
		t.Fatalf("same bytes wrote: %v %d", w, s2)
	}
	w, s3 := write(`{"a":2}`)
	if !w || s3 != 2 {
		t.Fatalf("changed: %v %d", w, s3)
	}
	st, _, _ := db.Seqs(ctx)
	if st != 2 {
		t.Fatalf("status_seq %d", st)
	}
	var items []Status
	_ = db.View(ctx, func(tx *Tx) error { var err error; items, err = tx.StatusSince(1); return err })
	if len(items) != 1 || string(items[0].Body) != `{"a":2}` {
		t.Fatalf("since: %+v", items)
	}
}

// status:pre-commit: status and sequence change together or not at all.
func TestStatusPreCommitCrash(t *testing.T) {
	db := open(t)
	ctx := context.Background()
	restore := faults.Set(faults.CrashAt("status:pre-commit", 1))
	func() {
		defer func() {
			if r := recover(); r == nil {
				t.Fatal("expected crash")
			}
		}()
		_ = db.Tx(ctx, func(tx *Tx) error {
			_, _, err := tx.WriteStatus("Tenant", "x", 1, "Pending", []byte(`{}`))
			return err
		})
	}()
	restore()
	seq, _, err := db.Seqs(ctx)
	if err != nil || seq != 0 {
		t.Fatalf("seq=%d err=%v", seq, err)
	}
	if _, err := db.GetStatus(ctx, "Tenant", "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("status leaked: %v", err)
	}
}

func TestIntentsAndTasks(t *testing.T) {
	db := open(t)
	ctx := context.Background()
	inc := int64(1)
	var id int64
	err := db.Tx(ctx, func(tx *Tx) error {
		var err error
		id, err = tx.AddIntent(Intent{OwnerKind: "Tenant", OwnerName: "aB3xQ9", Op: "tenant.gw.clone", ObjectType: "vm", ObjectID: "1107", Incarnation: &inc})
		if err != nil {
			return err
		}
		return tx.AddTask("UPID:pve01:1:2:3:qmclone:1107:root@pam:", id)
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = db.View(ctx, func(tx *Tx) error {
		in, ok, err := tx.OwnsObject("vm", "1107")
		if err != nil || !ok || in.ID != id || *in.Incarnation != 1 {
			t.Fatalf("owns: %+v %v %v", in, ok, err)
		}
		ts, _ := tx.RunningTasks()
		if len(ts) != 1 {
			t.Fatalf("tasks %+v", ts)
		}
		return nil
	})
	// a task referencing a missing intent violates the foreign key
	err = db.Tx(ctx, func(tx *Tx) error { return tx.AddTask("UPID:x", 999) })
	if err == nil {
		t.Fatal("foreign key not enforced")
	}
}

func TestEventsSequence(t *testing.T) {
	db := open(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = db.Tx(ctx, func(tx *Tx) error {
				_, err := tx.AppendEvent(EventRow{Level: "Info", Code: "X"})
				return err
			})
		}()
	}
	wg.Wait()
	_ = db.View(ctx, func(tx *Tx) error {
		evs, min, err := tx.EventsAfter(5, 100)
		if err != nil || len(evs) != 15 || min != 1 || evs[0].Seq != 6 {
			t.Fatalf("events %d min %d err %v", len(evs), min, err)
		}
		return nil
	})
}

func TestPathWithURISpecialCharacters(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a#b?c%d")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "agent.db")
	db, err := Open(path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("database not at the requested path: %v", err)
	}
}

// 04 §11: after a rollback the older program opens a store a newer one
// migrated (an added table and a defaulted column) and keeps working.
func TestOpenNewerStoreAfterRollback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.db")
	db, err := Open(path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	id := db.StoreID()
	newer := len(migrations) + 1
	for _, q := range []string{
		`ALTER TABLE resources ADD COLUMN newer_note TEXT NOT NULL DEFAULT ''`,
		`CREATE TABLE newer_things (id INTEGER PRIMARY KEY)`,
	} {
		if _, err := db.SQL().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.SQL().Exec(`INSERT INTO schema_migrations (version, applied_at) VALUES (?, 'x')`, newer); err != nil {
		t.Fatal(err)
	}
	db.Close()

	db, err = Open(path, Options{})
	if err != nil {
		t.Fatalf("the older program refused the newer store: %v", err)
	}
	defer db.Close()
	if db.StoreID() != id || db.Created() {
		t.Fatal("store identity changed")
	}
	ctx := context.Background()
	if err := db.Tx(ctx, func(tx *Tx) error {
		return tx.PutResource(Resource{Kind: "Fake", Name: "a", Generation: 1, SpecBytes: []byte(`{}`), SpecDigest: "sha256:x"})
	}); err != nil {
		t.Fatal(err)
	}
	if r, err := db.GetResource(ctx, "Fake", "a"); err != nil || r.Generation != 1 {
		t.Fatalf("read back %+v %v", r, err)
	}
	if v, _ := db.GetMeta(ctx, MetaSchemaVersion); v != strconv.Itoa(newer) {
		t.Fatalf("meta schema version %s, want %d", v, newer)
	}
}

// Migration 4 (M10) over a store of version 3: step rows keep their values
// and read with no details; a program of version 3 keeps writing step rows
// into the migrated table (04 §11).
func TestMigration4KeepsSteps(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.db")
	all := migrations
	migrations = all[:3]
	db, err := Open(path, Options{})
	if err != nil {
		migrations = all
		t.Fatal(err)
	}
	ctx := context.Background()
	err = db.Tx(ctx, func(tx *Tx) error {
		_, err := tx.tx.Exec(`INSERT INTO step_state (kind, name, step, inputs_digest, done, fail_streak, next_attempt_at_mono, last_error_class, last_error)
			VALUES ('Tenant', 't', 'WorkVerified', 'sha256:a', 0, 2, 0, 'Transient:ProbeFailed', 'probe failed')`)
		return err
	})
	db.Close()
	migrations = all
	if err != nil {
		t.Fatal(err)
	}
	db, err = Open(path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var st StepState
	if err := db.View(ctx, func(tx *Tx) error {
		var err error
		st, err = tx.GetStep("Tenant", "t", "WorkVerified")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if st.FailStreak != 2 || st.LastError != "probe failed" || st.LastDetails != "" {
		t.Fatalf("after migration %+v", st)
	}
	// The statement of version 3 still works on the new table.
	if err := db.Tx(ctx, func(tx *Tx) error {
		_, err := tx.tx.Exec(`INSERT INTO step_state (kind, name, step, inputs_digest, done, fail_streak, next_attempt_at_mono, last_error_class, last_error)
			VALUES ('Tenant', 't', 'WorkBooted', 'sha256:b', 1, 0, 0, '', '')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestWorkInstallRows(t *testing.T) {
	db := open(t)
	ctx := context.Background()
	secs := int64(19)
	rows := []WorkInstall{
		{Tenant: "t", Item: "", Revision: 0, Incarnation: 1, State: "Pending"},
		{Tenant: "t", Item: "meridian", Revision: 1, Incarnation: 1, ScriptSHA256: "b", State: "Running", Position: 1, FailStreak: 2},
		{Tenant: "t", Item: "nodejs", Revision: 1, Incarnation: 1, ScriptSHA256: "a", State: "Done", Seconds: &secs, Position: 0},
		{Tenant: "u", Item: "nodejs", Revision: 1, Incarnation: 1, State: "Pending"},
	}
	list := func(tenant string) []WorkInstall {
		var out []WorkInstall
		if err := db.View(ctx, func(tx *Tx) error {
			var err error
			out, err = tx.ListWorkInstall(tenant)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if err := db.Tx(ctx, func(tx *Tx) error {
		for _, r := range rows {
			if err := tx.PutWorkInstall(r); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	got := list("t")
	if len(got) != 3 || got[0].Item != "nodejs" || got[1].Item != "meridian" || got[2].Item != "" {
		t.Fatalf("order %+v", got)
	}
	if got[0].Seconds == nil || *got[0].Seconds != 19 || got[1].Seconds != nil || got[1].FailStreak != 2 || got[0].ScriptSHA256 != "a" {
		t.Fatalf("values %+v", got)
	}
	if err := db.Tx(ctx, func(tx *Tx) error {
		if err := tx.ClearWorkInstallFailures("t"); err != nil {
			return err
		}
		return tx.DeleteWorkInstallRow("t", "nodejs", 1)
	}); err != nil {
		t.Fatal(err)
	}
	got = list("t")
	if len(got) != 2 || got[0].Item != "meridian" || got[0].FailStreak != 0 {
		t.Fatalf("after clear and delete %+v", got)
	}
	if err := db.Tx(ctx, func(tx *Tx) error { return tx.DeleteWorkInstall("t") }); err != nil {
		t.Fatal(err)
	}
	if len(list("t")) != 0 || len(list("u")) != 1 {
		t.Fatal("purge touched the wrong tenant")
	}
}
