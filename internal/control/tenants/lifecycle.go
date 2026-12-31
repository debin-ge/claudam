package tenants

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"claudam/internal/agent/vault"
	"claudam/internal/control/proxies"
	"claudam/internal/control/software"
	"claudam/internal/core"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// Service runs tenant changes requested by the operator or the jobs.
type Service struct {
	DB    *pg.DB
	Vault *vault.Vault
	Log   *slog.Logger
	// Kick wakes the host's delivery loop.
	Kick func(host string)
	// Now is the wall clock (delete grace is shown to the operator as a
	// time; tests override it).
	Now func() time.Time
	// ServiceDomain is CLAUDAM_SERVICE_DOMAIN; empty: work VM ports cannot
	// be opened. Routes is told of every change to what can be reached.
	ServiceDomain string
	Routes        *Routes

	holder *Holder // set by For
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) kick(host string) {
	if s.Kick != nil && host != "" {
		s.Kick(host)
	}
}

// ProxyChoice picks the next proxy: a given Free proxy, or the pool's next.
type ProxyChoice struct {
	Auto bool
	ID   int64
}

// SwapProxy assigns a new proxy in spec (in memory) and the tenants row,
// writes a new proxy-<id> secret version and releases the old proxy as
// releaseAs. The caller stores the spec.
func SwapProxy(ctx context.Context, tx pgx.Tx, v *vault.Vault, t *Tenant, spec *resources.TenantSpec, choice ProxyChoice,
	releaseAs, reason string, details any) (proxies.Proxy, error) {
	var np proxies.Proxy
	var err error
	if choice.Auto {
		np, err = proxies.Take(ctx, tx, t.ID)
	} else {
		np, err = proxies.Assign(ctx, tx, choice.ID, t.ID)
	}
	if err != nil {
		return np, err
	}
	if t.ProxyID != nil {
		if _, err := proxies.Release(ctx, tx, *t.ProxyID, t.ID, releaseAs, reason, details); err != nil {
			return np, err
		}
	}
	ver, err := StoreProxySecret(ctx, tx, v, t.HostName(), t.ID, np)
	if err != nil {
		return np, err
	}
	spec.Gateway.Proxy = resources.ProxySpec{Address: np.Address, Port: np.Port, UDP: true,
		Credentials: resources.SecretRef{Name: core.ProxySecretName(t.ID), Version: ver}}
	if _, err := tx.Exec(ctx, `UPDATE tenants SET proxy_id = $2, updated_at = now() WHERE id = $1`, t.ID, np.ID); err != nil {
		return np, err
	}
	id := np.ID
	t.ProxyID = &id
	return np, nil
}

// changeable refuses changes to tenants without a live spec.
func changeable(t Tenant) error {
	switch t.Phase {
	case Unschedulable:
		return resources.Errf(resources.CodeConflict, "tenant %s is not scheduled yet", t.ID)
	case PendingDeletion, Deleting, Deleted, Purged:
		return resources.Errf(resources.CodeConflict, "tenant %s is %s", t.ID, t.Phase)
	}
	return nil
}

// afterChange moves a settled tenant to Updating when its spec changed
// (01 §5.6).
func afterChange(ctx context.Context, tx pgx.Tx, t *Tenant, oldGen, newGen int64) error {
	if newGen == oldGen {
		return nil
	}
	switch t.Phase {
	case Ready, Degraded, Blocked, Failed:
		return SetPhase(ctx, tx, t, Updating, "", newGen)
	}
	return nil
}

