package api

import (
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"claudam/internal/control/software"
	"claudam/internal/resources"
)

// Install items (03 §4.10, M10-06). The audit keeps the name, revision
// and script digest, never the script.

func init() { extraRoutes = append(extraRoutes, (*Server).routesSoftware) }

func (s *Server) routesSoftware() {
	s.handle("GET /api/v1/software", s.listSoftware)
	s.handle("PUT /api/v1/software", s.orderSoftware)
	s.handle("GET /api/v1/software/{name}", s.getSoftware)
	s.handle("PUT /api/v1/software/{name}", s.putSoftware)
	s.handle("DELETE /api/v1/software/{name}", s.deleteSoftware)
}

func (s *Server) listSoftware(w http.ResponseWriter, r *http.Request) error {
	items, err := software.List(r.Context(), s.DB.Pool)
	if err != nil {
		return err
	}
	return OK(w, map[string]any{"items": items})
}

type orderSoftwareReq struct {
	Order []string `json:"order"`
}

// orderSoftware sets the order every tenant's items install in and answers
// with the list.
func (s *Server) orderSoftware(w http.ResponseWriter, r *http.Request) error {
	Target(r, "Software", "")
	var req orderSoftwareReq
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	if err := s.DB.Tx(r.Context(), func(tx pgx.Tx) error {
		return software.Reorder(r.Context(), tx, req.Order)
	}); err != nil {
		return err
	}
	return s.listSoftware(w, r)
}

func (s *Server) getSoftware(w http.ResponseWriter, r *http.Request) error {
	name := r.PathValue("name")
	it, n, err := software.Get(r.Context(), s.DB.Pool, name)
	if errors.Is(err, software.ErrNotFound) {
		return Errorf(http.StatusNotFound, resources.CodeNotFound, "no install item %s", name)
	}
	if err != nil {
		return err
	}
	return OK(w, it.View(n, true))
}

type putSoftwareReq struct {
	Description    string   `json:"description" claudam:"optional"`
	Requires       []string `json:"requires" claudam:"optional"`
	Script         string   `json:"script"`
	Verify         string   `json:"verify"`
	TimeoutSeconds *int     `json:"timeoutSeconds" claudam:"optional"`
}

// auditItem is what the audit log keeps of an item.
func auditItem(it software.Item) map[string]any {
	return map[string]any{"name": it.Name, "revision": it.Revision, "requires": it.Requires, "scriptSha256": resources.SoftwareScriptSHA256(it.Script)}
}

// putSoftware creates or replaces an item: 201 when created, 200
// otherwise, unchanged content included.
func (s *Server) putSoftware(w http.ResponseWriter, r *http.Request) error {
	name := r.PathValue("name")
	Target(r, "Software", name)
	AuditSummary(r, map[string]any{"name": name, "script": "[not recorded]"})
	var req putSoftwareReq
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	var it software.Item
	var ch software.Change
	err := s.DB.Tx(r.Context(), func(tx pgx.Tx) error {
		var err error
		it, ch, err = software.Put(r.Context(), tx, name, software.Input{Description: req.Description, Requires: req.Requires,
			Script: req.Script, Verify: req.Verify, TimeoutSeconds: req.TimeoutSeconds})
		return err
	})
	if err != nil {
		return err
	}
	sum := auditItem(it)
	sum["change"] = string(ch)
	AuditSummary(r, sum)
	_, n, err := software.Get(r.Context(), s.DB.Pool, name)
	if err != nil && !errors.Is(err, software.ErrNotFound) {
		return err
	}
	if ch == software.Created {
		return Created(w, it.View(n, false))
	}
	return OK(w, it.View(n, false))
}

// deleteSoftware removes an item; 204 whether or not it existed, 409 while
// another item requires it. Declarations it was copied into keep it
// (03 §4.10).
func (s *Server) deleteSoftware(w http.ResponseWriter, r *http.Request) error {
	name := r.PathValue("name")
	Target(r, "Software", name)
	if err := RequireConfirm(r.URL.Query().Get("confirm"), name); err != nil {
		return err
	}
	var it software.Item
	var existed bool
	if err := s.DB.Tx(r.Context(), func(tx pgx.Tx) error {
		var err error
		it, existed, err = software.Delete(r.Context(), tx, name)
		return err
	}); err != nil {
		return err
	}
	if existed {
		AuditSummary(r, auditItem(it))
	} else {
		AuditSummary(r, map[string]any{"name": name, "existed": false})
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
