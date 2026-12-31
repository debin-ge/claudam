package tenants

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// Who a tenant belongs to, and the handover from one user to another (05
// §2.8). A handover first takes everything from the old owner — the login
// key, the open ports, the sight of the tenant — and gives it to the next
// one only once the work VM was made anew.

// States of ownership (tenants.ownership_state).
const (
	Unassigned   = "Unassigned"
	Assigned     = "Assigned"
	Transferring = "Transferring"
)

// details.reason of the refusals (02 §7.4).
const (
	ReasonOwnershipPending = "OwnershipPending"
	ReasonUserDisabled     = "UserDisabled"
)

func ownershipPending(t Tenant) error {
	return resources.Errf(resources.CodeConflict, "tenant %s is being handed over", t.ID).WithDetail("reason", ReasonOwnershipPending)
}

func sameUser(a, b *string) bool { return a == b || (a != nil && b != nil && *a == *b) }

// UserDisabled refuses a disabled user as an owner.
func UserDisabled(userID string) error {
	return resources.Errf(resources.CodeConflict, "user %s is disabled", userID).WithDetail("reason", ReasonUserDisabled)
}

// lockOwner locks the user who is to get a tenant; they must be active.
func lockOwner(ctx context.Context, tx pgx.Tx, id string) (pg.User, error) {
	u, err := pg.LockUser(ctx, tx, id)
	if errors.Is(err, pg.ErrNotFound) {
		return u, resources.Errf(resources.CodeNotFound, "no user %s", id)
	}
	return u, err
}

