package sync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	gosync "sync"

	"github.com/jackc/pgx/v5"

	"claudam/internal/control/agentclient"
	"claudam/internal/control/keys"
	"claudam/internal/core"
	"claudam/internal/faults"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// TakeoverPendingPrefix starts the write block of a host whose takeover is
// not done yet (05 §2.2, 03 §3.7).
const TakeoverPendingPrefix = "takeover pending"

// HeldReason marks a resource the database has and the agent does not.
const HeldReason = "takeover: not on the agent; resend or drop"

// Takeover states of one host.
const (
	TakeoverDone    = "done"
	TakeoverOffline = "offline"
	TakeoverError   = "error"
)

// ResourceRef names one resource of a takeover result.
type ResourceRef struct {
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	Generation int64  `json:"generation"`
}

// ImportConflict is a resource the agent holds that could not be recorded.
type ImportConflict struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// HostTakeover is the result of one host (03 §3.7).
type HostTakeover struct {
	Host  string `json:"host"`
	State string `json:"state"`
	Error string `json:"error,omitempty"`
	// AgentEpoch is the agent's epoch when it refused this takeover as
	// stale; the next takeover starts above it (03 §3.7).
	AgentEpoch      int64            `json:"agentEpoch,omitempty"`
	AgentEpochLabel string           `json:"agentEpochLabel,omitempty"`
	Reseeded        bool             `json:"reseeded,omitempty"`
	Imported        []ResourceRef    `json:"imported"`
	Held            []ResourceRef    `json:"held"`
	Purged          []ResourceRef    `json:"purged"`
	Conflicts       []ImportConflict `json:"conflicts"`
	Proxies         []any            `json:"proxies"`
}

func newHostTakeover(host string) HostTakeover {
	return HostTakeover{Host: host, Imported: []ResourceRef{}, Held: []ResourceRef{}, Purged: []ResourceRef{},
		Conflicts: []ImportConflict{}, Proxies: []any{}}
}

// hostLock serializes reconciliation and takeover of one host.
func (s *Syncer) hostLock(host string) *gosync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.locks == nil {
		s.locks = map[string]*gosync.Mutex{}
	}
	if s.locks[host] == nil {
		s.locks[host] = &gosync.Mutex{}
	}
	return s.locks[host]
}

// TakeoverHost runs the per-host part of a takeover now (03 §3.7). The
// instance epoch must already be the new one. A host that cannot be
// reached stays write-blocked; its session finishes the takeover once it
// connects.
func (s *Syncer) TakeoverHost(ctx context.Context, host, reason string) HostTakeover {
	c, err := s.Client(ctx, host)
	if err != nil {
		r := newHostTakeover(host)
		r.State, r.Error = TakeoverError, err.Error()
		return r
	}
	defer c.Close()
	l := s.hostLock(host)
	l.Lock()
	defer l.Unlock()
	r := s.takeoverHost(ctx, c, host, reason)
	s.Kick(host)
	return r
}

