package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/oklog/ulid/v2"

	"claudam/internal/control/scheduler"
	"claudam/internal/control/tenants"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// Users of the portal, their requests, who owns a tenant, and
// announcements (03 §4.13).

func (s *Server) routesPortalUsers() {
	s.handle("GET /api/v1/users", s.listUsers)
	s.handle("GET /api/v1/users/{id}", s.getUser)
	s.handle("PATCH /api/v1/users/{id}", s.patchUser)
	s.handle("DELETE /api/v1/users/{id}", s.deleteUser)
	s.handle("GET /api/v1/environment-requests", s.listEnvRequests)
	s.handle("POST /api/v1/environment-requests/{id}/approve", s.approveRequest)
	s.handle("POST /api/v1/environment-requests/{id}/reject", s.rejectRequest)
	s.handle("PUT /api/v1/tenants/{id}/owner", s.putOwner)
	s.handle("GET /api/v1/announcements", s.listAnnouncements)
	s.handle("POST /api/v1/announcements", s.postAnnouncement)
	s.handle("PATCH /api/v1/announcements/{id}", s.patchAnnouncement)
	s.handle("DELETE /api/v1/announcements/{id}", s.deleteAnnouncement)
}

// conflictErr is a 409 with details.reason (02 §7.4).
func conflictErr(reason, format string, args ...any) error {
	return resources.Errf(resources.CodeConflict, format, args...).WithDetail("reason", reason)
}

// portalRefusal names the refusals of the portal's storage.
func portalRefusal(err error) error {
	switch {
	case errors.Is(err, pg.ErrAlreadyDecided):
		return conflictErr("AlreadyDecided", "the request was approved, rejected or withdrawn already")
	case errors.Is(err, pg.ErrTenantLimit):
		return conflictErr("TenantLimitReached", "the user has as many tenants as they may")
	case errors.Is(err, pg.ErrOwnsTenants):
		return conflictErr("OwnsTenants", "the user still has tenants, a handover or a pending request")
	}
	return err
}

// plainText checks what the operator writes for users: 1 to limit
// characters, with line breaks only where lines says so.
func plainText(v string, limit int, lines bool) bool {
	n := utf8.RuneCountInString(v)
	return n >= 1 && n <= limit && utf8.ValidString(v) && strings.TrimSpace(v) != "" && !strings.ContainsFunc(v, func(r rune) bool {
		return unicode.IsControl(r) && (!lines || (r != '\n' && r != '\t'))
	})
}

// ---------- users ----------

type userRow struct {
	ID           string           `json:"id"`
	Email        string           `json:"email"`
	HasPassword  bool             `json:"hasPassword"`
	GoogleLinked bool             `json:"googleLinked"`
	DisabledAt   *time.Time       `json:"disabledAt"`
	TenantLimit  int              `json:"tenantLimit"`
	Tenants      []pg.OwnedTenant `json:"tenants"`
	CreatedAt    time.Time        `json:"createdAt"`
	LastLoginAt  *time.Time       `json:"lastLoginAt"`
}

func userView(u pg.UserSummary) userRow {
	return userRow{ID: u.User.ID, Email: u.User.Email, HasPassword: u.User.PasswordHash != nil, GoogleLinked: u.User.GoogleLinked,
		DisabledAt: utc(u.User.DisabledAt), TenantLimit: u.User.TenantLimit, Tenants: u.Tenants, CreatedAt: u.User.CreatedAt.UTC(),
		LastLoginAt: utc(u.User.LastLoginAt)}
}

func (s *Server) listUsers(w http.ResponseWriter, r *http.Request) error {
	limit, err := pageLimit(r)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	uq := pg.UserQuery{Q: strings.TrimSpace(q.Get("q")), Before: q.Get("before"), Limit: limit}
	switch q.Get("state") {
	case "":
	case "Active", "Disabled":
		disabled := q.Get("state") == "Disabled"
		uq.Disabled = &disabled
	default:
		return invalid("state", "state must be Active or Disabled")
	}
	list, err := s.DB.Users(r.Context(), uq)
	if err != nil {
		return err
	}
	items := make([]userRow, 0, len(list))
	for _, u := range list {
		items = append(items, userView(u))
	}
	return page(w, items, limit, func(u userRow) any { return u.ID })
}

