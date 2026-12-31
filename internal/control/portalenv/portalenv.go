// Package portalenv is what the user portal can see of and do to tenants
// (12 §2.2, §7): the implementation of portal.Environments on top of the
// tenants package and the master key, neither of which the portal itself
// may reach. Every method looks at the owner itself.
package portalenv

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"claudam/internal/agent/vault"
	"claudam/internal/control/meridian"
	"claudam/internal/control/portal"
	"claudam/internal/control/tenants"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// Service implements portal.Environments.
type Service struct {
	DB      *pg.DB
	Vault   *vault.Vault
	Tenants *tenants.Service

	// meridians asks the Meridians in the work VMs.
	meridians meridian.Reader
}

var _ portal.Environments = (*Service)(nil)

// States of an environment as its owner sees it (12 §6).
const (
	stateQueued    = "Queued"
	statePreparing = "Preparing"
	stateReady     = "Ready"
	stateUpdating  = "Updating"
	stateProblem   = "Problem"
	stateClosing   = "Closing"
	stateDeleting  = "Deleting"
)

// states is the table of 12 §6: the state for each phase, before and after
// the first delivery. Phases without one are not listed to users.
var states = map[string]struct{ before, after string }{
	tenants.Unschedulable:   {stateQueued, stateQueued},
	tenants.Requested:       {statePreparing, statePreparing},
	tenants.Scheduled:       {statePreparing, statePreparing},
	tenants.Declared:        {statePreparing, statePreparing},
	tenants.ProxySwapping:   {statePreparing, statePreparing},
	tenants.Converging:      {statePreparing, stateUpdating},
	tenants.Updating:        {statePreparing, stateUpdating},
	tenants.Ready:           {stateReady, stateReady},
	tenants.Degraded:        {stateProblem, stateProblem},
	tenants.Blocked:         {stateProblem, stateProblem},
	tenants.Failed:          {stateProblem, stateProblem},
	tenants.PendingDeletion: {stateClosing, stateClosing},
	tenants.Deleting:        {stateDeleting, stateDeleting},
	tenants.Deleted:         {},
	tenants.Purged:          {},
}

// stateOf is the state shown for a phase; empty: not listed.
func stateOf(phase string, delivered bool) string {
	s := states[phase]
	if delivered {
		return s.after
	}
	return s.before
}

// Whether the owner can log in (12 §7).
const (
	accessConnectable = "Connectable"
	accessPreparing   = "Preparing"
	accessUnavailable = "Unavailable"
)

// accessOf is the table of 12 §7, the first row that matches. state and
// reason are those of the admin API's access object (03 §4.6).
func accessOf(delivered, running bool, state, reason string) string {
	switch {
	case !delivered,
		state == resources.AccountPending,
		state == resources.AccountInactive && reason == tenants.AccessWaitingForHostKey:
		return accessPreparing
	case state == resources.AccountActive && running:
		return accessConnectable
	}
	return accessUnavailable
}

// Power as the agent reports it (PVE's word) and as the owner sees it.
const (
	vmRunning    = "running"
	powerRunning = "Running"
	powerStopped = "Stopped"
)

// snapshot runs fn on one view of the database, so that the owner that was
// checked and the data that are shown belong together.
func (s *Service) snapshot(ctx context.Context, fn func(tx pgx.Tx) error) error {
	return pgx.BeginTxFunc(ctx, s.DB.Pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, fn)
}

// Environments implements portal.Environments.
func (s *Service) Environments(ctx context.Context, userID string) ([]portal.Environment, error) {
	var out []portal.Environment
	err := s.snapshot(ctx, func(tx pgx.Tx) error {
		list, err := tenants.List(ctx, tx, tenants.Filter{Owner: userID})
		if err != nil {
			return err
		}
		list = slices.DeleteFunc(list, func(t tenants.Tenant) bool { return !t.HeldBy(userID) })
		slices.SortFunc(list, func(a, b tenants.Tenant) int {
			return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), cmp.Compare(a.ID, b.ID))
		})
		out = make([]portal.Environment, 0, len(list))
		for _, t := range list {
			e, err := s.view(ctx, tx, t)
			if err != nil {
				return err
			}
			out = append(out, e)
		}
		return nil
	})
	return out, err
}

// Environment implements portal.Environments.
func (s *Service) Environment(ctx context.Context, userID, id string) (portal.Environment, error) {
	var out portal.Environment
	err := s.snapshot(ctx, func(tx pgx.Tx) error {
		t, err := held(ctx, tx, userID, id)
		if err != nil {
			return err
		}
		out, err = s.view(ctx, tx, t)
		return err
	})
	return out, err
}

