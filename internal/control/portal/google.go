package portal

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"sync"
	"time"

	"claudam/internal/control/googleid"
	"claudam/internal/control/mailer"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// Google sign-in (12 §3.4). The portal keeps two things in memory for 10
// minutes each: the flow, from the click to Google's callback, and what is
// pending after it when one more step is wanted. Each belongs to the
// browser that has its cookie.

// GoogleClient talks to Google with the operator's client. The portal
// never sees the client secret.
type GoogleClient interface {
	// ClientID is empty when Google sign-in is off.
	ClientID(ctx context.Context) (string, error)
	URL(r googleid.Request) string
	Exchange(ctx context.Context, g googleid.Grant) (idToken string, err error)
}

const (
	oauthCookie   = "claudam_oauth"
	pendingCookie = "claudam_pending"
	googleLife    = 10 * time.Minute

	callbackPath = "/google/callback"
	purposeLogin = "login"
	purposeLink  = "link"
)

// What the callback tells the page, after #google= (12 §3.4).
const (
	googleOK         = "ok"
	googleTerms      = "terms"
	googleCode       = "code"
	googleProve      = "prove"
	googleConfirm    = "confirm"
	googleClosed     = "closed"
	googleDisabled   = "disabled"
	googleInUse      = "inUse"
	googleUnverified = "unverified"
	googleNoMail     = "noMail"
	googleCancelled  = "cancelled"
	googleExpired    = "expired"
	googleFailed     = "failed"
)

// flow is a login on its way through Google.
type flow struct {
	purpose  string
	clientID string
	// Digests of what comes back; the verifier is needed as it is.
	state, nonce []byte
	verifier     string
	// userID and sessionID are set when linking.
	userID, sessionID string
}

// pending is a sign-in that Google confirmed and that wants one more step.
type pending struct {
	// step is googleTerms, googleCode, googleProve or googleConfirm.
	step    string
	subject string
	// email is the new account's, or the existing one's to prove.
	email string
	// userID is the account to prove or to link; sessionID the session
	// that asked to link.
	userID, sessionID string
	until             time.Duration

	mu   sync.Mutex
	busy bool
}

func (s *Server) routesGoogle() {
	s.handle(route{pattern: "POST /google/start", run: s.googleStart, public: true, readOnlyOK: true})
	s.handle(route{pattern: "GET " + callbackPath, run: s.googleCallback, public: true})
	s.handle(route{pattern: "GET /google/pending", run: s.googlePending, public: true})
	s.handle(route{pattern: "POST /google/complete", run: s.googleComplete, public: true, readOnlyOK: true})
	s.handle(route{pattern: "DELETE /me/google", run: s.unlinkGoogle, verify: true})
}

var errIdentityInUse = conflict("IdentityInUse", "the Google account belongs to another account, or this account has another one")

// loggedIn applies the checks of a route that wants a login to one that
// wants it only sometimes.
func (s *Server) loggedIn(c *call) error {
	if err := s.authenticate(c); err != nil {
		return err
	}
	if wait := s.bySession.take(c.session.ID, s.Mono()); wait > 0 {
		return c.limited(wait)
	}
	if c.user.TermsVersion != TermsVersion {
		return errTerms
	}
	if !s.verified(&c.session) {
		return errReauth
	}
	return nil
}

type googleStartReq struct {
	Purpose string `json:"purpose"`
}

// googleStart gives the page the address to send the browser to. A browser
// has one sign-in at a time: an earlier one ends here.
func (s *Server) googleStart(c *call) error {
	c.result("invalid")
	var req googleStartReq
	if err := c.decode(&req); err != nil {
		return err
	}
	f := flow{purpose: req.Purpose}
	switch req.Purpose {
	case purposeLogin:
	case purposeLink:
		if err := s.loggedIn(c); err != nil {
			return err
		}
		if err := s.writable(c.ctx()); err != nil {
			return err
		}
		if c.user.GoogleLinked {
			return errIdentityInUse
		}
		f.userID, f.sessionID = c.user.ID, c.session.ID
	default:
		return invalid("purpose", "purpose must be login or link")
	}
	if s.Google != nil {
		id, err := s.Google.ClientID(c.ctx())
		if err != nil {
			return err
		}
		f.clientID = id
	}
	if f.clientID == "" {
		return conflict("NotAvailable", "Google sign-in is not available")
	}
	var values [4]string
	for i := range values {
		v, err := randomToken("")
		if err != nil {
			return err
		}
		values[i] = v
	}
	key, state, nonce := values[0], values[1], values[2]
	f.state, f.nonce, f.verifier = digest(state), digest(nonce), values[3]
	s.endGoogle(c)
	s.flows.put(key, f, c.limitKey, s.Mono())
	// Lax: the way back from Google is a navigation from another site.
	s.setCookie(c.w, oauthCookie, key, googleLife, http.SameSiteLaxMode)
	c.result("ok")
	return c.ok(map[string]any{"url": s.Google.URL(googleid.Request{ClientID: f.clientID, RedirectURI: s.redirectURI(), State: state, Nonce: nonce,
		Verifier: f.verifier})})
}

