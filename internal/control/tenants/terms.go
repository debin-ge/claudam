package tenants

import (
	"claudam/internal/resources"
	"claudam/internal/store/pg"
	"context"
	"errors"
	"github.com/jackc/pgx/v5"
	"time"
)

// Renew either extends a live term, requests a restart or finalizes that
// restart after observing the matching generation. It never allocates a VM.
func (s *Service) Renew(ctx context.Context, user, id string) error {
	var host, tenant string
	err := s.DB.Tx(ctx, func(tx pgx.Tx) error {
		if _, err := pg.LockActive(ctx, tx, user, ""); err != nil {
			return err
		}
		o, err := pg.LockOrder(ctx, tx, id)
		if err != nil {
			return err
		}
		if o.StartsAt != nil {
			return nil
		}
		if o.Kind != "Renew" || o.State != "Paid" || o.Held || o.UserID != user || !pg.PaymentKept(o.Adjustment) {
			return pg.ErrAlreadyDecided
		}
		t, err := Lock(ctx, tx, o.EnvironmentID)
		if err != nil {
			return err
		}
		if !t.HeldBy(user) || o.Version != t.OwnerVersion {
			return pg.PurchaseConflict("OwnerChanged")
		}
		if changeable(t) != nil {
			return pg.PurchaseConflict("EnvironmentClosing")
		}
		now := s.now().UTC()
		var state, prior string
		var resume bool
		var end time.Time
		err = tx.QueryRow(ctx, `SELECT d.state,coalesce(previous_power,''),resume_power,d.expires_at FROM tenant_terms d,commerce_settings c
 WHERE d.tenant_id=$1 AND renewal_id=$2 AND d.owner_version=$3 AND NOT c.recovery FOR UPDATE OF d`, t.ID, id, t.OwnerVersion).Scan(&state, &prior, &resume, &end)
		if err != nil {
			return err
		}
		host, tenant = t.HostName(), t.ID
		if state == "Suspended" || state == "Restoring" {
			r, spec, err := LoadSpec(ctx, tx, host, t.ID)
			if err != nil {
				return err
			}
			if prior == resources.PowerStopped {
				return pg.PurchaseConflict("OperatorStopped")
			}
			if resume && state == "Restoring" {
				var ready bool
				if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM resource_status WHERE host=$1 AND kind='Tenant' AND name=$2 AND observed_generation=$3 AND status->'work'->>'power'='running')`, host, t.ID, r.Generation).Scan(&ready); err != nil {
					return err
				}
				if !ready || t.Phase != Ready {
					return nil
				}
			}
			spec.Work.Power = prior
			if resume && state == "Suspended" {
				spec.Work.Power = resources.PowerRunning
			}
			gen, err := PutSpec(ctx, tx, host, t.ID, spec)
			if err != nil {
				return err
			}
			if err = afterChange(ctx, tx, &t, r.Generation, gen); err != nil {
				return err
			}
			if resume && state == "Suspended" {
				_, err = tx.Exec(ctx, `UPDATE tenant_terms SET state='Restoring' WHERE tenant_id=$1`, tenant)
				return err
			}
		} else if state != "Active" {
			return pg.ErrAlreadyDecided
		}
		if err = pg.Grant(ctx, tx, t.ID, now, true); err != nil {
			return err
		}
		if _, err = RecomputeAccounts(ctx, tx, s.Vault, host); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `UPDATE orders SET issue='' WHERE id=$1`, id); err != nil {
			return err
		}
		return pg.OrderAudit(ctx, tx, id, "renewed")
	})
	if err == nil && host != "" {
		s.Routes.Refresh(ctx, tenant)
		s.kick(host)
	}
	return err
}

// CancelRenewal lets go of a renewal that will not be fulfilled, with its
// order locked. A restart it had asked for is taken back. reopen gives the
// user time to renew again. The caller calls Changed after the commit when
// a host is returned.
func (s *Service) CancelRenewal(ctx context.Context, tx pgx.Tx, o pg.OrderRecord, reopen bool) (host string, err error) {
	t, err := Lock(ctx, tx, o.EnvironmentID)
	if err != nil {
		return "", err
	}
	var state string
	err = tx.QueryRow(ctx, `SELECT state FROM tenant_terms WHERE tenant_id=$1 AND renewal_id=$2 FOR UPDATE`, t.ID, o.ID).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if state == "Restoring" {
		host = t.HostName()
		r, spec, err := LoadSpec(ctx, tx, host, t.ID)
		if err != nil {
			return "", err
		}
		spec.Work.Power = resources.PowerStopped
		gen, err := PutSpec(ctx, tx, host, t.ID, spec)
		if err != nil {
			return "", err
		}
		if err = afterChange(ctx, tx, &t, r.Generation, gen); err != nil {
			return "", err
		}
	}
	if _, err = tx.Exec(ctx, `UPDATE tenant_terms SET renewal_id=NULL,state=CASE WHEN state='Restoring' THEN 'Suspended' ELSE state END WHERE tenant_id=$1`, t.ID); err != nil {
		return "", err
	}
	if reopen {
		err = reopenRetention(ctx, tx, t, s.now().UTC())
	}
	return host, err
}

// Changed tells the routes and the host about a tenant changed in the
// caller's own transaction.
func (s *Service) Changed(ctx context.Context, id, host string) {
	s.Routes.Refresh(ctx, id)
	s.kick(host)
}

// liftStop ends the operator's stop of a tenant whose term ran out under
// it. The work VM stays off until a renewal, which starts it: the user has
// no power button.
func liftStop(ctx context.Context, tx pgx.Tx, t Tenant, power string, now time.Time) error {
	if _, err := tx.Exec(ctx, `UPDATE tenant_terms SET previous_power=$2,resume_power=true WHERE tenant_id=$1`, t.ID, power); err != nil {
		return err
	}
	return reopenRetention(ctx, tx, t, now)
}

// reopenRetention gives the user a full retention period from now, after
// the operator kept them from renewing or took a deletion back (08 rule
// 1.31), and tells them the deadline. A later one stays, and a tenant
// without a term is left alone.
func reopenRetention(ctx context.Context, tx pgx.Tx, t Tenant, now time.Time) error {
	var version int64
	err := tx.QueryRow(ctx, `UPDATE tenant_terms SET state=CASE WHEN state='Ending' THEN 'Suspended' ELSE state END,automatic=false,
 retain_until=greatest(retain_until,$2),version=version+1
 WHERE tenant_id=$1 AND (state IN ('Suspended','Ending') OR state='Active' AND retain_until<$2) RETURNING version`, t.ID, now.Add(pg.Retention)).Scan(&version)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil || t.OwnerID == nil {
		return err
	}
	return pg.QueueNotice(ctx, tx, *t.OwnerID, "RetentionExtended", pg.NoticeData{Environment: t.ID, Version: version}, now)
}

// RunTerms is also run while collection is paused. A period without a
// renewal path never shortens the customer's recovery window.
func (s *Service) RunTerms(ctx context.Context, payments, cleanup bool) error {
	now := s.now().UTC()
	err := s.DB.Tx(ctx, func(tx pgx.Tx) error {
		var last, outage *time.Time
		var can bool
		err := tx.QueryRow(ctx, `SELECT last_scan,outage_since, payments AND NOT recovery AND EXISTS(SELECT 1 FROM products WHERE published AND allow_renew) FROM commerce_settings FOR UPDATE`).Scan(&last, &outage, &can)
		if err != nil {
			return err
		}
		// Only the operator arms the destruction again.
		disarm := func(reason string) error {
			cleanup = false
			tag, err := tx.Exec(ctx, `UPDATE commerce_settings SET cleanup=false,cleanup_off=$1 WHERE cleanup`, reason)
			if err != nil || tag.RowsAffected() == 0 {
				return err
			}
			return pg.AddEventTx(ctx, tx, nil, resources.LevelWarning, resources.EvCPCleanupDisarmed, "", "",
				"the deletion of expired tenants turned itself off", map[string]any{"reason": reason, "lastScan": last})
		}
		if last != nil && (now.Before(*last) || now.Sub(*last) > 10*time.Minute) {
			reason := "ScanGap"
			if now.Before(*last) {
				reason = "ClockBack"
			}
			if err = disarm(reason); err != nil {
				return err
			}
			if outage == nil && now.After(*last) {
				outage = last
			}
		}
		if cleanup {
			var bulk bool
			if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM tenant_terms d JOIN tenants t ON t.id=d.tenant_id
 WHERE d.state='Suspended' AND d.renewal_id IS NULL AND d.previous_power IS DISTINCT FROM 'Stopped' AND d.retain_until<=$1 GROUP BY t.host HAVING count(*)>$2)`, now, resources.DeleteQuotaHardMax).Scan(&bulk); err != nil {
				return err
			}
			if bulk {
				if err = disarm("BulkExpiry"); err != nil {
					return err
				}
			}
		}
		if !payments || !can {
			cleanup = false
			if outage == nil {
				outage = &now
			}
		} else if outage != nil && now.After(*outage) {
			if _, err = tx.Exec(ctx, `WITH extended AS (
 UPDATE tenant_terms SET retain_until=retain_until+($1::timestamptz-greatest(expires_at,$2::timestamptz)),version=version+1
 WHERE state IN ('Active','Suspended') AND retain_until>$2 AND expires_at<$1
 RETURNING tenant_id, owner_version, state, version
)
INSERT INTO mail_outbox(user_id,kind,data,next_at,created_at)
 SELECT t.owner_user_id,'RetentionExtended',jsonb_build_object('environment',x.tenant_id,'version',x.version),$1,$1
 FROM extended x JOIN tenants t ON t.id=x.tenant_id AND t.owner_version=x.owner_version
 WHERE x.state='Suspended' AND t.owner_user_id IS NOT NULL`, now, *outage); err != nil {
				return err
			}
			outage = nil
		}
		_, err = tx.Exec(ctx, `UPDATE commerce_settings SET last_scan=$1,outage_since=$2`, now, outage)
		return err
	})
	if err != nil {
		return err
	}
	rows, err := s.DB.Pool.Query(ctx, `SELECT tenant_id FROM tenant_terms WHERE state IN ('Active','Suspended') AND expires_at<=$1::timestamptz+interval '72 hours' ORDER BY expires_at`, now)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	var failures error
	for _, id := range ids {
		if err = s.tickTerm(ctx, id, now, cleanup); err != nil {
			failures = errors.Join(failures, err)
		}
	}
	return failures
}
func (s *Service) tickTerm(ctx context.Context, id string, now time.Time, cleanup bool) error {
	var host string
	var destroy bool
	err := s.DB.Tx(ctx, func(tx pgx.Tx) error {
		t, err := Lock(ctx, tx, id)
		if err != nil {
			return err
		}
		if t.OwnerID == nil || t.Ownership != Assigned || changeable(t) != nil {
			return nil
		}
		var state string
		var version int64
		var end, until time.Time
		var stopped, busy bool
		err = tx.QueryRow(ctx, `SELECT state,version,expires_at,retain_until,coalesce(previous_power='Stopped',false),renewal_id IS NOT NULL FROM tenant_terms
 WHERE tenant_id=$1 AND owner_version=$2 FOR UPDATE`, id, t.OwnerVersion).Scan(&state, &version, &end, &until, &stopped, &busy)
		if err != nil {
			return err
		}
		kind := ""
		switch state {
		case "Active":
			if now.Before(end) {
				if end.Sub(now) <= 24*time.Hour {
					kind = "ExpiresTomorrow"
				} else if end.Sub(now) <= 72*time.Hour {
					kind = "ExpiresSoon"
				}
				break
			}
			host = t.HostName()
			r, spec, err := LoadSpec(ctx, tx, host, id)
			if err != nil {
				return err
			}
			_, err = tx.Exec(ctx, `UPDATE tenant_terms SET state='Suspended',previous_power=$2,resume_power=($2='Running' OR ($2='Unmanaged' AND NOT EXISTS
 (SELECT 1 FROM resource_status WHERE host=$3 AND kind='Tenant' AND name=$1 AND status->'work'->>'power'='stopped'))) WHERE tenant_id=$1`, id, spec.Work.Power, host)
			if err != nil {
				return err
			}
			spec.Work.Power = resources.PowerStopped
			gen, err := PutSpec(ctx, tx, host, id, spec)
			if err != nil {
				return err
			}
			if err = afterChange(ctx, tx, &t, r.Generation, gen); err != nil {
				return err
			}
			if _, err = RecomputeAccounts(ctx, tx, s.Vault, host); err != nil {
				return err
			}
			kind = "TermSuspended"
		case "Suspended":
			if stopped {
				break // by the operator: the user cannot renew, so nothing runs out
			}
			if !now.Before(until) {
				destroy = cleanup && !busy
			} else if until.Sub(now) <= 24*time.Hour {
				kind = "RetentionEnding"
			}
		}
		if kind == "" {
			return nil
		}
		tag, err := tx.Exec(ctx, `INSERT INTO term_reminders VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, id, version, kind)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return pg.QueueNotice(ctx, tx, *t.OwnerID, kind, pg.NoticeData{Environment: id, Version: version}, now)
	})
	if err != nil {
		return err
	}
	if host != "" {
		s.Routes.Refresh(ctx, id)
		s.kick(host)
	}
	if destroy {
		_, err = s.destroy(ctx, id, 24*time.Hour, byExpiry)
	}
	return err
}

// Called with the tenant locked at BOTH transitions toward destruction.
func autoDeleteOK(ctx context.Context, tx pgx.Tx, t Tenant, now time.Time, state string) (bool, error) {
	var ok bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM tenant_terms d, commerce_settings c
 WHERE d.tenant_id=$1 AND d.owner_version=$2 AND d.state=$3 AND d.retain_until<=$4
 AND d.renewal_id IS NULL AND d.previous_power IS DISTINCT FROM 'Stopped' AND NOT c.recovery AND c.cleanup AND c.payments
 AND c.outage_since IS NULL AND c.last_scan BETWEEN $4::timestamptz-interval '3 minutes' AND $4
 AND EXISTS(SELECT 1 FROM products WHERE published AND allow_renew)
 AND EXISTS(SELECT 1 FROM resources r JOIN resource_status s ON s.host=r.host AND s.kind=r.kind AND s.name=r.name
 WHERE r.kind='Tenant' AND r.host=$5 AND r.name=d.tenant_id AND r.deleted_at IS NULL AND r.generation=s.observed_generation
 AND r.spec->'work'->>'power'='Stopped' AND s.status->'work'->>'power'='stopped')
 AND NOT EXISTS(SELECT 1 FROM orders o WHERE o.tenant_id=d.tenant_id AND o.held))`, t.ID, t.OwnerVersion, state, now, t.HostName()).Scan(&ok)
	return ok, err
}

const refundedSQL = `SELECT t.id,o.id FROM tenant_terms d JOIN orders o ON o.id=d.purchase_id JOIN tenants t ON t.id=d.tenant_id CROSS JOIN commerce_settings c
 WHERE d.state='PendingDelivery' AND o.state='Closed' AND o.issue='Refunded' AND NOT o.held AND NOT c.recovery
 AND NOT t.ever_ready AND t.delivered_at IS NULL AND t.purged_at IS NULL AND t.phase NOT IN ('PendingDeletion','Deleting','Deleted','Purged')`

// refundedPurchase is the order of t when it was paid back in full before
// the first delivery, else "". With t locked: the delivery locks it too.
func refundedPurchase(ctx context.Context, tx pgx.Tx, t Tenant) (string, error) {
	var id, order string
	err := tx.QueryRow(ctx, refundedSQL+` AND t.id=$1`, t.ID).Scan(&id, &order)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return order, err
}

// DestroyRefunded removes the tenants that were paid back before their
// first delivery (08 rule 1.31). Nobody was ever let into one, so there is
// nothing to keep and no grace.
func (s *Service) DestroyRefunded(ctx context.Context) error {
	rows, err := s.DB.Pool.Query(ctx, refundedSQL)
	if err != nil {
		return err
	}
	var id, order string
	var ids []string
	if _, err = pgx.ForEachRow(rows, []any{&id, &order}, func() error { ids = append(ids, id); return nil }); err != nil {
		return err
	}
	var failures error
	for _, id := range ids {
		if _, err := s.destroy(ctx, id, 0, byRefund); err != nil {
			failures = errors.Join(failures, err)
		}
	}
	return failures
}
func (s *Service) Clock() time.Time { return s.now() }