// held reads a tenant of the user's; anything else is not found.
func held(ctx context.Context, q tenants.Querier, userID, id string) (tenants.Tenant, error) {
	t, err := tenants.Get(ctx, q, id)
	if err == nil && !t.HeldBy(userID) {
		err = pg.ErrNotFound
	}
	return t, err
}

// view picks what the owner may see of t (12 §2.2 item 4).
func (s *Service) view(ctx context.Context, tx pgx.Tx, t tenants.Tenant) (portal.Environment, error) {
	delivered := t.DeliveredAt != nil
	e := portal.Environment{ID: t.ID, State: stateOf(t.Phase, delivered), Software: t.Software,
		DeliveredAt: utc(t.DeliveredAt), Services: []portal.EnvironmentService{}}
	term, err := pg.ReadTerm(ctx, tx, t.ID, s.Tenants.Clock())
	if err != nil {
		return e, err
	}
	e.Term = term
	if t.Phase == tenants.PendingDeletion || t.Phase == tenants.Deleting {
		if term != nil {
			term.CanRenew = false
		}
	}
	if term.Paused() {
		e.Access.State = accessUnavailable
		e.DeleteAfter = utc(t.DeleteAfter)
		return e, nil
	}
	if t.Phase == tenants.PendingDeletion {
		e.DeleteAfter = utc(t.DeleteAfter)
	}
	var address string
	var revision int
	running := false
	if t.Host != nil {
		var specB, statusB []byte
		err := tx.QueryRow(ctx, `SELECT host(h.address), COALESCE(a.schema_revision, 0), COALESCE(r.spec_bytes, ''), COALESCE(rs.status, 'null'::jsonb)
			FROM hosts h
			LEFT JOIN agents a ON a.host = h.name
			LEFT JOIN resources r ON r.host = h.name AND r.kind = 'Tenant' AND r.name = $2
			LEFT JOIN resource_status rs ON rs.host = r.host AND rs.kind = r.kind AND rs.name = r.name
			WHERE h.name = $1`, *t.Host, t.ID).Scan(&address, &revision, &specB, &statusB)
		if err != nil {
			return e, err
		}
		if len(specB) > 0 {
			var spec resources.TenantSpec
			if err := json.Unmarshal(specB, &spec); err != nil {
				return e, fmt.Errorf("declaration of tenant %s: %w", t.ID, err)
			}
			z := spec.Work.Sizes
			e.Resources = &portal.EnvironmentResources{Cores: z.Cores, MemoryMiB: z.MemoryMiB, DiskGiB: z.DiskGiB}
		}
		var st resources.TenantStatus
		_ = json.Unmarshal(statusB, &st)
		if st.EgressIP != "" {
			e.EgressIP = &st.EgressIP
		}
		if w := st.Work; w != nil {
			if w.Power != "" {
				running = w.Power == vmRunning
				e.Power = ptr(powerStopped)
				if running {
					e.Power = ptr(powerRunning)
				}
			}
			if delivered {
				// What this work VM has, not what the next one will get.
				e.Software = []string{}
				for _, p := range w.Software {
					if p.State == resources.SoftwareDone {
						e.Software = append(e.Software, p.Name)
					}
				}
			}
		}
	}

	a, err := tenants.View(ctx, tx, s.Vault, t, address, revision)
	if err != nil {
		return e, err
	}
	e.Access = portal.EnvironmentAccess{State: accessOf(delivered, running, a.State, a.Reason)}
	if delivered {
		e.Access.Login, e.Access.KnownHosts = a.Login, a.KnownHosts
	}
	if k := a.Key; k != nil {
		e.Access.KeyFingerprint, e.Access.KeySource, e.Access.PrivateKeyStored = &k.Fingerprint, ptr("own"), k.PrivateKeyStored
		if k.Source == tenants.KeySourceGenerated {
			e.Access.KeySource = ptr("generated")
		}
	}

	v, err := s.Tenants.ServicesView(ctx, tx, t)
	if err != nil {
		return e, err
	}
	e.PlainHTTPAvailable = v.PlainHTTPAvailable
	for _, p := range v.Ports {
		x := portal.EnvironmentService{Port: p.Port, Protocol: p.Protocol, PlainHTTP: p.PlainHTTP, Note: portal.UserWords(p.Note),
			Live: p.Live && !p.Frozen && !p.Held, Meridian: p.Meridian}
		if p.URL != "" {
			x.URL = ptr(p.URL)
		}
		e.Services = append(e.Services, x)
	}
	names := make([]string, len(e.Software))
	for i, n := range e.Software {
		names[i] = portal.UserWords(n)
	}
	e.Software = names
	return e, nil
}

