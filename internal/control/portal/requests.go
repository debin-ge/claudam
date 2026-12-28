package portal

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"claudam/internal/control/software"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// Asking for an environment (12 §6), and what the operator tells
// everybody.

func (s *Server) routesRequests() {
	s.handle(route{pattern: "GET /software", run: s.listSoftware})
	s.handle(route{pattern: "GET /requests", run: s.listRequests})
	s.handle(route{pattern: "POST /requests", run: s.submitRequest})
	s.handle(route{pattern: "DELETE /requests/{request}", run: s.withdrawRequest})
	s.handle(route{pattern: "GET /announcements", run: s.listAnnouncements})
	s.handle(route{pattern: "GET /activity", run: s.listActivity})
}

const (
	// maxPurpose bounds what a user writes about a request, in characters.
	maxPurpose = 500
	// requestsShown is how many of a user's requests are listed.
	requestsShown = 50
)

type softwareJSON struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Requires    []string `json:"requires"`
}

// listSoftware shows names, descriptions and what has to come first; the
// scripts are the operator's.
func (s *Server) listSoftware(c *call) error {
	list, err := software.List(c.ctx(), s.DB.Pool)
	if err != nil {
		return err
	}
	out := make([]softwareJSON, 0, len(list))
	for _, x := range list {
		out = append(out, softwareJSON{Name: x.Name, Description: x.Description, Requires: x.Requires})
	}
	return c.ok(map[string]any{"items": out})
}

type requestJSON struct {
	ID            string     `json:"id"`
	State         string     `json:"state"`
	Purpose       string     `json:"purpose"`
	Software      []string   `json:"software"`
	CreatedAt     time.Time  `json:"createdAt"`
	DecidedAt     *time.Time `json:"decidedAt,omitempty"`
	Reason        string     `json:"reason,omitempty"`
	EnvironmentID string     `json:"environmentId,omitempty"`
}

func requestView(r pg.EnvRequest) requestJSON {
	v := requestJSON{ID: r.ID, State: r.State, Purpose: r.Purpose, Software: r.Software, CreatedAt: r.CreatedAt.UTC(), Reason: r.Reason}
	if r.DecidedAt != nil {
		at := r.DecidedAt.UTC()
		v.DecidedAt = &at
	}
	if r.TenantID != nil {
		v.EnvironmentID = *r.TenantID
	}
	return v
}

func (s *Server) listRequests(c *call) error {
	list, err := s.DB.Requests(c.ctx(), pg.RequestQuery{UserID: c.user.ID, Limit: requestsShown})
	if err != nil {
		return err
	}
	out := make([]requestJSON, 0, len(list))
	for _, r := range list {
		out = append(out, requestView(r))
	}
	return c.ok(map[string]any{"items": out})
}

type submitReq struct {
	Purpose  string   `json:"purpose"`
	Software []string `json:"software"`
}

func (s *Server) submitRequest(c *call) error {
	c.result("invalid")
	var req submitReq
	if err := c.decode(&req); err != nil {
		return err
	}
	req.Purpose = strings.TrimSpace(req.Purpose)
	n := utf8.RuneCountInString(req.Purpose)
	if n < 1 || n > maxPurpose || !utf8.ValidString(req.Purpose) || strings.ContainsFunc(req.Purpose, func(r rune) bool {
		return unicode.IsControl(r) && r != '\n' && r != '\t'
	}) {
		return invalid("purpose", "purpose must be 1 to 500 characters of text")
	}
	if _, err := software.Resolve(c.ctx(), s.DB.Pool, "software", req.Software); err != nil {
		if _, bad := resources.AsError(err); bad {
			return invalid("software", "software must name items of the catalogue, each once and after the ones it requires")
		}
		return err
	}
	id, err := randomID("req_")
	if err != nil {
		return err
	}
	r := pg.EnvRequest{ID: id, Purpose: req.Purpose, Software: slices.Clone(req.Software), State: pg.RequestPending, CreatedAt: s.Now().UTC()}
	if r.Software == nil {
		r.Software = []string{}
	}
	c.target("EnvironmentRequest", id)
	c.result("submitted")
	err = s.DB.SubmitRequest(c.ctx(), pg.NewRequest{Request: r, UserID: c.user.ID, Session: c.session.ID, Audit: c.auditRecord(http.StatusCreated)})
	if err != nil {
		c.result("refused")
		return userChangeRefused(err)
	}
	c.audited = true
	return c.json(http.StatusCreated, requestView(r))
}

