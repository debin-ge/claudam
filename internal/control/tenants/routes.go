package tenants

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"claudam/internal/agent/vault"
	"claudam/internal/control/secrets"
	"claudam/internal/core"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// Routes is the table GET /internal/service-route answers from (03 §4.11):
// the tenants whose ports can be reached now, by the lower-case form of
// their id. Requests never read the database; the table is read from it at
// the start, after every change to a tenant's ports, keys or existence, and
// once a minute in case something was missed. A nil *Routes has no table.
//
// The keys of the tenants' Meridians are in the same table, as digests, so
// that a port and what opens it are always of one time (docs/13 §3).
type Routes struct {
	Now   func() time.Time
	DB    *pg.DB
	Vault *vault.Vault
	Log   *slog.Logger

	// reading is held from the query to the store, so that of two changes
	// the read that saw the later one is stored last.
	reading sync.Mutex

	mu     sync.RWMutex
	loaded bool
	byKey  map[string]route

	usedMu sync.Mutex
	used   map[string]time.Time // Meridian keys used since the last SaveUses
}

func (r *Routes) expired(t route) bool {
	if t.until == nil {
		return false
	}
	if r.Now != nil {
		return !r.Now().Before(*t.until)
	}
	return !time.Now().Before(*t.until)
}

type route struct {
	until   *time.Time
	origin  resources.MeridianKeyData
	tag     string
	gateway netip.Addr
	ports   []ServicePort
	owner   string
	// keys are the ids of the Meridian keys by digest.
	keys map[string]string
}