// RedirectURI is the callback address of a portal, as registered with
// Google.
func RedirectURI(origin string) string { return origin + Prefix + callbackPath }

func (s *Server) redirectURI() string { return RedirectURI(s.Origin) }

// endGoogle forgets the browser's sign-in, wherever it is.
func (s *Server) endGoogle(c *call) {
	if k := c.cookie(oauthCookie); k != "" {
		s.flows.take(k, s.Mono())
		s.dropCookie(c.w, oauthCookie, http.SameSiteLaxMode)
	}
	if k := c.cookie(pendingCookie); k != "" {
		s.pendings.take(k, s.Mono())
		s.dropCookie(c.w, pendingCookie, http.SameSiteStrictMode)
	}
}

// googleCallback is where Google sends the browser back to. It always
// answers with a redirect to the portal's own pages and one of the fixed
// words above, never with anything Google said.
func (s *Server) googleCallback(c *call) error {
	page := "/login"
	back := func(result string) error {
		h := c.w.Header()
		h.Set("Location", s.Origin+page+"#google="+result)
		// The address of this page holds the code.
		h.Set("Referrer-Policy", "no-referrer")
		return c.empty(http.StatusSeeOther)
	}
	q := c.r.URL.Query()
	key := c.cookie(oauthCookie)
	f, ok := s.flows.peek(key, s.Mono())
	if ok && f.purpose == purposeLink {
		page = "/account"
	}
	if !ok || subtle.ConstantTimeCompare(f.state, digest(q.Get("state"))) != 1 {
		return back(googleExpired)
	}
	if _, ok = s.flows.take(key, s.Mono()); !ok {
		return back(googleExpired)
	}
	s.dropCookie(c.w, oauthCookie, http.SameSiteLaxMode)
	if e := q.Get("error"); e != "" {
		if e == "access_denied" {
			return back(googleCancelled)
		}
		return back(googleFailed)
	}
	failed := func(err error) error {
		s.Log.Warn("google sign-in failed", "err", err)
		return back(googleFailed)
	}
	if q.Get("code") == "" {
		return back(googleFailed)
	}
	token, err := s.Google.Exchange(c.ctx(), googleid.Grant{ClientID: f.clientID, RedirectURI: s.redirectURI(), Code: q.Get("code"), Verifier: f.verifier})
	if err != nil {
		return failed(err)
	}
	id, err := googleid.Check(token, f.clientID, f.nonce, s.Now())
	if err != nil {
		return failed(err)
	}
	result, err := s.googleSignedIn(c, f, id)
	if err != nil {
		return failed(err)
	}
	return back(result)
}

// googleSignedIn decides what a confirmed Google account leads to, by the
// table of 12 §3.4. Only the subject identifies an account; the address
// serves to find one that may be the same person's.
func (s *Server) googleSignedIn(c *call, f flow, id googleid.Identity) (string, error) {
	owner, err := s.DB.UserByIdentity(c.ctx(), id.Subject)
	if err != nil && !errors.Is(err, pg.ErrNotFound) {
		return "", err
	}
	linked := err == nil
	if f.purpose == purposeLink {
		// Who is logged in is not visible here: the session cookie stays
		// away from a navigation that comes from another site.
		if linked {
			return googleInUse, nil
		}
		return googleConfirm, s.setPending(c, &pending{step: googleConfirm, subject: id.Subject, userID: f.userID, sessionID: f.sessionID})
	}
	if linked {
		if owner.DisabledAt != nil {
			return googleDisabled, nil
		}
		switch err := s.logIn(c, owner, pg.Login{}); {
		case errors.Is(err, pg.ErrUserDisabled):
			return googleDisabled, nil
		case err != nil:
			return "", err
		}
		return googleOK, nil
	}
	email, ok := mailer.ParseAddress(id.Email)
	if !ok || email != id.Email {
		return googleUnverified, nil
	}
	st, err := s.DB.PortalState(c.ctx())
	if err != nil {
		return "", err
	}
	u, err := s.DB.UserByEmail(c.ctx(), email)
	if err != nil && !errors.Is(err, pg.ErrNotFound) {
		return "", err
	}
	if err == nil {
		switch {
		case u.GoogleLinked:
			return googleInUse, nil
		case u.DisabledAt != nil:
			return googleDisabled, nil
		case u.PasswordHash == nil && !st.Mail:
			return googleNoMail, nil
		}
		return googleProve, s.setPending(c, &pending{step: googleProve, subject: id.Subject, email: u.Email, userID: u.ID})
	}
	if !s.canRegister(st) || (s.PilotOnly && !s.inPilot(email)) {
		return googleClosed, nil
	}
	if id.Authoritative {
		return googleTerms, s.setPending(c, &pending{step: googleTerms, subject: id.Subject, email: email})
	}
	if !st.Mail {
		return googleNoMail, nil
	}
	return googleCode, s.setPending(c, &pending{step: googleCode, subject: id.Subject, email: email})
}

