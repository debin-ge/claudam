// Package secrets seals the control plane's secret columns with the master
// key (05 §2.2). The associated data binds a ciphertext to its row, so a
// ciphertext copied to another row does not open.
package secrets

import (
	"context"

	"github.com/jackc/pgx/v5"

	"claudam/internal/agent/vault"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

func label(host, name string) string { return host + "/" + name }

// Seal encrypts the {type, data} body that will be sent to the agent.
func Seal(v *vault.Vault, host, name string, version int64, body []byte) (pg.Secret, error) {
	ct, nonce, kid, err := v.Seal(label(host, name), version, body)
	if err != nil {
		return pg.Secret{}, err
	}
	return pg.Secret{Host: host, Name: name, Version: version, Ciphertext: ct, Nonce: nonce, KeyID: kid}, nil
}

// Open decrypts a stored secret body.
func Open(v *vault.Vault, s pg.Secret) ([]byte, error) {
	return v.Open(label(s.Host, s.Name), s.Version, s.Ciphertext, s.Nonce, s.KeyID)
}

// Store seals and inserts a secret body {type, data} in tx.
func Store(ctx context.Context, tx pgx.Tx, v *vault.Vault, host, name string, version int64, typ string, data any) error {
	body, err := resources.Canonicalize(map[string]any{"type": typ, "data": data})
	if err != nil {
		return err
	}
	s, err := Seal(v, host, name, version, body)
	if err != nil {
		return err
	}
	s.Type = typ
	return pg.PutSecret(ctx, tx, s)
}

// SealField encrypts a single value (tenant passwords, platform keys, proxy
// passwords) bound to its table, row and column.
func SealField(v *vault.Vault, table, row, column string, plaintext []byte) (ct, nonce []byte, keyID string, err error) {
	return v.Seal(table+"/"+row+"/"+column, 1, plaintext)
}

// OpenField decrypts a value sealed with SealField.
func OpenField(v *vault.Vault, table, row, column string, ct, nonce []byte, keyID string) ([]byte, error) {
	return v.Open(table+"/"+row+"/"+column, 1, ct, nonce, keyID)
}
