package backup_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base32"
	"encoding/hex"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"claudam/internal/control/credential"
	"claudam/internal/control/secrets"
	"claudam/internal/store/pg"
	"claudam/internal/store/pg/pgtest"
)

// The web admin's password hash and authenticator secret are in a backup,
// the secret only as ciphertext, and a restore with the backed-up master
// key opens it again (05 迁移 13, 06 M12 "密钥不落地").
func TestBackupAdminCredential(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	pw := "pw-backup-" + rand.Text()
	hash, err := credential.Hash(pw, credential.Params{Memory: 64, Time: 1, Threads: 1})
	if err != nil {
		t.Fatal(err)
	}
	secret, err := credential.NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	ct, nonce, kid, err := secrets.SealField(e.keys.Master, "admin_credential", "singleton", "totp_secret", secret)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := e.db.SetPendingAdminCredential(ctx, hash, ct, nonce, kid, now); err != nil {
		t.Fatal(err)
	}
	if err := e.db.Tx(ctx, func(tx pgx.Tx) error { return pg.ConfirmAdminCredential(ctx, tx, credential.Step(now), now) }); err != nil {
		t.Fatal(err)
	}

	res, err := e.b.Once(ctx)
	if err != nil {
		t.Fatal(err)
	}
	dump := e.open(res.Path)["db.sql"]
	if !bytes.Contains(dump, []byte("admin_credential")) || !bytes.Contains(dump, []byte(hash)) {
		t.Fatal("the dump lacks the credential")
	}
	b32 := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(secret)
	if bytes.Contains(dump, []byte(pw)) || bytes.Contains(dump, []byte(b32)) || bytes.Contains(dump, []byte(hex.EncodeToString(secret))) {
		t.Fatal("the dump holds the password or the authenticator secret in clear")
	}
	rdb, err := pg.Open(ctx, pgtest.Restore(t, dump))
	if err != nil {
		t.Fatal(err)
	}
	defer rdb.Close()
	c, err := rdb.GetAdminCredential(ctx)
	if err != nil || !c.Set() || c.Pending() || *c.PasswordHash != hash || c.TOTPLastStep != credential.Step(now) {
		t.Fatalf("restored credential %v", err)
	}
	got, err := secrets.OpenField(e.keys.Master, "admin_credential", "singleton", "totp_secret", c.TOTPCT, c.TOTPNonce, *c.KeyID)
	if err != nil || !bytes.Equal(got, secret) {
		t.Fatalf("restored secret: %v", err)
	}
	if ok, err := credential.Verify(*c.PasswordHash, pw); err != nil || !ok {
		t.Fatalf("restored password: %v", err)
	}
}