// SetOwner gives a tenant to a user, or with nil to nobody. A tenant that
// is nobody's changes at once, with everything in it. One that is
// somebody's is handed over; pending says that this is still going on.
// Asking for the same again changes nothing.
func (s *Service) SetOwner(ctx context.Context, id string, user *string) (pending bool, err error) {
	var host string
	started, kick := false, false
	err = s.DB.Tx(ctx, func(tx pgx.Tx) error {
		// The user before the tenant (05 §2.8).
		var u pg.User
		if user != nil {
			var err error
			if u, err = lockOwner(ctx, tx, *user); err != nil {
				return err
			}
		}
		t, err := Lock(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := keyRefused(t); err != nil {
			return err
		}
		host = t.HostName()
		switch {
		case t.Ownership == Transferring && sameUser(user, t.NextOwnerID):
			pending = true
			return nil
		case t.Ownership == Transferring && user != nil:
			return ownershipPending(t)
		case t.Ownership == Transferring:
			if _, err := tx.Exec(ctx, `UPDATE tenants SET next_owner_user_id = NULL, updated_at = now() WHERE id = $1`, id); err != nil {
				return err
			}
			t.NextOwnerID = nil
			done, err := FinishHandover(ctx, tx, &t)
			pending = !done
			return err
		case sameUser(user, t.OwnerID):
			return nil
		}
		if user != nil && u.DisabledAt != nil {
			return UserDisabled(u.ID)
		}
		term, err := pg.ReadTerm(ctx, tx, id, s.now())
		if err != nil {
			return err
		}
		if term != nil && term.State != "Ended" {
			return resources.Errf(resources.CodeConflict, "a paid term belongs to this account")
		}
		if user != nil {
			if err := pg.CheckReservations(ctx, tx, u.ID, u.TenantLimit, 1); err != nil {
				return err
			}
		}
		if t.Ownership == Unassigned {
			return Assign(ctx, tx, &t, user)
		}
		pending, started = true, true
		kick, err = s.startHandover(ctx, tx, &t, user)
		return err
	})
	if err != nil {
		return false, err
	}
	if started {
		s.Routes.Refresh(ctx, id)
	}
	if kick {
		s.kick(host)
	}
	return pending, nil
}

// Assign makes user the owner of a locked tenant, or with nil nobody, and
// ends its handover.
func Assign(ctx context.Context, tx pgx.Tx, t *Tenant, user *string) error {
	state := Assigned
	if user == nil {
		state = Unassigned
	}
	if _, err := tx.Exec(ctx, `UPDATE tenants SET owner_user_id = $2, ownership_state = $3, owner_version = owner_version + 1,
		next_owner_user_id = NULL, transfer_started_at = NULL, transfer_work_incarnation = NULL, updated_at = now() WHERE id = $1`, t.ID, user, state); err != nil {
		return err
	}
	t.OwnerID, t.Ownership, t.NextOwnerID, t.TransferStartedAt, t.TransferIncarnation = user, state, nil, nil, 0
	t.OwnerVersion++
	return nil
}

// startHandover takes the tenant from its owner: from here on neither side
// sees it, the login key, the Meridian keys and the open ports are gone. It reports whether
// the host has something new to apply.
func (s *Service) startHandover(ctx context.Context, tx pgx.Tx, t *Tenant, next *string) (bool, error) {
	host := t.HostName()
	var r pg.Resource
	var spec resources.TenantSpec
	if host != "" {
		var err error
		if r, spec, err = LoadSpec(ctx, tx, host, t.ID); err != nil {
			return false, err
		}
	}
	at := s.now().UTC()
	if _, err := tx.Exec(ctx, `UPDATE tenants SET ownership_state = 'Transferring', owner_version = owner_version + 1, next_owner_user_id = $2,
		transfer_started_at = $3, transfer_work_incarnation = $4, updated_at = now() WHERE id = $1`, t.ID, next, at, spec.Work.Incarnation); err != nil {
		return false, err
	}
	t.Ownership, t.NextOwnerID, t.TransferStartedAt, t.TransferIncarnation = Transferring, next, &at, spec.Work.Incarnation
	t.OwnerVersion++
	kick, err := s.clearAccessKey(ctx, tx, *t)
	if err != nil {
		return false, err
	}
	if err := dropMeridianKeys(ctx, tx, t.ID); err != nil {
		return false, err
	}
	if len(t.Services) == 0 {
		return kick, nil
	}
	if err := setServices(ctx, tx, t.ID, nil); err != nil {
		return false, err
	}
	t.Services = []ServicePort{}
	if host == "" || spec.Gateway.Services == nil {
		return kick, nil
	}
	spec.Gateway.Services = nil
	gen, err := PutSpec(ctx, tx, host, t.ID, spec)
	if err != nil {
		return false, err
	}
	return true, afterChange(ctx, tx, t, r.Generation, gen)
}

// What is left to clean up in a handover.
const (
	CleanupDone    = "Done"
	CleanupPending = "Pending"
)

// Cleanup is how far each part of a handover is (03 §4.13).
type Cleanup struct {
	SSH      string `json:"ssh"`
	Services string `json:"services"`
	Data     string `json:"data"`
}

func (c Cleanup) done() bool {
	return !slices.Contains([]string{c.SSH, c.Services, c.Data}, CleanupPending)
}

func doneIf(ok bool) string {
	if ok {
		return CleanupDone
	}
	return CleanupPending
}

// cleanup looks at what became of the old owner's access and data. current
// reports that the agent has taken the tenant's latest declaration.
func cleanup(ctx context.Context, q Querier, t Tenant) (c Cleanup, current bool, err error) {
	f, err := GetAccessFields(ctx, q, t.ID)
	if err != nil {
		return c, false, err
	}
	gone, err := accountGone(ctx, q, t)
	if err != nil {
		return c, false, err
	}
	c = Cleanup{SSH: doneIf(f.Key == nil && !f.PrivStored && gone), Services: doneIf(len(t.Services) == 0), Data: CleanupPending}
	if t.Host == nil {
		return c, false, nil
	}
	var gen int64
	var specB, statusB []byte
	err = q.QueryRow(ctx, `SELECT r.generation, r.spec_bytes, COALESCE(rs.status, 'null'::jsonb) FROM resources r
		LEFT JOIN resource_status rs ON rs.host = r.host AND rs.kind = r.kind AND rs.name = r.name
		WHERE r.host = $1 AND r.kind = 'Tenant' AND r.name = $2`, *t.Host, t.ID).Scan(&gen, &specB, &statusB)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, false, nil
	}
	if err != nil {
		return c, false, err
	}
	var spec resources.TenantSpec
	if err := json.Unmarshal(specB, &spec); err != nil {
		return c, false, err
	}
	var st resources.TenantStatus
	_ = json.Unmarshal(statusB, &st)
	inc := spec.Work.Incarnation
	c.Services = doneIf(portsHandedOver(t, spec, inc) &&
		trueAt(&st.CommonStatus, gen, resources.CondGatewayFirewalled, resources.CondGatewayConfigured))
	// The host key is stored when the agent reports Ready for the declared
	// incarnation: the mark of a new work VM that was Ready once.
	c.Data = doneIf(inc > t.TransferIncarnation && f.WorkHostKeyInc != nil && *f.WorkHostKeyInc == inc)
	return c, st.ObservedGeneration == gen, nil
}

// portsHandedOver reports whether none of the old owner's ports is left: they
// went when the handover began, and since then only the reset opens one, the
// Meridian port of the new work VM (itemport.go), which has no keys yet.
func portsHandedOver(t Tenant, spec resources.TenantSpec, inc int64) bool {
	var declared []int
	if spec.Gateway.Services != nil {
		declared = spec.Gateway.Services.Ports
	}
	if len(t.Services) == 0 {
		return len(declared) == 0
	}
	return inc > t.TransferIncarnation && slices.Equal(portNumbers(t.Services), declared) &&
		!slices.ContainsFunc(t.Services, func(p ServicePort) bool { return !p.Meridian })
}

