package backup_test

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/jackc/pgx/v5"

	"claudam/internal/control/backup"
	"claudam/internal/control/keys"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
	"claudam/internal/store/pg/pgtest"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Stop()
	os.Exit(code)
}

type env struct {
	t        *testing.T
	url      string
	db       *pg.DB
	keys     *keys.Dir
	recovery age.Identity
	b        *backup.Backups
	now      time.Time
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	e := &env{t: t, url: pgtest.URL(t), now: time.Date(2026, 12, 8, 3, 4, 5, 0, time.UTC)}
	var err error
	if e.db, err = pg.Open(ctx, e.url); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.db.Close)
	k, gen, err := keys.Ensure(filepath.Join(t.TempDir(), "keys"), e.now)
	if err != nil {
		t.Fatal(err)
	}
	e.keys = k
	if e.recovery, err = age.ParseX25519Identity(gen.Recovery); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.InitInstance(ctx, k.Instance.ControllerID, k.Instance.Epoch); err != nil {
		t.Fatal(err)
	}
	e.b = &backup.Backups{DB: e.db, Keys: k, Dir: filepath.Join(t.TempDir(), "backups"), Dump: pgtest.Dump(e.url),
		Interval: time.Hour, Keep: 3, Now: func() time.Time { return e.now }}
	return e
}

// open decrypts a backup with the recovery key and returns its files.
func (e *env) open(path string) map[string][]byte {
	e.t.Helper()
	f, err := os.Open(path)
	if err != nil {
		e.t.Fatal(err)
	}
	defer f.Close()
	r, err := age.Decrypt(f, e.recovery)
	if err != nil {
		e.t.Fatal(err)
	}
	out := map[string][]byte{}
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			e.t.Fatal(err)
		}
		b, _ := io.ReadAll(tr)
		out[h.Name] = b
	}
}

func (e *env) events(code string) int {
	e.t.Helper()
	evs, err := e.db.ListEvents(context.Background(), 0, 0, "", "", "")
	if err != nil {
		e.t.Fatal(err)
	}
	n := 0
	for _, ev := range evs {
		if ev.Code == code {
			n++
		}
	}
	return n
}

