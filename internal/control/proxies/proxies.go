// Package proxies is the proxy pool (01 §8.3, 05 §2.4): import, states and
// their history, assignment, the egress IP record and the per-host circuit
// breaker. Passwords are sealed with the master key and never returned.
package proxies

import (
	"bufio"
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"claudam/internal/agent/vault"
	"claudam/internal/control/secrets"
	"claudam/internal/core"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// Proxy states (05 §2.4).
const (
	Free      = "Free"
	Assigned  = "Assigned"
	Used      = "Used"
	Bad       = "Bad"
	Suspect   = "Suspect"
	Duplicate = "Duplicate"
	Disabled  = "Disabled"
)

// States lists every state.
var States = []string{Free, Assigned, Used, Bad, Suspect, Duplicate, Disabled}

// ErrNoFreeProxy means the pool has no Free proxy.
var ErrNoFreeProxy = errors.New("no free proxy")

// Proxy is a proxies row without the password.
type Proxy struct {
	ID            int64      `json:"id"`
	Address       string     `json:"address"`
	Port          int        `json:"port"`
	Username      string     `json:"username"`
	OriginalHost  *string    `json:"originalHost"`
	State         string     `json:"state"`
	StateReason   string     `json:"stateReason"`
	EgressIP      *string    `json:"egressIP"`
	TenantID      *string    `json:"tenantId"`
	LastCheckedAt *time.Time `json:"lastCheckedAt"`
	Note          string     `json:"note"`
}

// Endpoint is "address:port", as the agent reports details.proxy.
func (p Proxy) Endpoint() string { return net.JoinHostPort(p.Address, strconv.Itoa(p.Port)) }

const cols = `id, host(address), port, username, original_host, state, state_reason, host(egress_ip), tenant_id, last_checked_at, note`

func scan(r pgx.Row) (Proxy, error) {
	var p Proxy
	err := r.Scan(&p.ID, &p.Address, &p.Port, &p.Username, &p.OriginalHost, &p.State, &p.StateReason, &p.EgressIP, &p.TenantID, &p.LastCheckedAt, &p.Note)
	return p, err
}

// Get reads one proxy.
func Get(ctx context.Context, q pgx.Tx, id int64) (Proxy, error) {
	p, err := scan(q.QueryRow(ctx, `SELECT `+cols+` FROM proxies WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return p, pg.ErrNotFound
	}
	return p, err
}

// GetDB reads one proxy outside a transaction.
func GetDB(ctx context.Context, db *pg.DB, id int64) (Proxy, error) {
	p, err := scan(db.Pool.QueryRow(ctx, `SELECT `+cols+` FROM proxies WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return p, pg.ErrNotFound
	}
	return p, err
}

// List lists proxies, optionally of one state, after id, at most limit.
func List(ctx context.Context, db *pg.DB, state string, after int64, limit int) ([]Proxy, error) {
	if limit <= 0 || limit > 1000 {
		limit = 1000
	}
	rows, err := db.Pool.Query(ctx, `SELECT `+cols+` FROM proxies WHERE ($1 = '' OR state = $1) AND id > $2 ORDER BY id LIMIT $3`, state, after, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Proxy, error) { return scan(r) })
}

// ---------- import ----------

// Entry is one proxy to import. Password never leaves this package except
// sealed.
type Entry struct {
	Line         int
	Address      string
	Port         int
	Username     string
	Password     string
	OriginalHost string
}

// Skip is a refused import line.
type Skip struct {
	Line   int    `json:"line"`
	Reason string `json:"reason"`
}

// Resolver resolves a domain name once at import (03 §4.5).
type Resolver func(ctx context.Context, host string) ([]netip.Addr, error)

// DefaultResolver uses the system resolver.
func DefaultResolver(ctx context.Context, host string) ([]netip.Addr, error) {
	return net.DefaultResolver.LookupNetIP(ctx, "ip4", host)
}

type jsonEntry struct {
	Address  string `json:"address"`
	Port     int    `json:"port"`
	Username string `json:"username"`
	Password string `json:"password"`
}

// Parse reads a CSV body (address,port,username,password per line) or a
// JSON array. Domain names are resolved once; non-public addresses are
// refused. The reasons never contain the password.
func Parse(ctx context.Context, body []byte, contentType string, resolve Resolver) ([]Entry, []Skip, error) {
	var raw []Entry
	ct := strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0]))
	switch ct {
	case "application/json":
		var js []jsonEntry
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&js); err != nil {
			return nil, nil, fmt.Errorf("body must be a JSON array of {address, port, username, password}: %v", err)
		}
		for i, e := range js {
			raw = append(raw, Entry{Line: i + 1, Address: strings.TrimSpace(e.Address), Port: e.Port, Username: e.Username, Password: e.Password})
		}
	case "text/csv", "text/plain", "":
		r := csv.NewReader(bufio.NewReader(bytes.NewReader(body)))
		r.FieldsPerRecord = -1
		r.TrimLeadingSpace = true
		line := 0
		var skips []Skip
		for {
			rec, err := r.Read()
			if errors.Is(err, io.EOF) {
				break
			}
			line++
			if err != nil {
				skips = append(skips, Skip{Line: line, Reason: "unreadable CSV line"})
				continue
			}
			if len(rec) == 1 && strings.TrimSpace(rec[0]) == "" {
				continue
			}
			if len(rec) != 4 {
				skips = append(skips, Skip{Line: line, Reason: "expected address,port,username,password"})
				continue
			}
			port, err := strconv.Atoi(strings.TrimSpace(rec[1]))
			if err != nil {
				port = -1
			}
			raw = append(raw, Entry{Line: line, Address: strings.TrimSpace(rec[0]), Port: port, Username: strings.TrimSpace(rec[2]), Password: rec[3]})
		}
		out, more := check(ctx, raw, resolve)
		return out, append(skips, more...), nil
	default:
		return nil, nil, fmt.Errorf("content type must be text/csv or application/json")
	}
	out, skips := check(ctx, raw, resolve)
	return out, skips, nil
}