func (s *Server) userAnswer(w http.ResponseWriter, r *http.Request, id string) error {
	list, err := s.DB.Users(r.Context(), pg.UserQuery{ID: id, Limit: 1})
	if err != nil {
		return err
	}
	if len(list) == 0 || id == "" {
		return pg.ErrNotFound
	}
	return OK(w, userView(list[0]))
}

func (s *Server) getUser(w http.ResponseWriter, r *http.Request) error {
	return s.userAnswer(w, r, r.PathValue("id"))
}

type patchUserReq struct {
	Disabled    *bool `json:"disabled" claudam:"optional"`
	TenantLimit *int  `json:"tenantLimit" claudam:"optional"`
}

// maxTenantLimit bounds users.tenant_limit (05 §2.7).
const maxTenantLimit = 20

func (s *Server) patchUser(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	Target(r, "User", id)
	var req patchUserReq
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	if l := req.TenantLimit; l != nil && (*l < 0 || *l > maxTenantLimit) {
		return invalid("tenantLimit", "tenantLimit must be 0 to %d", maxTenantLimit)
	}
	if _, err := s.DB.PatchUser(r.Context(), id, pg.UserPatch{Disabled: req.Disabled, TenantLimit: req.TenantLimit, At: s.Now().UTC()}); err != nil {
		return err
	}
	if req.Disabled != nil {
		// Their Meridian entrances stop with them, and open again.
		s.Tenants.Routes.RefreshOwner(r.Context(), id)
		if *req.Disabled {
			s.forgetUser(id)
		}
	}
	return s.userAnswer(w, r, id)
}

func (s *Server) forgetUser(id string) {
	if s.PortalForget != nil {
		s.PortalForget(id)
	}
}

func (s *Server) deleteUser(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	Target(r, "User", id)
	if err := RequireConfirm(r.URL.Query().Get("confirm"), id); err != nil {
		return err
	}
	if err := s.DB.DeleteUser(r.Context(), id, "", nil); err != nil {
		return portalRefusal(err)
	}
	s.forgetUser(id)
	return OK(w, map[string]any{"deleted": true})
}

// ---------- requests ----------

type envRequestRow struct {
	ID        string            `json:"id"`
	User      *tenants.OwnerRef `json:"user"`
	Purpose   string            `json:"purpose"`
	Software  []string          `json:"software"`
	State     string            `json:"state"`
	Reason    string            `json:"reason"`
	Tenant    *string           `json:"tenant"`
	CreatedAt time.Time         `json:"createdAt"`
	DecidedAt *time.Time        `json:"decidedAt"`
	DecidedBy string            `json:"decidedBy"`
}

func envRequestView(q pg.EnvRequest) envRequestRow {
	v := envRequestRow{ID: q.ID, Purpose: q.Purpose, Software: q.Software, State: q.State, Reason: q.Reason, Tenant: q.TenantID,
		CreatedAt: q.CreatedAt.UTC(), DecidedAt: utc(q.DecidedAt), DecidedBy: q.DecidedBy}
	if q.UserID != nil {
		v.User = &tenants.OwnerRef{ID: *q.UserID, Email: q.Email}
	}
	return v
}

func (s *Server) listEnvRequests(w http.ResponseWriter, r *http.Request) error {
	limit, err := pageLimit(r)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	switch q.Get("state") {
	case "", pg.RequestPending, pg.RequestApproved, pg.RequestRejected, pg.RequestWithdrawn:
	default:
		return invalid("state", "state must be Pending, Approved, Rejected or Withdrawn")
	}
	list, err := s.DB.Requests(r.Context(), pg.RequestQuery{State: q.Get("state"), UserID: q.Get("user"), Before: q.Get("before"), Limit: limit})
	if err != nil {
		return err
	}
	items := make([]envRequestRow, 0, len(list))
	for _, x := range list {
		items = append(items, envRequestView(x))
	}
	return page(w, items, limit, func(x envRequestRow) any { return x.ID })
}

