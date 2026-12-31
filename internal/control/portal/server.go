// Package portal is the user portal's API (03 §4.12, docs/12): its own
// route table, accounts and sessions, reached only on the host name of
// CLAUDAM_USER_ORIGIN.
//
// It must not import, even indirectly, the packages that hold the control
// plane's power over hosts: keys, secrets, portalcfg, agentclient, proxies,
// enroll, fwconfirm, backup, meridian (12 §2.2, checked by a test). What it needs from them
// is declared here as interfaces that internal/control/app fills in.
package portal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"claudam/internal/control/credential"
	"claudam/internal/control/reqmeta"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

const (
	// Prefix starts every path of the portal's API.
	Prefix = "/api/user/v1"
	// MaxBody bounds a request body (12 §2.2).
	MaxBody = 64 << 10
	// VerifyWindow is how long a proof of identity opens the operations
	// that want one; the login counts (12 §3.6).
	VerifyWindow = 10 * time.Minute

	DefaultSessionIdle = 168 * time.Hour
	DefaultSessionMax  = 720 * time.Hour
	// SessionRetention keeps dead sessions this long (05 §2.7).
	SessionRetention = 30 * 24 * time.Hour
)

// TermsVersion is the version of the terms and the privacy policy a user
// agrees to (12 §8.2). web/tenant has the same constant next to the text;
// a test compares the two.
const TermsVersion = "draft-2026-12-31"

// Server is the portal's API.
type Server struct {
	Store Store
	// TestCheckout is injected only by the isolated payment simulator.
	TestCheckout   func(context.Context, string, string, string) error
	checkoutLimits *windows
	DB             *pg.DB
	// Origin is CLAUDAM_USER_ORIGIN, checked by ParseOrigin. The Host
	// name, the Origin check, links in mails and Google's callback address
	// all come from it, never from a request.
	Origin string
	// Contact is CLAUDAM_USER_CONTACT, the address the pages name for help;
	// everybody sees it. Empty: the pages offer none.
	Contact string
	Log     *slog.Logger
	// ReadOnly reports whether the control plane is read-only (03 §4.1).
	// Why is the operator's business and is not told to users.
	ReadOnly func(ctx context.Context) (bool, error)

	// Mail sends the mails; nil: none can be sent.
	Mail Mailer
	// Google signs users in with Google; nil: off.
	Google GoogleClient
	// Environments is the way to the tenants.
	Environments Environments
	// PilotOnly: a restricted trial is configured (09 §16.3). Only the
	// addresses in PilotEmails can make an account, whatever the
	// registration switch says; an empty list (the file was unusable) lets
	// nobody in.
	PilotOnly   bool
	PilotEmails []string

	SessionIdle, SessionMax time.Duration
	// PasswordParams hash new passwords (credential.Default; tests use
	// cheaper ones).
	PasswordParams credential.Params
	// Now is the wall clock and Mono the monotonic one (tests override
	// them).
	Now  func() time.Time
	Mono func() time.Duration

	host     string
	secure   bool
	mux      *http.ServeMux
	routes   []route
	sess     sessionClock
	hashing  *credential.Gate
	hashHook func()
	dummy    func() string

	// Rate limits (12 §5), in memory and on the monotonic clock.
	bySource, bySession *windows
	logins              *sourceLocks
	accounts            *accountLocks
	mails               *mailLimits

	// Open links and codes, and the mails they go out with (12 §3.2, §4).
	registrations *oneTime[registration]
	resets        *oneTime[reset]
	flows         *oneTime[flow]
	pendings      *oneTime[*pending]
	codes         *codes
	letters       *letters
	// mailFailing: the last mail failed. Only deliver uses it.
	mailFailing bool
	pilot       map[string]bool
}

// ParseOrigin checks CLAUDAM_USER_ORIGIN (03 §5) and returns the Host name
// it is served on.
func ParseOrigin(origin string) (host string, err error) {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" || origin != u.Scheme+"://"+u.Host || origin != strings.ToLower(origin) {
		return "", errors.New("must be a scheme, a host name in lower case and maybe a port, such as https://claudam.example")
	}
	name := u.Hostname()
	switch u.Scheme {
	case "https":
		if u.Port() == "443" {
			return "", errors.New("must leave out port 443, as browsers do")
		}
	case "http":
		if name != "localhost" && !strings.HasSuffix(name, ".localhost") {
			return "", errors.New("may be http only on localhost or a name ending in .localhost")
		}
		if u.Port() == "80" {
			return "", errors.New("must leave out port 80, as browsers do")
		}
	default:
		return "", errors.New("must start with https:// (or http:// on localhost)")
	}
	return u.Host, nil
}