func check(ctx context.Context, raw []Entry, resolve Resolver) ([]Entry, []Skip) {
	var out []Entry
	var skips []Skip
	seen := map[string]bool{}
	for _, e := range raw {
		if e.Port < 1 || e.Port > 65535 {
			skips = append(skips, Skip{e.Line, "port must be 1 to 65535"})
			continue
		}
		if e.Username == "" || e.Password == "" {
			skips = append(skips, Skip{e.Line, "username and password are required"})
			continue
		}
		if len(e.Username) > 255 || len(e.Password) > 255 {
			skips = append(skips, Skip{e.Line, "username or password longer than 255 bytes"})
			continue
		}
		// The credentials reach the gateway in JSON, which would silently
		// replace invalid bytes (03 §4.5).
		if !utf8.ValidString(e.Username) || !utf8.ValidString(e.Password) {
			skips = append(skips, Skip{e.Line, "username or password is not valid UTF-8"})
			continue
		}
		addr, err := netip.ParseAddr(e.Address)
		if err != nil {
			if resolve == nil {
				resolve = DefaultResolver
			}
			rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			ips, rerr := resolve(rctx, e.Address)
			cancel()
			if rerr != nil || len(ips) == 0 {
				skips = append(skips, Skip{e.Line, "address is neither an IPv4 address nor a resolvable name"})
				continue
			}
			e.OriginalHost = e.Address
			addr = ips[0]
		}
		addr = addr.Unmap()
		if !addr.Is4() || !core.IsPublicUnicast(addr) {
			skips = append(skips, Skip{e.Line, "address must be a public IPv4 address"})
			continue
		}
		e.Address = addr.String()
		k := net.JoinHostPort(e.Address, strconv.Itoa(e.Port))
		if seen[k] {
			skips = append(skips, Skip{e.Line, "duplicate address and port in the import"})
			continue
		}
		seen[k] = true
		out = append(out, e)
	}
	return out, skips
}

