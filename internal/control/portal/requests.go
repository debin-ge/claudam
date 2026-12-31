package portal

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"claudam/internal/control/software"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

func (s *Server) routesInformation() {
	s.handle(route{pattern: "GET /software", run: s.listSoftware})
	s.handle(route{pattern: "GET /announcements", run: s.listAnnouncements})
	s.handle(route{pattern: "GET /activity", run: s.listActivity})
}

type softwareJSON struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// listSoftware shows what every environment comes with, in install order:
// names and descriptions; the scripts are the operator's.
func (s *Server) listSoftware(c *call) error {
	list, err := software.List(c.ctx(), s.DB.Pool)
	if err != nil {
		return err
	}
	out := make([]softwareJSON, 0, len(list))
	for _, x := range list {
		out = append(out, softwareJSON{Name: UserWords(x.Name), Description: UserWords(x.Description)})
	}
	return c.ok(map[string]any{"items": out})
}

// userChangeRefused is the answer to a change that the database refused.
func userChangeRefused(err error) error {
	switch {
	case errors.Is(err, pg.ErrTenantLimit):
		return conflict("TenantLimitReached", "no more environments are possible for this account")
	case errors.Is(err, pg.ErrOwnsTenants):
		return conflict("OwnsTenants", "there are environments or unsettled orders")
	case errors.Is(err, pg.ErrUserDisabled), errors.Is(err, pg.ErrSessionEnded):
		return errUnauthorized
	}
	return err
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