// A backup holds the dump and the whole key directory, is readable only
// with the recovery key, and its restore starts read-only (09 §8).
func TestBackupRoundTrip(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if err := e.db.AddEvent(ctx, nil, resources.LevelInfo, resources.EvCPHostOnline, "", "", "marker-before-backup", nil); err != nil {
		t.Fatal(err)
	}
	// A web admin session is not in the backup (05 §2.5).
	now := time.Now()
	if err := e.db.Tx(ctx, func(tx pgx.Tx) error {
		return pg.CreateSession(ctx, tx, pg.Session{ID: "session-in-db", TokenSHA256: []byte("sum-of-session-token"), AdminTokenFP: []byte("fp"),
			Scope: "operate", Actor: "admin", CreatedAt: now, ExpiresAt: now.Add(time.Hour)})
	}); err != nil {
		t.Fatal(err)
	}
	res, err := e.b.Once(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`/claudam-backup-20261208T030405Z-e1\.tar\.age$`).MatchString(res.Path) {
		t.Fatalf("path %s", res.Path)
	}
	st, err := os.Stat(res.Path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 || st.Size() != res.Size {
		t.Fatalf("mode %v size %d/%d", st.Mode(), st.Size(), res.Size)
	}
	raw, _ := os.ReadFile(res.Path)
	if sum := sha256.Sum256(raw); hex.EncodeToString(sum[:]) != res.SHA256 {
		t.Fatal("checksum")
	}
	if bytes.Contains(raw, []byte("marker-before-backup")) {
		t.Fatal("backup not encrypted")
	}
	ents, _ := os.ReadDir(e.b.Dir)
	if len(ents) != 1 {
		t.Fatalf("files %v", ents)
	}

	files := e.open(res.Path)
	var man backup.Manifest
	if err := json.Unmarshal(files["manifest.json"], &man); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(files["db.sql"])
	if man.Epoch != 1 || man.ControllerID != e.keys.Instance.ControllerID || man.DBSHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("manifest %+v", man)
	}
	for _, f := range keys.All {
		want, err := os.ReadFile(filepath.Join(e.keys.Path, f))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(files["keys/"+f], want) {
			t.Fatalf("keys/%s differs", f)
		}
	}

	// Restore into a new database: read-only, with the data.
	rdb, err := pg.Open(ctx, pgtest.Restore(t, files["db.sql"]))
	if err != nil {
		t.Fatal(err)
	}
	defer rdb.Close()
	in, err := rdb.GetInstance(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if in.ReadOnlyReason == nil || *in.ReadOnlyReason != backup.RestoredReason || in.Epoch != 1 {
		t.Fatalf("restored instance %+v", in)
	}
	evs, _ := rdb.ListEvents(ctx, 0, 0, "", "", "")
	found := false
	for _, ev := range evs {
		found = found || ev.Message == "marker-before-backup"
	}
	if !found {
		t.Fatal("restored database lacks the data")
	}
	var sessions int
	if err := rdb.Pool.QueryRow(ctx, `SELECT count(*) FROM sessions`).Scan(&sessions); err != nil || sessions != 0 {
		t.Fatalf("restored sessions: %d %v", sessions, err)
	}
	if bytes.Contains(files["db.sql"], []byte("session-in-db")) {
		t.Fatal("the dump holds a session row")
	}
	// The running database is untouched.
	if in, _ := e.db.GetInstance(ctx); in.ReadOnlyReason != nil {
		t.Fatalf("live database read-only: %s", *in.ReadOnlyReason)
	}
	if e.events(resources.EvCPBackupDone) != 1 {
		t.Fatal("no CP_BACKUP_DONE")
	}
	var result string
	if err := e.db.Pool.QueryRow(ctx, `SELECT result FROM backups ORDER BY id DESC LIMIT 1`).Scan(&result); err != nil || result != "ok" {
		t.Fatalf("backups row %q %v", result, err)
	}
}

// A failed dump leaves no file, a row with the reason and a critical event.
func TestBackupFails(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.b.Dump = func(ctx context.Context, w io.Writer) error {
		_, _ = w.Write([]byte("partial"))
		return errors.New("pg_dump: connection refused")
	}
	if _, err := e.b.Once(ctx); err == nil {
		t.Fatal("no error")
	}
	ents, _ := os.ReadDir(e.b.Dir)
	if len(ents) != 0 {
		t.Fatalf("files left: %v", ents)
	}
	var result string
	if err := e.db.Pool.QueryRow(ctx, `SELECT result FROM backups`).Scan(&result); err != nil || !strings.Contains(result, "connection refused") {
		t.Fatalf("row %q %v", result, err)
	}
	if e.events(resources.EvCPBackupFailed) != 1 {
		t.Fatal("no CP_BACKUP_FAILED")
	}
	// No recipient: refused, no file.
	e.b.Dump = pgtest.Dump(e.url)
	e.keys.Backup = nil
	if _, err := e.b.Once(ctx); err == nil {
		t.Fatal("backup without a recipient")
	}
}

// Only the newest Keep files stay; a schedule is due once the last good
// backup is older than the interval.
func TestBackupRetentionAndSchedule(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	var paths []string
	for i := 0; i < 5; i++ {
		res, err := e.b.Once(ctx)
		if err != nil {
			t.Fatal(err)
		}
		paths = append(paths, res.Path)
		e.now = e.now.Add(time.Hour)
	}
	ents, _ := os.ReadDir(e.b.Dir)
	var names []string
	for _, x := range ents {
		names = append(names, x.Name())
	}
	if len(names) != 3 || names[0] != filepath.Base(paths[2]) || names[2] != filepath.Base(paths[4]) {
		t.Fatalf("kept %v", names)
	}

	// Due: the last ok row is from the real clock (now()); move e.now.
	e2 := newEnv(t)
	e2.now = time.Now()
	ctx2, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); e2.b.Run(ctx2) }()
	deadline := time.Now().Add(30 * time.Second)
	for e2.events(resources.EvCPBackupDone) == 0 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	<-done
	if e2.events(resources.EvCPBackupDone) != 1 {
		t.Fatal("first scheduled backup not made")
	}
}

func TestParseSchedule(t *testing.T) {
	for _, c := range []struct {
		in   string
		iv   time.Duration
		keep int
		ok   bool
	}{
		{"", 24 * time.Hour, 14, true}, {"24h,14", 24 * time.Hour, 14, true}, {"6h, 4", 6 * time.Hour, 4, true},
		{"0,3", 0, 3, true}, {"24h", 0, 0, false}, {"24h,0", 0, 0, false}, {"-1h,3", 0, 0, false}, {"x,3", 0, 0, false},
	} {
		iv, keep, err := backup.ParseSchedule(c.in)
		if (err == nil) != c.ok || (c.ok && (iv != c.iv || keep != c.keep)) {
			t.Errorf("%q: %v %d %v", c.in, iv, keep, err)
		}
	}
}

// Backups named before the rename to claudam (cc-backup-…) count towards
// Keep and are pruned by the time in their names (08 rule 3.5).
func TestBackupRetentionCountsLegacyNames(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	if err := os.MkdirAll(e.b.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"cc-backup-20000101T000000Z-e1.tar.age", "cc-backup-20000102T000000Z-e1.tar.age", "other.txt"} {
		if err := os.WriteFile(filepath.Join(e.b.Dir, n), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var made []string
	for i := 0; i < 2; i++ {
		res, err := e.b.Once(ctx)
		if err != nil {
			t.Fatal(err)
		}
		made = append(made, filepath.Base(res.Path))
		e.now = e.now.Add(time.Hour)
	}
	ents, _ := os.ReadDir(e.b.Dir)
	var names []string
	for _, x := range ents {
		names = append(names, x.Name())
	}
	// Keep is 3: the newer legacy file and both new ones; other.txt is not a backup.
	want := []string{"cc-backup-20000102T000000Z-e1.tar.age", made[0], made[1], "other.txt"}
	if !slices.Equal(names, want) {
		t.Fatalf("kept %v, want %v", names, want)
	}
}