// Import stores entries as Free; existing address and port pairs are
// skipped (03 §4.5).
func Import(ctx context.Context, db *pg.DB, v *vault.Vault, entries []Entry) (int, []Skip, error) {
	imported := 0
	var skips []Skip
	for _, e := range entries {
		err := db.Tx(ctx, func(tx pgx.Tx) error {
			var id int64
			err := tx.QueryRow(ctx, `INSERT INTO proxies (address, port, username, password_ct, password_nonce, key_id, original_host, state, note)
				VALUES ($1, $2, $3, '\x'::bytea, '\x'::bytea, '', $4, 'Free', $5) ON CONFLICT (address, port) DO NOTHING RETURNING id`,
				e.Address, e.Port, e.Username, nullable(e.OriginalHost), noteFor(e)).Scan(&id)
			if errors.Is(err, pgx.ErrNoRows) {
				skips = append(skips, Skip{e.Line, "already in the pool"})
				return nil
			}
			if err != nil {
				return err
			}
			ct, nonce, kid, err := secrets.SealField(v, "proxies", strconv.FormatInt(id, 10), "password", []byte(e.Password))
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE proxies SET password_ct = $2, password_nonce = $3, key_id = $4 WHERE id = $1`, id, ct, nonce, kid); err != nil {
				return err
			}
			if err := history(ctx, tx, id, "", Free, nil, "Imported", nil); err != nil {
				return err
			}
			imported++
			return nil
		})
		if err != nil {
			return imported, skips, err
		}
	}
	return imported, skips, nil
}

func noteFor(e Entry) string {
	if e.OriginalHost != "" {
		return "imported from " + e.OriginalHost
	}
	return ""
}

func nullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// Password opens a proxy's password. Callers must not log it.
func Password(ctx context.Context, tx pgx.Tx, v *vault.Vault, id int64) (string, error) {
	var ct, nonce []byte
	var kid string
	if err := tx.QueryRow(ctx, `SELECT password_ct, password_nonce, key_id FROM proxies WHERE id = $1`, id).Scan(&ct, &nonce, &kid); err != nil {
		return "", err
	}
	b, err := secrets.OpenField(v, "proxies", strconv.FormatInt(id, 10), "password", ct, nonce, kid)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// ---------- states ----------

func history(ctx context.Context, tx pgx.Tx, id int64, from, to string, tenant *string, reason string, details any) error {
	var d []byte
	if details != nil {
		var err error
		if d, err = json.Marshal(details); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `INSERT INTO proxy_history (proxy_id, from_state, to_state, tenant_id, reason, details) VALUES ($1, $2, $3, $4, $5, $6)`,
		id, from, to, tenant, reason, d)
	return err
}

// Transition moves a proxy to state to with a reason, writing history. The
// tenant link is kept (it records the last tenant).
func Transition(ctx context.Context, tx pgx.Tx, id int64, to, reason string, details any) error {
	var from string
	var tenant *string
	if err := tx.QueryRow(ctx, `SELECT state, tenant_id FROM proxies WHERE id = $1 FOR UPDATE`, id).Scan(&from, &tenant); err != nil {
		return err
	}
	if from == to {
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE proxies SET state = $2, state_reason = $3 WHERE id = $1`, id, to, reason); err != nil {
		return err
	}
	return history(ctx, tx, id, from, to, tenant, reason, details)
}

// Take assigns the lowest-numbered Free proxy to tenant.
func Take(ctx context.Context, tx pgx.Tx, tenant string) (Proxy, error) {
	var id int64
	err := tx.QueryRow(ctx, `SELECT id FROM proxies WHERE state = 'Free' ORDER BY id LIMIT 1 FOR UPDATE SKIP LOCKED`).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Proxy{}, ErrNoFreeProxy
	}
	if err != nil {
		return Proxy{}, err
	}
	if _, err := tx.Exec(ctx, `UPDATE proxies SET state = 'Assigned', state_reason = '', tenant_id = $2, egress_ip = NULL, last_checked_at = NULL
		WHERE id = $1`, id, tenant); err != nil {
		return Proxy{}, err
	}
	t := tenant
	if err := history(ctx, tx, id, Free, Assigned, &t, "Assigned", nil); err != nil {
		return Proxy{}, err
	}
	return Get(ctx, tx, id)
}

// Assign assigns a chosen proxy (operator's choice, 03 §4.6). Only a Free
// proxy can be assigned.
func Assign(ctx context.Context, tx pgx.Tx, id int64, tenant string) (Proxy, error) {
	p, err := scan(tx.QueryRow(ctx, `SELECT `+cols+` FROM proxies WHERE id = $1 FOR UPDATE`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return p, resources.Errf(resources.CodeNotFound, "no proxy %d", id)
	}
	if err != nil {
		return p, err
	}
	if p.State != Free {
		return p, resources.Errf(resources.CodeConflict, "proxy %d is %s, not Free", id, p.State)
	}
	if _, err := tx.Exec(ctx, `UPDATE proxies SET state = 'Assigned', state_reason = '', tenant_id = $2, egress_ip = NULL, last_checked_at = NULL
		WHERE id = $1`, id, tenant); err != nil {
		return p, err
	}
	t := tenant
	if err := history(ctx, tx, id, Free, Assigned, &t, "Assigned", nil); err != nil {
		return p, err
	}
	return Get(ctx, tx, id)
}

// Release ends an assignment: a proxy still Assigned becomes to (Bad,
// Duplicate, Used); one already re-marked (Suspect after the breaker) keeps
// its state.
func Release(ctx context.Context, tx pgx.Tx, id int64, to, reason string, details any) error {
	var state string
	if err := tx.QueryRow(ctx, `SELECT state FROM proxies WHERE id = $1 FOR UPDATE`, id).Scan(&state); err != nil {
		return err
	}
	if state != Assigned {
		return nil
	}
	return Transition(ctx, tx, id, to, reason, details)
}

// RecordPass stores the egress IP of the first pass seen for the current
// assignment. It returns first=true for that first pass (the breaker's
// "a tenant passed", 05 §2.4) and duplicate=true when another Assigned proxy
// already leaves with the same IP (01 §8.3, the global check).
func RecordPass(ctx context.Context, tx pgx.Tx, id int64, egress string) (first, duplicate bool, err error) {
	var checked *time.Time
	var state string
	if err := tx.QueryRow(ctx, `SELECT last_checked_at, state FROM proxies WHERE id = $1 FOR UPDATE`, id).Scan(&checked, &state); err != nil {
		return false, false, err
	}
	if checked != nil || state != Assigned {
		return false, false, nil
	}
	var other int64
	err = tx.QueryRow(ctx, `SELECT id FROM proxies WHERE state = 'Assigned' AND egress_ip = $1::inet AND id <> $2 LIMIT 1`, egress, id).Scan(&other)
	switch {
	case err == nil:
		return true, true, nil
	case !errors.Is(err, pgx.ErrNoRows):
		return false, false, err
	}
	_, err = tx.Exec(ctx, `UPDATE proxies SET egress_ip = $2::inet, last_checked_at = now() WHERE id = $1`, id, egress)
	return true, false, err
}

// Patch applies an operator change (03 §4.5): Disabled, or Free to put a
// Suspect, Bad, Duplicate or Disabled proxy back for a new test.
func Patch(ctx context.Context, db *pg.DB, id int64, state *string, note *string) (Proxy, error) {
	var out Proxy
	err := db.Tx(ctx, func(tx pgx.Tx) error {
		p, err := scan(tx.QueryRow(ctx, `SELECT `+cols+` FROM proxies WHERE id = $1 FOR UPDATE`, id))
		if errors.Is(err, pgx.ErrNoRows) {
			return pg.ErrNotFound
		}
		if err != nil {
			return err
		}
		if state != nil && *state != p.State {
			switch *state {
			case Disabled:
				if p.State == Assigned {
					return resources.Errf(resources.CodeConflict, "proxy %d is assigned to tenant %s; change that tenant's proxy first", id, deref(p.TenantID))
				}
			case Free:
				switch p.State {
				case Suspect, Bad, Duplicate, Disabled:
				default:
					return resources.Errf(resources.CodeConflict, "a %s proxy cannot be put back to Free", p.State)
				}
			default:
				return resources.Errf(resources.CodeSchemaInvalidValue, "state must be Disabled or Free").WithDetail("field", "state")
			}
			if err := Transition(ctx, tx, id, *state, "Operator", nil); err != nil {
				return err
			}
		}
		if note != nil {
			if _, err := tx.Exec(ctx, `UPDATE proxies SET note = $2 WHERE id = $1`, id, *note); err != nil {
				return err
			}
		}
		out, err = Get(ctx, tx, id)
		return err
	})
	return out, err
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// ---------- circuit breaker (01 §8.3) ----------

// Breaker is a host's breaker state.
type Breaker struct {
	Streak    int
	Suspended bool
}

// GetBreaker reads (and locks) a host's breaker.
func GetBreaker(ctx context.Context, tx pgx.Tx, host string) (Breaker, error) {
	var b Breaker
	err := tx.QueryRow(ctx, `SELECT proxy_fail_streak, proxy_swap_suspended FROM hosts WHERE name = $1 FOR UPDATE`, host).Scan(&b.Streak, &b.Suspended)
	return b, err
}

// CountFailure adds one proxy-side failure on host. When the streak reaches
// limit the breaker trips: swaps stop on that host and the proxies of the
// streak (latest first, including failed, the one just failed) become
// Suspect. It returns whether the breaker is now tripped.
func CountFailure(ctx context.Context, tx pgx.Tx, host string, failed int64, limit int) (bool, error) {
	b, err := GetBreaker(ctx, tx, host)
	if err != nil {
		return false, err
	}
	if b.Suspended {
		return true, nil
	}
	b.Streak++
	if _, err := tx.Exec(ctx, `UPDATE hosts SET proxy_fail_streak = $2 WHERE name = $1`, host, b.Streak); err != nil {
		return false, err
	}
	if limit <= 0 || b.Streak < limit {
		return false, nil
	}
	if _, err := tx.Exec(ctx, `UPDATE hosts SET proxy_swap_suspended = true WHERE name = $1`, host); err != nil {
		return false, err
	}
	// The streak: the latest proxies of this host's tenants marked Bad,
	// plus the one that just failed.
	rows, err := tx.Query(ctx, `SELECT DISTINCT ON (ph.proxy_id) ph.proxy_id, ph.at FROM proxy_history ph
		JOIN tenants t ON t.id = ph.tenant_id
		WHERE t.host = $1 AND ph.to_state = 'Bad' AND ph.proxy_id <> $2
		ORDER BY ph.proxy_id, ph.at DESC`, host, failed)
	if err != nil {
		return false, err
	}
	type hit struct {
		id int64
		at time.Time
	}
	var hits []hit
	for rows.Next() {
		var h hit
		if err := rows.Scan(&h.id, &h.at); err != nil {
			rows.Close()
			return false, err
		}
		hits = append(hits, h)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return false, err
	}
	// Latest first.
	for i := 1; i < len(hits); i++ {
		for j := i; j > 0 && hits[j].at.After(hits[j-1].at); j-- {
			hits[j], hits[j-1] = hits[j-1], hits[j]
		}
	}
	ids := []int64{failed}
	for _, h := range hits {
		if len(ids) >= b.Streak {
			break
		}
		ids = append(ids, h.id)
	}
	for _, id := range ids {
		var state string
		if err := tx.QueryRow(ctx, `SELECT state FROM proxies WHERE id = $1 FOR UPDATE`, id).Scan(&state); err != nil {
			return false, err
		}
		if state == Bad || state == Assigned {
			if err := Transition(ctx, tx, id, Suspect, "BreakerTripped", map[string]any{"host": host}); err != nil {
				return false, err
			}
		}
	}
	return true, nil
}

// CountPass resets the streak (a tenant passed).
func CountPass(ctx context.Context, tx pgx.Tx, host string) error {
	_, err := tx.Exec(ctx, `UPDATE hosts SET proxy_fail_streak = 0 WHERE name = $1 AND proxy_fail_streak <> 0`, host)
	return err
}

// Resume clears the breaker of host (resume-proxy-swap).
func Resume(ctx context.Context, db *pg.DB, host string) error {
	tag, err := db.Pool.Exec(ctx, `UPDATE hosts SET proxy_swap_suspended = false, proxy_fail_streak = 0 WHERE name = $1`, host)
	if err == nil && tag.RowsAffected() == 0 {
		return pg.ErrNotFound
	}
	return err
}