// update runs fn on a locked tenant with its spec and stores the result.
// With accounts set it also recomputes the host's access point accounts
// (03 §3.2a) in the same transaction.
func (s *Service) update(ctx context.Context, id string, accounts bool, fn func(tx pgx.Tx, t *Tenant, spec *resources.TenantSpec) error) (int64, error) {
	var gen int64
	var host string
	err := s.DB.Tx(ctx, func(tx pgx.Tx) error {
		t, err := Lock(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := changeable(t); err != nil {
			return err
		}
		host = t.HostName()
		r, spec, err := LoadSpec(ctx, tx, host, id)
		if err != nil {
			return err
		}
		if err := fn(tx, &t, &spec); err != nil {
			return err
		}
		if gen, err = PutSpec(ctx, tx, host, id, spec); err != nil {
			return err
		}
		if accounts {
			if _, err := RecomputeAccounts(ctx, tx, s.Vault, host); err != nil {
				return err
			}
		}
		return afterChange(ctx, tx, &t, r.Generation, gen)
	})
	if err == nil {
		s.kick(host)
	}
	return gen, err
}

// Patch is PATCH /api/v1/tenants/{id} (03 §4.6). Nil fields are unchanged.
type Patch struct {
	Proxy      *ProxyChoice
	WorkPower  *string
	DiskLimits *resources.DiskLimitsSpec
	Limits     *resources.LimitsSpec
	// Software replaces the tenant's install items (an empty list: none):
	// the way out for one that does not get through installing. A reset
	// takes all items again (08 rule 5.24).
	Software *[]string
	// Note replaces the note (03 §4.9). It lives in the control plane only
	// and is set in the same transaction as the rest; alone it goes by
	// SetNote, not Apply.
	Note *string
}

// Apply applies a patch; a proxy change releases the old proxy as Used
// (01 §10.5). A list of install items is copied in with the items'
// current content, the same list again included.
func (s *Service) Apply(ctx context.Context, id string, p Patch) (int64, error) {
	gen, err := s.update(ctx, id, false, func(tx pgx.Tx, t *Tenant, spec *resources.TenantSpec) error {
		if p.Software != nil {
			items, err := software.Resolve(ctx, tx, "software", *p.Software)
			if err != nil {
				return err
			}
			// A delivered VM will never run new install items. A PATCH
			// cannot migrate an old VM or redirect an existing credential.
			if m := spec.Work.Meridian; m != nil {
				old, had := resources.MeridianItem(spec.Work.Software, m.Port)
				next, ok := resources.MeridianItem(items, 0)
				if !had || !ok || next.Revision != old.Revision {
					return resources.Errf(resources.CodeConflict, "cannot remove or replace the bound Meridian installer").WithDetail("reason", ReasonMeridianPort)
				}
			}
			if resources.NeedsMeridianKey(items) {
				m := spec.Work.Meridian
				current, ok := meridianPort(t.Services)
				if t.DeliveredAt != nil && (m == nil || !ok || m.Port != current.Port) {
					return resources.Errf(resources.CodeConflict, "managed Meridian requires a work VM reset").WithDetail("reason", ReasonMeridianPort)
				}
			}
			if err := copySoftware(ctx, tx, t, spec, *p.Software, items); err != nil {
				return err
			}
			if err := s.givePort(ctx, tx, t, spec); err != nil {
				return err
			}
		}
		if p.Proxy != nil {
			if _, err := SwapProxy(ctx, tx, s.Vault, t, spec, *p.Proxy, proxies.Used, "Operator", nil); err != nil {
				if errors.Is(err, proxies.ErrNoFreeProxy) {
					return resources.Errf(resources.CodeConflict, "the proxy pool has no Free proxy")
				}
				return err
			}
		}
		if p.WorkPower != nil {
			term, err := pg.ReadTerm(ctx, tx, id, s.now())
			if err != nil {
				return err
			}
			switch {
			case !term.Paused():
				spec.Work.Power = *p.WorkPower
			case term.CountdownPaused && *p.WorkPower != resources.PowerStopped:
				if err := liftStop(ctx, tx, *t, *p.WorkPower, s.now().UTC()); err != nil {
					return err
				}
			default:
				return resources.Errf(resources.CodeConflict, "the paid term is suspended")
			}
		}
		if p.DiskLimits != nil {
			spec.Work.DiskLimits = *p.DiskLimits
		}
		if p.Limits != nil {
			spec.Gateway.Limits = *p.Limits
		}
		if p.Note != nil {
			return SetNote(ctx, tx, id, *p.Note)
		}
		return nil
	})
	if err == nil && p.Software != nil {
		s.Routes.Refresh(ctx, id) // an item may have opened a port
	}
	return gen, err
}

// copySoftware replaces t's list with names and puts the items' content
// into spec (05 §2.6). A non-empty list needs the host's agent at
// revision 3: 409 Conflict with details.reason AgentTooOld otherwise.
func copySoftware(ctx context.Context, tx pgx.Tx, t *Tenant, spec *resources.TenantSpec, names []string, items []resources.SoftwareItem) error {
	if len(items) > 0 {
		var rev int
		err := tx.QueryRow(ctx, `SELECT schema_revision FROM agents WHERE host = $1`, t.HostName()).Scan(&rev)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		minRev := resources.RevisionWorkSoftware
		if resources.NeedsMeridianKey(items) {
			minRev = resources.RevisionMeridian
		}
		if rev < minRev {
			return resources.Errf(resources.CodeConflict, "the agent on %s is at schema revision %d; install items need %d",
				t.HostName(), rev, minRev).WithDetail("reason", ReasonAgentTooOld)
		}
	}
	spec.Work.Software = declaredSoftware(items)
	return SetSoftware(ctx, tx, t, names)
}

// templateOK checks that name is a Present template of host with role.
func templateOK(ctx context.Context, tx pgx.Tx, host, name, role string) error {
	var b []byte
	err := tx.QueryRow(ctx, `SELECT spec_bytes FROM resources WHERE host = $1 AND kind = 'Template' AND name = $2 AND deleted_at IS NULL`, host, name).Scan(&b)
	if errors.Is(err, pgx.ErrNoRows) {
		return resources.Errf(resources.CodeNotFound, "no template %s on %s", name, host)
	}
	if err != nil {
		return err
	}
	var ts resources.TemplateSpec
	if err := json.Unmarshal(b, &ts); err != nil {
		return err
	}
	if ts.Role != role || ts.State != resources.StatePresent {
		return resources.Errf(resources.CodeSchemaInvalidValue, "template %s is not a present %s template", name, role).WithDetail("field", "template")
	}
	return nil
}

// RebuildGateway raises the gateway incarnation (03 §4.6), optionally with
// another template: with ports open, one that can serve them.
func (s *Service) RebuildGateway(ctx context.Context, id, template string) (int64, error) {
	return s.update(ctx, id, false, func(tx pgx.Tx, t *Tenant, spec *resources.TenantSpec) error {
		if template != "" {
			if err := templateOK(ctx, tx, t.HostName(), template, resources.RoleGateway); err != nil {
				return err
			}
			if len(t.Services) > 0 {
				ok, err := TemplateServesPorts(ctx, tx, t.HostName(), template)
				if err != nil {
					return err
				}
				if !ok {
					return resources.Errf(resources.CodeConflict, "tenant %s has ports open and gateways from %s cannot serve them; close the ports first or use a newer template", id, template).
						WithDetail("reason", ReasonGatewayTemplateTooOld).WithDetail("template", template)
				}
			}
			spec.Templates.Gateway = template
		}
		spec.Gateway.Incarnation++
		return nil
	})
}

// ResetWork raises the work incarnation with a new root password (03
// §4.6); the agent counts it against the delete quota. The tenant's
// account leaves the access point until the new work VM's host key is
// stored. The install items are copied in again with their current
// content: all there are now, whatever the tenant had (08 rule 5.24). The
// Meridian keys go; the port and its mark stay (docs/13 §5).
func (s *Service) ResetWork(ctx context.Context, id, template string) (int64, error) {
	gen, err := s.update(ctx, id, true, func(tx pgx.Tx, t *Tenant, spec *resources.TenantSpec) error {
		names, items, err := software.All(ctx, tx)
		if err != nil {
			return err
		}
		spec.Work.Incarnation++
		spec.Work.Meridian = nil
		spec.Work.MeridianPorts = nil
		if err := EnableMeridianProtection(ctx, tx, t); err != nil {
			return err
		}
		if err := copySoftware(ctx, tx, t, spec, names, items); err != nil {
			return err
		}
		if err := s.givePort(ctx, tx, t, spec); err != nil {
			return err
		}
		if template != "" {
			if err := templateOK(ctx, tx, t.HostName(), template, resources.RoleWork); err != nil {
				return err
			}
			spec.Templates.Work = template
		}
		pw, err := NewWorkPassword()
		if err != nil {
			return err
		}
		ver, err := StorePasswordSecret(ctx, tx, s.Vault, t.HostName(), t.ID, pw.Hash)
		if err != nil {
			return err
		}
		if err := StoreWorkPassword(ctx, tx, s.Vault, t.ID, pw.Plain); err != nil {
			return err
		}
		spec.Work.RootPasswordHash.Version = ver
		// They were for the Meridian that goes with the old work VM.
		return dropMeridianKeys(ctx, tx, t.ID)
	})
	if err != nil {
		return 0, err
	}
	s.Routes.Refresh(ctx, id)
	return gen, nil
}

// ---------- destroy (01 §4.5, §10.7) ----------

// Destroy starts the deletion. With grace > 0 the tenant waits in
// PendingDeletion with its work VM stopped; grace 0 deletes at once. An
// Unschedulable tenant has nothing on any host and is purged directly.
func (s *Service) Destroy(ctx context.Context, id string, grace time.Duration) (Tenant, error) {
	return s.destroy(ctx, id, grace, byOperator)
}

// Who starts a deletion. Each has its own conditions, looked at with the
// tenant locked.
type destroyer int

const (
	byOperator destroyer = iota
	byExpiry             // the paid term and its retention ran out
	byRefund             // paid back before the first delivery
)

func (s *Service) destroy(ctx context.Context, id string, grace time.Duration, by destroyer) (Tenant, error) {
	var out Tenant
	var host string
	err := s.DB.Tx(ctx, func(tx pgx.Tx) error {
		t, err := Lock(ctx, tx, id)
		if err != nil {
			return err
		}
		switch by {
		case byRefund:
			order, err := refundedPurchase(ctx, tx, t)
			if err != nil || order == "" {
				return err
			}
			if err := pg.OrderAudit(ctx, tx, order, "destroyed"); err != nil {
				return err
			}
		case byExpiry:
			ok, err := autoDeleteOK(ctx, tx, t, s.now(), "Suspended")
			if err != nil || !ok || changeable(t) != nil {
				return err
			}
			if _, err = tx.Exec(ctx, `UPDATE tenant_terms SET state='Ending',automatic=true WHERE tenant_id=$1`, id); err != nil {
				return err
			}
		default:
			term, err := pg.ReadTerm(ctx, tx, id, s.now())
			if err != nil {
				return err
			}
			if term != nil && (term.RenewalID != "" || term.State == "Ending" || term.State == "PendingDelivery" && !term.PurchaseClosed) {
				return resources.Errf(resources.CodeConflict, "pending payment, delivery or automatic deletion")
			}
		}
		host = t.HostName()
		switch t.Phase {
		case Purged, Deleted, Deleting:
			out = t
			return nil
		case Unschedulable:
			if _, err := tx.Exec(ctx, `UPDATE tenants SET purged_at = now() WHERE id = $1`, id); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE tenant_terms SET state='Ended' WHERE tenant_id=$1`, id); err != nil {
				return err
			}
			if err := endHandover(ctx, tx, id); err != nil {
				return err
			}
			if err := SetPhase(ctx, tx, &t, Purged, "", 0); err != nil {
				return err
			}
			out = t
			return nil
		}
		r, spec, err := LoadSpec(ctx, tx, host, id)
		if err != nil {
			return err
		}
		if t.Phase != PendingDeletion {
			power, phase := spec.Work.Power, t.Phase
			if _, err := tx.Exec(ctx, `UPDATE tenants SET power_before_delete = $2, phase_before_delete = $3 WHERE id = $1`, id, power, phase); err != nil {
				return err
			}
			t.PowerBeforeDelete, t.PhaseBeforeDelete = &power, &phase
		}
		if grace <= 0 {
			spec.State = resources.StateAbsent
			gen, err := PutSpec(ctx, tx, host, id, spec)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE tenants SET delete_after = $2 WHERE id = $1`, id, s.now().UTC()); err != nil {
				return err
			}
			if err := SetPhase(ctx, tx, &t, Deleting, "", gen); err != nil {
				return err
			}
			if _, err := RecomputeAccounts(ctx, tx, s.Vault, host); err != nil {
				return err
			}
			out = t
			return nil
		}
		spec.Work.Power = resources.PowerStopped
		gen, err := PutSpec(ctx, tx, host, id, spec)
		if err != nil {
			return err
		}
		after := s.now().UTC().Add(grace)
		if _, err := tx.Exec(ctx, `UPDATE tenants SET delete_after = $2 WHERE id = $1`, id, after); err != nil {
			return err
		}
		t.DeleteAfter = &after
		if gen == r.Generation {
			gen = 0
		}
		if err := SetPhase(ctx, tx, &t, PendingDeletion, ReasonWaitingForDelete, gen); err != nil {
			return err
		}
		if by == byExpiry && t.OwnerID != nil {
			// The last thing the user hears while it can still be taken back.
			var version int64
			if err := tx.QueryRow(ctx, `SELECT version FROM tenant_terms WHERE tenant_id=$1`, id).Scan(&version); err != nil {
				return err
			}
			if err := pg.QueueNotice(ctx, tx, *t.OwnerID, "DeletionScheduled", pg.NoticeData{Environment: id, Version: version}, s.now().UTC()); err != nil {
				return err
			}
		}
		if _, err := RecomputeAccounts(ctx, tx, s.Vault, host); err != nil {
			return err
		}
		out = t
		return nil
	})
	if err == nil {
		s.Routes.Refresh(ctx, id)
		s.kick(host)
	}
	return out, err
}

