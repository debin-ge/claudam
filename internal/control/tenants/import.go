package tenants

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"claudam/internal/control/proxies"
	"claudam/internal/core"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// ReasonImported is the phase reason of a tenant brought back by a
// takeover until its status is derived (03 §3.7).
const ReasonImported = "ImportedByTakeover"

// ErrImportConflict means an imported tenant cannot be recorded: its slot
// or proxy belongs to another tenant in the database.
var ErrImportConflict = errors.New("import conflict")

// ProxyChange is one proxy re-check of a takeover (09 §3.1 step 5).
type ProxyChange struct {
	Tenant string `json:"tenant"`
	Proxy  string `json:"proxy"`
	Change string `json:"change"`
}

// Import records the control-plane side of a Tenant the agent holds at a
// newer generation (03 §3.7): the id, the slot, the tenants row, the proxy
// the spec uses and the service ports it opens. The resources row is written by the caller. It
// returns the proxy changes; ErrImportConflict leaves tx unchanged for the
// caller to roll back.
func Import(ctx context.Context, tx pgx.Tx, host, id string, specBytes []byte) ([]ProxyChange, error) {
	var spec struct {
		Slot    int                `json:"slot"`
		Work    resources.WorkSpec `json:"work"`
		Gateway struct {
			Proxy struct {
				Address string `json:"address"`
				Port    int    `json:"port"`
			} `json:"proxy"`
			Services struct {
				Ports []int `json:"ports"`
			} `json:"services"`
		} `json:"gateway"`
	}
	if err := json.Unmarshal(specBytes, &spec); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO id_registry (id_lower, id) VALUES ($1, $2) ON CONFLICT DO NOTHING`, core.IDKey(id), id); err != nil {
		return nil, err
	}
	// The slot.
	var holder *string
	if err := tx.QueryRow(ctx, `SELECT tenant_id FROM slots WHERE host = $1 AND slot = $2 FOR UPDATE`, host, spec.Slot).Scan(&holder); err != nil {
		return nil, fmt.Errorf("slot %d on %s: %w", spec.Slot, host, err)
	}
	if holder != nil && *holder != id {
		return nil, fmt.Errorf("%w: slot %d belongs to %s", ErrImportConflict, spec.Slot, *holder)
	}
	// The proxy the spec uses.
	var changes []ProxyChange
	endpoint := fmt.Sprintf("%s:%d", spec.Gateway.Proxy.Address, spec.Gateway.Proxy.Port)
	var pid *int64
	var pstate string
	var ptenant *string
	err := tx.QueryRow(ctx, `SELECT id, state, tenant_id FROM proxies WHERE address = $1::inet AND port = $2 FOR UPDATE`,
		spec.Gateway.Proxy.Address, spec.Gateway.Proxy.Port).Scan(&pid, &pstate, &ptenant)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		pid = nil
		changes = append(changes, ProxyChange{Tenant: id, Proxy: endpoint, Change: "NotInPool"})
	case err != nil:
		return nil, err
	case pstate == proxies.Assigned && ptenant != nil && *ptenant != id:
		return nil, fmt.Errorf("%w: proxy %s is assigned to %s", ErrImportConflict, endpoint, *ptenant)
	}
	if pid != nil {
		// A blocked tenant may still own a failed proxy. Recheck after
		// acquiring the proxy lock so a concurrent import is visible.
		var owner string
		err = tx.QueryRow(ctx, `SELECT id FROM tenants
			WHERE proxy_id = $1 AND purged_at IS NULL AND id <> $2 LIMIT 1`, *pid, id).Scan(&owner)
		if err == nil {
			return nil, fmt.Errorf("%w: proxy %s is in use by %s", ErrImportConflict, endpoint, owner)
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
	}

	t, err := Lock(ctx, tx, id)
	switch {
	case errors.Is(err, pg.ErrNotFound):
		if _, err := tx.Exec(ctx, `INSERT INTO tenants (id, host, slot, phase, phase_reason, proxy_id, delivered_at, note)
			VALUES ($1, $2, $3, $4, $5, $6, now(), 'imported by takeover')`, id, host, spec.Slot, Declared, ReasonImported, pid); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO tenant_history (tenant_id, from_phase, to_phase, reason) VALUES ($1, '', $2, $3)`,
			id, Declared, ReasonImported); err != nil {
			return nil, err
		}
	case err != nil:
		return nil, err
	default:
		// A purged tenant's old proxy may already belong to a new tenant.
		if t.PurgedAt == nil && t.ProxyID != nil && (pid == nil || *t.ProxyID != *pid) {
			// The tenant moved to another proxy after the backup: the old
			// one is no longer used; leave it for the operator to check.
			changed, err := proxies.Release(ctx, tx, *t.ProxyID, t.ID, proxies.Suspect, "takeover: the tenant uses another proxy", nil)
			if err != nil {
				return nil, err
			}
			if changed {
				changes = append(changes, ProxyChange{Tenant: id, Proxy: fmt.Sprintf("#%d", *t.ProxyID), Change: "OldProxySuspect"})
			}
		}
		if t.Slot != nil && (*t.Slot != spec.Slot || t.HostName() != host) {
			if _, err := tx.Exec(ctx, `UPDATE slots SET tenant_id = NULL, released_at = now() WHERE host = $1 AND slot = $2 AND tenant_id = $3`,
				t.HostName(), *t.Slot, id); err != nil {
				return nil, err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE tenants SET host = $2, slot = $3, proxy_id = $4, purged_at = NULL, updated_at = now() WHERE id = $1`,
			id, host, spec.Slot, pid); err != nil {
			return nil, err
		}
		if t.PurgedAt != nil || t.Phase == Purged {
			t.PurgedAt = nil
			if err := SetPhase(ctx, tx, &t, Declared, ReasonImported, 0); err != nil {
				return nil, err
			}
		}
	}
	// Reconstruct reservations even for ports closed before the backup.
	if len(spec.Work.MeridianPorts) > 0 {
		t.ID = id
		if err := EnableMeridianProtection(ctx, tx, &t); err != nil {
			return nil, err
		}
		for _, port := range spec.Work.MeridianPorts {
			if err := reserveMeridian(ctx, tx, id, port, spec.Work.Incarnation); err != nil {
				return nil, err
			}
		}
	}
	if m := spec.Work.Meridian; m != nil {
		if err := reserveMeridian(ctx, tx, id, m.Port, spec.Work.Incarnation); err != nil {
			return nil, err
		}
	}
	if want := mergeServices(t.Services, spec.Gateway.Services.Ports); !slices.Equal(want, t.Services) {
		if err := setServices(ctx, tx, id, want); err != nil {
			return nil, err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE slots SET tenant_id = $3, released_at = NULL WHERE host = $1 AND slot = $2`, host, spec.Slot, id); err != nil {
		return nil, err
	}
	if pid != nil && !(pstate == proxies.Assigned && ptenant != nil && *ptenant == id) {
		if _, err := tx.Exec(ctx, `UPDATE proxies SET tenant_id = $2, egress_ip = NULL, last_checked_at = NULL WHERE id = $1`, *pid, id); err != nil {
			return nil, err
		}
		if err := proxies.Transition(ctx, tx, *pid, proxies.Assigned, "takeover: in use by "+id, nil); err != nil {
			return nil, err
		}
		changes = append(changes, ProxyChange{Tenant: id, Proxy: endpoint, Change: pstate + "->Assigned"})
	}
	return changes, nil
}
