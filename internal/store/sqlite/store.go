// Package sqlite is the agent's local store (05 §3).
//
// Only the agent process reads and writes the database. All writes go through
// Tx; the database runs with a single connection so transactions are strictly
// serial and SQLITE_BUSY cannot occur inside the process.
package sqlite

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"claudam/internal/faults"

	_ "modernc.org/sqlite"
)

// Meta keys (05 §3.1).
const (
	MetaStoreID           = "store_id"
	MetaStatusSeq         = "status_seq"
	MetaEventSeq          = "event_seq"
	MetaSchemaVersion     = "schema_version"
	MetaDataKeyID         = "data_key_id"
	MetaSDNLockToken      = "sdn_lock_token"
	MetaMaintenanceAction = "maintenance_action"
)

// DB is the agent's local database.
type DB struct {
	sql     *sql.DB
	path    string
	now     func() time.Time
	storeID string
	created bool
	// schema is the store's migration version (may be above this
	// program's after a rollback).
	schema int

	statusHook func()
}

// SetStatusHook installs a function called after every commit that changed
// a status row (long-poll wakeups).
func (db *DB) SetStatusHook(f func()) { db.statusHook = f }

// Options controls Open.
type Options struct {
	// Now returns wall-clock time for timestamps; defaults to time.Now.
	Now func() time.Time
}

// ErrCorrupt is returned when an existing database cannot be opened.
var ErrCorrupt = errors.New("agent store is unreadable")