func (s *Server) setPending(c *call, p *pending) error {
	key, err := randomToken("")
	if err != nil {
		return err
	}
	mono := s.Mono()
	p.until = mono + googleLife
	s.pendings.put(key, p, c.limitKey, mono)
	s.setCookie(c.w, pendingCookie, key, googleLife, http.SameSiteStrictMode)
	return nil
}

type pendingJSON struct {
	Step              string `json:"step"`
	Email             string `json:"email"`
	PasswordAvailable bool   `json:"passwordAvailable"`
	CodeAvailable     bool   `json:"codeAvailable"`
}

// googlePending tells the page which step is left and for which address,
// which must not be in the address bar.
func (s *Server) googlePending(c *call) error {
	p, ok := s.pendings.peek(c.cookie(pendingCookie), s.Mono())
	if !ok {
		return errNotFound
	}
	st, err := s.DB.PortalState(c.ctx())
	if err != nil {
		return err
	}
	a := pendingJSON{Step: p.step, Email: p.email, CodeAvailable: st.Mail && (p.step == googleCode || p.step == googleProve)}
	if p.userID != "" {
		u, err := s.DB.UserByID(c.ctx(), p.userID)
		if err != nil {
			return err
		}
		a.Email = u.Email
		a.PasswordAvailable = p.step == googleProve && u.PasswordHash != nil
	}
	return c.ok(a)
}

type googleCompleteReq struct {
	TermsVersion *string `json:"termsVersion" claudam:"optional"`
	Password     *string `json:"password" claudam:"optional"`
	Code         *string `json:"code" claudam:"optional"`
	SendCode     bool    `json:"sendCode" claudam:"optional"`
	Cancel       bool    `json:"cancel" claudam:"optional"`
}

var errPending = invalid("pending", "this sign-in is over; start again")

// googleComplete does the step that is left. What it does comes from the
// pending sign-in alone; the body only proves something. One request at a
// time has it. A wrong password or code leaves it open; success, and
// anything that changed in the meantime, ends it.
func (s *Server) googleComplete(c *call) error {
	c.result("invalid")
	var req googleCompleteReq
	if err := c.decode(&req); err != nil {
		return err
	}
	if req.Cancel {
		s.endGoogle(c)
		c.result("cancelled")
		return c.empty(http.StatusNoContent)
	}
	key := c.cookie(pendingCookie)
	p, ok := s.pendings.peek(key, s.Mono())
	if !ok || !p.claim() {
		return errPending
	}
	defer p.release()
	// The one before may have just finished it.
	if _, ok := s.pendings.peek(key, s.Mono()); !ok {
		return errPending
	}
	if err := s.writable(c.ctx()); err != nil {
		return err
	}
	if req.SendCode {
		return s.googleSendCode(c, key, p)
	}
	open, err := s.googleStep(c, key, p, req)
	if !open {
		s.pendings.take(key, s.Mono())
		s.dropCookie(c.w, pendingCookie, http.SameSiteStrictMode)
	}
	if err != nil {
		return err
	}
	return c.ok(map[string]any{"user": me(c.user, c.session)})
}

func (p *pending) claim() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.busy {
		return false
	}
	p.busy = true
	return true
}

func (p *pending) release() {
	p.mu.Lock()
	p.busy = false
	p.mu.Unlock()
}

func googleCodeKey(key string) string { return "google:" + string(digest(key)) }

func (s *Server) googleSendCode(c *call, key string, p *pending) error {
	st, err := s.DB.PortalState(c.ctx())
	if err != nil {
		return err
	}
	if !st.Mail || (p.step != googleCode && p.step != googleProve) {
		return conflict("NotAvailable", "a code is not wanted here, or mail is not available")
	}
	// A new address counts with the registrations.
	class := mailForm
	if p.step == googleProve {
		class = mailAccount
		c.target("User", p.userID)
	}
	life := min(codeLife, p.until-s.Mono())
	c.result("codeSent")
	if err := s.mailWithSecret(c, p.email, class, life, func() (mailer.Mail, error) {
		code, err := s.codes.issue(googleCodeKey(key), life, s.Mono())
		return s.codeMail(p.email, code), err
	}); err != nil {
		return err
	}
	return c.empty(http.StatusAccepted)
}

