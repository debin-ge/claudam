package backup_test

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"claudam/internal/control/tenants"
	"claudam/internal/store/pg"
	"claudam/internal/store/pg/pgtest"
)

// A stored login private key (08 rule 5.18) is in a backup only as
// ciphertext, and a restore with the backed-up master key opens it again
// (09 §8, 06 M10 "登录密钥：备份").
func TestBackupLoginKey(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	const id = "aB3xQ9"
	k, err := tenants.NewLoginKey(id)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(k.PrivatePEM)), "\n")
	secretLine := lines[len(lines)/2]
	if err := e.db.Tx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, phase) VALUES ($1, 'Unschedulable')`, id); err != nil {
			return err
		}
		_, err := tenants.StoreLoginKey(ctx, tx, e.keys.Master, id, k, time.Now().UTC())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	res, err := e.b.Once(ctx)
	if err != nil {
		t.Fatal(err)
	}
	files := e.open(res.Path)
	dump := files["db.sql"]
	if !bytes.Contains(dump, []byte(id)) {
		t.Fatal("the dump lacks the tenant")
	}
	if bytes.Contains(dump, []byte("PRIVATE KEY")) || bytes.Contains(dump, []byte(secretLine)) {
		t.Fatal("the dump holds the login private key in clear")
	}
	rdb, err := pg.Open(ctx, pgtest.Restore(t, dump))
	if err != nil {
		t.Fatal(err)
	}
	defer rdb.Close()
	got, _, err := tenants.LoginPrivateKey(ctx, rdb.Pool, e.keys.Master, id)
	if err != nil || !bytes.Equal(got, k.PrivatePEM) {
		t.Fatalf("restored login key: %v", err)
	}
}