type approveReq struct {
	Software *[]string `json:"software" claudam:"optional"`
}

func (s *Server) approveRequest(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	Target(r, "EnvironmentRequest", id)
	var req approveReq
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	b, err := s.Sched.Approve(r.Context(), scheduler.Approval{Request: id, Software: req.Software, By: info(r).actor})
	if err != nil {
		return portalRefusal(err)
	}
	return OK(w, map[string]any{"tenant": b})
}

type rejectReq struct {
	Reason string `json:"reason" claudam:"optional"`
}

func (s *Server) rejectRequest(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	Target(r, "EnvironmentRequest", id)
	var req rejectReq
	if err := DecodeJSON(r, &req); err != nil {
		AuditSummary(r, map[string]any{"invalid": true})
		return err
	}
	req.Reason = strings.TrimSpace(req.Reason)
	// The text goes when the user closes the account (05 §2.7), so the
	// audit record does not keep it.
	AuditSummary(r, map[string]any{"withReason": req.Reason != ""})
	if req.Reason != "" && !plainText(req.Reason, 500, true) {
		return invalid("reason", "reason must be at most 500 characters of text")
	}
	q, err := s.DB.RejectRequest(r.Context(), id, req.Reason, info(r).actor, s.Now().UTC())
	if err != nil {
		return portalRefusal(err)
	}
	return OK(w, envRequestView(q))
}

// ---------- the owner of a tenant ----------

type putOwnerReq struct {
	// User is a user's id or null; it has to be there.
	User json.RawMessage `json:"user" claudam:"optional"`
}

func (s *Server) putOwner(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	Target(r, resources.KindTenant, id)
	var req putOwnerReq
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	if len(req.User) == 0 {
		return resources.Errf(resources.CodeSchemaMissingField, "user: missing field; null for nobody").WithDetail("field", "user")
	}
	var user *string
	if json.Unmarshal(req.User, &user) != nil || (user != nil && *user == "") {
		return invalid("user", "user must be a user's id, or null for nobody")
	}
	pending, err := s.Tenants.SetOwner(r.Context(), id, user)
	if err != nil {
		return err
	}
	t, err := tenants.Get(r.Context(), s.DB.Pool, id)
	if err != nil {
		return err
	}
	owner, o, err := tenants.Ownership(r.Context(), s.DB.Pool, t)
	if err != nil {
		return err
	}
	out := map[string]any{"owner": owner, "ownership": o}
	if pending {
		return Accepted(w, out)
	}
	return OK(w, out)
}

// ---------- announcements ----------

const (
	maxAnnouncementTitle = 100
	maxAnnouncementBody  = 5000
)

type announcementRow struct {
	ID        string     `json:"id"`
	Title     string     `json:"title"`
	Body      string     `json:"body"`
	StartsAt  time.Time  `json:"startsAt"`
	EndsAt    *time.Time `json:"endsAt"`
	CreatedAt time.Time  `json:"createdAt"`
	UpdatedAt time.Time  `json:"updatedAt"`
}

func announcementView(a pg.Announcement) announcementRow {
	return announcementRow{ID: a.ID, Title: a.Title, Body: a.Body, StartsAt: a.StartsAt.UTC(), EndsAt: utc(a.EndsAt), CreatedAt: a.CreatedAt.UTC(), UpdatedAt: a.UpdatedAt.UTC()}
}

func (s *Server) listAnnouncements(w http.ResponseWriter, r *http.Request) error {
	list, err := s.DB.Announcements(r.Context())
	if err != nil {
		return err
	}
	n, err := s.DB.NoticeRecipients(r.Context())
	if err != nil {
		return err
	}
	items := make([]announcementRow, 0, len(list))
	for _, a := range list {
		items = append(items, announcementView(a))
	}
	return OK(w, map[string]any{"items": items, "recipients": n})
}