// checkCode compares a mailed code, within the limits on failures of a
// source.
func (s *Server) checkCode(c *call, key, code string) error {
	if wait := s.logins.wait(c.limitKey, s.Mono()); wait > 0 {
		return c.limited(wait)
	}
	if !s.codes.check(key, code, s.Mono()) {
		s.logins.fail(c.limitKey, s.Mono())
		c.result("wrongCredential")
		return invalid("code", "the code is wrong or too old")
	}
	s.logins.succeed(c.limitKey)
	return nil
}

// googleStep does one step and reports whether the pending sign-in stays
// open. On success c.user and c.session are the ones to show.
func (s *Server) googleStep(c *call, key string, p *pending, req googleCompleteReq) (open bool, err error) {
	switch p.step {
	case googleTerms, googleCode:
		if req.TermsVersion == nil {
			return true, invalid("termsVersion", "agree to the terms first")
		}
		if err := checkTerms(*req.TermsVersion); err != nil {
			return true, err
		}
		if p.step == googleCode {
			if req.Code == nil {
				return true, invalid("code", "the code from the mail is wanted")
			}
			if err := s.checkCode(c, googleCodeKey(key), *req.Code); err != nil {
				return true, err
			}
		}
		return false, googleRefused(s.createAccount(c, http.StatusOK, newAccount{email: p.email, termsVersion: *req.TermsVersion, googleSubject: p.subject}))

	case googleProve:
		u, err := s.DB.UserByID(c.ctx(), p.userID)
		if err != nil {
			return false, googleRefused(err)
		}
		if u.DisabledAt != nil {
			c.result("disabled")
			return false, errAccountDisabled
		}
		l := pg.Login{GoogleSubject: p.subject}
		switch {
		case req.Password != nil && req.Code == nil:
			if err := s.checkPassword(c, u.Email, u.PasswordHash, *req.Password); err != nil {
				return true, err
			}
			l.PasswordHash = u.PasswordHash
		case req.Code != nil && req.Password == nil:
			if err := s.checkCode(c, googleCodeKey(key), *req.Code); err != nil {
				return true, err
			}
		default:
			return true, invalid("password", "give either password or code")
		}
		if err := s.logIn(c, u, l); err != nil {
			return false, googleRefused(err)
		}
		u.GoogleLinked = true
		c.user = u
		return false, nil

	default: // googleConfirm
		if err := s.loggedIn(c); err != nil {
			return true, err
		}
		if c.user.ID != p.userID || c.session.ID != p.sessionID {
			return false, errPending
		}
		c.target("User", c.user.ID)
		c.result("linked")
		if err := s.DB.LinkGoogle(c.ctx(), c.user.ID, c.session.ID, p.subject, s.Now(), c.auditRecord(http.StatusOK)); err != nil {
			c.result("refused")
			return false, googleRefused(err)
		}
		c.audited = true
		c.user.GoogleLinked = true
		return false, nil
	}
}

// googleRefused turns a refusal of the database into the answer: what was
// true at the callback no longer is.
func googleRefused(err error) error {
	switch {
	case errors.Is(err, pg.ErrRegistrationClosed):
		return errRegistrationClosed
	case errors.Is(err, pg.ErrUserDisabled):
		return errAccountDisabled
	case errors.Is(err, pg.ErrIdentityInUse):
		return errIdentityInUse
	case errors.Is(err, pg.ErrSessionEnded):
		return errUnauthorized
	case errors.Is(err, pg.ErrEmailTaken), errors.Is(err, pg.ErrCredentialChanged), errors.Is(err, pg.ErrNotFound):
		return errPending
	}
	return err
}

// unlinkGoogle removes the Google account, unless it is the only way in.
func (s *Server) unlinkGoogle(c *call) error {
	if err := c.noBody(); err != nil {
		return err
	}
	c.target("User", c.user.ID)
	c.result("ok")
	switch err := s.DB.UnlinkGoogle(c.ctx(), c.user.ID, c.auditRecord(http.StatusOK)); {
	case errors.Is(err, pg.ErrLastLoginMethod):
		c.result("refused")
		return refuse(http.StatusConflict, resources.CodeConflict, "LastLoginMethod", "set a password first: there would be no way to log in")
	case errors.Is(err, pg.ErrUserDisabled):
		c.result("refused")
		return errUnauthorized
	case err != nil:
		c.result("refused")
		return err
	}
	c.audited = true
	c.user.GoogleLinked = false
	return c.ok(me(c.user, c.session))
}