// Loaded reports whether the table was read since the start.
func (r *Routes) Loaded() bool {
	if r == nil {
		return false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.loaded
}

// Lookup finds a port that can be reached: the address its gateway answers
// on and the port's settings.
func (r *Routes) Lookup(idKey string, port int) (netip.AddrPort, ServicePort, bool) {
	at, p, _, ok := r.LookupRoute(idKey, port)
	return at, p, ok
}

// LookupRoute returns a non-secret binding for Caddy's second check.
func (r *Routes) LookupRoute(idKey string, port int) (netip.AddrPort, ServicePort, string, bool) {
	if r == nil {
		return netip.AddrPort{}, ServicePort{}, "", false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	t, ok := r.byKey[idKey]
	if !ok || r.expired(t) {
		return netip.AddrPort{}, ServicePort{}, "", false
	}
	p, ok := portIn(t.ports, port)
	if !ok {
		return netip.AddrPort{}, ServicePort{}, "", false
	}
	tag := ""
	if p.Meridian {
		tag = t.tag
	}
	return netip.AddrPortFrom(t.gateway, uint16(port)), p, tag, true
}

// MeridianAt is where the Meridian of a tenant can be reached now.
func (r *Routes) MeridianAt(id string) (netip.AddrPort, bool) {
	at, _, _, ok := r.SubscriptionTarget(id)
	return at, ok
}

// SubscriptionTarget reads the endpoint and credential in one snapshot.
func (r *Routes) SubscriptionTarget(id string) (netip.AddrPort, string, resources.MeridianKeyData, bool) {
	if r == nil {
		return netip.AddrPort{}, "", resources.MeridianKeyData{}, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	t := r.byKey[core.IDKey(id)]
	if r.expired(t) {
		return netip.AddrPort{}, "", resources.MeridianKeyData{}, false
	}
	p, ok := meridianPort(t.ports)
	if !ok {
		return netip.AddrPort{}, "", resources.MeridianKeyData{}, false
	}
	return netip.AddrPortFrom(t.gateway, uint16(p.Port)), t.tag, t.origin, true
}

// KeyFits reports whether one of keys opens the Meridian behind an open
// port, and notes that it was used. found is false when there is no open
// Meridian port there.
func (r *Routes) KeyFits(idKey string, port int, keys ...string) (found, fits bool) {
	_, _, tag, ok := r.LookupRoute(idKey, port)
	if !ok {
		return false, false
	}
	_, found, fits = r.Authorize(idKey, port, tag, keys...)
	return found, fits
}

// Authorize checks user and target together. The legacy HTTP endpoint
// cannot authorize requests to a managed instance.
func (r *Routes) Authorize(idKey string, port int, tag string, keys ...string) (origin resources.MeridianKeyData, found, fits bool) {
	if r == nil {
		return
	}
	r.mu.RLock()
	t := r.byKey[idKey]
	r.mu.RUnlock()
	if r.expired(t) {
		return origin, false, false
	}
	p, ok := portIn(t.ports, port)
	if !ok || !p.Meridian || tag != t.tag || tag != "" && !t.origin.Valid() {
		return
	}
	known := t.keys
	for _, k := range keys {
		if id, ok := known[digestName(k)]; ok && strings.HasPrefix(k, meridianKeyPrefix) {
			r.usedMu.Lock()
			defer r.usedMu.Unlock()
			if r.used == nil {
				r.used = map[string]time.Time{}
			}
			r.used[id] = time.Now()
			if tag != "" {
				origin = t.origin
			}
			return origin, true, true
		}
	}
	return origin, true, false
}

// SaveUses writes down when the keys were last used. What a restart loses is
// what came in since the last time.
func (r *Routes) SaveUses(ctx context.Context) error {
	if r == nil {
		return nil
	}
	r.usedMu.Lock()
	used := r.used
	r.used = nil
	r.usedMu.Unlock()
	if len(used) == 0 {
		return nil
	}
	ids, at := make([]string, 0, len(used)), make([]time.Time, 0, len(used))
	for id, t := range used {
		ids, at = append(ids, id), append(at, t)
	}
	// A use from before a rotation was of the old value.
	_, err := r.DB.Pool.Exec(ctx, `UPDATE meridian_keys k SET last_used_at = u.at FROM unnest($1::text[], $2::timestamptz[]) AS u (id, at)
		WHERE k.id = u.id AND u.at >= COALESCE(k.rotated_at, k.created_at) AND (k.last_used_at IS NULL OR k.last_used_at < u.at)`, ids, at)
	return err
}

// Reload reads the whole table.
func (r *Routes) Reload(ctx context.Context) error {
	if r == nil {
		return nil
	}
	r.reading.Lock()
	defer r.reading.Unlock()
	t, err := r.read(ctx, "", "")
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.byKey, r.loaded = t, true
	r.mu.Unlock()
	return nil
}

// Forget empties the table: nothing can be reached until the next Reload.
func (r *Routes) Forget() {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.byKey, r.loaded = nil, false
	r.mu.Unlock()
}

// Refresh reads one tenant again after a transaction that changed it was
// committed. It does not stop with the request that made the change. If the
// read fails, the tenant is taken out: a port that was just closed must not
// stay reachable; the next Reload brings back what is still open.
func (r *Routes) Refresh(ctx context.Context, id string) { r.refresh(ctx, id, "") }

// RefreshOwner is Refresh for every tenant of a user.
func (r *Routes) RefreshOwner(ctx context.Context, user string) { r.refresh(ctx, "", user) }

func (r *Routes) refresh(ctx context.Context, id, owner string) {
	if r == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	r.reading.Lock()
	defer r.reading.Unlock()
	t, err := r.read(ctx, id, owner)
	if err != nil && r.Log != nil {
		r.Log.Error("service routes: reading a tenant failed; its ports are unreachable until the next full read", "tenant", id, "owner", owner, "err", err)
	}
	key := core.IDKey(id)
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.loaded {
		return // the first full read is still to come
	}
	maps.DeleteFunc(r.byKey, func(k string, rt route) bool { return k == key || (owner != "" && rt.owner == owner) })
	if err == nil {
		maps.Copy(r.byKey, t)
	}
}

// read reads the reachable tenants, all of them for id and owner "", in one
// statement: ports and keys are of the same moment.
func (r *Routes) read(ctx context.Context, id, owner string) (map[string]route, error) {
	rows, err := r.DB.Pool.Query(ctx, `SELECT t.id, t.service_ports, r.spec->'gateway'->>'egressAddress', COALESCE(t.owner_user_id, ''), u.disabled_at IS NOT NULL,
		(SELECT COALESCE(jsonb_object_agg(encode(k.digest, 'hex'), k.id), '{}') FROM meridian_keys k WHERE k.tenant_id = t.id),
 ARRAY(SELECT port FROM meridian_ports WHERE tenant_id=t.id
 UNION SELECT jsonb_array_elements_text(r.spec->'work'->'meridianPorts')::int), r.spec->'work'->'meridian', COALESCE(t.meridian_ready_inc,0),
 COALESCE((r.spec->'work'->>'incarnation')::bigint,0), t.host, sk.ciphertext, sk.nonce, COALESCE(sk.key_id,''),d.expires_at
		FROM tenants t JOIN resources r ON r.host = t.host AND r.kind = 'Tenant' AND r.name = t.id AND r.deleted_at IS NULL
		LEFT JOIN users u ON u.id = t.owner_user_id LEFT JOIN tenant_terms d ON d.tenant_id=t.id
 LEFT JOIN secrets sk ON sk.host=t.host AND sk.name='meridian-'||t.id AND sk.type='MeridianKey'
 AND sk.version=(r.spec->'work'->'meridian'->'key'->>'version')::bigint AND sk.purged_at IS NULL
		WHERE ($1 = '' OR t.id = $1) AND ($2 = '' OR t.owner_user_id = $2) AND t.service_ports <> '[]'::jsonb AND t.delivered_at IS NOT NULL AND t.purged_at IS NULL
		AND (d.state IS NULL OR d.state='Active') AND r.held_reason IS NULL AND t.phase NOT IN ('PendingDeletion', 'Deleting', 'Deleted', 'Purged') AND r.spec->>'state' = 'Present'`, id, owner)
	if err != nil {
		return nil, err
	}
	out := map[string]route{}
	var tid, egress, user string
	var disabled bool
	var until *time.Time
	var ports []ServicePort
	var reserved []int
	var m *resources.MeridianSpec
	var ready, inc int64
	var sk pg.Secret
	var keys map[string]string
	_, err = pgx.ForEachRow(rows, []any{&tid, &ports, &egress, &user, &disabled, &keys, &reserved, &m, &ready, &inc, &sk.Host, &sk.Ciphertext, &sk.Nonce, &sk.KeyID, &until}, func() error {
		p, err := netip.ParsePrefix(egress)
		if err != nil {
			return fmt.Errorf("tenant %s: egress address: %w", tid, err)
		}
		rt := route{until: until, gateway: p.Addr(), owner: user, keys: keys}
		if m != nil && m.Key.Name == core.MeridianSecretName(tid) && inc > 0 && inc == ready && r.Vault != nil && sk.KeyID != "" {
			sk.Name, sk.Version = m.Key.Name, m.Key.Version
			var body struct {
				Type string                    `json:"type"`
				Data resources.MeridianKeyData `json:"data"`
			}
			raw, err := secrets.Open(r.Vault, sk)
			if err == nil && json.Unmarshal(raw, &body) == nil && body.Type == resources.SecretMeridianKey &&
				body.Data.Name == m.OriginName(tid, egress, inc) && body.Data.ValidDelivery() {
				body.Data.PrivateKey, body.Data.Cert = "", ""
				rt.origin = body.Data
				rt.tag = body.Data.Name
			}
			clear(raw)
		}
		rt.ports = slices.DeleteFunc(ports, func(p ServicePort) bool {
			if p.Held {
				return true
			}
			if !p.Meridian {
				return slices.Contains(reserved, p.Port) || m != nil && p.Port == m.Port
			}
			return p.Frozen || disabled || p.Protocol != ProtocolHTTP || p.PlainHTTP || m != nil && (m.Port != p.Port || rt.tag == "")
		})
		out[core.IDKey(tid)] = rt
		ports, keys = nil, nil
		return nil
	})
	return out, err
}
