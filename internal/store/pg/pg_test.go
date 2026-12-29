package pg_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"claudam/internal/control/software"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
	"claudam/internal/store/pg/pgtest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Stop()
	os.Exit(code)
}

func open(t *testing.T) *pg.DB {
	t.Helper()
	url := pgtest.URL(t)
	db, err := pg.Open(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return db
}

func canon(t *testing.T, v any) []byte {
	t.Helper()
	b, err := resources.Canonicalize(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestMigrateTwiceAndSingleton(t *testing.T) {
	ctx := context.Background()
	url := pgtest.URL(t)
	db, err := pg.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.InitInstance(ctx, "ctl-a", 1); err != nil {
		t.Fatal(err)
	}
	db.Close()
	db, err = pg.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	in, err := db.InitInstance(ctx, "ctl-b", 7)
	if err != nil {
		t.Fatal(err)
	}
	if in.ControllerID != "ctl-a" || in.Epoch != 1 {
		t.Fatalf("instance overwritten: %+v", in)
	}
	if _, err := db.Pool.Exec(ctx, `INSERT INTO instance (singleton, controller_id, epoch, schema_version) VALUES (false, 'x', 1, 1)`); err == nil {
		t.Fatal("second instance row accepted")
	}
	// A database from a newer program is refused.
	if _, err := db.Pool.Exec(ctx, `INSERT INTO schema_migrations (version) VALUES (999)`); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.Open(ctx, url); err == nil {
		t.Fatal("newer schema accepted")
	}
}

func TestResourceGenerationsAndDelivery(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	if err := db.AddHost(ctx, pg.Host{Name: "h1", HostNumber: 1, Address: "192.0.2.1", Phase: "Registered"}, "sha256:aa"); err != nil {
		t.Fatal(err)
	}
	put := func(kind, name string, spec []byte) (int64, bool) {
		var gen int64
		var changed bool
		err := db.Tx(ctx, func(tx pgx.Tx) error {
			var err error
			gen, changed, err = pg.PutResource(ctx, tx, "h1", kind, name, spec, nil)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return gen, changed
	}
	s1 := canon(t, map[string]any{"state": "Present", "x": 1})
	s2 := canon(t, map[string]any{"state": "Present", "x": 2})
	if g, c := put("Tenant", "t1", s1); g != 1 || !c {
		t.Fatalf("first put: %d %v", g, c)
	}
	if g, c := put("Tenant", "t1", s1); g != 1 || c {
		t.Fatalf("same bytes must not bump generation: %d %v", g, c)
	}
	if g, c := put("Tenant", "t1", s2); g != 2 || !c {
		t.Fatalf("changed put: %d %v", g, c)
	}
	put("HostConfig", "h1", canon(t, map[string]any{"a": 1}))
	put("Template", "tpl", canon(t, map[string]any{"a": 1}))
	err := db.Tx(ctx, func(tx pgx.Tx) error {
		_, _, err := pg.PutResource(ctx, tx, "h1", "Tenant", "bad", []byte(`{"b":1, "a":2}`), nil)
		return err
	})
	if err == nil {
		t.Fatal("non-canonical bytes accepted")
	}

	und, err := db.Undelivered(ctx, "h1")
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, r := range und {
		order = append(order, r.Kind)
	}
	if len(order) != 3 || order[0] != "HostConfig" || order[1] != "Template" || order[2] != "Tenant" {
		t.Fatalf("delivery order: %v", order)
	}
	r, err := db.GetResource(ctx, "h1", "Tenant", "t1")
	if err != nil {
		t.Fatal(err)
	}
	if string(r.SpecBytes) != string(s2) || r.SpecDigest != resources.Digest(s2) {
		t.Fatal("stored bytes or digest differ from what was put")
	}
	for _, r := range und {
		if err := db.MarkDelivered(ctx, "h1", r.Kind, r.Name, r.Generation); err != nil {
			t.Fatal(err)
		}
	}
	// A stale ack does not move delivery backwards.
	if err := db.MarkDelivered(ctx, "h1", "Tenant", "t1", 1); err != nil {
		t.Fatal(err)
	}
	if und, _ := db.Undelivered(ctx, "h1"); len(und) != 0 {
		t.Fatalf("still undelivered: %d", len(und))
	}
	var hist int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM resource_history WHERE kind = 'Tenant' AND name = 't1'`).Scan(&hist); err != nil || hist != 2 {
		t.Fatalf("history rows: %d %v", hist, err)
	}

	// Purged names are not reused.
	if err := db.MarkPurged(ctx, "h1", "Tenant", "t1"); err != nil {
		t.Fatal(err)
	}
	err = db.Tx(ctx, func(tx pgx.Tx) error {
		_, _, err := pg.PutResource(ctx, tx, "h1", "Tenant", "t1", s1, nil)
		return err
	})
	if err == nil {
		t.Fatal("purged name reused")
	}
}

func TestReseedAndStatusBatch(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	if err := db.AddHost(ctx, pg.Host{Name: "h1", HostNumber: 1, Address: "192.0.2.1", Phase: "Ready"}, "sha256:aa"); err != nil {
		t.Fatal(err)
	}
	if err := db.AdoptStoreID(ctx, "h1", "store-a"); err != nil {
		t.Fatal(err)
	}
	spec := canon(t, map[string]any{"a": 1})
	if err := db.Tx(ctx, func(tx pgx.Tx) error {
		if _, _, err := pg.PutResource(ctx, tx, "h1", "Tenant", "t1", spec, nil); err != nil {
			return err
		}
		if err := pg.PutSecret(ctx, tx, pg.Secret{Host: "h1", Name: "proxy-t1", Version: 1, Type: "ProxyCredentials", Ciphertext: []byte{1}, Nonce: []byte{2}, KeyID: "k"}); err != nil {
			return err
		}
		for _, id := range []string{"01A", "01B", "01C"} {
			if err := pg.InsertAction(ctx, tx, pg.Action{ID: id, Host: "h1", Kind: "Pause", TargetKind: "HostConfig", TargetName: "h1",
				Body: json.RawMessage(`{}`), ExpiresAt: time.Now().Add(time.Hour)}, nil); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_ = db.MarkDelivered(ctx, "h1", "Tenant", "t1", 1)
	_ = db.MarkSecretDelivered(ctx, "h1", "proxy-t1", 1)
	_ = db.UpdateActionState(ctx, "h1", "01A", resources.ActionAccepted, "", nil)
	_ = db.UpdateActionState(ctx, "h1", "01B", resources.ActionSucceeded, "", json.RawMessage(`{"ok":true}`))

	item := pg.StatusItem{Kind: "Tenant", Name: "t1", Generation: 1, StatusSeq: 5, ObservedGeneration: 1, Phase: "Ready", Status: json.RawMessage(`{"phase":"Ready"}`)}
	failing := errors.New("injected")
	if err := db.ApplyStatusBatch(ctx, "h1", "store-a", 5, []pg.StatusItem{item}, func(pgx.Tx) error { return failing }); !errors.Is(err, failing) {
		t.Fatalf("hook error not returned: %v", err)
	}
	if _, err := db.GetStatus(ctx, "h1", "Tenant", "t1"); !errors.Is(err, pg.ErrNotFound) {
		t.Fatal("aborted batch left a status row")
	}
	if a, _ := db.GetAgent(ctx, "h1"); a.StatusSeq != 0 {
		t.Fatal("aborted batch moved the cursor")
	}
	if err := db.ApplyStatusBatch(ctx, "h1", "store-a", 5, []pg.StatusItem{item}, nil); err != nil {
		t.Fatal(err)
	}
	// An older item does not overwrite a newer one.
	old := item
	old.StatusSeq, old.Phase = 3, "Provisioning"
	if err := db.ApplyStatusBatch(ctx, "h1", "store-a", 3, []pg.StatusItem{old}, nil); err != nil {
		t.Fatal(err)
	}
	if s, _ := db.GetStatus(ctx, "h1", "Tenant", "t1"); s.Phase != "Ready" {
		t.Fatalf("older status overwrote newer: %s", s.Phase)
	}
	if err := db.ApplyStatusBatch(ctx, "h1", "store-other", 9, nil, nil); err == nil {
		t.Fatal("batch from another store accepted")
	}

	lost, err := db.ResetForReseed(ctx, "h1", "store-b")
	if err != nil {
		t.Fatal(err)
	}
	if lost != 1 {
		t.Fatalf("lost actions: %d", lost)
	}
	a, _, _ := db.GetAction(ctx, "01A")
	if a.State != resources.ActionLost {
		t.Fatalf("accepted action after reseed: %s", a.State)
	}
	if a, _, _ := db.GetAction(ctx, "01B"); a.State != resources.ActionSucceeded {
		t.Fatal("finished action changed by reseed")
	}
	if p, _ := db.PendingActions(ctx, "h1"); len(p) != 1 || p[0].ID != "01C" {
		t.Fatalf("pending after reseed: %+v", p)
	}
	ag, _ := db.GetAgent(ctx, "h1")
	if ag.StoreID != "store-b" || ag.StatusSeq != 0 || ag.EventSeq != 0 {
		t.Fatalf("cursors after reseed: %+v", ag)
	}
	if und, _ := db.Undelivered(ctx, "h1"); len(und) != 1 {
		t.Fatal("resource not marked for redelivery")
	}
	if s, _ := db.UndeliveredSecrets(ctx, "h1"); len(s) != 1 {
		t.Fatal("secret not marked for redelivery")
	}
	// The new store numbers its statuses from 0 again: its first status
	// replaces the one the old store left (03 §3.5), and within the new
	// store an older one still does not overwrite a newer one.
	fresh := item
	fresh.StatusSeq, fresh.Phase, fresh.Status = 1, "Pending", json.RawMessage(`{"phase":"Pending"}`)
	if err := db.ApplyStatusBatch(ctx, "h1", "store-b", 1, []pg.StatusItem{fresh}, nil); err != nil {
		t.Fatal(err)
	}
	if s, _ := db.GetStatus(ctx, "h1", "Tenant", "t1"); s.Phase != "Pending" || s.StatusSeq != 1 {
		t.Fatalf("status after the store changed: %+v", s)
	}
	stale := fresh
	stale.StatusSeq, stale.Phase = 0, "Provisioning"
	if err := db.ApplyStatusBatch(ctx, "h1", "store-b", 1, []pg.StatusItem{stale}, nil); err != nil {
		t.Fatal(err)
	}
	if s, _ := db.GetStatus(ctx, "h1", "Tenant", "t1"); s.Phase != "Pending" {
		t.Fatalf("older status of the new store overwrote newer: %s", s.Phase)
	}
}

func TestEventsImportIdempotent(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	if err := db.AddHost(ctx, pg.Host{Name: "h1", HostNumber: 1, Address: "192.0.2.1", Phase: "Ready"}, "sha256:aa"); err != nil {
		t.Fatal(err)
	}
	_ = db.AdoptStoreID(ctx, "h1", "s")
	seq := func(n int64) *int64 { return &n }
	evs := []pg.Event{
		{AgentSeq: seq(1), Time: time.Now(), Level: "info", Code: "AGENT_STARTED"},
		{AgentSeq: seq(2), Time: time.Now(), Level: "warning", Code: "STEP_FAILED", ResourceKind: "Tenant", ResourceName: "t1"},
	}
	for range 2 {
		if err := db.ImportAgentEvents(ctx, "h1", "s", evs, 2); err != nil {
			t.Fatal(err)
		}
	}
	got, err := db.ListEvents(ctx, 0, 100, "", "h1", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("events after double import: %d", len(got))
	}
	if ag, _ := db.GetAgent(ctx, "h1"); ag.EventSeq != 2 {
		t.Fatalf("event cursor: %d", ag.EventSeq)
	}
	if got, _ := db.ListEvents(ctx, 0, 100, "warning", "", "t1"); len(got) != 1 {
		t.Fatal("filter")
	}
}

// PutResource and ImportResource record the schema revision a spec needs
// (03 §3.2a); an access point name, put or imported, is never issued again.
func TestSchemaRevisionAndAccessPointNames(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	if err := db.AddHost(ctx, pg.Host{Name: "h1", HostNumber: 1, Address: "192.0.2.1", Phase: "Ready"}, "sha256:aa"); err != nil {
		t.Fatal(err)
	}
	minRev := func(kind, name string) int {
		t.Helper()
		var n int
		if err := db.Pool.QueryRow(ctx, `SELECT min_schema_revision FROM resources WHERE host = 'h1' AND kind = $1 AND name = $2`, kind, name).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	next := func() int {
		t.Helper()
		var n int
		if err := db.Pool.QueryRow(ctx, `SELECT ap_next_seq FROM hosts WHERE name = 'h1'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	ap := canon(t, map[string]any{"state": "Present"})
	access := canon(t, map[string]any{"state": "Present", "role": "Access"})
	work := canon(t, map[string]any{"state": "Present", "role": "Work"})
	if err := db.Tx(ctx, func(tx pgx.Tx) error {
		for _, r := range []struct {
			kind, name string
			spec       []byte
		}{{"AccessPoint", "ap-1", ap}, {"Template", "ap-2026.12.1", access}, {"Template", "work-2026.12.1", work}} {
			if _, _, err := pg.PutResource(ctx, tx, "h1", r.kind, r.name, r.spec, nil); err != nil {
				return err
			}
		}
		if err := pg.ImportResource(ctx, tx, "h1", "AccessPoint", "ap-5", 3, ap, resources.Digest(ap)); err != nil {
			return err
		}
		for _, n := range []string{"ap-5", "ap-3", "ap-x", "tenant"} {
			if err := pg.ReserveAccessPointName(ctx, tx, "h1", n); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if minRev("AccessPoint", "ap-1") != 2 || minRev("Template", "ap-2026.12.1") != 2 || minRev("Template", "work-2026.12.1") != 1 || minRev("AccessPoint", "ap-5") != 2 {
		t.Fatal("min_schema_revision")
	}
	if n := next(); n != 6 {
		t.Fatalf("ap_next_seq %d", n)
	}
}

// PruneEvents deletes events older than the cut-off in batches (05 §2.5);
// RecentEvents lists one level since a time, newest first by event time.
func TestPruneAndRecentEvents(t *testing.T) {
	db := open(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	add := func(at time.Time, level, code string) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, `INSERT INTO events (time, level, code, message) VALUES ($1, $2, $3, '')`, at, level, code); err != nil {
			t.Fatal(err)
		}
	}
	for range 25 {
		add(now.Add(-181*24*time.Hour), resources.LevelInfo, "OLD")
	}
	add(now.Add(-179*24*time.Hour), resources.LevelCritical, "KEPT")
	add(now.Add(-time.Hour), resources.LevelCritical, "RECENT")
	cut := now.Add(-180 * 24 * time.Hour)
	var total int64
	for {
		n, err := db.PruneEvents(ctx, cut, 10)
		if err != nil {
			t.Fatal(err)
		}
		if n > 10 {
			t.Fatalf("batch of 10 deleted %d", n)
		}
		total += n
		if n == 0 {
			break
		}
	}
	if total != 25 {
		t.Fatalf("pruned %d, want 25", total)
	}
	var left int
	if err := db.Pool.QueryRow(ctx, `SELECT count(*) FROM events`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 2 {
		t.Fatalf("%d events left, want 2", left)
	}
	evs, err := db.RecentEvents(ctx, resources.LevelCritical, now.Add(-24*time.Hour), 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 || evs[0].Code != "RECENT" {
		t.Fatalf("recent: %+v", evs)
	}
}

// Migrations 11 and 20 ship nodejs and meridian (03 §4.10): byte for byte
// the scripts that ran clean in the lab (07 §2.25, §2.42), the same revision
// in both tables, and each passes the checks an item gets when stored.
func TestMigration11Items(t *testing.T) {
	ctx := context.Background()
	db := open(t)
	want := map[string]struct {
		file, verify string
		timeout      int
		rev          int64
	}{
		"nodejs":   {"nodejs.sh", "node --version && npm --version", 600, 1},
		"meridian": {"meridian-v21.sh", "command -v meridian && command -v claude && systemctl is-active --quiet meridian.service", 900, 3},
	}
	requires := map[string]string{"nodejs": "", "meridian": "nodejs"} // migration 18
	rows, err := db.Pool.Query(ctx, `SELECT s.name, s.requires, s.revision, s.description, s.script, s.verify, s.timeout_seconds, r.last_revision
		FROM software_items s JOIN software_revisions r ON r.name = s.name ORDER BY s.name`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var name, desc, script, verify string
		var needs []string
		var rev, last int64
		var timeout int
		if err := rows.Scan(&name, &needs, &rev, &desc, &script, &verify, &timeout, &last); err != nil {
			t.Fatal(err)
		}
		n++
		w, ok := want[name]
		if !ok {
			t.Fatalf("unexpected item %s", name)
		}
		if needs == nil || strings.Join(needs, ",") != requires[name] {
			t.Errorf("%s requires %v", name, needs)
		}
		path := "../../../docs/reference/install-lab/items/" + w.file
		if name == "meridian" {
			path = "../../resources/" + w.file
		}
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if script != string(b) {
			t.Errorf("%s: script differs from %s", name, w.file)
		}
		if rev != w.rev || last != w.rev || verify != w.verify || timeout != w.timeout {
			t.Errorf("%s: revision %d/%d verify %q timeout %d", name, rev, last, verify, timeout)
		}
		if _, err := software.Validate(name, software.Input{Description: desc, Script: script, Verify: verify, TimeoutSeconds: &timeout}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := rows.Err(); err != nil || n != 2 {
		t.Fatalf("%v: %d items", err, n)
	}
	var sw string
	if _, err := db.Pool.Exec(ctx, `INSERT INTO tenants (id, phase) VALUES ('aB3xQ9', 'Unschedulable')`); err != nil {
		t.Fatal(err)
	}
	if err := db.Pool.QueryRow(ctx, `SELECT software::text FROM tenants WHERE id = 'aB3xQ9'`).Scan(&sw); err != nil || sw != "[]" {
		t.Fatalf("default software %q %v", sw, err)
	}
	// Both together fit one tenant's list.
	nodejs, meridian := want["nodejs"], want["meridian"]
	if nodejs.timeout+meridian.timeout > resources.SoftwareTimeoutsMaxSeconds {
		t.Fatal("timeouts too long together")
	}
}

// Migration 18 on a database that has run for a while: meridian comes to
// require nodejs only where both are still there; the operator's own items
// and everything else about the two stay as they are.
func TestMigration18Requires(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct{ before, want string }{
		"both, changed":    {`UPDATE software_items SET revision = 4, script = 'echo mine' WHERE name = 'meridian'`, `meridian 4 ["nodejs"], nodejs 1 [], own 1 []`},
		"without nodejs":   {`DELETE FROM software_items WHERE name = 'nodejs'`, `meridian 1 [], own 1 []`},
		"without meridian": {`DELETE FROM software_items WHERE name = 'meridian'`, `nodejs 1 [], own 1 []`},
	} {
		t.Run(name, func(t *testing.T) {
			url := pgtest.URL(t)
			db, err := pg.OpenAt(ctx, url, 20)
			if err != nil {
				t.Fatal(err)
			}
			for _, q := range []string{
				`ALTER TABLE software_items DROP COLUMN requires, DROP COLUMN position`,
				`DELETE FROM schema_migrations WHERE version >= 18`,
				`INSERT INTO software_items (name, revision, script, verify, timeout_seconds) VALUES ('own', 1, 'npm --version', 'true', 60)`,
				`UPDATE software_items SET revision = 1`,
				c.before,
				`UPDATE software_items SET updated_at = '2026-01-02T03:04:05Z'`,
			} {
				if _, err := db.Pool.Exec(ctx, q); err != nil {
					t.Fatalf("%s: %v", q, err)
				}
			}
			db.Close()
			if db, err = pg.OpenAt(ctx, url, 20); err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			var got string
			var touched int
			if err := db.Pool.QueryRow(ctx, `SELECT string_agg(name || ' ' || revision || ' ' || requires::text, ', ' ORDER BY name),
				count(*) FILTER (WHERE updated_at <> '2026-01-02T03:04:05Z') FROM software_items`).Scan(&got, &touched); err != nil {
				t.Fatal(err)
			}
			if got != c.want || touched != 0 {
				t.Fatalf("got %s, %d touched, want %s", got, touched, c.want)
			}
		})
	}
}

// Migration 19 puts every item behind the ones it requires, then by name,
// and leaves the rest of it alone; a tenant that waits loses the list it
// had chosen (08 rule 5.24).
func TestMigration19Order(t *testing.T) {
	ctx := context.Background()
	url := pgtest.URL(t)
	db, err := pg.OpenAt(ctx, url, 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`ALTER TABLE software_items DROP COLUMN position`,
		`DELETE FROM schema_migrations WHERE version >= 19`,
		`INSERT INTO software_items (name, revision, script, verify, timeout_seconds, requires) VALUES
			('a-last', 1, 'x', 'true', 60, '["meridian", "own"]'), ('own', 1, 'x', 'true', 60, '[]')`,
		`UPDATE software_items SET revision = 1`,
		`UPDATE software_items SET updated_at = '2026-01-02T03:04:05Z'`,
		`INSERT INTO tenants (id, phase, software) VALUES ('aB3xQ9', 'Unschedulable', '["nodejs"]'), ('aB3xQ8', 'Ready', '["nodejs"]')`,
	} {
		if _, err := db.Pool.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	db.Close()
	if db, err = pg.OpenAt(ctx, url, 20); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var got, lists string
	var touched int
	if err := db.Pool.QueryRow(ctx, `SELECT string_agg(name || ' ' || position, ', ' ORDER BY position),
		count(*) FILTER (WHERE updated_at <> '2026-01-02T03:04:05Z' OR revision <> 1) FROM software_items`).Scan(&got, &touched); err != nil {
		t.Fatal(err)
	}
	if got != "nodejs 1, own 2, meridian 3, a-last 4" || touched != 0 {
		t.Fatalf("got %s, %d touched", got, touched)
	}
	if err := db.Pool.QueryRow(ctx, `SELECT string_agg(id || ' ' || software::text, ', ' ORDER BY id DESC) FROM tenants`).Scan(&lists); err != nil {
		t.Fatal(err)
	}
	if lists != `aB3xQ9 [], aB3xQ8 ["nodejs"]` {
		t.Fatalf("lists %s", lists)
	}
}

// Migration 20 replaces meridian only where it is still the one migration
// 11 put there; the operator's own description stays.
func TestMigration20MeridianService(t *testing.T) {
	ctx := context.Background()
	old, err := os.ReadFile("../../../docs/reference/install-lab/items/meridian.sh")
	if err != nil {
		t.Fatal(err)
	}
	const oldVerify = "command -v meridian && command -v claude"
	for name, c := range map[string]struct {
		change             string
		rev, last          int
		replaced, ownWords bool
	}{
		"as shipped":      {`SELECT 1`, 6, 6, true, false},
		"own description": {`UPDATE software_items SET description = 'mine' WHERE name = 'meridian'`, 6, 6, true, true},
		"script changed":  {`UPDATE software_items SET script = script || 'true' WHERE name = 'meridian'`, 3, 5, false, false},
		"verify changed":  {`UPDATE software_items SET verify = 'true' WHERE name = 'meridian'`, 3, 5, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			url := pgtest.URL(t)
			db, err := pg.OpenAt(ctx, url, 20)
			if err != nil {
				t.Fatal(err)
			}
			for _, q := range []struct {
				sql  string
				args []any
			}{
				{`DELETE FROM schema_migrations WHERE version >= 20`, nil},
				{`UPDATE software_items SET revision = 3, script = $1, verify = $2 WHERE name = 'meridian'`, []any{string(old), oldVerify}},
				{`UPDATE software_revisions SET last_revision = 5 WHERE name = 'meridian'`, nil}, // deleted and made again since
				{c.change, nil},
			} {
				if _, err := db.Pool.Exec(ctx, q.sql, q.args...); err != nil {
					t.Fatalf("%s: %v", q.sql, err)
				}
			}
			db.Close()
			if db, err = pg.OpenAt(ctx, url, 20); err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			var rev, last int
			var asks, own bool
			if err := db.Pool.QueryRow(ctx, `SELECT s.revision, r.last_revision, s.script LIKE '%@SERVICE_PORT@%', s.description = 'mine'
				FROM software_items s JOIN software_revisions r USING (name) WHERE name = 'meridian'`).Scan(&rev, &last, &asks, &own); err != nil {
				t.Fatal(err)
			}
			if rev != c.rev || last != c.last || asks != c.replaced || own != c.ownWords {
				t.Fatalf("revision %d/%d, asks for a port %v, own description %v", rev, last, asks, own)
			}
		})
	}
}

func TestMigration21Meridian(t *testing.T) {
	ctx := context.Background()
	url := pgtest.URL(t)
	db, err := pg.OpenAt(ctx, url, 20)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Pool.Exec(ctx, `
 INSERT INTO hosts(name,host_number,address,phase) VALUES('metal-a',1,'203.0.113.1','Ready');
 INSERT INTO tenants(id,host,phase,ever_ready,delivered_at,service_ports) VALUES ('aB3xQ9','metal-a','Ready',true,now(),
 '[{"port":23456,"protocol":"http"},{"port":23457,"protocol":"http","meridian":true},{"port":8080,"protocol":"http"}]');
 INSERT INTO resources(host,kind,name,generation,spec,spec_bytes,spec_digest)
 VALUES ('metal-a','Tenant','aB3xQ9',1,'{"work":{"incarnation":2,"software":[{"name":"meridian","script":"set -eu\nport=23456\nEnvironment=MERIDIAN_HOST=0.0.0.0\n"}]}}','','');
 INSERT INTO audit_log(method,path,target_kind,target_name,request_summary,result_status)
 VALUES('PUT','/api/v1/tenants/aB3xQ9/services','Tenant','aB3xQ9','{"ports":[{"port":24001,"meridian":true}]}',200);
 UPDATE software_items SET script='echo customized' WHERE name='meridian';`)
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	db, err = pg.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var ok bool
	err = db.Pool.QueryRow(ctx, `SELECT meridian_ready_inc IS NULL AND NOT EXISTS(SELECT 1 FROM meridian_ports)
 AND service_ports='[{"port":23456,"protocol":"http"},{"port":23457,"protocol":"http","meridian":true},{"port":8080,"protocol":"http"}]'::jsonb
 AND NOT EXISTS(SELECT 1 FROM secrets WHERE type='MeridianKey')
 AND (SELECT NOT (spec->'work' ? 'meridian') FROM resources WHERE kind='Tenant' AND name='aB3xQ9')
 AND (SELECT script='echo customized' FROM software_items WHERE name='meridian')
 FROM tenants WHERE id='aB3xQ9'`).Scan(&ok)
	if err != nil || !ok {
		t.Fatal("upgrade changed a delivered VM or a custom installer", err)
	}
}