// Open opens or creates the database at path and runs migrations.
func Open(path string, opt Options) (*DB, error) {
	if opt.Now == nil {
		opt.Now = time.Now
	}
	_, statErr := os.Stat(path)
	fresh := errors.Is(statErr, os.ErrNotExist)
	dsn := "file:" + escapePath(path) + "?_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)" +
		"&_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)&_txlock=immediate"
	sdb, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	sdb.SetMaxOpenConns(1)
	sdb.SetMaxIdleConns(1)
	sdb.SetConnMaxLifetime(0)
	db := &DB{sql: sdb, path: path, now: opt.Now, created: fresh}
	if err := db.migrate(); err != nil {
		_ = sdb.Close()
		if fresh {
			return nil, err
		}
		return nil, fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	if err := db.ensureMeta(); err != nil {
		_ = sdb.Close()
		return nil, fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	return db, nil
}

// escapePath makes a filesystem path safe inside a "file:" URI: '%', '?'
// and '#' would otherwise be read as escapes, the query or a fragment.
func escapePath(p string) string {
	return strings.NewReplacer("%", "%25", "?", "%3f", "#", "%23").Replace(p)
}

// OpenOrRecreate opens the database; when it exists but is unreadable it is
// renamed aside and a new one is created (05 §3.5). created reports whether
// the returned store is new (fresh file or recreated).
func OpenOrRecreate(path string, opt Options) (db *DB, created bool, aside string, err error) {
	db, err = Open(path, opt)
	if err == nil {
		return db, db.created, "", nil
	}
	if !errors.Is(err, ErrCorrupt) {
		return nil, false, "", err
	}
	now := time.Now
	if opt.Now != nil {
		now = opt.Now
	}
	aside = fmt.Sprintf("%s.corrupt-%s", path, now().UTC().Format("20060102T150405Z"))
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if _, e := os.Stat(path + suffix); e == nil {
			if e := os.Rename(path+suffix, aside+suffix); e != nil {
				return nil, false, "", e
			}
		}
	}
	db, err = Open(path, opt)
	if err != nil {
		return nil, false, aside, err
	}
	return db, true, aside, nil
}

// Created reports whether Open created a new database.
func (db *DB) Created() bool { return db.created }

// Close closes the database.
func (db *DB) Close() error { return db.sql.Close() }

// Path returns the database file path.
func (db *DB) Path() string { return db.path }

// StoreID returns the store identity (05 §3.1).
func (db *DB) StoreID() string { return db.storeID }

// SQL exposes the underlying handle for tests.
func (db *DB) SQL() *sql.DB { return db.sql }

func (db *DB) migrate() error {
	if _, err := db.sql.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		return err
	}
	var cur int
	if err := db.sql.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&cur); err != nil {
		return err
	}
	if cur > len(migrations) {
		// A newer version migrated this store and was rolled back. Its
		// changes only add tables and nullable or defaulted columns, so
		// this program goes on with it as it is (04 §11).
		db.schema = cur
		return nil
	}
	db.schema = len(migrations)
	for v := cur + 1; v <= len(migrations); v++ {
		tx, err := db.sql.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(migrations[v-1]); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("migration %d: %w", v, err)
		}
		if _, err := tx.Exec(`INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`, v, db.ts()); err != nil {
			_ = tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

func (db *DB) ensureMeta() error {
	return db.Tx(context.Background(), func(tx *Tx) error {
		id, err := tx.Meta(MetaStoreID)
		if err != nil {
			return err
		}
		if id == "" {
			id = newStoreID()
			for k, v := range map[string]string{
				MetaStoreID: id, MetaStatusSeq: "0", MetaEventSeq: "0",
				MetaSchemaVersion: strconv.Itoa(db.schema),
			} {
				if err := tx.SetMeta(k, v); err != nil {
					return err
				}
			}
		} else if err := tx.SetMeta(MetaSchemaVersion, strconv.Itoa(db.schema)); err != nil {
			return err
		}
		db.storeID = id
		return nil
	})
}

func newStoreID() string {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return "st-" + hex.EncodeToString(b)
}

func (db *DB) ts() string { return db.now().UTC().Format(time.RFC3339Nano) }

// Tx is a write transaction.
type Tx struct {
	tx            *sql.Tx
	db            *DB
	statusWritten bool
	afterCommit   []func()
}

// Now returns the transaction's wall-clock timestamp string.
func (tx *Tx) Now() string { return tx.db.ts() }

// AfterCommit registers fn to run after a successful commit.
func (tx *Tx) AfterCommit(fn func()) { tx.afterCommit = append(tx.afterCommit, fn) }

// Exec runs a statement.
func (tx *Tx) Exec(q string, args ...any) (sql.Result, error) { return tx.tx.Exec(q, args...) }

// QueryRow runs a single-row query.
func (tx *Tx) QueryRow(q string, args ...any) *sql.Row { return tx.tx.QueryRow(q, args...) }

// Query runs a query.
func (tx *Tx) Query(q string, args ...any) (*sql.Rows, error) { return tx.tx.Query(q, args...) }

// Tx runs fn in a transaction. The fault point status:pre-commit is reached
// before committing any transaction that changed a status row.
func (db *DB) Tx(ctx context.Context, fn func(tx *Tx) error) (err error) {
	stx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	tx := &Tx{tx: stx, db: db}
	committed := false
	defer func() {
		if !committed {
			_ = stx.Rollback()
		}
	}()
	if err := fn(tx); err != nil {
		return err
	}
	if tx.statusWritten {
		faults.Point("status:pre-commit")
	}
	if err := stx.Commit(); err != nil {
		return err
	}
	committed = true
	if tx.statusWritten && db.statusHook != nil {
		db.statusHook()
	}
	for _, f := range tx.afterCommit {
		f()
	}
	return nil
}

// View runs fn in a transaction that is always rolled back.
func (db *DB) View(ctx context.Context, fn func(tx *Tx) error) error {
	stx, err := db.sql.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer func() { _ = stx.Rollback() }()
	return fn(&Tx{tx: stx, db: db})
}

// ---------- meta ----------

// Meta reads a meta key; missing keys read as "".
func (tx *Tx) Meta(key string) (string, error) {
	var v string
	err := tx.tx.QueryRow(`SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

// SetMeta writes a meta key.
func (tx *Tx) SetMeta(key, value string) error {
	_, err := tx.tx.Exec(`INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

// MetaInt reads an integer meta key.
func (tx *Tx) MetaInt(key string) (int64, error) {
	s, err := tx.Meta(key)
	if err != nil || s == "" {
		return 0, err
	}
	return strconv.ParseInt(s, 10, 64)
}

func (tx *Tx) bump(key string) (int64, error) {
	v, err := tx.MetaInt(key)
	if err != nil {
		return 0, err
	}
	v++
	return v, tx.SetMeta(key, strconv.FormatInt(v, 10))
}

// Seqs returns the current status and event sequence numbers.
func (db *DB) Seqs(ctx context.Context) (statusSeq, eventSeq int64, err error) {
	err = db.View(ctx, func(tx *Tx) error {
		var e error
		if statusSeq, e = tx.MetaInt(MetaStatusSeq); e != nil {
			return e
		}
		eventSeq, e = tx.MetaInt(MetaEventSeq)
		return e
	})
	return
}

// GetMeta reads a meta key outside a transaction.
func (db *DB) GetMeta(ctx context.Context, key string) (v string, err error) {
	err = db.View(ctx, func(tx *Tx) error { v, err = tx.Meta(key); return err })
	return
}