// takeoverHost does the work under the host lock.
func (s *Syncer) takeoverHost(ctx context.Context, c *agentclient.Client, host, reason string) HostTakeover {
	r := newHostTakeover(host)
	fail := func(err error) HostTakeover {
		r.State, r.Error = TakeoverError, err.Error()
		var ae *agentclient.Error
		if !errors.As(err, &ae) && ctx.Err() == nil {
			r.State = TakeoverOffline
		}
		if ae != nil && ae.Code == resources.CodeStaleController {
			if e, ok := epochOf(ae.Details["epoch"]); ok {
				r.AgentEpoch, r.AgentEpochLabel = e, keys.EpochLabel(e)
			}
		}
		return r
	}
	db := s.cfg.DB
	inst := s.cfg.Keys.Inst()
	m, err := c.Takeover(ctx, inst.ControllerID, inst.Epoch, reason)
	if err != nil {
		return fail(err)
	}
	faults.Point("takeover:host-announced")
	a, err := db.GetAgent(ctx, host)
	if err != nil {
		return fail(err)
	}
	if a.StoreID != "" && a.StoreID != m.StoreID {
		// A new agent store: everything is resent (03 §3.5); nothing to
		// import and nothing to hold.
		if _, err := db.ResetForReseed(ctx, host, m.StoreID); err != nil {
			return fail(err)
		}
		r.Reseeded = true
		if err := db.SetWriteBlocked(ctx, host, nil); err != nil {
			return fail(err)
		}
		r.State = TakeoverDone
		return r
	}

	dbRes, err := db.ListResources(ctx, host)
	if err != nil {
		return fail(err)
	}
	inDB := map[key]pg.Resource{}
	for _, x := range dbRes {
		inDB[key{x.Kind, x.Name}] = x
	}
	onAgent := map[key]bool{}
	type pulled struct {
		kind, name string
		v          agentclient.ResourceView
	}
	var views []pulled
	for _, ar := range m.Resources {
		k := key{ar.Kind, ar.Name}
		onAgent[k] = true
		x, ok := inDB[k]
		if ok && x.DeletedAt == nil && (x.Generation > ar.Generation || (x.Generation == ar.Generation && x.SpecDigest == ar.SpecDigest)) {
			continue
		}
		v, err := c.GetResource(ctx, ar.Kind, ar.Name)
		if err != nil {
			return fail(err)
		}
		views = append(views, pulled{ar.Kind, ar.Name, v})
	}
	// Tenants before the access point that references them (03 §3.7).
	slices.SortStableFunc(views, func(a, b pulled) int { return pg.KindOrder(a.kind) - pg.KindOrder(b.kind) })
	tomb := map[key]bool{}
	for _, t := range m.Tombstones {
		tomb[key{t.Kind, t.Name}] = true
	}

	// Tombstones first (03 §3.7): a tenant deleted after the backup gives
	// up its slot and proxy before the imports, which may reuse them.
	var marked []key
	err = db.Tx(ctx, func(tx pgx.Tx) error {
		marked = nil
		for _, x := range dbRes {
			k := key{x.Kind, x.Name}
			if x.DeletedAt != nil || onAgent[k] || !tomb[k] {
				continue
			}
			if _, err := tx.Exec(ctx, `UPDATE resources SET deleted_at = COALESCE(deleted_at, now()), held_reason = NULL
				WHERE host = $1 AND kind = $2 AND name = $3`, host, x.Kind, x.Name); err != nil {
				return err
			}
			marked = append(marked, k)
		}
		return nil
	})
	if err != nil {
		return fail(err)
	}
	// Tenants recorded as purged whose slot and proxy are still taken:
	// marked just now, or earlier by a read-only session or before a crash.
	unreleased, err := s.unreleasedTenants(ctx, host)
	if err != nil {
		return fail(err)
	}
	purgedSeen := map[key]bool{}
	addPurged := func(k key) {
		if !purgedSeen[k] {
			purgedSeen[k] = true
			r.Purged = append(r.Purged, ResourceRef{k.kind, k.name, inDB[k].Generation})
		}
	}
	for _, k := range marked {
		addPurged(k)
	}
	for _, n := range unreleased {
		addPurged(key{resources.KindTenant, n})
	}
	if s.cfg.Hooks.OnPurged != nil {
		// OnPurged is idempotent: run it for every tombstoned resource
		// the database knows, and for the unreleased tenants.
		release := map[key]bool{}
		for _, x := range dbRes {
			if k := (key{x.Kind, x.Name}); tomb[k] && !onAgent[k] {
				release[k] = true
			}
		}
		for _, n := range unreleased {
			release[key{resources.KindTenant, n}] = true
		}
		ks := make([]key, 0, len(release))
		for k := range release {
			ks = append(ks, k)
		}
		slices.SortFunc(ks, func(a, b key) int { return strings.Compare(a.kind+"/"+a.name, b.kind+"/"+b.name) })
		for _, k := range ks {
			if err := s.cfg.Hooks.OnPurged(ctx, host, k.kind, k.name); err != nil {
				return fail(err)
			}
		}
	}

	err = db.Tx(ctx, func(tx pgx.Tx) error {
		r.Imported, r.Held, r.Conflicts, r.Proxies = r.Imported[:0], r.Held[:0], r.Conflicts[:0], r.Proxies[:0]
		for _, p := range views {
			kind, name, v := p.kind, p.name, p.v
			gen := v.Metadata.Generation
			sp, err := tx.Begin(ctx)
			if err != nil {
				return err
			}
			if err := pg.ImportResource(ctx, sp, host, kind, name, gen, v.Spec, v.SpecDigest); err != nil {
				_ = sp.Rollback(ctx)
				r.Conflicts = append(r.Conflicts, ImportConflict{Kind: kind, Name: name, Reason: err.Error()})
				continue
			}
			var notes []any
			if s.cfg.Hooks.OnImport != nil {
				n, conflict, err := s.cfg.Hooks.OnImport(ctx, sp, host, kind, name, v.Spec)
				if err != nil {
					_ = sp.Rollback(ctx)
					return err
				}
				if conflict != "" {
					if err := sp.Rollback(ctx); err != nil {
						return err
					}
					r.Conflicts = append(r.Conflicts, ImportConflict{Kind: kind, Name: name, Reason: conflict})
					continue
				}
				notes = n
			}
			if err := sp.Commit(ctx); err != nil {
				return err
			}
			r.Imported = append(r.Imported, ResourceRef{kind, name, gen})
			r.Proxies = append(r.Proxies, notes...)
		}
		for _, ar := range m.Resources {
			x, ok := inDB[key{ar.Kind, ar.Name}]
			if !ok {
				continue
			}
			switch {
			case x.Generation == ar.Generation && x.SpecDigest == ar.SpecDigest:
				if _, err := tx.Exec(ctx, `UPDATE resources SET delivered_generation = GREATEST(delivered_generation, generation), held_reason = NULL
					WHERE host = $1 AND kind = $2 AND name = $3`, host, ar.Kind, ar.Name); err != nil {
					return err
				}
			case x.Generation > ar.Generation:
				if _, err := tx.Exec(ctx, `UPDATE resources SET delivered_generation = LEAST(delivered_generation, $4), held_reason = NULL
					WHERE host = $1 AND kind = $2 AND name = $3`, host, ar.Kind, ar.Name, ar.Generation); err != nil {
					return err
				}
			}
		}
		for _, x := range dbRes {
			k := key{x.Kind, x.Name}
			if x.DeletedAt != nil || onAgent[k] || tomb[k] {
				continue
			}
			if _, err := tx.Exec(ctx, `UPDATE resources SET held_reason = $4 WHERE host = $1 AND kind = $2 AND name = $3`,
				host, x.Kind, x.Name, HeldReason); err != nil {
				return err
			}
			r.Held = append(r.Held, ResourceRef{x.Kind, x.Name, x.Generation})
		}
		// Tenant and access point names the agent has purged are never
		// issued again.
		for _, t := range m.Tombstones {
			switch t.Kind {
			case resources.KindTenant:
				if _, err := tx.Exec(ctx, `INSERT INTO id_registry (id_lower, id) VALUES ($1, $2) ON CONFLICT DO NOTHING`,
					core.IDKey(t.Name), t.Name); err != nil {
					return err
				}
			case resources.KindAccessPoint:
				if err := pg.ReserveAccessPointName(ctx, tx, host, t.Name); err != nil {
					return err
				}
			}
		}
		// Secret versions issued after the backup: reserve the numbers
		// (no content; the agent keeps its copy), so new versions go above.
		have := map[string]bool{}
		for _, sv := range m.Secrets {
			have[sv.Name+"/"+strconv.FormatInt(sv.Version, 10)] = true
			if _, err := tx.Exec(ctx, `INSERT INTO secrets (host, name, version, type, ciphertext, nonce, key_id, delivered, purged_at)
				VALUES ($1, $2, $3, $4, ''::bytea, ''::bytea, '', true, now()) ON CONFLICT DO NOTHING`,
				host, sv.Name, sv.Version, sv.Type); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE secrets SET delivered = false WHERE host = $1 AND delivered AND purged_at IS NULL
			AND NOT (name || '/' || version::text = ANY($2))`, host, keysOf(have)); err != nil {
			return err
		}
		faults.Point("takeover:host-pre-commit")
		_, err := tx.Exec(ctx, `UPDATE agents SET store_id = $2, write_blocked_reason = NULL, last_reconcile_at = now(),
			last_reconcile_result = 'ok' WHERE host = $1`, host, m.StoreID)
		return err
	})
	if err != nil {
		return fail(err)
	}
	if s.cfg.Hooks.AfterTakeover != nil {
		s.cfg.Hooks.AfterTakeover(ctx, host)
	}
	if err := s.pullAllStatus(ctx, c, host, m.StoreID); err != nil {
		return fail(err)
	}
	r.State = TakeoverDone
	return r
}

// pullAllStatus reads every resource's current status from sequence 0, so
// imported resources get their status and phases are derived.
func (s *Syncer) pullAllStatus(ctx context.Context, c *agentclient.Client, host, storeID string) error {
	var since int64
	for i := 0; i < 1000; i++ {
		ch, err := c.StatusChanges(ctx, storeID, since, 0)
		if err != nil {
			return err
		}
		if len(ch.Items) == 0 {
			return nil
		}
		items := make([]pg.StatusItem, 0, len(ch.Items))
		for _, it := range ch.Items {
			var cs resources.CommonStatus
			_ = json.Unmarshal(it.Status, &cs)
			items = append(items, pg.StatusItem{Kind: it.Kind, Name: it.Name, Generation: it.Generation, StatusSeq: it.StatusSeq,
				ObservedGeneration: cs.ObservedGeneration, Phase: cs.Phase, Status: it.Status})
		}
		err = s.cfg.DB.ApplyStatusBatch(ctx, host, storeID, ch.Seq, items, func(tx pgx.Tx) error {
			if s.cfg.Hooks.OnStatus != nil {
				return s.cfg.Hooks.OnStatus(ctx, tx, host, items)
			}
			return nil
		})
		if s.cfg.Hooks.AfterStatus != nil {
			s.cfg.Hooks.AfterStatus(ctx, host, err == nil)
		}
		if err != nil {
			return err
		}
		if ch.Seq <= since {
			return nil
		}
		since = ch.Seq
	}
	return fmt.Errorf("status of %s did not settle", host)
}

// pendingTakeover reports whether the host still waits for its takeover.
func pendingTakeover(a pg.Agent) bool {
	return a.WriteBlockedReason != nil && strings.HasPrefix(*a.WriteBlockedReason, TakeoverPendingPrefix)
}
