package scheduler

import (
	"claudam/internal/control/proxies"
	"claudam/internal/control/software"
	"claudam/internal/control/tenants"
	"claudam/internal/faults"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
	"context"
	"github.com/jackc/pgx/v5"
)

// CanSell runs under the store's inventory lock. Reserve sales, not VMs.
// The final placement is always re-evaluated at fulfillment.
func (s *Scheduler) CanSell(ctx context.Context, tx pgx.Tx) (bool, error) {
	_, items, err := software.All(ctx, tx)
	if err != nil {
		return false, err
	}
	port := tenants.NeedsPort(items)
	if !tenants.ValidAutoPort(items) || port && s.ServiceDomain == "" {
		return false, nil
	}
	hosts, err := pg.ListHosts(ctx, tx)
	if err != nil {
		return false, err
	}
	fit := 0
	for _, h := range hosts {
		hs, err := s.Evaluate(ctx, tx, h.Name)
		if err != nil {
			return false, err
		}
		if !hs.Schedulable || hs.Storage == "" || !hs.Fits || len(items) > 0 && !hs.SoftwareReady() || port && hs.AgentRevision < resources.RevisionServicePorts || resources.NeedsMeridianKey(items) && hs.AgentRevision < resources.RevisionMeridian {
			continue
		}
		if port {
			ok, err := tenants.TemplateServesPorts(ctx, tx, h.Name, hs.GatewayTemplate)
			if err != nil {
				return false, err
			}
			if !ok {
				continue
			}
		}
		fit += hs.TenantsFit
	}
	pool, err := proxies.SummaryFrom(ctx, tx)
	if err != nil {
		return false, err
	}
	var reserved int
	err = tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM orders WHERE kind='New' AND state<>'Closed' AND tenant_id IS NULL)
 + (SELECT count(*) FROM tenants t WHERE phase='Unschedulable' AND purged_at IS NULL AND NOT EXISTS
 (SELECT 1 FROM tenant_terms d JOIN orders o ON o.id=d.purchase_id WHERE d.tenant_id=t.id AND o.state='Closed'))`).Scan(&reserved)
	return min(fit, int(pool.Available+pool.Reusable)) > reserved, err
}

func (s *Scheduler) Purchase(ctx context.Context, user, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var host, reason, tenant string
	err := s.DB.Tx(ctx, func(tx pgx.Tx) error {
		u, err := pg.LockUser(ctx, tx, user)
		if err != nil {
			return err
		}
		o, err := pg.LockOrder(ctx, tx, id)
		if err != nil {
			return err
		}
		if o.EnvironmentID != "" {
			return nil
		}
		if o.UserID != user || o.Kind != "New" || o.State != "Paid" || o.Held || !pg.PaymentKept(o.Adjustment) {
			return pg.ErrAlreadyDecided
		}
		if u.DisabledAt != nil {
			return pg.ErrUserDisabled
		}
		if err = pg.CheckReservations(ctx, tx, user, u.TenantLimit, 0); err != nil {
			return err
		}
		var recovery bool
		if err = tx.QueryRow(ctx, "SELECT recovery FROM commerce_settings FOR SHARE").Scan(&recovery); err != nil {
			return err
		}
		if recovery {
			return pg.ErrAlreadyDecided
		}
		t, why, err := s.provisionOne(ctx, tx, Request{})
		if err != nil {
			return err
		}
		if err = tenants.Assign(ctx, tx, &t, &user); err != nil {
			return err
		}
		host, tenant, reason = t.HostName(), t.ID, why
		if _, err = tx.Exec(ctx, `UPDATE orders SET tenant_id=$2,owner_version=$3,issue='' WHERE id=$1`, id, t.ID, t.OwnerVersion); err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO tenant_terms(tenant_id,purchase_id,owner_version,state) VALUES($1,$2,$3,'PendingDelivery')`, t.ID, id, t.OwnerVersion); err != nil {
			return err
		}
		faults.Point("schedule:pre-commit")
		return pg.OrderAudit(ctx, tx, id, "provisioned")
	})
	if err == nil {
		if reason != "" {
			s.unschedulable(ctx, tenant, reason)
		}
		if host != "" && s.Kick != nil {
			s.Kick(host)
		}
	}
	return err
}
