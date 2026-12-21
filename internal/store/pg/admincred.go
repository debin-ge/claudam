package pg

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// AdminCredential is the admin_credential row (05 §2.5): the web admin's
// one login. The authenticator secrets are sealed with the master key;
// the password is an argon2id PHC string.
type AdminCredential struct {
	PasswordHash *string
	TOTPCT       []byte
	TOTPNonce    []byte
	KeyID        *string
	TOTPLastStep int64

	PendingPasswordHash *string
	PendingTOTPCT       []byte
	PendingTOTPNonce    []byte
	PendingKeyID        *string
	PendingAt           *time.Time

	UpdatedAt *time.Time

	// OTPRequired: the login wants a one-time code (migration 14).
	OTPRequired bool
}

// Set reports whether a confirmed password and secret are in use.
func (c AdminCredential) Set() bool {
	return c.PasswordHash != nil && c.TOTPCT != nil && c.KeyID != nil
}

// Pending reports whether a pair waits for its confirmation.
func (c AdminCredential) Pending() bool {
	return c.PendingPasswordHash != nil && c.PendingTOTPCT != nil && c.PendingKeyID != nil
}

const adminCredentialCols = `password_hash, totp_secret_ct, totp_secret_nonce, key_id, totp_last_step,
	pending_password_hash, pending_totp_secret_ct, pending_totp_secret_nonce, pending_key_id, pending_at, updated_at, otp_required`

func scanAdminCredential(row pgx.Row) (AdminCredential, error) {
	var c AdminCredential
	err := row.Scan(&c.PasswordHash, &c.TOTPCT, &c.TOTPNonce, &c.KeyID, &c.TOTPLastStep,
		&c.PendingPasswordHash, &c.PendingTOTPCT, &c.PendingTOTPNonce, &c.PendingKeyID, &c.PendingAt, &c.UpdatedAt, &c.OTPRequired)
	return c, notFound(err)
}

// GetAdminCredential reads the row; ErrNotFound before the first PUT.
func (db *DB) GetAdminCredential(ctx context.Context) (AdminCredential, error) {
	return scanAdminCredential(db.Pool.QueryRow(ctx, `SELECT `+adminCredentialCols+` FROM admin_credential`))
}

// LockAdminCredential reads the row for update in tx.
func LockAdminCredential(ctx context.Context, tx pgx.Tx) (AdminCredential, error) {
	return scanAdminCredential(tx.QueryRow(ctx, `SELECT `+adminCredentialCols+` FROM admin_credential FOR UPDATE`))
}

// SetPendingAdminCredential stores a new pair to be confirmed, replacing
// any earlier pending one; the pair in use stays (03 §4.9).
func (db *DB) SetPendingAdminCredential(ctx context.Context, hash string, ct, nonce []byte, keyID string, at time.Time) error {
	_, err := db.Pool.Exec(ctx, `INSERT INTO admin_credential (singleton, pending_password_hash, pending_totp_secret_ct, pending_totp_secret_nonce, pending_key_id, pending_at)
		VALUES (true, $1, $2, $3, $4, $5)
		ON CONFLICT (singleton) DO UPDATE SET pending_password_hash = $1, pending_totp_secret_ct = $2, pending_totp_secret_nonce = $3,
			pending_key_id = $4, pending_at = $5`, hash, ct, nonce, keyID, at)
	return err
}

// ConfirmAdminCredential moves the pending pair into use, records step as
// the last used time step and clears the pending columns (03 §4.9).
func ConfirmAdminCredential(ctx context.Context, tx pgx.Tx, step int64, at time.Time) error {
	_, err := tx.Exec(ctx, `UPDATE admin_credential SET password_hash = pending_password_hash, totp_secret_ct = pending_totp_secret_ct,
		totp_secret_nonce = pending_totp_secret_nonce, key_id = pending_key_id, totp_last_step = $1, updated_at = $2,
		pending_password_hash = NULL, pending_totp_secret_ct = NULL, pending_totp_secret_nonce = NULL, pending_key_id = NULL, pending_at = NULL
		WHERE singleton`, step, at)
	return err
}

// UseTOTPStep records step as used if it is later than the last used one.
// It reports false when another request took this step or a later one
// first: the code is then refused, so a code never works twice, also
// across restarts (03 §4.9).
func UseTOTPStep(ctx context.Context, tx pgx.Tx, step int64) (bool, error) {
	tag, err := tx.Exec(ctx, `UPDATE admin_credential SET totp_last_step = $1 WHERE singleton AND totp_last_step < $1 AND password_hash IS NOT NULL`, step)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// SetOTPRequired turns the login's one-time code on or off (03 §4.9).
func SetOTPRequired(ctx context.Context, tx pgx.Tx, required bool) error {
	_, err := tx.Exec(ctx, `UPDATE admin_credential SET otp_required = $1 WHERE singleton`, required)
	return err
}
