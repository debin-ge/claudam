package tenants

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"claudam/internal/agent/vault"
	"claudam/internal/control/secrets"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// Login keys the platform generates for tenants (08 rule 5.18, 01 §8.2,
// 03 §4.6): the public key becomes the tenant's registered key, the
// private key is sealed in tenants.access_key_priv_* and only leaves
// through the credentials/access-key endpoint. It is never sent to an
// agent, logged, put in an event or audited.

// Sources of the registered key (tenants.access_key_source, 05 §2.3).
const (
	KeySourceGenerated  = "generated"
	KeySourceRegistered = "registered"
)

// ReasonNoStoredKey is details.reason of the 404 when no generated private
// key is stored (03 §4.6).
const ReasonNoStoredKey = "NoStoredKey"

// colLoginKey is the SealField column name of the sealed login key.
const colLoginKey = "access_key_priv"

// LoginKeyFileName is the file name suggested to the tenant (09 §9.3).
func LoginKeyFileName(id string) string { return "claudam-" + id }

// NewLoginKey generates the tenant's ed25519 login key; its comment is
// cc-<id>.
func NewLoginKey(id string) (PlatformKey, error) {
	return newSSHKey(LoginKeyFileName(id))
}

// StoreLoginKey makes k the tenant's registered key: the two-field public
// line, the comment, the time, source generated and the sealed private key.
// It returns the key's fingerprint.
func StoreLoginKey(ctx context.Context, tx pgx.Tx, v *vault.Vault, id string, k PlatformKey, at time.Time) (string, error) {
	ak, err := ParseAccessKey(k.PublicLine)
	if err != nil {
		return "", err
	}
	ct, nonce, kid, err := secrets.SealField(v, "tenants", id, colLoginKey, k.PrivatePEM)
	if err != nil {
		return "", err
	}
	_, err = tx.Exec(ctx, `UPDATE tenants SET access_key = $2, access_key_comment = $3, access_key_set_at = $4,
		access_key_source = 'generated', access_key_priv_ct = $5, access_key_priv_nonce = $6, key_id = $7, updated_at = now()
		WHERE id = $1`, id, ak.Line, ak.Comment, at, ct, nonce, kid)
	return ak.Fingerprint(), err
}

// EnsureLoginKey generates the login key of a tenant that has no
// registered key (the scheduler, 01 §8.2); a key registered before
// scheduling is kept, and a tenant being handed over gets none (05 §2.8).
// It reports whether it generated one.
func EnsureLoginKey(ctx context.Context, tx pgx.Tx, v *vault.Vault, id string, at time.Time) (bool, error) {
	var has bool
	if err := tx.QueryRow(ctx, `SELECT access_key IS NOT NULL OR ownership_state = 'Transferring' FROM tenants WHERE id = $1`, id).Scan(&has); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, pg.ErrNotFound
		}
		return false, err
	}
	if has {
		return false, nil
	}
	k, err := NewLoginKey(id)
	if err != nil {
		return false, err
	}
	defer clear(k.PrivatePEM)
	_, err = StoreLoginKey(ctx, tx, v, id, k, at)
	return true, err
}

// GenerateAccessKey generates a new login key for the tenant and makes it
// the registered key, replacing any other (03 §4.6 generate-access-key):
// the same path as SetAccessKey, so the host's account list is recomputed
// in the same transaction. It returns the new key's fingerprint.
func (s *Service) GenerateAccessKey(ctx context.Context, id string) (string, error) {
	var host, fp string
	var changed bool
	err := s.keyTx(ctx, id, func(tx pgx.Tx, t Tenant) (string, error) {
		if err := newKeyRefused(t); err != nil {
			return "", err
		}
		k, err := NewLoginKey(id)
		if err != nil {
			return "", err
		}
		defer clear(k.PrivatePEM)
		if fp, err = StoreLoginKey(ctx, tx, s.Vault, id, k, s.now().UTC()); err != nil {
			return "", err
		}
		host = t.HostName()
		if host == "" {
			return fp, nil // the scheduler generates the host key
		}
		if _, err := EnsureAccessHostKey(ctx, tx, s.Vault, id); err != nil {
			return "", err
		}
		changed, err = RecomputeAccounts(ctx, tx, s.Vault, host)
		return fp, err
	})
	if err == nil && changed {
		s.kick(host)
	}
	return fp, err
}

// LoginPrivateKey opens the tenant's stored login private key (03 §4.6
// credentials/access-key). The caller clears the PEM. A tenant without
// one gets a NotFound error with details.reason NoStoredKey.
func LoginPrivateKey(ctx context.Context, q Querier, v *vault.Vault, id string) (pemBytes []byte, fingerprint string, err error) {
	var key *string
	var ct []byte
	if err := q.QueryRow(ctx, `SELECT access_key, access_key_priv_ct FROM tenants WHERE id = $1`, id).Scan(&key, &ct); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, "", pg.ErrNotFound
		}
		return nil, "", err
	}
	if ct == nil || key == nil {
		return nil, "", resources.Errf(resources.CodeNotFound, "tenant %s has no stored login private key", id).
			WithDetail("reason", ReasonNoStoredKey)
	}
	b, err := openKey(ctx, q, v, id, colLoginKey)
	if err != nil {
		return nil, "", err
	}
	return b, KeyFingerprint(*key), nil
}

// DropLoginPrivateKey deletes the stored login private key; the registered
// public key and the account stay (03 §4.6). Dropping none is not an
// error.
func (s *Service) DropLoginPrivateKey(ctx context.Context, id string) error {
	return s.keyTx(ctx, id, func(tx pgx.Tx, _ Tenant) (string, error) {
		_, err := tx.Exec(ctx, `UPDATE tenants SET access_key_priv_ct = NULL, access_key_priv_nonce = NULL, updated_at = now()
			WHERE id = $1 AND access_key_priv_ct IS NOT NULL`, id)
		return "", err
	})
}