func ptr[T any](v T) *T { return &v }

func utc(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	return ptr(t.UTC())
}

// ---------- login keys ----------

// SetLoginKey implements portal.Environments.
func (s *Service) SetLoginKey(ctx context.Context, id string, by portal.KeyChange, publicKey string) error {
	k, err := tenants.ParseAccessKey(publicKey)
	if err != nil {
		return err
	}
	return s.change(ctx, id, by, func(ts *tenants.Service) error { return ts.SetAccessKey(ctx, id, k) })
}

// GenerateLoginKey implements portal.Environments.
func (s *Service) GenerateLoginKey(ctx context.Context, id string, by portal.KeyChange) error {
	return s.change(ctx, id, by, func(ts *tenants.Service) error {
		_, err := ts.GenerateAccessKey(ctx, id)
		return err
	})
}

// RevokeLoginKey implements portal.Environments.
func (s *Service) RevokeLoginKey(ctx context.Context, id string, by portal.KeyChange) error {
	return s.change(ctx, id, by, func(ts *tenants.Service) error { return ts.ClearAccessKey(ctx, id) })
}

// ForgetPrivateKey implements portal.Environments.
func (s *Service) ForgetPrivateKey(ctx context.Context, id string, by portal.KeyChange) error {
	return s.change(ctx, id, by, func(ts *tenants.Service) error { return ts.DropLoginPrivateKey(ctx, id) })
}

// PrivateKey implements portal.Environments.
func (s *Service) PrivateKey(ctx context.Context, id string, by portal.KeyChange) (portal.LoginKey, error) {
	pem, fingerprint, err := s.as(by).RevealLoginKey(ctx, id)
	if err != nil {
		return portal.LoginKey{}, refused(err)
	}
	return portal.LoginKey{Fingerprint: fingerprint, PEM: pem}, nil
}

func (s *Service) as(by portal.KeyChange) *tenants.Service {
	return s.Tenants.For(tenants.Holder{Revoke: by.Revoke, UserID: by.UserID, Session: by.Session, Audit: by.Audit})
}

// change runs fn unless the tenant's host is not to be written to, as the
// admin API does (03 §4.1).
func (s *Service) change(ctx context.Context, id string, by portal.KeyChange, fn func(ts *tenants.Service) error) error {
	t, err := held(ctx, s.DB.Pool, by.UserID, id)
	if err != nil {
		return err
	}
	if t.Host != nil {
		a, err := s.DB.GetAgent(ctx, *t.Host)
		if err != nil && !errors.Is(err, pg.ErrNotFound) {
			return err
		}
		if err == nil && a.WriteBlockedReason != nil {
			return portal.ErrNotAvailable
		}
	}
	return refused(fn(s.as(by)))
}

// refused turns what the tenants package says into what the portal may
// tell: no phase, no reason, no host.
func refused(err error) error {
	re, ok := resources.AsError(err)
	switch {
	case !ok:
		return err
	case re.Code == resources.CodeConflict && re.Details["reason"] == tenants.ReasonKeyLimit:
		return portal.ErrKeyLimit
	case re.Code == resources.CodeConflict:
		return portal.ErrNotAvailable
	case re.Code == resources.CodeSchemaInvalidValue && re.Details["field"] == "name":
		return err // the name of an API key, which the user chose
	case re.Code == resources.CodeNotFound && re.Details["reason"] == tenants.ReasonNoStoredKey:
		return portal.ErrNoStoredKey
	}
	// Not the user's doing: %v, so that nobody takes its words for an answer
	// about the request.
	return fmt.Errorf("change to a key: %v", err)
}

// ---------- the Meridian (docs/13) ----------

// States of the entrance to a Meridian (03 §4.12).
const (
	meridianNotSet    = "NotSet"
	meridianPreparing = "Preparing"
	meridianReady     = "Ready"
	meridianClosed    = "Closed"
)

