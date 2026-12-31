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
	InUse         bool       `json:"inUse"`
	StateReason   string     `json:"stateReason"`
	EgressIP      *string    `json:"egressIP"`
	TenantID      *string    `json:"tenantId"`
	LastCheckedAt *time.Time `json:"lastCheckedAt"`
	Note          string     `json:"note"`
}

// Endpoint is "address:port", as the agent reports details.proxy.
func (p Proxy) Endpoint() string { return net.JoinHostPort(p.Address, strconv.Itoa(p.Port)) }

// BelongsTo checks the proxy side of a tenant reference. Older databases
// can contain a stale tenant.proxy_id after reassignment.
func (p Proxy) BelongsTo(tenant string) bool {
	return p.TenantID != nil && *p.TenantID == tenant
}

// Pre-rotation controllers could put a failed proxy back in Free even
// while a blocked tenant still referred to it.
const liveReference = `EXISTS (SELECT 1 FROM tenants t WHERE t.proxy_id = proxies.id AND t.purged_at IS NULL)`
const available = `state = 'Free' AND NOT ` + liveReference

const cols = `id, host(address), port, username, original_host, state,
    (state = 'Assigned' OR ` + liveReference + `),
    state_reason, host(egress_ip), tenant_id, last_checked_at, note`

func scan(r pgx.Row) (Proxy, error) {
	var p Proxy
	err := r.Scan(&p.ID, &p.Address, &p.Port, &p.Username, &p.OriginalHost, &p.State, &p.InUse, &p.StateReason, &p.EgressIP, &p.TenantID, &p.LastCheckedAt, &p.Note)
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

// Summary keeps the state totals separate from the actual capacity of
// this round and the next. Use the same live references as allocation.
type Summary struct {
	ByState   map[string]int64 `json:"byState"`
	Available int64            `json:"available"`
	Reusable  int64            `json:"reusable"`
}

// Summarize computes all counts from one snapshot.
func Summarize(ctx context.Context, db *pg.DB) (Summary, error) {
	return SummaryFrom(ctx, db.Pool)
}

// SummaryFrom counts the pool on the same connection as a reservation.
func SummaryFrom(ctx context.Context, q pg.RowsQuery) (Summary, error) {
	rows, err := q.Query(ctx, `SELECT state, count(*),
		count(*) FILTER (WHERE state IN ('Free', 'Used') AND NOT `+liveReference+`)
		FROM proxies GROUP BY state`)
	if err != nil {
		return Summary{}, err
	}
	defer rows.Close()
	out := Summary{ByState: make(map[string]int64)}
	for rows.Next() {
		var state string
		var total, eligible int64
		if err := rows.Scan(&state, &total, &eligible); err != nil {
			return Summary{}, err
		}
		out.ByState[state] = total
		switch state {
		case Free:
			out.Available = eligible
		case Used:
			out.Reusable = eligible
		}
	}
	return out, rows.Err()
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
	var skips []Skip
	ct := strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0]))
	switch ct {
	case "application/json":
		// Keep each row's original bytes until UTF-8 validation. Decoding
		// directly into strings would silently replace malformed passwords.
		var rows []json.RawMessage
		if err := json.Unmarshal(body, &rows); err != nil || rows == nil {
			return nil, nil, errors.New("body must be one JSON array of {address, port, username, password}")
		}
		for i, row := range rows {
			if !utf8.Valid(row) {
				skips = append(skips, Skip{i + 1, "row is not valid UTF-8"})
				continue
			}
			var e jsonEntry
			dec := json.NewDecoder(bytes.NewReader(row))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&e); err != nil {
				// Decoder errors may include arbitrary input, including credentials.
				return nil, nil, errors.New("expected {address, port, username, password} for each proxy")
			}
			raw = append(raw, Entry{Line: i + 1, Address: strings.TrimSpace(e.Address), Port: e.Port, Username: e.Username, Password: e.Password})
		}
	case "text/csv", "text/plain", "":
		r := csv.NewReader(bufio.NewReader(bytes.NewReader(body)))
		r.FieldsPerRecord = -1
		r.TrimLeadingSpace = true
		line := 0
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
	default:
		return nil, nil, errors.New("content type must be text/csv or application/json")
	}
	out, more := check(ctx, raw, resolve)
	return out, append(skips, more...), nil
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
		if strings.ContainsRune(e.Username, 0) {
			skips = append(skips, Skip{e.Line, "username cannot contain NUL"})
			continue
		}
		address, original, err := resolveAddress(ctx, e.Address, resolve)
		if err != nil {
			skips = append(skips, Skip{e.Line, err.Error()})
			continue
		}
		e.Address, e.OriginalHost = address, original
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