// New builds the portal and registers its routes.
func New(s *Server) (*Server, error) {
	host, err := ParseOrigin(s.Origin)
	if err != nil {
		return nil, fmt.Errorf("the user portal's origin %w", err)
	}
	s.host, s.secure = host, strings.HasPrefix(s.Origin, "https://")
	if s.Log == nil {
		s.Log = slog.Default()
	}
	if s.Now == nil {
		s.Now = time.Now
	}
	if s.Mono == nil {
		start := time.Now()
		s.Mono = func() time.Duration { return time.Since(start) }
	}
	if s.SessionIdle <= 0 {
		s.SessionIdle = DefaultSessionIdle
	}
	if s.SessionMax <= 0 {
		s.SessionMax = DefaultSessionMax
	}
	if s.PasswordParams == (credential.Params{}) {
		s.PasswordParams = credential.Default
	}
	s.hashing = credential.NewGate()
	s.dummy = sync.OnceValue(func() string {
		h, err := credential.Dummy(s.PasswordParams)
		if err != nil {
			s.Log.Error("dummy password hash failed", "err", err)
		}
		return h
	})
	s.sess.seen = map[string]deadlines{}
	s.bySource = newWindows(sourceRequests, time.Minute)
	s.bySession = newWindows(sessionRequests, time.Minute)
	s.logins = newSourceLocks()
	s.accounts = newAccountLocks()
	s.mails = newMailLimits()
	s.registrations = newOneTime[registration](linkLife)
	s.resets = newOneTime[reset](linkLife)
	s.flows = newOneTime[flow](googleLife)
	s.pendings = newOneTime[*pending](googleLife)
	s.codes = newCodes()
	s.letters = newLetters()
	s.pilot = map[string]bool{}
	for _, e := range s.PilotEmails {
		s.pilot[pg.EmailKey(e)] = true
	}
	s.mux = http.NewServeMux()
	s.routesSession()
	s.routesRegister()
	s.routesGoogle()
	s.routesInformation()
	s.initCheckouts()
	s.routesEnvironments()
	return s, nil
}

// Host is the host name the portal answers on.
func (s *Server) Host() string { return s.host }

// ServeHTTP answers a request on the portal's host name. Everything counts
// against its source's requests per minute, unknown paths included.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	c := &call{s: s, w: w, r: r}
	if !strings.EqualFold(r.Host, s.host) {
		c.fail(refuse(http.StatusForbidden, resources.CodeForbidden, "", "Host header not allowed"))
		return
	}
	c.source = reqmeta.Source(r)
	c.limitKey = reqmeta.LimitKey(c.source)
	if wait := s.bySource.take(c.limitKey, s.Mono()); wait > 0 {
		c.fail(c.limited(wait))
		return
	}
	if _, pattern := s.mux.Handler(r); pattern == "" {
		c.fail(errNotFound)
		return
	}
	// Through the mux, which fills in the path values.
	s.mux.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), callKey{}, c)))
}

type callKey struct{}

// call is one request on its way through the checks.
type call struct {
	s        *Server
	w        http.ResponseWriter
	r        *http.Request
	source   string
	limitKey string
	// user and session are set on routes that want a login.
	user    pg.User
	session pg.UserSession
	// env is the environment in the path, checked to be the user's.
	env string

	body   []byte
	status int
	code   string
	// What the audit record says: the object, and fixed fields chosen by
	// the handler, never the request (03 §4.12).
	targetKind, targetName string
	summary                map[string]any
	actor                  string
	// audited: the record was written with the change it is about.
	audited bool
}

func (c *call) ctx() context.Context { return c.r.Context() }

// route is one row of the portal's route table, with what the checks of 03
// §4.12 need to know about it.
type route struct {
	webhook bool
	pattern string
	run     func(c *call) error
	// public: no login wanted.
	public bool
	// anyTerms: open to a user who has not agreed to the current terms.
	anyTerms bool
	// env: the path's {id} is an environment, which must be the user's.
	env bool
	// closed: not open to users for now (12 §7): refused with ViewOnly,
	// before anything is asked of the user.
	closed bool
	// verify: wants a proof of identity from the last 10 minutes.
	verify bool
	// readOnlyOK: works while the control plane is read-only.
	readOnlyOK bool
	// secret: shows a secret, so it is refused while read-only although it
	// changes nothing.
	secret bool
}

