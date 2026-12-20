package api_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"claudam/internal/control/api"
	"claudam/internal/control/backup"
	"claudam/internal/control/ctltest"
	"claudam/internal/resources"
)

func TestBackupRoute(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	s := api.New(&api.Server{DB: e.DB, Keys: e.Keys})
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	c := &client{t: t, srv: srv, tok: e.Keys.Token}
	if code, _ := c.do("POST", "/api/v1/system/backup", "", nil); code != 503 {
		t.Fatalf("unconfigured: %d", code)
	}
	fail := true
	s.Backups = &backup.Backups{DB: e.DB, Keys: e.Keys, Dir: t.TempDir(), Keep: 2,
		Dump: func(ctx context.Context, w io.Writer) error {
			if fail {
				return errors.New("pg_dump: boom")
			}
			_, err := w.Write([]byte("SELECT 1;\n"))
			return err
		}}
	if code, out := c.do("POST", "/api/v1/system/backup", "", nil); code != 500 || !strings.Contains(out["error"].(map[string]any)["message"].(string), "boom") {
		t.Fatalf("failing dump: %d %v", code, out)
	}
	fail = false
	// Backups are allowed while the control plane is read-only.
	reason := "restored from backup"
	if err := e.DB.SetReadOnly(e.Ctx, &reason); err != nil {
		t.Fatal(err)
	}
	code, out := c.do("POST", "/api/v1/system/backup", "", nil)
	if code != 200 || out["sha256"] == "" {
		t.Fatalf("backup %d %v", code, out)
	}
	if _, err := os.Stat(out["path"].(string)); err != nil {
		t.Fatal(err)
	}
	if code, out := c.do("GET", "/api/v1/status", "", nil); code != 200 || out["backup"].(map[string]any)["lastResult"] != "ok" {
		t.Fatalf("status %d %v", code, out)
	}
}