func checkAnnouncement(a pg.Announcement) error {
	switch {
	case !plainText(a.Title, maxAnnouncementTitle, false):
		return invalid("title", "title must be 1 to %d characters on one line", maxAnnouncementTitle)
	case !plainText(a.Body, maxAnnouncementBody, true):
		return invalid("body", "body must be 1 to %d characters of plain text", maxAnnouncementBody)
	case a.EndsAt != nil && !a.EndsAt.After(a.StartsAt):
		return invalid("endsAt", "endsAt must be after startsAt")
	}
	return nil
}

func parseTime(field, v string) (*time.Time, error) {
	at, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return nil, invalid(field, "%s must be a time such as 2027-01-15T08:00:00Z", field)
	}
	at = at.UTC().Truncate(time.Microsecond)
	return &at, nil
}

type postAnnouncementReq struct {
	Title    string  `json:"title"`
	Body     string  `json:"body"`
	StartsAt *string `json:"startsAt" claudam:"optional"`
	EndsAt   *string `json:"endsAt" claudam:"optional"`
	SendMail bool    `json:"sendMail" claudam:"optional"`
}

func (s *Server) postAnnouncement(w http.ResponseWriter, r *http.Request) error {
	var req postAnnouncementReq
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	now := s.Now().UTC().Truncate(time.Microsecond)
	a := pg.Announcement{ID: "ann_" + strings.ToLower(ulid.Make().String()), Title: strings.TrimSpace(req.Title), Body: strings.TrimSpace(req.Body), StartsAt: now, CreatedAt: now, UpdatedAt: now}
	if req.StartsAt != nil {
		at, err := parseTime("startsAt", *req.StartsAt)
		if err != nil {
			return err
		}
		a.StartsAt = *at
	}
	if req.EndsAt != nil {
		at, err := parseTime("endsAt", *req.EndsAt)
		if err != nil {
			return err
		}
		a.EndsAt = at
	}
	if err := checkAnnouncement(a); err != nil {
		return err
	}
	Target(r, "Announcement", a.ID)
	AuditSummary(r, map[string]any{"title": a.Title, "startsAt": a.StartsAt, "endsAt": a.EndsAt, "sendMail": req.SendMail})
	if err := s.DB.CreateAnnouncement(r.Context(), a, req.SendMail); err != nil {
		return err
	}
	return Created(w, announcementView(a))
}

type patchAnnouncementReq struct {
	Title    *string         `json:"title" claudam:"optional"`
	Body     *string         `json:"body" claudam:"optional"`
	StartsAt *string         `json:"startsAt" claudam:"optional"`
	EndsAt   json.RawMessage `json:"endsAt" claudam:"optional"`
}

func (s *Server) patchAnnouncement(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	Target(r, "Announcement", id)
	var req patchAnnouncementReq
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	p := pg.AnnouncementPatch{At: s.Now().UTC().Truncate(time.Microsecond), Check: checkAnnouncement}
	for _, f := range []struct{ from, to **string }{{&req.Title, &p.Title}, {&req.Body, &p.Body}} {
		if *f.from != nil {
			v := strings.TrimSpace(**f.from)
			*f.to = &v
		}
	}
	var err error
	if req.StartsAt != nil {
		if p.StartsAt, err = parseTime("startsAt", *req.StartsAt); err != nil {
			return err
		}
	}
	if len(req.EndsAt) > 0 {
		var v *string
		if json.Unmarshal(req.EndsAt, &v) != nil {
			return invalid("endsAt", "endsAt must be a time or null")
		}
		p.SetEndsAt = true
		if v != nil {
			if p.EndsAt, err = parseTime("endsAt", *v); err != nil {
				return err
			}
		}
	}
	a, err := s.DB.PatchAnnouncement(r.Context(), id, p)
	if err != nil {
		return err
	}
	AuditSummary(r, map[string]any{"title": a.Title, "startsAt": a.StartsAt, "endsAt": a.EndsAt})
	return OK(w, announcementView(a))
}

func (s *Server) deleteAnnouncement(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	Target(r, "Announcement", id)
	if err := s.DB.DeleteAnnouncement(r.Context(), id); err != nil {
		return err
	}
	return OK(w, map[string]any{"deleted": true})
}