// Meridian implements portal.Environments.
func (s *Service) Meridian(ctx context.Context, userID, id string) (portal.Meridian, error) {
	out := portal.Meridian{State: meridianNotSet, MaxKeys: tenants.MaxMeridianKeys}
	err := s.snapshot(ctx, func(tx pgx.Tx) error {
		t, err := held(ctx, tx, userID, id)
		if err != nil {
			return err
		}
		v, err := s.Tenants.ServicesView(ctx, tx, t)
		if err != nil {
			return err
		}
		for _, p := range v.Ports {
			switch {
			case !p.Meridian:
				// One of the ports nobody has looked at since a restore may be
				// the Meridian (13 §5).
				if p.Held && out.State == meridianNotSet {
					out.State = meridianClosed
				}
				continue
			case p.Frozen, p.URL == "", t.Phase == tenants.PendingDeletion, t.Phase == tenants.Deleting:
				out.State = meridianClosed
			case !p.Live:
				out.State, out.BaseURL = meridianPreparing, ptr(p.URL)
			default:
				out.State, out.BaseURL = meridianReady, ptr(p.URL)
			}
			break
		}
		return nil
	})
	return out, err
}

// Subscriptions implements portal.Environments. The address is the route
// table's: an entrance that is closed is not asked either.
func (s *Service) Subscriptions(ctx context.Context, userID, id string) (portal.Subscriptions, error) {
	out := portal.Subscriptions{Items: []portal.Subscription{}}
	if _, err := held(ctx, s.DB.Pool, userID, id); err != nil {
		return out, err
	}
	at, tag, origin, ok := s.Tenants.Routes.SubscriptionTarget(id)
	if !ok {
		return out, portal.ErrMeridianUnavailable
	}
	v, err := s.meridians.ReadWithKey(ctx, userID+" "+id+" "+tag, at, origin)
	if errors.Is(err, meridian.ErrUnreadable) {
		// Not logged: it is the user's Meridian, and they are told.
		return out, portal.ErrMeridianUnavailable
	}
	if err != nil {
		return out, err
	}
	out.ObservedAt = v.ObservedAt
	for _, i := range v.Items {
		out.Items = append(out.Items, portal.Subscription{ID: i.ID, Name: i.Name, Current: i.Current, Plan: known(i.Plan), Account: known(i.Account),
			Connected: i.Connected, FiveHour: window(i.FiveHour), SevenDay: window(i.SevenDay)})
	}
	return out, nil
}

func known(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func window(w *meridian.Window) *portal.QuotaWindow {
	if w == nil {
		return nil
	}
	return &portal.QuotaWindow{Utilization: w.Utilization, ResetsAt: w.ResetsAt}
}

// APIKeys implements portal.Environments.
func (s *Service) APIKeys(ctx context.Context, userID, id string) ([]portal.APIKey, error) {
	var out []portal.APIKey
	err := s.snapshot(ctx, func(tx pgx.Tx) error {
		if _, err := held(ctx, tx, userID, id); err != nil {
			return err
		}
		list, err := tenants.MeridianKeys(ctx, tx, id)
		for _, k := range list {
			out = append(out, apiKey(k))
		}
		return err
	})
	return out, err
}

func apiKey(k tenants.MeridianKey) portal.APIKey {
	return portal.APIKey{ID: k.ID, Name: k.Name, Suffix: k.Suffix, CreatedAt: k.CreatedAt.UTC(), RotatedAt: utc(k.RotatedAt), LastUsedAt: utc(k.LastUsedAt)}
}

// The operations on API keys send nothing to the host, so they do not ask
// whether it takes writes.

func shown(k tenants.MeridianKey, value string, err error) (portal.APIKey, string, error) {
	if err != nil {
		return portal.APIKey{}, "", refused(err)
	}
	return apiKey(k), value, nil
}

// CreateAPIKey implements portal.Environments.
func (s *Service) CreateAPIKey(ctx context.Context, id string, by portal.KeyChange, name string) (portal.APIKey, string, error) {
	return shown(s.as(by).CreateMeridianKey(ctx, id, name))
}

// RotateAPIKey implements portal.Environments.
func (s *Service) RotateAPIKey(ctx context.Context, id string, by portal.KeyChange, keyID string) (portal.APIKey, string, error) {
	return shown(s.as(by).RotateMeridianKey(ctx, id, keyID))
}

// RevealAPIKey implements portal.Environments.
func (s *Service) RevealAPIKey(ctx context.Context, id string, by portal.KeyChange, keyID string) (portal.APIKey, string, error) {
	return shown(s.as(by).RevealMeridianKey(ctx, id, keyID))
}

// DeleteAPIKey implements portal.Environments.
func (s *Service) DeleteAPIKey(ctx context.Context, id string, by portal.KeyChange, keyID string) error {
	return refused(s.as(by).DeleteMeridianKey(ctx, id, keyID))
}