// Undelete cancels a pending deletion: the work VM's power setting and
// the phase before it come back (03 §4.6).
func (s *Service) Undelete(ctx context.Context, id string) (Tenant, error) {
	var out Tenant
	var host string
	err := s.DB.Tx(ctx, func(tx pgx.Tx) error {
		t, err := Lock(ctx, tx, id)
		if err != nil {
			return err
		}
		if t.Phase != PendingDeletion {
			return resources.Errf(resources.CodeConflict, "tenant %s is %s, not PendingDeletion", id, t.Phase)
		}
		host = t.HostName()
		r, spec, err := LoadSpec(ctx, tx, host, id)
		if err != nil {
			return err
		}
		if err := reopenRetention(ctx, tx, t, s.now().UTC()); err != nil {
			return err
		}
		if t.PowerBeforeDelete != nil {
			spec.Work.Power = *t.PowerBeforeDelete
		}
		gen, err := PutSpec(ctx, tx, host, id, spec)
		if err != nil {
			return err
		}
		back := Converging
		if t.PhaseBeforeDelete != nil {
			back = *t.PhaseBeforeDelete
		}
		if _, err := tx.Exec(ctx, `UPDATE tenants SET delete_after = NULL, power_before_delete = NULL, phase_before_delete = NULL WHERE id = $1`, id); err != nil {
			return err
		}
		t.DeleteAfter, t.PowerBeforeDelete, t.PhaseBeforeDelete = nil, nil, nil
		// The power change is a new generation: a settled tenant converges
		// to it like any other change.
		if err := SetPhase(ctx, tx, &t, back, "", gen); err != nil {
			return err
		}
		if err := afterChange(ctx, tx, &t, r.Generation, gen); err != nil {
			return err
		}
		if _, err := RecomputeAccounts(ctx, tx, s.Vault, host); err != nil {
			return err
		}
		out = t
		return nil
	})
	if err == nil {
		s.Routes.Refresh(ctx, id)
		s.kick(host)
	}
	return out, err
}

