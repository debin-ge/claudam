package tenants

import (
	"context"
	"fmt"
	"log/slog"
	"net/netip"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"claudam/internal/core"
	"claudam/internal/store/pg"
)

// Routes is the table GET /internal/service-route answers from (03 §4.11):
// the tenants whose ports can be reached now, by the lower-case form of
// their id. Requests never read the database; the table is read from it at
// the start, after every change to a tenant's ports or existence, and once
// a minute in case something was missed. A nil *Routes has no table.
type Routes struct {
	DB  *pg.DB
	Log *slog.Logger

	// reading is held from the query to the store, so that of two changes
	// the read that saw the later one is stored last.
	reading sync.Mutex

	mu     sync.RWMutex
	loaded bool
	byKey  map[string]route
}

type route struct {
	gateway netip.Addr
	ports   []ServicePort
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

// Lookup finds an open port: the address its gateway answers on and the
// port's settings.
func (r *Routes) Lookup(idKey string, port int) (netip.AddrPort, ServicePort, bool) {
	if r == nil {
		return netip.AddrPort{}, ServicePort{}, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	t, ok := r.byKey[idKey]
	if !ok {
		return netip.AddrPort{}, ServicePort{}, false
	}
	p, ok := portIn(t.ports, port)
	if !ok {
		return netip.AddrPort{}, ServicePort{}, false
	}
	return netip.AddrPortFrom(t.gateway, uint16(port)), p, true
}

// Reload reads the whole table.
func (r *Routes) Reload(ctx context.Context) error {
	if r == nil {
		return nil
	}
	r.reading.Lock()
	defer r.reading.Unlock()
	t, err := r.read(ctx, "")
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.byKey, r.loaded = t, true
	r.mu.Unlock()
	return nil
}

// Refresh reads one tenant again after a transaction that changed it was
// committed. It does not stop with the request that made the change. If the
// read fails, the tenant is taken out: a port that was just closed must not
// stay reachable; the next Reload brings back what is still open.
func (r *Routes) Refresh(ctx context.Context, id string) {
	if r == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	r.reading.Lock()
	defer r.reading.Unlock()
	t, err := r.read(ctx, id)
	if err != nil && r.Log != nil {
		r.Log.Error("service routes: reading a tenant failed; its ports are unreachable until the next full read", "tenant", id, "err", err)
	}
	key := core.IDKey(id)
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.loaded {
		return // the first full read is still to come
	}
	if rt, ok := t[key]; ok && err == nil {
		r.byKey[key] = rt
	} else {
		delete(r.byKey, key)
	}
}

// read reads the reachable tenants, all of them for id "".
func (r *Routes) read(ctx context.Context, id string) (map[string]route, error) {
	rows, err := r.DB.Pool.Query(ctx, `SELECT t.id, t.service_ports, r.spec->'gateway'->>'egressAddress'
		FROM tenants t JOIN resources r ON r.host = t.host AND r.kind = 'Tenant' AND r.name = t.id AND r.deleted_at IS NULL
		WHERE ($1 = '' OR t.id = $1) AND t.service_ports <> '[]'::jsonb AND t.delivered_at IS NOT NULL AND t.purged_at IS NULL
		AND t.phase NOT IN ('PendingDeletion', 'Deleting', 'Deleted', 'Purged') AND r.spec->>'state' = 'Present'`, id)
	if err != nil {
		return nil, err
	}
	out := map[string]route{}
	var tid, egress string
	var ports []ServicePort
	_, err = pgx.ForEachRow(rows, []any{&tid, &ports, &egress}, func() error {
		p, err := netip.ParsePrefix(egress)
		if err != nil {
			return fmt.Errorf("tenant %s: egress address: %w", tid, err)
		}
		out[core.IDKey(tid)] = route{gateway: p.Addr(), ports: ports}
		ports = nil
		return nil
	})
	return out, err
}
