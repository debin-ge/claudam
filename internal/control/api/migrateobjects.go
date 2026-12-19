package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"claudam/internal/control/enroll"
	"claudam/internal/core"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// migrate-objects (03 §4.3, 04 §15.4, M11-07): the next HostConfig
// generation of an old-family host, in the new family. The agent converges
// to it by the normal reconcile; nothing else is sent.

func init() { extraRoutes = append(extraRoutes, (*Server).routesMigrateObjects) }

func (s *Server) routesMigrateObjects() {
	s.handle("POST /api/v1/hosts/{h}/migrate-objects", s.migrateObjects)
}

// details.reason of the 409 answers (03 §4.3).
const (
	migrateNoConfig           = "NoConfig"
	migrateAlreadyMigrated    = "AlreadyMigrated"
	migrateAgentTooOld        = "AgentTooOld"
	migrateNotConverged       = "NotConverged"
	migrateResourcesInTransit = "ResourcesInTransit"
	migrateHostBusy           = "HostBusy"
)

func migrateConflict(reason, format string, args ...any) *HTTPError {
	e := Errorf(http.StatusConflict, resources.CodeConflict, format, args...)
	e.Err = e.Err.WithDetail("reason", reason)
	return e
}

func (s *Server) migrateObjects(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	name := r.PathValue("h")
	Target(r, resources.KindHostConfig, name)
	var req struct {
		Confirm string `json:"confirm"`
	}
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	if err := RequireConfirm(req.Confirm, name); err != nil {
		return err
	}
	if _, err := s.loadHost(ctx, name); err != nil {
		return err
	}
	// Held until the generation is stored: a layout migration takes the
	// host before it looks at the HostConfig (migrateLayout), so it either
	// refuses this one or sees the new generation and refuses itself.
	if s.Enroll != nil {
		release, ok := s.Enroll.Reserve(name)
		if !ok {
			return migrateConflict(migrateHostBusy, "%v", enroll.ErrBusy)
		}
		defer release()
	}
	cur, err := s.DB.GetResource(ctx, name, resources.KindHostConfig, name)
	if errors.Is(err, pg.ErrNotFound) {
		return migrateConflict(migrateNoConfig, "host %s has no HostConfig yet", name)
	}
	if err != nil {
		return err
	}
	var spec resources.HostConfigSpec
	if err := json.Unmarshal(cur.SpecBytes, &spec); err != nil {
		return err
	}
	if !spec.Names().Legacy {
		return migrateConflict(migrateAlreadyMigrated, "the PVE objects of %s already have the new names", name)
	}
	if err := s.migrationReady(ctx, name, cur); err != nil {
		return err
	}
	next := spec.InFamily(core.Claudam)
	normalizeHostConfig(&next)
	if err := resources.ValidateHostConfig(name, &next); err != nil {
		return err
	}
	b, err := resources.Canonicalize(next)
	if err != nil {
		return err
	}
	// The rule the agent applies to this generation (02 §2.1, invariant 4).
	if err := resources.CheckMutability(resources.KindHostConfig, cur.SpecBytes, b); err != nil {
		return err
	}
	var gen int64
	if err := s.DB.Tx(ctx, func(tx pgx.Tx) error {
		// The checks above hold for the generation read; another change
		// may have landed since (08 rule 7.21).
		var now int64
		if err := tx.QueryRow(ctx, `SELECT generation FROM resources WHERE host = $1 AND kind = $2 AND name = $3 FOR UPDATE`,
			name, resources.KindHostConfig, name).Scan(&now); err != nil {
			return err
		}
		if now != cur.Generation {
			return migrateConflict(migrateNotConverged, "the HostConfig of %s changed meanwhile (generation %d, now %d)", name, cur.Generation, now)
		}
		var err error
		gen, _, err = pg.PutResource(ctx, tx, name, resources.KindHostConfig, name, b, nil)
		return err
	}); err != nil {
		return err
	}
	w.Header().Set("ETag", etag(gen))
	if s.Sync != nil {
		s.Sync.Kick(name)
	}
	// The rules keep their digest; their comments change with the next
	// FirewallApply (04 §15.4.5).
	return OK(w, map[string]any{"generation": gen, "spec": json.RawMessage(b), "firewallApplyNeeded": true})
}