// ExpireDeletions declares Absent for tenants whose grace has run out.
func (s *Service) ExpireDeletions(ctx context.Context) error {
	rows, err := s.DB.Pool.Query(ctx, `SELECT id FROM tenants WHERE phase = 'PendingDeletion' AND delete_after <= $1 AND purged_at IS NULL`, s.now().UTC())
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, id := range ids {
		var host string
		err := s.DB.Tx(ctx, func(tx pgx.Tx) error {
			t, err := Lock(ctx, tx, id)
			if err != nil || t.Phase != PendingDeletion || t.DeleteAfter == nil || t.DeleteAfter.After(s.now()) {
				return err
			}
			var auto bool
			if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM tenant_terms WHERE tenant_id=$1 AND automatic)`, id).Scan(&auto); err != nil {
				return err
			}
			if auto {
				ok, err := autoDeleteOK(ctx, tx, t, s.now(), "Ending")
				if err != nil || !ok {
					return err
				}
			}
			host = t.HostName()
			_, spec, err := LoadSpec(ctx, tx, host, id)
			if err != nil {
				return err
			}
			spec.State = resources.StateAbsent
			gen, err := PutSpec(ctx, tx, host, id, spec)
			if err != nil {
				return err
			}
			if err := SetPhase(ctx, tx, &t, Deleting, "", gen); err != nil {
				return err
			}
			_, err = RecomputeAccounts(ctx, tx, s.Vault, host)
			return err
		})
		if err != nil {
			return err
		}
		s.Routes.Refresh(ctx, id)
		s.kick(host)
	}
	return nil
}

// Purged finishes a tenant the agent removed (Deleted → Purged): the slot
// is released, the proxy is marked Used, the key material and the open
// service ports are dropped.
// It runs after the sync's DELETE succeeded; it is idempotent.
func Purge(ctx context.Context, tx pgx.Tx, host, id string) error {
	t, err := Lock(ctx, tx, id)
	if errors.Is(err, pg.ErrNotFound) {
		return nil
	}
	if err != nil || t.PurgedAt != nil {
		return err
	}
	if _, err = tx.Exec(ctx, "UPDATE tenant_terms SET state='Ended' WHERE tenant_id=$1", id); err != nil {
		return err
	}
	if t.Slot != nil {
		if _, err := tx.Exec(ctx, `UPDATE slots SET tenant_id = NULL, released_at = now() WHERE host = $1 AND slot = $2 AND tenant_id = $3`,
			host, *t.Slot, id); err != nil {
			return err
		}
	}
	if t.ProxyID != nil {
		if _, err := proxies.Release(ctx, tx, *t.ProxyID, t.ID, proxies.Used, "TenantPurged", nil); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE tenants SET purged_at = now(), work_password_ct = NULL, work_password_nonce = NULL,
		platform_key_ct = NULL, platform_key_nonce = NULL, ap_host_key_ct = NULL, ap_host_key_nonce = NULL, ap_host_pub = NULL,
		access_key_priv_ct = NULL, access_key_priv_nonce = NULL, service_ports = '[]', updated_at = now() WHERE id = $1`, id); err != nil {
		return err
	}
	if err := dropMeridianKeys(ctx, tx, id); err != nil {
		return err
	}
	if err := endHandover(ctx, tx, id); err != nil {
		return err
	}
	return SetPhase(ctx, tx, &t, Purged, "", 0)
}
