package tenants

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"claudam/internal/control/secrets"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// The keys a user calls the Meridian in their work VM with (08 rules 1.24
// and 8.16, docs/13). The platform makes them and checks them at its
// entrance; Meridian knows nothing of them. A key is stored twice: its
// digest, which requests are checked against, and itself, sealed, for the
// user to see again. It is never logged, put in an event or audited.

// MaxMeridianKeys is how many keys a tenant can have (08 rule 1.24).
const MaxMeridianKeys = 10

// maxKeyName is the longest name of a key, in characters.
const maxKeyName = 48

// ReasonKeyLimit is details.reason of the 409 for one key too many.
const ReasonKeyLimit = "KeyLimitReached"

const (
	meridianKeyPrefix = "cm_"
	keySuffixLen      = 4
)

// MeridianKey is what a list shows of a key.
type MeridianKey struct {
	ID         string
	Name       string
	Suffix     string
	CreatedAt  time.Time
	RotatedAt  *time.Time
	LastUsedAt *time.Time
}

const meridianKeyCols = `id, name, suffix, created_at, rotated_at, last_used_at`

func scanMeridianKey(r pgx.CollectableRow) (MeridianKey, error) {
	var k MeridianKey
	err := r.Scan(&k.ID, &k.Name, &k.Suffix, &k.CreatedAt, &k.RotatedAt, &k.LastUsedAt)
	return k, err
}

// MeridianKeys lists the keys of a tenant, the newest first.
func MeridianKeys(ctx context.Context, q Querier, id string) ([]MeridianKey, error) {
	rows, err := q.Query(ctx, `SELECT `+meridianKeyCols+` FROM meridian_keys WHERE tenant_id = $1 ORDER BY created_at DESC, id`, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanMeridianKey)
}

// MeridianKeyCount is what the operator sees of a tenant's keys.
type MeridianKeyCount struct {
	Count      int        `json:"count"`
	LastUsedAt *time.Time `json:"lastUsedAt"`
}

func countMeridianKeys(ctx context.Context, q Querier, id string) (MeridianKeyCount, error) {
	var n MeridianKeyCount
	err := q.QueryRow(ctx, `SELECT count(*), max(last_used_at) FROM meridian_keys WHERE tenant_id = $1`, id).Scan(&n.Count, &n.LastUsedAt)
	if n.LastUsedAt != nil {
		at := n.LastUsedAt.UTC()
		n.LastUsedAt = &at
	}
	return n, err
}

// dropMeridianKeys deletes every key of a tenant. The caller has the routes
// read again after the commit.
func dropMeridianKeys(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx, `DELETE FROM meridian_keys WHERE tenant_id = $1`, id)
	return err
}

// DistrustEntrances is what a takeover does to the entrances of every
// tenant, since this database may be behind the one that was in charge: no
// key is valid any more, and ports that are not known to be a Meridian stay
// closed until the operator has looked (docs/13 §5).
func DistrustEntrances(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `DELETE FROM meridian_keys`); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, pg.HoldServicePorts+"\n"+pg.HoldCommerce)
	return err
}

func keyDigest(key string) []byte {
	d := sha256.Sum256([]byte(key))
	return d[:]
}

// digestName is a digest as the route table has it.
func digestName(key string) string { return hex.EncodeToString(keyDigest(key)) }

func newMeridianKey() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // never fails
	return meridianKeyPrefix + base64.RawURLEncoding.EncodeToString(b)
}

func newMeridianKeyID() string {
	b := make([]byte, 10)
	_, _ = rand.Read(b)
	return "mk_" + hex.EncodeToString(b)
}

// checkKeyName trims a name and checks it.
func checkKeyName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > maxKeyName || slices.ContainsFunc([]rune(name), unicode.IsControl) {
		return "", resources.Errf(resources.CodeSchemaInvalidValue, "name must have 1 to %d characters and no control characters", maxKeyName).WithDetail("field", "name")
	}
	return name, nil
}

// entranceOpen refuses a new key while no request could use it.
func entranceOpen(t Tenant) error {
	if err := changeable(t); err != nil {
		return err
	}
	if p, ok := meridianPort(t.Services); !ok || p.Frozen {
		return resources.Errf(resources.CodeConflict, "tenant %s has no open Meridian port", t.ID).WithDetail("reason", ReasonNoMeridianPort)
	}
	return nil
}

func (s *Service) sealMeridianKey(id, key string) (ct, nonce []byte, keyID string, err error) {
	return secrets.SealField(s.Vault, "meridian_keys", id, "key", []byte(key))
}