func (rt route) method() string { m, _, _ := strings.Cut(rt.pattern, " "); return m }

func (rt route) mutating() bool { return rt.method() != http.MethodGet }

// handle registers a route. pattern is "METHOD /path" below Prefix. The
// checks run in the order of 03 §4.12.
func (s *Server) handle(rt route) {
	method, path, _ := strings.Cut(rt.pattern, " ")
	rt.pattern = method + " " + Prefix + path
	s.routes = append(s.routes, rt)
	s.mux.HandleFunc(rt.pattern, func(w http.ResponseWriter, r *http.Request) {
		c := r.Context().Value(callKey{}).(*call)
		c.r = r
		if err := s.serve(c, rt); err != nil {
			c.fail(err)
		}
		if rt.mutating() && !c.audited && (c.actor != "" || rt.public) && c.status != http.StatusTooManyRequests {
			c.writeAudit()
		}
	})
}

func (s *Server) serve(c *call, rt route) error {
	if rt.mutating() && !rt.webhook {
		if o := c.r.Header.Values("Origin"); len(o) != 1 || o[0] != s.Origin {
			// Not a user's doing: nothing to audit.
			c.audited = true
			return refuse(http.StatusForbidden, resources.CodeForbidden, "OriginMismatch", "the request does not come from the portal's own pages")
		}
		if mt, _, err := mime.ParseMediaType(c.r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
			c.audited = true
			return invalid("Content-Type", "Content-Type must be application/json")
		}
	}
	if !rt.public {
		if err := s.authenticate(c); err != nil {
			return err
		}
		if wait := s.bySession.take(c.session.ID, s.Mono()); wait > 0 {
			return c.limited(wait)
		}
		if !rt.anyTerms && c.user.TermsVersion != TermsVersion {
			return errTerms
		}
	}
	if rt.env {
		id := c.r.PathValue("id")
		if err := s.DB.OwnsTenant(c.ctx(), c.user.ID, id); err != nil {
			return err
		}
		c.env = id
		if c.r.Method != "DELETE" && rt.pattern != "GET "+Prefix+"/environments/{id}" && rt.pattern != "GET "+Prefix+"/environments/{id}/api-keys" {
			term, err := pg.ReadTerm(c.ctx(), s.DB.Pool, id, s.Now())
			if err != nil {
				return err
			}
			if term.Paused() {
				return conflict("TermSuspended", "service suspended")
			}
		}
		c.target("Tenant", id)
	}
	if rt.closed {
		return refuse(http.StatusForbidden, resources.CodeForbidden, "ViewOnly", "this is not open to users for now")
	}
	if rt.verify && !s.verified(&c.session) {
		return errReauth
	}
	if (rt.mutating() || rt.secret) && !rt.readOnlyOK {
		if err := s.writable(c.ctx()); err != nil {
			return err
		}
	}
	if rt.mutating() {
		b, err := io.ReadAll(io.LimitReader(c.r.Body, MaxBody+1))
		if err != nil || len(b) > MaxBody {
			return refuse(http.StatusBadRequest, resources.CodeSchemaInvalidValue, "", "request body too large or unreadable")
		}
		c.body = b
	}
	return rt.run(c)
}

// writable refuses while the control plane is read-only.
func (s *Server) writable(ctx context.Context) error {
	if s.ReadOnly == nil {
		return nil
	}
	ro, err := s.ReadOnly(ctx)
	if err != nil {
		return err
	}
	if ro {
		return refuse(http.StatusServiceUnavailable, resources.CodeReadOnly, "", "changes are not possible right now")
	}
	return nil
}

// ---------- answers ----------

// apiError is an answer other than success.
type apiError struct {
	status int
	err    *resources.Error
}

func (e *apiError) Error() string { return e.err.Error() }

// refuse builds an error answer; reason goes to details.reason (02 §7.4).
func refuse(status int, code, reason, message string) *apiError {
	e := &resources.Error{Code: code, Message: message}
	if reason != "" {
		e.Details = map[string]any{"reason": reason}
	}
	return &apiError{status: status, err: e}
}

func conflict(reason, message string) *apiError {
	return refuse(http.StatusConflict, resources.CodeConflict, reason, message)
}

func invalid(field, message string) *apiError {
	return &apiError{status: http.StatusBadRequest,
		err: &resources.Error{Code: resources.CodeSchemaInvalidValue, Message: message, Details: map[string]any{"field": field}}}
}

// errNotFound is the one answer for what does not exist, is someone
// else's, or is gone (12 §2.2).
var errNotFound = refuse(http.StatusNotFound, resources.CodeNotFound, "", "not found")

