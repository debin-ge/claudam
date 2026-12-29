package meridian

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"

	"claudam/internal/agent/vault"
	"claudam/internal/control/secrets"
	"claudam/internal/pki"
	"claudam/internal/resources"
	"github.com/jackc/pgx/v5"
)

// The signing key never leaves control. Backups carry the encrypted row.
func authority(ctx context.Context, tx pgx.Tx, v *vault.Vault) (pki.KeyPair, error) {
	var ca pki.KeyPair
	var ct, nonce []byte
	var kid string
	err := tx.QueryRow(ctx, `SELECT cert,ciphertext,nonce,key_id FROM meridian_ca WHERE singleton`).Scan(&ca.CertPEM, &ct, &nonce, &kid)
	if errors.Is(err, pgx.ErrNoRows) {
		ca, err = pki.NewCA("Claudam Meridian origins", 20*365*24*time.Hour, time.Now())
		if err != nil {
			return ca, err
		}
		ct, nonce, kid, err = secrets.SealField(v, "meridian_ca", "1", "key", ca.KeyPEM)
		if err != nil {
			return ca, err
		}
		_, err = tx.Exec(ctx, `INSERT INTO meridian_ca VALUES(true,$1,$2,$3,$4) ON CONFLICT DO NOTHING`, ca.CertPEM, ct, nonce, kid)
		if err != nil {
			return ca, err
		}
		err = tx.QueryRow(ctx, `SELECT cert,ciphertext,nonce,key_id FROM meridian_ca WHERE singleton`).Scan(&ca.CertPEM, &ct, &nonce, &kid)
	}
	if err != nil {
		return ca, err
	}
	ca.KeyPEM, err = secrets.OpenField(v, "meridian_ca", "1", "key", ct, nonce, kid)
	if err == nil && !pki.KeyMatches(ca.CertPEM, ca.KeyPEM) {
		err = errors.New("origin CA does not match its key")
	}
	return ca, err
}

func PublicRoot(ctx context.Context, tx pgx.Tx, v *vault.Vault) ([]byte, error) {
	ca, err := authority(ctx, tx, v)
	clear(ca.KeyPEM)
	return ca.CertPEM, err
}

func Issue(ctx context.Context, tx pgx.Tx, v *vault.Vault, name string) (resources.MeridianKeyData, error) {
	var d resources.MeridianKeyData
	ca, err := authority(ctx, tx, v)
	if err != nil {
		return d, err
	}
	defer clear(ca.KeyPEM)
	leaf, err := pki.IssueLeaf(ca, pki.LeafSpec{CommonName: "Meridian origin", DNSNames: []string{name}, Usage: pki.ServerAuth, Validity: 10 * 365 * 24 * time.Hour}, time.Now())
	if err != nil {
		return d, err
	}
	defer clear(leaf.KeyPEM)
	var k [32]byte
	rand.Read(k[:])
	d = resources.MeridianKeyData{Key: hex.EncodeToString(k[:]), Name: name, CA: string(ca.CertPEM), Cert: string(leaf.CertPEM), PrivateKey: string(leaf.KeyPEM)}
	if !d.ValidDelivery() {
		return resources.MeridianKeyData{}, errors.New("invalid Meridian origin identity")
	}
	return d, nil
}
