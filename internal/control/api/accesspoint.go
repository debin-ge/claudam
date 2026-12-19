package api

import (
	"bytes"
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"claudam/internal/control/accesspoint"
	"claudam/internal/control/tenants"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// The platform access point of a host (03 §4.8; M8-06).

func init() { extraRoutes = append(extraRoutes, (*Server).routesAccessPoint) }

func (s *Server) routesAccessPoint() {
	s.handle("GET /api/v1/hosts/{h}/access-point", s.getAccessPoint)
	s.handle("PATCH /api/v1/hosts/{h}/access-point", s.patchAccessPoint)
	s.handle("DELETE /api/v1/hosts/{h}/access-point", s.deleteAccessPoint)
	s.handle("POST /api/v1/hosts/{h}/access-point/actions/rebuild", s.rebuildAccessPoint)
	s.handle("POST /api/v1/hosts/{h}/access-point/actions/retry", s.retryAccessPoint)
}

func (s *Server) accessPoints() *accesspoint.Service {
	if s.AccessPoints != nil {
		return s.AccessPoints
	}
	kick := func(h string) {
		if s.Sync != nil {
			s.Sync.Kick(h)
		}
	}
	return &accesspoint.Service{DB: s.DB, Vault: s.Keys.Master, Kick: kick}
}

func noAccessPoint(host string) error {
	return Errorf(http.StatusNotFound, resources.CodeNotFound, "host %s has no access point", host)
}

func (s *Server) getAccessPoint(w http.ResponseWriter, r *http.Request) error {
	host := r.PathValue("h")
	if _, err := s.DB.GetHost(r.Context(), host); errors.Is(err, pg.ErrNotFound) {
		return Errorf(http.StatusNotFound, resources.CodeNotFound, "no host %s", host)
	}
	v, err := accesspoint.GetView(r.Context(), s.DB, host)
	if errors.Is(err, pg.ErrNotFound) {
		return noAccessPoint(host)
	}
	if err != nil {
		return err
	}
	return OK(w, v)
}

func (s *Server) patchAccessPoint(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	host := r.PathValue("h")
	Target(r, resources.KindAccessPoint, "")
	if _, err := s.loadHost(ctx, host); err != nil {
		return err
	}
	body := Body(r)
	if len(bytes.TrimSpace(body)) == 0 {
		body = []byte("{}")
	}
	res, err := s.accessPoints().Patch(ctx, host, body, MergePatch)
	if err != nil {
		return err
	}
	Target(r, resources.KindAccessPoint, res.Name)
	return OK(w, res)
}

func (s *Server) deleteAccessPoint(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	host := r.PathValue("h")
	Target(r, resources.KindAccessPoint, "")
	if err := RequireConfirm(r.URL.Query().Get("confirm"), host); err != nil {
		return err
	}
	if _, err := s.loadHost(ctx, host); err != nil {
		return err
	}
	res, err := s.accessPoints().Delete(ctx, host)
	if err != nil {
		return err
	}
	Target(r, resources.KindAccessPoint, res.Name)
	return OK(w, res)
}

func (s *Server) rebuildAccessPoint(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	host := r.PathValue("h")
	Target(r, resources.KindAccessPoint, "")
	var req templateReq
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	if _, err := s.loadHost(ctx, host); err != nil {
		return err
	}
	res, err := s.accessPoints().Rebuild(ctx, host, req.Template)
	if err != nil {
		return err
	}
	Target(r, resources.KindAccessPoint, res.Name)
	return OK(w, res)
}

// retryAccessPoint sends Retry to the access point, bound to its current
// generation (02 §6.2).
func (s *Server) retryAccessPoint(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	host := r.PathValue("h")
	Target(r, resources.KindAccessPoint, "")
	p := &resources.RetryParams{}
	if len(bytes.TrimSpace(Body(r))) == 0 {
		p.Scope = resources.RetryScopeSteps
	} else if err := DecodeJSON(r, p); err != nil {
		return err
	}
	if err := validateHostActionParams(resources.ActionRetry, p); err != nil {
		return err
	}
	if _, err := s.loadHost(ctx, host); err != nil {
		return err
	}
	ap, err := tenants.LiveAccessPoint(ctx, s.DB.Pool, host)
	if errors.Is(err, pg.ErrNotFound) {
		return noAccessPoint(host)
	}
	if err != nil {
		return err
	}
	Target(r, resources.KindAccessPoint, ap.Name)
	id, err := s.InsertAction(ctx, host, resources.ActionRetry, resources.KindAccessPoint, ap.Name, resources.GenerationPre{Generation: ap.Generation}, p)
	if err != nil {
		return err
	}
	return Accepted(w, map[string]any{"actionId": id})
}

// TooOld is a resource held back because the host's agent reports an
// older schema revision than it needs (03 §3.2a, §4.3).
type TooOld struct {
	Kind              string `json:"kind"`
	Name              string `json:"name"`
	MinSchemaRevision int    `json:"minSchemaRevision"`
}

// tooOldFor lists the resources of host waiting for a newer agent.
func tooOldFor(ctx context.Context, db *pg.DB, host string, rev int) ([]TooOld, error) {
	rows, err := db.Pool.Query(ctx, `SELECT kind, name, min_schema_revision FROM resources WHERE host = $1 AND deleted_at IS NULL
		AND delivered_generation < generation AND min_schema_revision > $2 ORDER BY kind, name`, host, rev)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (TooOld, error) {
		var t TooOld
		err := r.Scan(&t.Kind, &t.Name, &t.MinSchemaRevision)
		return t, err
	})
	if out == nil {
		out = []TooOld{}
	}
	return out, err
}
