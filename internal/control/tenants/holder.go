package tenants

import (
	"context"

	"github.com/jackc/pgx/v5"

	"claudam/internal/store/pg"
)

// Holder is a user of the portal who changes the login key or the Meridian
// keys of a tenant of theirs (12 §7, §8.1).
type Holder struct {
	Revoke          bool
	UserID, Session string
	// Audit is the record of the change. key says which one: a login key's
	// fingerprint, a Meridian key's id, or "" for none. It is written in the
	// change's own transaction.
	Audit func(key string) pg.Audit
}

// For returns the service as h may use it: the operations on keys look again, under lock, whether the user is active and logged in and the
// tenant theirs. One that is not, or is being handed over, is not found.
func (s *Service) For(h Holder) *Service {
	c := *s
	c.holder = &h
	return &c
}

// HeldBy reports whether t is there for the user to see: theirs, not being
// handed over, not deleted (the same condition as pg.OwnsTenant).
func (t Tenant) HeldBy(userID string) bool {
	return t.Ownership == Assigned && t.OwnerID != nil && *t.OwnerID == userID && t.Phase != Deleted && t.Phase != Purged && t.PurgedAt == nil
}

// keyTx runs one operation on a key of a locked tenant; fn returns what the
// record calls the key it is about.
func (s *Service) keyTx(ctx context.Context, id string, fn func(tx pgx.Tx, t Tenant) (string, error)) error {
	return s.DB.Tx(ctx, func(tx pgx.Tx) error {
		h := s.holder
		if h != nil {
			// The user before the tenant (05 §2.8).
			if _, err := pg.LockActive(ctx, tx, h.UserID, h.Session); err != nil {
				return err
			}
		}
		t, err := Lock(ctx, tx, id)
		if err != nil {
			return err
		}
		if h != nil && !t.HeldBy(h.UserID) {
			return pg.ErrNotFound
		}
		if h != nil && !h.Revoke {
			term, err := pg.ReadTerm(ctx, tx, id, s.now())
			if err != nil {
				return err
			}
			if term.Paused() {
				return pg.ErrNotFound
			}
		}
		fp, err := fn(tx, t)
		if err != nil || h == nil {
			return err
		}
		return pg.AddAuditTx(ctx, tx, h.Audit(fp))
	})
}

// RevealLoginKey is LoginPrivateKey for a holder: the record that it was
// looked at is written first, and without it nothing is returned. The
// caller clears the PEM.
func (s *Service) RevealLoginKey(ctx context.Context, id string) (pemBytes []byte, fingerprint string, err error) {
	err = s.keyTx(ctx, id, func(tx pgx.Tx, _ Tenant) (string, error) {
		clear(pemBytes)
		var err error
		pemBytes, fingerprint, err = LoginPrivateKey(ctx, tx, s.Vault, id)
		return fingerprint, err
	})
	if err != nil {
		clear(pemBytes)
		return nil, "", err
	}
	return pemBytes, fingerprint, nil
}