func TestAgentReleaseRoute(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	e.AddHost("metal-a", 1, ctltest.Capacity{Cores: 10, MemMiB: 10000, DiskGiB: 100})
	s := api.New(&api.Server{DB: e.DB, Keys: e.Keys})
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	c := &client{t: t, srv: srv, tok: e.Keys.Token}
	path := "/api/v1/hosts/metal-a/agent-release"
	if code, out := c.do("PUT", path, `{"version":"9.9.9"}`, nil); code != 404 {
		t.Fatalf("unknown version: %d %v", code, out)
	}
	if code, _ := c.do("PUT", "/api/v1/hosts/nope/agent-release", `{"version":"1.1.0"}`, nil); code != 404 {
		t.Fatalf("unknown host: %d", code)
	}
	if _, err := e.DB.Pool.Exec(e.Ctx, `INSERT INTO artifacts (version, sha256, size_bytes, signature, path) VALUES ('1.1.0', 'aa11', 9, 'sig', '/x')`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.DB.Pool.Exec(e.Ctx, `INSERT INTO failed_releases (host, sha256, version, reason) VALUES ('metal-a', 'aa11', '1.1.0', 'RolledBack')`); err != nil {
		t.Fatal(err)
	}
	if code, out := c.do("PUT", path, `{"version":"1.1.0"}`, nil); code != 409 || !strings.Contains(out["error"].(map[string]any)["message"].(string), "RolledBack") {
		t.Fatalf("known bad: %d %v", code, out)
	}
	// force skips the list; here no syncer runs, so it stops there.
	if code, out := c.do("PUT", path, `{"version":"1.1.0","force":true}`, nil); code != 503 {
		t.Fatalf("force: %d %v", code, out)
	}
}

// GET /api/v1/artifacts lists the versions newest first without signature
// or path, the failed releases (all, or one host's), and the version an
// install picks (03 §4.9).
func TestArtifactsRoute(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	s := api.New(&api.Server{DB: e.DB, Keys: e.Keys})
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	c := &client{t: t, srv: srv, tok: e.Keys.Token}
	code, out := c.do("GET", "/api/v1/artifacts", "", nil)
	if code != 200 || out["installVersion"] != nil || len(out["items"].([]any)) != 0 || len(out["failed"].([]any)) != 0 {
		t.Fatalf("empty: %d %v", code, out)
	}
	for _, q := range []string{
		`INSERT INTO artifacts (version, sha256, size_bytes, signature, path, added_at) VALUES ('1.0.0', 'aa10', 9, 'sig-secret-ish', '/lib/1.0.0', '2026-12-01T00:00:00Z')`,
		`INSERT INTO artifacts (version, sha256, size_bytes, signature, path, schema_revision, min_controller_version, added_at) VALUES ('1.1.0', 'aa11', 10, 'sig', '/lib/1.1.0', 3, '1.0.0', '2026-12-02T00:00:00Z')`,
		`INSERT INTO failed_releases (host, sha256, version, reason, at) VALUES ('metal-a', 'aa11', '1.1.0', 'RolledBack', '2026-12-03T00:00:00Z')`,
		`INSERT INTO failed_releases (host, sha256, version, reason, at) VALUES ('metal-b', 'aa10', '1.0.0', 'HealthCheckFailed', '2026-12-04T00:00:00Z')`,
	} {
		if _, err := e.DB.Pool.Exec(e.Ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	code, out = c.do("GET", "/api/v1/artifacts", "", nil)
	if code != 200 || out["installVersion"] != "1.1.0" {
		t.Fatalf("list: %d %v", code, out)
	}
	items := out["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("items %v", items)
	}
	newest, oldest := items[0].(map[string]any), items[1].(map[string]any)
	if newest["version"] != "1.1.0" || newest["schemaRevision"] != float64(3) || newest["minControllerVersion"] != "1.0.0" ||
		newest["sizeBytes"] != float64(10) || newest["addedAt"] != "2026-12-02T00:00:00Z" {
		t.Fatalf("newest %v", newest)
	}
	if oldest["version"] != "1.0.0" || oldest["schemaRevision"] != nil || oldest["minControllerVersion"] != nil {
		t.Fatalf("oldest %v", oldest)
	}
	for _, it := range items {
		for _, k := range []string{"signature", "path"} {
			if _, ok := it.(map[string]any)[k]; ok {
				t.Fatalf("%s given: %v", k, it)
			}
		}
	}
	if f := out["failed"].([]any); len(f) != 2 || f[0].(map[string]any)["host"] != "metal-b" {
		t.Fatalf("failed %v", f)
	}
	code, out = c.do("GET", "/api/v1/artifacts?host=metal-a", "", nil)
	f := out["failed"].([]any)
	if code != 200 || len(f) != 1 || f[0].(map[string]any)["version"] != "1.1.0" || f[0].(map[string]any)["reason"] != "RolledBack" ||
		f[0].(map[string]any)["sha256"] != "aa11" || f[0].(map[string]any)["at"] != "2026-12-03T00:00:00Z" {
		t.Fatalf("host metal-a: %d %v", code, out)
	}
}

// The upload configuration is write-only for its secret, audited without
// it, refused while read-only, and shown in status (03 §4.2, 08 §2.16).
func TestBackupRemoteRoutes(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	s := api.New(&api.Server{DB: e.DB, Keys: e.Keys})
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	c := &client{t: t, srv: srv, tok: e.Keys.Token}
	const secret = "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"
	path := "/api/v1/system/backup-remote"
	if code, out := c.do("GET", path, "", nil); code != 200 || out != nil {
		t.Fatalf("unconfigured GET %d %v", code, out)
	}
	body := `{"endpoint":"https://s3.example.com","bucket":"claudam-backups","accessKeyId":"AKIAIOSFODNN7EXAMPLE","secretAccessKey":"` + secret + `"}`
	code, out := c.do("PUT", path, body, nil)
	if code != 200 || out["secretSet"] != true || out["region"] != "us-east-1" || out["prefix"] != "claudam/" {
		t.Fatalf("PUT %d %v", code, out)
	}
	if code, out := c.do("PUT", path, `{"endpoint":"https://s3.example.com","bucket":"claudam-backups","accessKeyId":"x","extra":1}`, nil); code != 400 {
		t.Fatalf("unknown field %d %v", code, out)
	}
	code, out = c.do("GET", path, "", nil)
	if code != 200 || out["bucket"] != "claudam-backups" || out["secretSet"] != true {
		t.Fatalf("GET %d %v", code, out)
	}
	code, st := c.do("GET", "/api/v1/status", "", nil)
	rem := st["backup"].(map[string]any)["remote"].(map[string]any)
	if code != 200 || rem["configured"] != true || rem["lastResult"] != nil {
		t.Fatalf("status %d %v", code, st["backup"])
	}
	// The connection test needs the backups (here: none) and is audited
	// without the secret too.
	if code, _ := c.do("POST", path+"/test", body, nil); code != 503 {
		t.Fatalf("test without backups %d", code)
	}
	if auditHolds(t, e, secret) {
		t.Fatal("secret in the audit log")
	}
	var n int
	_ = e.DB.Pool.QueryRow(e.Ctx, `SELECT count(*) FROM audit_log WHERE path = $1`, path+"/test").Scan(&n)
	if n != 1 {
		t.Fatalf("test audited %d", n)
	}
	_ = e.DB.Pool.QueryRow(e.Ctx, `SELECT count(*) FROM audit_log WHERE path = $1`, path).Scan(&n)
	if n != 2 {
		t.Fatalf("audited %d", n)
	}
	// Read-only: no changes.
	reason := "restored from backup"
	if err := e.DB.SetReadOnly(e.Ctx, &reason); err != nil {
		t.Fatal(err)
	}
	if code, _ := c.do("PUT", path, body, nil); code != 503 {
		t.Fatalf("read-only PUT %d", code)
	}
	if code, _ := c.do("DELETE", path+"?confirm=backup-remote", "", nil); code != 503 {
		t.Fatalf("read-only DELETE %d", code)
	}
	if code, out := c.do("POST", path+"/test", body, nil); code != 503 || !strings.Contains(fmt.Sprint(out), "ReadOnly") {
		t.Fatalf("read-only test %d %v", code, out)
	}
	if err := e.DB.SetReadOnly(e.Ctx, nil); err != nil {
		t.Fatal(err)
	}
	if code, _ := c.do("DELETE", path, "", nil); code != 400 {
		t.Fatalf("DELETE without confirm %d", code)
	}
	if code, _ := c.do("DELETE", path+"?confirm=backup-remote", "", nil); code != 200 {
		t.Fatalf("DELETE %d", code)
	}
	if code, _ := c.do("DELETE", path+"?confirm=backup-remote", "", nil); code != 404 {
		t.Fatalf("second DELETE %d", code)
	}
	if code, out := c.do("GET", path, "", nil); code != 200 || out != nil {
		t.Fatalf("GET after delete %d %v", code, out)
	}
}

// criticalSince lists the newest critical events of the last 24 hours by
// event time (03 §4.2). It used to read the 200 oldest critical events by
// id and filter those, so it stayed empty for good once more than 200 had
// piled up; and ids do not follow event time for agent events imported
// after a disconnection.
func TestStatusCriticalSince(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	s := api.New(&api.Server{DB: e.DB, Keys: e.Keys, Now: func() time.Time { return now }})
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	c := &client{t: t, srv: srv, tok: e.Keys.Token}
	add := func(at time.Time, level, code string) {
		t.Helper()
		if _, err := e.DB.Pool.Exec(e.Ctx, `INSERT INTO events (time, level, code, message) VALUES ($1, $2, $3, '')`, at, level, code); err != nil {
			t.Fatal(err)
		}
	}
	for range 250 {
		add(now.Add(-25*time.Hour), resources.LevelCritical, "OLD")
	}
	add(now.Add(-2*time.Hour), resources.LevelCritical, "NEW_EARLIER")
	add(now.Add(-time.Hour), resources.LevelCritical, "NEW_LATER")
	// Imported last, so its id is the largest, but it happened first.
	add(now.Add(-3*time.Hour), resources.LevelCritical, "IMPORTED_LATE")
	add(now.Add(-time.Minute), resources.LevelWarning, "NOT_CRITICAL")
	codes := func() []string {
		t.Helper()
		code, out := c.do("GET", "/api/v1/status", "", nil)
		if code != 200 {
			t.Fatalf("status %d %v", code, out)
		}
		var got []string
		for _, ev := range out["events"].(map[string]any)["criticalSince"].([]any) {
			got = append(got, ev.(map[string]any)["code"].(string))
		}
		return got
	}
	if got := strings.Join(codes(), ","); got != "NEW_LATER,NEW_EARLIER,IMPORTED_LATE" {
		t.Fatalf("criticalSince: %s", got)
	}
	// At most 20, the newest.
	for i := range 30 {
		add(now.Add(-time.Duration(30+i)*time.Second), resources.LevelCritical, fmt.Sprintf("BURST_%02d", i))
	}
	got := codes()
	if len(got) != 20 || got[0] != "BURST_00" || got[19] != "BURST_19" {
		t.Fatalf("criticalSince after a burst: %v", got)
	}
}

// connection follows the last contact (01 §5.1), in the overview and in
// the host detail; an Offline host is not schedulable.
func TestHostConnection(t *testing.T) {
	e := ctltest.New(t, 3, 4)
	e.AddHost("metal-a", 1, ctltest.Capacity{Cores: 10, MemMiB: 10000, DiskGiB: 100})
	s := api.New(&api.Server{DB: e.DB, Keys: e.Keys, Sched: e.Sched, Now: e.Now})
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	c := &client{t: t, srv: srv, tok: e.Keys.Token}
	check := func(want string, schedulable bool) {
		t.Helper()
		_, st := c.do("GET", "/api/v1/status", "", nil)
		h := st["hosts"].([]any)[0].(map[string]any)
		if h["connection"] != want || h["schedulable"] != schedulable {
			t.Fatalf("status: connection %v schedulable %v, want %s %v", h["connection"], h["schedulable"], want, schedulable)
		}
		_, d := c.do("GET", "/api/v1/hosts/metal-a", "", nil)
		if d["connection"] != want {
			t.Fatalf("host detail: connection %v, want %s", d["connection"], want)
		}
	}
	check(resources.ConnOnline, true)
	e.Advance(5 * time.Minute)
	check(resources.ConnStale, true)
	e.Advance(6 * time.Minute)
	check(resources.ConnOffline, false)
	if _, err := e.DB.Pool.Exec(e.Ctx, `UPDATE agents SET last_contact_at = NULL WHERE host = 'metal-a'`); err != nil {
		t.Fatal(err)
	}
	check(resources.ConnOffline, false)
}