func resolveAddress(ctx context.Context, address string, resolve Resolver) (string, string, error) {
	if address == "" || strings.ContainsRune(address, 0) || !utf8.ValidString(address) {
		return "", "", errors.New("address must be a public IPv4 address or a resolvable name")
	}
	addr, err := netip.ParseAddr(address)
	var original string
	if err != nil {
		if resolve == nil {
			resolve = DefaultResolver
		}
		rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		ips, err := resolve(rctx, address)
		if err != nil || len(ips) == 0 {
			return "", "", errors.New("address is neither an IPv4 address nor a resolvable name")
		}
		original, addr = address, ips[0]
	}
	addr = addr.Unmap()
	if !core.IsPublicUnicast(addr) {
		return "", "", errors.New("address must be a public IPv4 address")
	}
	return addr.String(), original, nil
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
			if err := setPassword(ctx, tx, v, id, e.Password); err != nil {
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
	return openPassword(v, id, ct, nonce, kid)
}

func openPassword(v *vault.Vault, id int64, ct, nonce []byte, kid string) (string, error) {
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

// startRound recycles only released proxies. A locked Free row is still
// Free for this check: SKIP LOCKED alone cannot tell us the pool is empty.
// The reset and its history roll back with the assignment.
func startRound(ctx context.Context, tx pgx.Tx) error {
	// Serialize only round changes. Concurrent UPDATEs of the same Used
	// rows could otherwise hold locks on freshly recycled Free rows, hiding
	// them from other allocators. Recheck after waiting in a new snapshot.
	tag, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('claudam:proxy-round'))
		WHERE NOT EXISTS (SELECT 1 FROM proxies WHERE `+available+`)`)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	_, err = tx.Exec(ctx, `WITH reset AS (
		UPDATE proxies SET state = 'Free', state_reason = 'RoundReset'
		WHERE state = 'Used' AND NOT EXISTS (SELECT 1 FROM proxies WHERE `+available+`)
		  AND NOT `+liveReference+`
		RETURNING id, tenant_id
	)
	INSERT INTO proxy_history (proxy_id, from_state, to_state, tenant_id, reason)
	SELECT id, 'Used', 'Free', tenant_id, 'RoundReset' FROM reset`)
	return err
}

// Take takes the lowest numbered available proxy in this round.
func Take(ctx context.Context, tx pgx.Tx, tenant string) (Proxy, error) {
	// Try the allocation first. A preflight check can see a last Free
	// proxy that another transaction takes before we can lock it.
	var id int64
	take := func() error {
		return tx.QueryRow(ctx, `SELECT id FROM proxies WHERE `+available+` ORDER BY id LIMIT 1 FOR UPDATE SKIP LOCKED`).Scan(&id)
	}
	err := take()
	if errors.Is(err, pgx.ErrNoRows) {
		if err := startRound(ctx, tx); err != nil {
			return Proxy{}, err
		}
		err = take()
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return Proxy{}, ErrNoFreeProxy
	}
	if err != nil {
		return Proxy{}, err
	}
	return assign(ctx, tx, id, tenant)
}

// Assign honors the operator's choice under the same round rules as Take.
func Assign(ctx context.Context, tx pgx.Tx, id int64, tenant string) (Proxy, error) {
	if err := startRound(ctx, tx); err != nil {
		return Proxy{}, err
	}
	p, err := lockProxy(ctx, tx, id)
	if errors.Is(err, pg.ErrNotFound) {
		return Proxy{}, resources.Errf(resources.CodeNotFound, "no proxy %d", id)
	}
	if err != nil {
		return Proxy{}, err
	}
	if p.InUse {
		return Proxy{}, occupied(id)
	}
	if p.State != Free {
		return Proxy{}, resources.Errf(resources.CodeConflict, "proxy %d is %s, not Free", id, p.State)
	}
	return assign(ctx, tx, id, tenant)
}

// assign records an allocation after the caller has locked a Free proxy.
func assign(ctx context.Context, tx pgx.Tx, id int64, tenant string) (Proxy, error) {
	if _, err := tx.Exec(ctx, `UPDATE proxies SET state = 'Assigned', state_reason = '', tenant_id = $2, egress_ip = NULL, last_checked_at = NULL
		WHERE id = $1`, id, tenant); err != nil {
		return Proxy{}, err
	}
	if err := history(ctx, tx, id, Free, Assigned, &tenant, "Assigned", nil); err != nil {
		return Proxy{}, err
	}
	return Get(ctx, tx, id)
}

// Release ends only the specified tenant's assignment. It reports false
// for a stale reference or a proxy already re-marked by the breaker.
func Release(ctx context.Context, tx pgx.Tx, id int64, tenant, to, reason string, details any) (bool, error) {
	tag, err := tx.Exec(ctx, `SELECT id FROM proxies
		WHERE id = $1 AND state = 'Assigned' AND tenant_id = $2 FOR UPDATE`, id, tenant)
	if err != nil || tag.RowsAffected() == 0 {
		return false, err
	}
	err = Transition(ctx, tx, id, to, reason, details)
	return err == nil, err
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
	// Let the partial unique index decide, even when another pass has
	// not yet committed. Use a savepoint so a duplicate cannot abort
	// the caller's status update or the resulting swap.
	err = pgx.BeginFunc(ctx, tx, func(sp pgx.Tx) error {
		_, err := sp.Exec(ctx, `UPDATE proxies SET egress_ip = $2::inet, last_checked_at = now() WHERE id = $1`, id, egress)
		return err
	})
	if pg.IsUniqueViolation(err) {
		return true, true, nil
	}
	return true, false, err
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
	// Only failures in this streak are candidates. An operator may have
	// restored a proxy, or a different host may already have reused it.
	// A duplicate counts toward the streak but keeps its own diagnosis.
	rows, err := tx.Query(ctx, `SELECT ph.proxy_id, ph.id FROM proxy_history ph
		JOIN tenants t ON t.id = ph.tenant_id
		WHERE t.host = $1 AND ph.to_state IN ('Bad', 'Duplicate') AND ph.proxy_id <> $2
		ORDER BY ph.id DESC LIMIT $3`, host, failed, b.Streak-1)
	if err != nil {
		return false, err
	}
	type hit struct{ Proxy, History int64 }
	hits, err := pgx.CollectRows(rows, pgx.RowToStructByPos[hit])
	if err != nil {
		return false, err
	}
	hits = append(hits, hit{Proxy: failed})
	for _, h := range hits {
		tag, err := tx.Exec(ctx, `SELECT id FROM proxies WHERE id = $1 AND state = 'Bad' FOR UPDATE`, h.Proxy)
		if err != nil {
			return false, err
		}
		if tag.RowsAffected() == 0 {
			continue
		}
		if h.History != 0 {
			// Recheck after locking. Even a Bad proxy may have failed
			// again on an unrelated assignment since the recorded failure.
			var latest int64
			if err := tx.QueryRow(ctx, `SELECT id FROM proxy_history WHERE proxy_id = $1 ORDER BY id DESC LIMIT 1`, h.Proxy).Scan(&latest); err != nil {
				return false, err
			}
			if latest != h.History {
				continue
			}
		}
		if err := Transition(ctx, tx, h.Proxy, Suspect, "BreakerTripped", map[string]any{"host": host}); err != nil {
			return false, err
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
