package proxies

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"claudam/internal/agent/vault"
	"claudam/internal/control/secrets"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// Changes contains only fields supplied by the operator. Password is write-only.
type Changes struct {
	State    *string `json:"state" claudam:"optional"`
	Note     *string `json:"note" claudam:"optional"`
	Address  *string `json:"address" claudam:"optional"`
	Port     *int    `json:"port" claudam:"optional"`
	Username *string `json:"username" claudam:"optional"`
	Password *string `json:"password" claudam:"optional"`
}

func setPassword(ctx context.Context, tx pgx.Tx, v *vault.Vault, id int64, password string) error {
	ct, nonce, kid, err := secrets.SealField(v, "proxies", strconv.FormatInt(id, 10), "password", []byte(password))
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE proxies SET password_ct = $2, password_nonce = $3, key_id = $4 WHERE id = $1`, id, ct, nonce, kid)
	return err
}

// A failed proxy can still be the current proxy of a blocked tenant. Read
// the live reference after acquiring the lock, including after a lock wait.
func lockProxy(ctx context.Context, tx pgx.Tx, id int64) (Proxy, error) {
	var locked int64
	if err := tx.QueryRow(ctx, `SELECT id FROM proxies WHERE id = $1 FOR UPDATE`, id).Scan(&locked); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Proxy{}, pg.ErrNotFound
		}
		return Proxy{}, err
	}
	return Get(ctx, tx, id)
}

func occupied(id int64) error {
	return resources.Errf(resources.CodeConflict, "proxy %d is still in use; change the tenant's proxy first", id)
}

func invalidField(field, message string) error {
	return resources.Errf(resources.CodeSchemaInvalidValue, "%s", message).WithDetail("field", field)
}

// Patch changes just the state and note.
func Patch(ctx context.Context, db *pg.DB, id int64, state, note *string) (Proxy, error) {
	return Edit(ctx, db, nil, id, Changes{State: state, Note: note}, nil)
}

// Edit updates a proxy without changing its place in the rotation.
func Edit(ctx context.Context, db *pg.DB, v *vault.Vault, id int64, c Changes, resolve Resolver) (Proxy, error) {
	var out Proxy
	if c.State != nil && *c.State != Disabled && *c.State != Free {
		return out, invalidField("state", "state must be Disabled or Free")
	}
	var addr, original string
	if c.Address != nil {
		var err error
		addr, original, err = resolveAddress(ctx, strings.TrimSpace(*c.Address), resolve)
		if err != nil {
			return out, invalidField("address", err.Error())
		}
	}
	if c.Port != nil && (*c.Port < 1 || *c.Port > 65535) {
		return out, invalidField("port", "port must be 1 to 65535")
	}
	for field, value := range map[string]*string{"username": c.Username, "password": c.Password} {
		if value != nil && (len(*value) == 0 || len(*value) > 255 || !utf8.ValidString(*value)) {
			return out, invalidField(field, "credentials must be 1 to 255 UTF-8 bytes")
		}
	}
	if c.Username != nil && strings.ContainsRune(*c.Username, 0) {
		return out, invalidField("username", "username cannot contain NUL")
	}
	connection := c.Address != nil || c.Port != nil || c.Username != nil || c.Password != nil
	err := db.Tx(ctx, func(tx pgx.Tx) error {
		p, err := lockProxy(ctx, tx, id)
		if err != nil {
			return err
		}
		if p.InUse && (connection || c.State != nil) {
			return occupied(id)
		}
		if connection {
			oldEndpoint := p.Endpoint()
			if c.Address != nil {
				if p.OriginalHost != nil && p.Note == "imported from "+*p.OriginalHost {
					p.Note = noteFor(Entry{OriginalHost: original})
				}
				p.Address, p.OriginalHost = addr, nullable(original)
			}
			if c.Port != nil {
				p.Port = *c.Port
			}
			if c.Username != nil {
				p.Username = *c.Username
			}
			// Never send an existing password to a different destination.
			if p.Endpoint() != oldEndpoint && c.Password == nil {
				return invalidField("password", "re-enter the password when changing the address or port")
			}
			_, err = tx.Exec(ctx, `UPDATE proxies SET address = $2, original_host = $3, port = $4, username = $5,
				note = $6, egress_ip = NULL, last_checked_at = NULL WHERE id = $1`, id, p.Address, p.OriginalHost, p.Port, p.Username, p.Note)
			if pg.IsUniqueViolation(err) {
				return resources.Errf(resources.CodeUniquenessConflict, "address and port already in the pool")
			}
			if err != nil {
				return err
			}
			if c.Password != nil {
				if err := setPassword(ctx, tx, v, id, *c.Password); err != nil {
					return err
				}
			}
		}
		if c.State != nil && *c.State != p.State {
			to := *c.State
			if to == Free {
				switch p.State {
				case Disabled:
					// A temporary disable must not bypass this round. Read
					// the previous state under the proxy lock, including for
					// rows disabled before rotation was introduced.
					var wasUsed bool
					err := tx.QueryRow(ctx, `SELECT COALESCE((
						SELECT from_state = 'Used' AND to_state = 'Disabled'
						FROM proxy_history WHERE proxy_id = $1 ORDER BY id DESC LIMIT 1
					), false)`, id).Scan(&wasUsed)
					if err != nil {
						return err
					}
					if wasUsed {
						to = Used
					}
				case Suspect, Bad, Duplicate:
				default:
					return resources.Errf(resources.CodeConflict, "a %s proxy cannot be put back to Free", p.State)
				}
			}
			if err := Transition(ctx, tx, id, to, "Operator", nil); err != nil {
				return err
			}
		}
		if c.Note != nil {
			if _, err := tx.Exec(ctx, `UPDATE proxies SET note = $2 WHERE id = $1`, id, *c.Note); err != nil {
				return err
			}
		}
		out, err = Get(ctx, tx, id)
		return err
	})
	return out, err
}

// Delete removes an unassigned proxy and its dependent history atomically.
func Delete(ctx context.Context, db *pg.DB, id int64) error {
	return db.Tx(ctx, func(tx pgx.Tx) error {
		p, err := lockProxy(ctx, tx, id)
		if err != nil {
			return err
		}
		if p.InUse {
			return occupied(id)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM proxy_history WHERE proxy_id = $1`, id); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM proxies WHERE id = $1`, id)
		return err
	})
}