// migrationReady checks the agent, the HostConfig and the host's other
// resources (03 §4.3, 04 §15.4.6).
func (s *Server) migrationReady(ctx context.Context, host string, hc pg.Resource) error {
	ag, err := s.DB.GetAgent(ctx, host)
	if err != nil && !errors.Is(err, pg.ErrNotFound) {
		return err
	}
	var st resources.HostConfigStatus
	stRow, err := s.DB.GetStatus(ctx, host, resources.KindHostConfig, host)
	switch {
	case errors.Is(err, pg.ErrNotFound):
	case err != nil:
		return err
	default:
		if err := json.Unmarshal(stRow.Status, &st); err != nil {
			return err
		}
	}
	if ag.SchemaRevision < resources.RevisionObjectMigration || st.Agent.State != resources.AgentRunning {
		e := migrateConflict(migrateAgentTooOld, "the agent on %s is at schema revision %d (%s); the migration needs %d with its upgrade confirmed",
			host, ag.SchemaRevision, st.Agent.State, resources.RevisionObjectMigration)
		e.Err = e.Err.WithDetail("schemaRevision", ag.SchemaRevision).WithDetail("agentState", st.Agent.State)
		return e
	}
	if stRow.ObservedGeneration != hc.Generation {
		return migrateConflict(migrateNotConverged, "the agent on %s has not converged generation %d of its HostConfig (observed %d)",
			host, hc.Generation, stRow.ObservedGeneration)
	}
	var notTrue []string
	for _, c := range st.Conditions {
		if c.Class == resources.ClassStep && c.Status != resources.CondTrue {
			notTrue = append(notTrue, c.Type)
		}
	}
	if len(notTrue) > 0 {
		e := migrateConflict(migrateNotConverged, "HostConfig conditions of %s are not all true: %v", host, notTrue)
		e.Err = e.Err.WithDetail("conditions", notTrue)
		return e
	}
	transit, err := s.resourcesInTransit(ctx, host)
	if err != nil {
		return err
	}
	if len(transit) > 0 {
		e := migrateConflict(migrateResourcesInTransit, "%d resources on %s are on their way", len(transit), host)
		e.Err = e.Err.WithDetail("resources", transit)
		return e
	}
	return nil
}

// objectsMigrating reports whether the object migration of host is on its
// way: the HostConfig is in the new family and the agent has not converged
// it, or ObjectsMigrated is not true (03 §4.3 migrate-layout).
func (s *Server) objectsMigrating(ctx context.Context, host string) (bool, error) {
	cur, err := s.DB.GetResource(ctx, host, resources.KindHostConfig, host)
	if errors.Is(err, pg.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var spec resources.HostConfigSpec
	if err := json.Unmarshal(cur.SpecBytes, &spec); err != nil {
		return false, err
	}
	if spec.Names().Legacy {
		return false, nil
	}
	stRow, err := s.DB.GetStatus(ctx, host, resources.KindHostConfig, host)
	if errors.Is(err, pg.ErrNotFound) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if stRow.ObservedGeneration != cur.Generation {
		return true, nil
	}
	var st resources.HostConfigStatus
	if err := json.Unmarshal(stRow.Status, &st); err != nil {
		return false, err
	}
	for _, c := range st.Conditions {
		if c.Type == resources.CondObjectsMigrated {
			return c.Status != resources.CondTrue, nil
		}
	}
	return false, nil
}

// Phases in the middle of creating, changing or deleting (02 §7, §10.4).
var (
	transitTenantPhases   = []string{resources.TenantPending, resources.TenantProvisioning, resources.TenantUpdating, resources.TenantDeleting}
	transitTemplatePhases = []string{resources.TemplatePending, resources.TemplateDownloading, resources.TemplateBuilding,
		resources.TemplateInstalling, resources.TemplateSealing}
)

type transitResource struct {
	Kind  string `json:"kind"`
	Name  string `json:"name"`
	Phase string `json:"phase"`
}

// resourcesInTransit lists the tenants, access points and templates of a
// host that are not settled: not delivered or converged at their
// generation, or in a phase of creating, changing or deleting.
func (s *Server) resourcesInTransit(ctx context.Context, host string) ([]transitResource, error) {
	rs, err := s.DB.ListResources(ctx, host)
	if err != nil {
		return nil, err
	}
	var out []transitResource
	for _, r := range rs {
		var phases []string
		switch r.Kind {
		case resources.KindTenant, resources.KindAccessPoint:
			phases = transitTenantPhases
		case resources.KindTemplate:
			phases = transitTemplatePhases
		default:
			continue
		}
		if r.DeletedAt != nil {
			continue // purged: gone from the host (05 §2)
		}
		st, err := s.DB.GetStatus(ctx, host, r.Kind, r.Name)
		if err != nil && !errors.Is(err, pg.ErrNotFound) {
			return nil, err
		}
		if err == nil && st.ObservedGeneration == r.Generation && !slices.Contains(phases, st.Phase) {
			continue
		}
		out = append(out, transitResource{Kind: r.Kind, Name: r.Name, Phase: st.Phase})
	}
	return out, nil
}