// userChangeRefused is the answer to a change that the database refused.
func userChangeRefused(err error) error {
	switch {
	case errors.Is(err, pg.ErrRequestPending):
		return conflict("RequestPending", "there is a pending request already")
	case errors.Is(err, pg.ErrTenantLimit):
		return conflict("TenantLimitReached", "no more environments are possible for this account")
	case errors.Is(err, pg.ErrAlreadyDecided):
		return conflict("AlreadyDecided", "the request was decided already")
	case errors.Is(err, pg.ErrOwnsTenants):
		return conflict("OwnsTenants", "there are environments or a pending request left")
	case errors.Is(err, pg.ErrUserDisabled), errors.Is(err, pg.ErrSessionEnded):
		return errUnauthorized
	}
	return err
}

func (s *Server) withdrawRequest(c *call) error {
	if err := c.noBody(); err != nil {
		return err
	}
	id := c.r.PathValue("request")
	c.target("EnvironmentRequest", id)
	c.result("withdrawn")
	if err := s.DB.WithdrawRequest(c.ctx(), c.user.ID, c.session.ID, id, s.Now().UTC(), c.auditRecord(http.StatusNoContent)); err != nil {
		c.result("refused")
		return userChangeRefused(err)
	}
	c.audited = true
	return c.empty(http.StatusNoContent)
}

type announcementJSON struct {
	ID          string    `json:"id"`
	Title       string    `json:"title"`
	Body        string    `json:"body"`
	PublishedAt time.Time `json:"publishedAt"`
}

func (s *Server) listAnnouncements(c *call) error {
	list, err := s.DB.CurrentAnnouncements(c.ctx(), s.Now())
	if err != nil {
		return err
	}
	out := make([]announcementJSON, 0, len(list))
	for _, a := range list {
		out = append(out, announcementJSON{ID: a.ID, Title: a.Title, Body: a.Body, PublishedAt: a.StartsAt.UTC()})
	}
	return c.ok(map[string]any{"items": out})
}

type closeReq struct {
	Confirm string `json:"confirm"`
}

// closeAccount is DELETE /me (12 §8.2).
func (s *Server) closeAccount(c *call) error {
	c.target("User", c.user.ID)
	c.result("invalid")
	var req closeReq
	if err := c.decode(&req); err != nil {
		return err
	}
	if pg.EmailKey(strings.TrimSpace(req.Confirm)) != pg.EmailKey(c.user.Email) {
		return refuse(http.StatusBadRequest, resources.CodeConfirmationRequired, "", "confirm must be the address of this account")
	}
	c.result("closed")
	a := c.auditRecord(http.StatusNoContent)
	if err := s.DB.DeleteUser(c.ctx(), c.user.ID, c.session.ID, &a); err != nil {
		c.result("refused")
		return userChangeRefused(err)
	}
	c.audited = true
	s.Forget(c.user.ID)
	s.endedHere(c)
	return c.empty(http.StatusNoContent)
}

// Forget drops the links and sign-ins under way of a user who was disabled
// or is gone. Each of them would be refused in the end anyway.
func (s *Server) Forget(userID string) {
	s.resets.drop(func(r reset) bool { return r.userID == userID })
	s.pendings.drop(func(p *pending) bool { return p.userID == userID })
}
