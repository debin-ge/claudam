package api

import (
	"errors"
	"net/http"

	"claudam/internal/control/enroll"
	"claudam/internal/resources"
)

func init() { extraRoutes = append(extraRoutes, (*Server).routesMigrateLayout) }

func (s *Server) routesMigrateLayout() {
	s.handle("POST /api/v1/hosts/{h}/migrate-layout", s.migrateLayout)
}

type migrateLayoutReq struct {
	Confirm string `json:"confirm"`
}

// migrateLayout starts the layout migration over SSH (03 §4.3, 04 §15.5).
// The host is taken before the agent upgrade and the firewall confirmation
// are looked at; an upgrade started afterwards sees the host taken
// (putAgentRelease).
func (s *Server) migrateLayout(w http.ResponseWriter, r *http.Request) error {
	name := r.PathValue("h")
	Target(r, resources.KindHostConfig, name)
	var req migrateLayoutReq
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	if err := RequireConfirm(req.Confirm, name); err != nil {
		return err
	}
	if err := s.enrolledIdle(r, name, "the layout migration"); err != nil {
		return err
	}
	if err := s.Enroll.CheckMigrateLayout(r.Context(), name); errors.Is(err, enroll.ErrAgentTooOld) || errors.Is(err, enroll.ErrNotEnrolled) {
		return Errorf(http.StatusConflict, resources.CodeConflict, "%v", err)
	} else if err != nil {
		return err
	}
	release, ok := s.Enroll.Reserve(name)
	if !ok {
		return Errorf(http.StatusConflict, resources.CodeConflict, "%v", enroll.ErrBusy)
	}
	if s.Sync != nil {
		if running, v := s.Sync.Upgrading(name); running {
			release()
			return Errorf(http.StatusConflict, resources.CodeConflict, "an upgrade of the agent of %s to %s is running", name, v)
		}
	}
	if s.Firewall != nil {
		if running, _ := s.Firewall.State(name); running {
			release()
			return Errorf(http.StatusConflict, resources.CodeConflict, "a firewall transaction of %s is being confirmed", name)
		}
	}
	// migrate-objects stores its generation with the host taken, so this
	// sees it once the reservation above holds.
	if moving, err := s.objectsMigrating(r.Context(), name); err != nil {
		release()
		return err
	} else if moving {
		release()
		return Errorf(http.StatusConflict, resources.CodeConflict, "the object migration of %s is on its way", name)
	}
	go func() { _ = s.Enroll.MigrateLayoutReserved(s.Jobs, name, release) }()
	return Accepted(w, map[string]any{"name": name, "migrateLayout": "started"})
}