var (
	errUnauthorized = refuse(http.StatusUnauthorized, resources.CodeUnauthorized, "", "log in first")
	errTerms        = refuse(http.StatusForbidden, resources.CodeForbidden, "TermsNotAccepted", "the terms changed: agree to the current version first")
	errReauth       = refuse(http.StatusForbidden, resources.CodeForbidden, "ReauthRequired", "confirm that it is you first")
)

func (c *call) setRetryAfter(d time.Duration) {
	c.w.Header().Set("Retry-After", strconv.FormatInt(int64(math.Ceil(d.Seconds())), 10))
}

func (c *call) limited(wait time.Duration) error {
	c.setRetryAfter(wait)
	return refuse(http.StatusTooManyRequests, resources.CodeRateLimited, "", "too many requests; try again later")
}

// busy answers when a password could not be computed now (12 §5). It is
// not a failed login.
func (c *call) busy() error {
	c.setRetryAfter(credential.GateWait)
	return refuse(http.StatusServiceUnavailable, resources.CodeUnavailable, "", "too many logins at the same time; try again in a few seconds")
}

func (c *call) json(status int, v any) error {
	c.w.Header().Set("Content-Type", "application/json; charset=utf-8")
	c.status = status
	c.w.WriteHeader(status)
	_ = json.NewEncoder(c.w).Encode(v)
	return nil
}

func (c *call) ok(v any) error { return c.json(http.StatusOK, v) }

func (c *call) empty(status int) error {
	c.status = status
	c.w.WriteHeader(status)
	return nil
}

func (c *call) fail(err error) {
	var ae *apiError
	var re *resources.Error
	switch {
	case errors.As(err, &ae):
	case errors.Is(err, pg.ErrNotFound):
		ae = errNotFound
	case errors.Is(err, credential.ErrBusy):
		_ = errors.As(c.busy(), &ae)
	case errors.As(err, &re) && (re.Code == resources.CodeSchemaUnknownField || re.Code == resources.CodeSchemaMissingField ||
		re.Code == resources.CodeSchemaInvalidValue):
		// The strict decoder's own words: they name a field of the request.
		ae = &apiError{status: http.StatusBadRequest, err: re}
	default:
		// Anything else may say more than a user should read.
		c.s.Log.Error("portal request failed", "method", c.r.Method, "path", c.r.URL.Path, "err", err)
		ae = refuse(http.StatusInternalServerError, resources.CodeInternal, "", "internal error")
	}
	c.code = ae.err.Code
	_ = c.json(ae.status, map[string]any{"error": ae.err})
}

// decode strictly decodes the request body into v; an empty body is {}.
func (c *call) decode(v any) error {
	b := c.body
	if len(bytes.TrimSpace(b)) == 0 {
		b = []byte("{}")
	}
	return resources.DecodeStrict(b, v)
}

// noBody accepts only {} or nothing.
func (c *call) noBody() error {
	var v struct{}
	return c.decode(&v)
}

// ---------- audit ----------

func (c *call) target(kind, name string) { c.targetKind, c.targetName = kind, name }

// result notes the outcome in the audit record. Fields are fixed words,
// ids and counts: never an address, a secret or the body.
func (c *call) result(result string) {
	if c.summary == nil {
		c.summary = map[string]any{}
	}
	c.summary["result"] = result
}

// auditRecord is the record of this request with the given status, for a
// change that writes it in its own transaction.
func (c *call) auditRecord(status int) pg.Audit {
	a := pg.Audit{Method: c.r.Method, Path: c.r.URL.Path, TargetKind: c.targetKind, TargetName: c.targetName,
		ResultStatus: status, Actor: c.actor, Source: c.source}
	if c.summary != nil {
		a.RequestSummary, _ = json.Marshal(c.summary)
	}
	if c.code != "" {
		code := c.code
		a.ErrorCode = &code
	}
	return a
}

// writeAudit records the request on a deadline of its own, so a client
// that hangs up does not keep the record out.
func (c *call) writeAudit() {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.ctx()), 5*time.Second)
	defer cancel()
	if _, err := c.s.DB.AddAudit(ctx, c.auditRecord(c.status)); err != nil {
		c.s.Log.Error("audit write failed", "path", c.r.URL.Path, "err", err)
	}
}

func (c *call) actAs(userID string) { c.actor = Actor(userID) }

// Actor is audit_log.actor for a user.
func Actor(userID string) string { return pg.Actor(userID) }