// accountGone reports whether the host's access point no longer lets the
// tenant's key in: it went through its accounts for the current
// declaration, which has none for the tenant, and could remove it.
func accountGone(ctx context.Context, q Querier, t Tenant) (bool, error) {
	if t.Host == nil {
		return true, nil
	}
	ap, err := LiveAccessPoint(ctx, q, *t.Host)
	if errors.Is(err, pg.ErrNotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if _, in := ap.Spec.Account(t.ID); in {
		return false, nil
	}
	var b []byte
	err = q.QueryRow(ctx, `SELECT status FROM resource_status WHERE host = $1 AND kind = 'AccessPoint' AND name = $2`, *t.Host, ap.Name).Scan(&b)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var st resources.AccessPointStatus
	if json.Unmarshal(b, &st) != nil || st.ObservedGeneration != ap.Generation {
		return false, nil
	}
	c, ok := st.Cond(resources.CondAccountsInSync)
	if !ok || c.ObservedGeneration != ap.Generation {
		return false, nil
	}
	if c.IsTrue() {
		return true, nil
	}
	var left struct {
		Tenants []string `json:"tenants"`
	}
	return c.Status == resources.CondFalse && json.Unmarshal(c.Details, &left) == nil && !slices.Contains(left.Tenants, t.ID), nil
}

// FinishHandover gives a locked tenant to its next owner once nothing of
// the old one is left, and reports whether it did.
func FinishHandover(ctx context.Context, tx pgx.Tx, t *Tenant) (bool, error) {
	if t.Ownership != Transferring || keyRefused(*t) != nil {
		return false, nil
	}
	c, current, err := cleanup(ctx, tx, *t)
	if err != nil || !c.done() || !current {
		return false, err
	}
	if t.NextOwnerID != nil {
		// Read without a lock: whoever disables the user now finds them
		// owning a tenant, which a disabled user may.
		var disabled bool
		if err := tx.QueryRow(ctx, `SELECT disabled_at IS NOT NULL FROM users WHERE id = $1`, *t.NextOwnerID).Scan(&disabled); err != nil {
			return false, err
		}
		if disabled {
			return false, nil
		}
	}
	if err := Assign(ctx, tx, t, t.NextOwnerID); err != nil {
		return false, err
	}
	summary, err := json.Marshal(map[string]any{"result": "handedOver", "user": t.OwnerID, "version": t.OwnerVersion})
	if err != nil {
		return false, err
	}
	return true, pg.AddAuditTx(ctx, tx, pg.Audit{Method: "PUT", Path: "/api/v1/tenants/" + t.ID + "/owner", TargetKind: resources.KindTenant, TargetName: t.ID,
		RequestSummary: summary, ResultStatus: 200, Actor: ActorSystem})
}

// ActorSystem is audit_log.actor of what the control plane does by itself.
const ActorSystem = "system"

// endHandover forgets the handover of a tenant that is gone. It stays with
// the owner it was taken from, for the record.
func endHandover(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx, `UPDATE tenants SET ownership_state = 'Assigned', next_owner_user_id = NULL, transfer_started_at = NULL,
		transfer_work_incarnation = NULL WHERE id = $1 AND ownership_state = 'Transferring'`, id)
	return err
}

// OwnerRef names a user to the operator.
type OwnerRef struct {
	ID    string `json:"id"`
	Email string `json:"email"`
}

// OwnershipView is the ownership object of a tenant's details (03 §4.13).
type OwnershipView struct {
	State     string     `json:"state"`
	Version   int64      `json:"version"`
	StartedAt *time.Time `json:"startedAt"`
	NextOwner *OwnerRef  `json:"nextOwner"`
	Cleanup   *Cleanup   `json:"cleanup"`
}

// Owners names the owners of tenants.
func Owners(ctx context.Context, q Querier, list ...Tenant) (map[string]*OwnerRef, error) {
	var ids []string
	for _, t := range list {
		for _, u := range []*string{t.OwnerID, t.NextOwnerID} {
			if u != nil {
				ids = append(ids, *u)
			}
		}
	}
	out := map[string]*OwnerRef{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := q.Query(ctx, `SELECT id, email FROM users WHERE id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	users, err := pgx.CollectRows(rows, pgx.RowToStructByPos[OwnerRef])
	for _, u := range users {
		out[u.ID] = &u
	}
	return out, err
}

// Ownership builds the owner and the ownership object of a tenant.
func Ownership(ctx context.Context, q Querier, t Tenant) (*OwnerRef, OwnershipView, error) {
	v := OwnershipView{State: t.Ownership, Version: t.OwnerVersion}
	names, err := Owners(ctx, q, t)
	if err != nil {
		return nil, v, err
	}
	var owner *OwnerRef
	if t.OwnerID != nil {
		owner = names[*t.OwnerID]
	}
	if t.Ownership != Transferring {
		return owner, v, nil
	}
	if t.TransferStartedAt != nil {
		at := t.TransferStartedAt.UTC()
		v.StartedAt = &at
	}
	if t.NextOwnerID != nil {
		v.NextOwner = names[*t.NextOwnerID]
	}
	c, _, err := cleanup(ctx, q, t)
	v.Cleanup = &c
	return owner, v, err
}