// CreateMeridianKey makes a key for a tenant and returns it with its value.
func (s *Service) CreateMeridianKey(ctx context.Context, id, name string) (k MeridianKey, value string, err error) {
	if name, err = checkKeyName(name); err != nil {
		return k, "", err
	}
	err = s.keyTx(ctx, id, func(tx pgx.Tx, t Tenant) (string, error) {
		if err := entranceOpen(t); err != nil {
			return "", err
		}
		n, err := countMeridianKeys(ctx, tx, id)
		if err != nil {
			return "", err
		}
		if n.Count >= MaxMeridianKeys {
			return "", resources.Errf(resources.CodeConflict, "tenant %s has %d keys already", id, n.Count).WithDetail("reason", ReasonKeyLimit)
		}
		value = newMeridianKey()
		k = MeridianKey{ID: newMeridianKeyID(), Name: name, Suffix: value[len(value)-keySuffixLen:], CreatedAt: s.now().UTC().Truncate(time.Microsecond)}
		ct, nonce, kid, err := s.sealMeridianKey(k.ID, value)
		if err != nil {
			return "", err
		}
		_, err = tx.Exec(ctx, `INSERT INTO meridian_keys (id, tenant_id, name, suffix, digest, key_ct, key_nonce, key_id, created_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`, k.ID, id, k.Name, k.Suffix, keyDigest(value), ct, nonce, kid, k.CreatedAt)
		return k.ID, err
	})
	if err != nil {
		return MeridianKey{}, "", err
	}
	s.Routes.Refresh(ctx, id)
	return k, value, nil
}

// RotateMeridianKey gives a key a new value; the old one is refused from the
// moment this returns.
func (s *Service) RotateMeridianKey(ctx context.Context, id, keyID string) (k MeridianKey, value string, err error) {
	err = s.keyTx(ctx, id, func(tx pgx.Tx, t Tenant) (string, error) {
		if k, err = lockMeridianKey(ctx, tx, id, keyID); err != nil {
			return "", err
		}
		if err := entranceOpen(t); err != nil {
			return "", err
		}
		value = newMeridianKey()
		at := s.now().UTC().Truncate(time.Microsecond)
		k.Suffix, k.RotatedAt, k.LastUsedAt = value[len(value)-keySuffixLen:], &at, nil
		ct, nonce, kid, err := s.sealMeridianKey(k.ID, value)
		if err != nil {
			return "", err
		}
		_, err = tx.Exec(ctx, `UPDATE meridian_keys SET suffix = $2, digest = $3, key_ct = $4, key_nonce = $5, key_id = $6, rotated_at = $7, last_used_at = NULL WHERE id = $1`,
			k.ID, k.Suffix, keyDigest(value), ct, nonce, kid, at)
		return k.ID, err
	})
	if err != nil {
		return MeridianKey{}, "", err
	}
	s.Routes.Refresh(ctx, id)
	return k, value, nil
}

// RevealMeridianKey opens a key. The record that it was looked at is written
// first, and without it nothing is returned.
func (s *Service) RevealMeridianKey(ctx context.Context, id, keyID string) (k MeridianKey, value string, err error) {
	err = s.keyTx(ctx, id, func(tx pgx.Tx, _ Tenant) (string, error) {
		if k, err = lockMeridianKey(ctx, tx, id, keyID); err != nil {
			return "", err
		}
		var ct, nonce []byte
		var kid string
		if err := tx.QueryRow(ctx, `SELECT key_ct, key_nonce, key_id FROM meridian_keys WHERE id = $1`, k.ID).Scan(&ct, &nonce, &kid); err != nil {
			return "", err
		}
		b, err := secrets.OpenField(s.Vault, "meridian_keys", k.ID, "key", ct, nonce, kid)
		value = string(b)
		return k.ID, err
	})
	if err != nil {
		return MeridianKey{}, "", err
	}
	return k, value, nil
}

// DeleteMeridianKey deletes a key; it is refused from the moment this
// returns.
func (s *Service) DeleteMeridianKey(ctx context.Context, id, keyID string) error {
	err := s.keyTx(ctx, id, func(tx pgx.Tx, _ Tenant) (string, error) {
		k, err := lockMeridianKey(ctx, tx, id, keyID)
		if err != nil {
			return "", err
		}
		_, err = tx.Exec(ctx, `DELETE FROM meridian_keys WHERE id = $1`, k.ID)
		return k.ID, err
	})
	if err != nil {
		return err
	}
	s.Routes.Refresh(ctx, id)
	return nil
}

func lockMeridianKey(ctx context.Context, tx pgx.Tx, id, keyID string) (MeridianKey, error) {
	rows, err := tx.Query(ctx, `SELECT `+meridianKeyCols+` FROM meridian_keys WHERE tenant_id = $1 AND id = $2 FOR UPDATE`, id, keyID)
	if err != nil {
		return MeridianKey{}, err
	}
	k, err := pgx.CollectExactlyOneRow(rows, scanMeridianKey)
	if errors.Is(err, pgx.ErrNoRows) {
		err = pg.ErrNotFound
	}
	return k, err
}
