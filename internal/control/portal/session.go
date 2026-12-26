package portal

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"claudam/internal/control/credential"
	"claudam/internal/control/mailer"
	"claudam/internal/control/reqmeta"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// sessionTokenPrefix starts every session token of the portal.
const sessionTokenPrefix = "clu_"

// sessionClock is the in-memory half of the session checks (12 §3.5, as 11
// §3.5): the deadlines of the sessions this process has seen, on the
// monotonic clock. Setting the wall clock back does not make one live
// longer.
type sessionClock struct {
	mu   sync.Mutex
	seen map[string]deadlines
}

type deadlines struct{ idle, max, verified time.Duration }

func (s *Server) routesSession() {
	s.handle(route{pattern: "GET /options", run: s.getOptions, public: true})
	s.handle(route{pattern: "POST /session", run: s.login, public: true, readOnlyOK: true})
	s.handle(route{pattern: "DELETE /session", run: s.logout, anyTerms: true, readOnlyOK: true})
	s.handle(route{pattern: "GET /sessions", run: s.listSessions})
	s.handle(route{pattern: "DELETE /sessions/{session}", run: s.deleteSession, readOnlyOK: true})
	s.handle(route{pattern: "GET /me", run: s.getMe, anyTerms: true})
	s.handle(route{pattern: "DELETE /me", run: s.closeAccount, verify: true})
	s.handle(route{pattern: "PUT /me/terms", run: s.putTerms, anyTerms: true})
	s.handle(route{pattern: "POST /reauth", run: s.reauth, readOnlyOK: true})
}

// cookieName gives a cookie the __Host- prefix on https: a page on a
// tenant's service name, which is a subdomain of the portal's, cannot set
// or replace it then. Plain http exists on this computer only.
func (s *Server) cookieName(name string) string {
	if s.secure {
		return "__Host-" + name
	}
	return name
}

const sessionCookie = "claudam_user"

func (s *Server) setCookie(w http.ResponseWriter, name, value string, maxAge time.Duration, same http.SameSite) {
	http.SetCookie(w, &http.Cookie{Name: s.cookieName(name), Value: value, Path: "/", MaxAge: int(maxAge / time.Second),
		HttpOnly: true, Secure: s.secure, SameSite: same})
}

func (s *Server) dropCookie(w http.ResponseWriter, name string, same http.SameSite) {
	http.SetCookie(w, &http.Cookie{Name: s.cookieName(name), Path: "/", MaxAge: -1, HttpOnly: true, Secure: s.secure, SameSite: same})
}

func (c *call) cookie(name string) string {
	k, err := c.r.Cookie(c.s.cookieName(name))
	if err != nil {
		return ""
	}
	return k.Value
}

func digest(v string) []byte {
	d := sha256.Sum256([]byte(v))
	return d[:]
}

// authenticate takes the session cookie and nothing else: the admin token
// and the web admin's sessions mean nothing here (12 §2.2).
func (s *Server) authenticate(c *call) error {
	tok := c.cookie(sessionCookie)
	if !strings.HasPrefix(tok, sessionTokenPrefix) {
		return errUnauthorized
	}
	sess, user, err := s.DB.UserSessionByHash(c.ctx(), digest(tok))
	if errors.Is(err, pg.ErrNotFound) {
		return errUnauthorized
	}
	if err != nil {
		return err
	}
	now := s.Now()
	valid, monoEnded := s.sessionValid(&sess, now)
	if monoEnded {
		// Only the wall clock, set back, says it lives on: end it for good.
		if _, err := s.DB.RevokeUserSession(context.WithoutCancel(c.ctx()), user.ID, sess.ID, now); err != nil {
			s.Log.Warn("user session ended by the monotonic clock not revoked", "session", sess.ID, "err", err)
		}
	}
	if !valid || user.DisabledAt != nil {
		return errUnauthorized
	}
	if touched, err := s.DB.TouchUserSession(c.ctx(), sess.ID, now); err != nil {
		s.Log.Warn("user session last use not recorded", "session", sess.ID, "err", err)
	} else if touched {
		sess.LastUsedAt = now
	}
	c.session, c.user = sess, user
	c.actAs(user.ID)
	return nil
}

// sessionValid checks the revocation and both deadlines, on the wall clock
// and, while this process lives, on the monotonic clock; a valid session's
// idle deadline restarts. monoEnded reports a session only the monotonic
// clock ended.
func (s *Server) sessionValid(sess *pg.UserSession, now time.Time) (valid, monoEnded bool) {
	idleEnd := sess.LastUsedAt.Add(s.SessionIdle)
	if sess.RevokedAt != nil || !now.Before(sess.ExpiresAt) || !now.Before(idleEnd) {
		s.forgetSession(sess.ID)
		return false, false
	}
	mono := s.Mono()
	s.sess.mu.Lock()
	defer s.sess.mu.Unlock()
	d, ok := s.sess.seen[sess.ID]
	if !ok {
		d = deadlines{idle: mono + idleEnd.Sub(now), max: mono + sess.ExpiresAt.Sub(now),
			verified: mono + sess.VerifiedAt.Add(VerifyWindow).Sub(now)}
	}
	if mono >= d.idle || mono >= d.max {
		delete(s.sess.seen, sess.ID)
		return false, true
	}
	d.idle = mono + s.SessionIdle
	s.sess.seen[sess.ID] = d
	return true, false
}

// verified reports whether the user proved who they are within the last 10
// minutes, on both clocks (12 §3.6).
func (s *Server) verified(sess *pg.UserSession) bool {
	if !s.Now().Before(sess.VerifiedAt.Add(VerifyWindow)) {
		return false
	}
	s.sess.mu.Lock()
	defer s.sess.mu.Unlock()
	d, ok := s.sess.seen[sess.ID]
	return ok && s.Mono() < d.verified
}

func (s *Server) markVerified(id string) {
	mono := s.Mono()
	s.sess.mu.Lock()
	defer s.sess.mu.Unlock()
	if d, ok := s.sess.seen[id]; ok {
		d.verified = mono + VerifyWindow
		s.sess.seen[id] = d
	}
}

func (s *Server) forgetSession(id string) {
	s.sess.mu.Lock()
	delete(s.sess.seen, id)
	s.sess.mu.Unlock()
}

// newSession makes a session and its token for a user who just proved who
// they are. Nothing is stored yet.
func (s *Server) newSession(c *call, userID string) (string, pg.UserSession, error) {
	tok, err := randomToken(sessionTokenPrefix)
	if err != nil {
		return "", pg.UserSession{}, err
	}
	id, err := randomID("")
	if err != nil {
		return "", pg.UserSession{}, err
	}
	now := s.Now()
	return tok, pg.UserSession{ID: id, TokenSHA256: digest(tok), UserID: userID, CreatedAt: now, LastUsedAt: now,
		ExpiresAt: now.Add(s.SessionMax), VerifiedAt: now, UserAgent: reqmeta.UserAgent(c.r), Source: c.source}, nil
}

// logIn opens a session for a user in the database and gives the browser
// its cookie; l says how the user proved who they are.
func (s *Server) logIn(c *call, u pg.User, l pg.Login) error {
	tok, sess, err := s.newSession(c, u.ID)
	if err != nil {
		return err
	}
	l.Session = sess
	if old := c.cookie(sessionCookie); old != "" {
		l.Replaces = digest(old)
	}
	c.actAs(u.ID)
	c.target("User", u.ID)
	c.result("ok")
	l.Audit = c.auditRecord(http.StatusOK)
	if err := s.DB.LogIn(c.ctx(), l); err != nil {
		c.actor = ""
		c.result("refused")
		return err
	}
	c.audited = true
	s.startSession(c, tok, sess)
	return nil
}

// startSession gives the browser the cookie of a session just stored. Its
// deadlines on the monotonic clock start here, not at its first request:
// the wall clock may be set back in between.
func (s *Server) startSession(c *call, tok string, sess pg.UserSession) {
	c.session = sess
	mono := s.Mono()
	s.sess.mu.Lock()
	s.sess.seen[sess.ID] = deadlines{idle: mono + s.SessionIdle, max: mono + s.SessionMax, verified: mono + VerifyWindow}
	s.sess.mu.Unlock()
	s.setCookie(c.w, sessionCookie, tok, s.SessionMax, http.SameSiteStrictMode)
}

func randomToken(prefix string) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return prefix + base64.RawURLEncoding.EncodeToString(b), nil
}

// randomID is a short public identifier; it is not a credential.
func randomID(prefix string) (string, error) {
	b := make([]byte, 10)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return prefix + strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b)), nil
}

// ---------- routes ----------

type optionsJSON struct {
	RegistrationOpen bool   `json:"registrationOpen"`
	PilotEnabled     bool   `json:"pilotEnabled"`
	EmailEnabled     bool   `json:"emailEnabled"`
	GoogleEnabled    bool   `json:"googleEnabled"`
	TermsVersion     string `json:"termsVersion"`
	// Contact is the address the pages name for help; null: none is set.
	Contact *string `json:"contact"`
}

// getOptions is what the login pages show (03 §4.12).
func (s *Server) getOptions(c *call) error {
	st, err := s.DB.PortalState(c.ctx())
	if err != nil {
		return err
	}
	o := optionsJSON{RegistrationOpen: st.RegistrationOpen && !s.PilotOnly, PilotEnabled: s.PilotOnly && len(s.pilot) > 0,
		EmailEnabled: st.Mail, GoogleEnabled: st.Google && s.Google != nil, TermsVersion: TermsVersion}
	if s.Contact != "" {
		o.Contact = &s.Contact
	}
	return c.ok(o)
}

type meJSON struct {
	ID            string    `json:"id"`
	Email         string    `json:"email"`
	HasPassword   bool      `json:"hasPassword"`
	GoogleLinked  bool      `json:"googleLinked"`
	TermsVersion  string    `json:"termsVersion"`
	TenantLimit   int       `json:"tenantLimit"`
	VerifiedUntil time.Time `json:"verifiedUntil"`
}

func me(u pg.User, sess pg.UserSession) meJSON {
	return meJSON{ID: u.ID, Email: u.Email, HasPassword: u.PasswordHash != nil, GoogleLinked: u.GoogleLinked, TermsVersion: u.TermsVersion,
		TenantLimit: u.TenantLimit, VerifiedUntil: sess.VerifiedAt.Add(VerifyWindow).UTC()}
}

func (s *Server) getMe(c *call) error { return c.ok(me(c.user, c.session)) }

type loginReq struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

var (
	errWrongLogin      = refuse(http.StatusUnauthorized, resources.CodeUnauthorized, "", "wrong address or password")
	errAccountDisabled = refuse(http.StatusForbidden, resources.CodeForbidden, "AccountDisabled", "this account is disabled")
)

// login is POST /session (12 §3.3). An unknown address, one without a
// password and a wrong password give the same answer after the same work.
func (s *Server) login(c *call) error {
	c.result("invalid")
	var req loginReq
	if err := c.decode(&req); err != nil {
		return err
	}
	email, ok := mailer.ParseAddress(req.Email)
	if !ok {
		return invalid("email", "email must be one plain address")
	}
	u, err := s.DB.UserByEmail(c.ctx(), email)
	if err != nil && !errors.Is(err, pg.ErrNotFound) {
		return err
	}
	if err := s.checkPassword(c, email, u.PasswordHash, req.Password); err != nil {
		return err
	}
	if u.DisabledAt != nil {
		c.result("disabled")
		return errAccountDisabled
	}
	if err := s.logIn(c, u, pg.Login{PasswordHash: u.PasswordHash}); err != nil {
		return loginRefused(err)
	}
	return c.ok(map[string]any{"user": me(u, c.session)})
}

func loginRefused(err error) error {
	switch {
	case errors.Is(err, pg.ErrUserDisabled):
		return errAccountDisabled
	case errors.Is(err, pg.ErrCredentialChanged), errors.Is(err, pg.ErrNotFound):
		return errWrongLogin
	}
	return err
}

// checkPassword compares a password typed for an address, within the
// limits per source and per address. A nil hash (no such account, or no
// password) costs as much as a wrong password.
func (s *Server) checkPassword(c *call, email string, hash *string, password string) error {
	key := pg.EmailKey(email)
	if wait := max(s.logins.wait(c.limitKey, s.Mono()), s.accounts.wait(key, s.Mono())); wait > 0 {
		return c.limited(wait)
	}
	ok, err := s.verifyPassword(c.ctx(), hash, password)
	if errors.Is(err, credential.ErrBusy) {
		c.result("busy")
		return c.busy()
	}
	if err != nil {
		return err
	}
	if !ok {
		c.result("wrongCredential")
		s.logins.fail(c.limitKey, s.Mono())
		s.accounts.fail(key, s.Mono())
		return errWrongLogin
	}
	s.logins.succeed(c.limitKey)
	return nil
}

func (s *Server) verifyPassword(ctx context.Context, hash *string, password string) (ok bool, err error) {
	if gateErr := s.hashing.Do(ctx, func() {
		if s.hashHook != nil {
			s.hashHook()
		}
		h := s.dummy()
		if hash != nil {
			h = *hash
		}
		ok, err = credential.Verify(h, password)
	}); gateErr != nil {
		return false, gateErr
	}
	return ok && hash != nil, err
}

// hashPassword checks the length rules and hashes a new password.
func (s *Server) hashPassword(c *call, password string) (hash string, err error) {
	if err := credential.CheckPassword(password); err != nil {
		return "", invalid("password", err.Error())
	}
	if gateErr := s.hashing.Do(c.ctx(), func() { hash, err = credential.Hash(password, s.PasswordParams) }); gateErr != nil {
		c.result("busy")
		return "", gateErr
	}
	return hash, err
}

func (s *Server) logout(c *call) error {
	if err := c.noBody(); err != nil {
		return err
	}
	c.target("UserSession", c.session.ID)
	// A client that hangs up part way still ends the session.
	if _, err := s.DB.RevokeUserSession(context.WithoutCancel(c.ctx()), c.user.ID, c.session.ID, s.Now()); err != nil {
		return err
	}
	s.endedHere(c)
	return c.empty(http.StatusNoContent)
}

// endedHere cleans up after this browser's own session ended.
func (s *Server) endedHere(c *call) {
	s.forgetSession(c.session.ID)
	s.dropCookie(c.w, sessionCookie, http.SameSiteStrictMode)
	c.w.Header().Set("Clear-Site-Data", `"cache", "storage"`)
}

type sessionJSON struct {
	ID         string    `json:"id"`
	Client     string    `json:"client"`
	Address    string    `json:"address"`
	LastUsedAt time.Time `json:"lastUsedAt"`
	Current    bool      `json:"current"`
}

func (s *Server) listSessions(c *call) error {
	list, err := s.DB.UserSessions(c.ctx(), c.user.ID, s.Now(), s.SessionIdle)
	if err != nil {
		return err
	}
	out := make([]sessionJSON, 0, len(list))
	for _, x := range list {
		out = append(out, sessionJSON{ID: x.ID, Client: clientName(x.UserAgent), Address: x.Source, LastUsedAt: x.LastUsedAt.UTC(),
			Current: x.ID == c.session.ID})
	}
	return c.ok(map[string]any{"items": out})
}

func (s *Server) deleteSession(c *call) error {
	if err := c.noBody(); err != nil {
		return err
	}
	id := c.r.PathValue("session")
	c.target("UserSession", id)
	done, err := s.DB.RevokeUserSession(context.WithoutCancel(c.ctx()), c.user.ID, id, s.Now())
	if err != nil {
		return err
	}
	if !done {
		return errNotFound
	}
	if id == c.session.ID {
		s.endedHere(c)
	} else {
		s.forgetSession(id)
	}
	return c.empty(http.StatusNoContent)
}

type termsReq struct {
	TermsVersion string `json:"termsVersion"`
}

// checkTerms wants the current version: agreeing to an older text, read on
// a page opened before it changed, does not count.
func checkTerms(version string) error {
	if version != TermsVersion {
		return invalid("termsVersion", "agree to the current version of the terms")
	}
	return nil
}

func (s *Server) putTerms(c *call) error {
	var req termsReq
	if err := c.decode(&req); err != nil {
		return err
	}
	if err := checkTerms(req.TermsVersion); err != nil {
		return err
	}
	c.target("User", c.user.ID)
	c.summary = map[string]any{"termsVersion": req.TermsVersion}
	if err := s.DB.AcceptTerms(c.ctx(), c.user.ID, req.TermsVersion, s.Now()); err != nil {
		return err
	}
	c.user.TermsVersion = req.TermsVersion
	return c.ok(me(c.user, c.session))
}

type reauthReq struct {
	Password *string `json:"password" claudam:"optional"`
	Code     *string `json:"code" claudam:"optional"`
}

// reauth is POST /reauth (12 §3.6): it opens the operations that want a
// proof of identity for 10 minutes, for this session only. An account with
// a password gives that; one without gives a mailed code.
func (s *Server) reauth(c *call) error {
	c.target("UserSession", c.session.ID)
	c.result("invalid")
	var req reauthReq
	if err := c.decode(&req); err != nil {
		return err
	}
	if (req.Password == nil) == (req.Code == nil) {
		return invalid("password", "give either password or code")
	}
	if wait := s.logins.wait(c.limitKey, s.Mono()); wait > 0 {
		return c.limited(wait)
	}
	var ok bool
	var hash *string
	if req.Code != nil {
		ok = s.codes.check(reauthKey(c.session.ID), *req.Code, s.Mono())
	} else {
		hash = c.user.PasswordHash
		var err error
		ok, err = s.verifyPassword(c.ctx(), hash, *req.Password)
		if errors.Is(err, credential.ErrBusy) {
			c.result("busy")
			return c.busy()
		}
		if err != nil {
			return err
		}
	}
	if !ok {
		s.logins.fail(c.limitKey, s.Mono())
		c.result("wrongCredential")
		return refuse(http.StatusUnauthorized, resources.CodeUnauthorized, "WrongCredential", "wrong password or code")
	}
	return s.confirmIdentity(c, hash)
}

func (s *Server) confirmIdentity(c *call, hash *string) error {
	s.logins.succeed(c.limitKey)
	now := s.Now()
	if err := s.DB.VerifyUserSession(c.ctx(), c.session.ID, hash, now); errors.Is(err, pg.ErrSessionEnded) {
		return errUnauthorized
	} else if err != nil {
		return err
	}
	s.markVerified(c.session.ID)
	c.session.VerifiedAt = now
	c.result("ok")
	return c.ok(me(c.user, c.session))
}

// PruneSessions deletes sessions dead for SessionRetention and drops the
// deadlines, links and codes that have passed. It runs with the minute jobs.
func (s *Server) PruneSessions(ctx context.Context) error {
	mono := s.Mono()
	s.sess.mu.Lock()
	for id, d := range s.sess.seen {
		if mono >= d.idle || mono >= d.max {
			delete(s.sess.seen, id)
		}
	}
	s.sess.mu.Unlock()
	s.registrations.sweep(mono)
	s.resets.sweep(mono)
	s.codes.sweep(mono)
	s.flows.sweep(mono)
	s.pendings.sweep(mono)
	_, err := s.DB.PruneUserSessions(ctx, s.Now().Add(-SessionRetention), s.SessionIdle)
	return err
}

// clientName turns a browser identification into "browser · system" for
// the list of devices. It is a guess from what the browser says.
func clientName(ua string) string {
	pick := func(table [][2]string) string {
		for _, e := range table {
			if strings.Contains(ua, e[0]) {
				return e[1]
			}
		}
		return ""
	}
	// Order matters: Edge and Opera say Chrome too, Chrome says Safari.
	browser := pick([][2]string{{"Edg", "Edge"}, {"OPR/", "Opera"}, {"Firefox/", "Firefox"}, {"FxiOS/", "Firefox"}, {"CriOS/", "Chrome"},
		{"Chrome/", "Chrome"}, {"Safari/", "Safari"}})
	system := pick([][2]string{{"iPhone", "iOS"}, {"iPad", "iPadOS"}, {"Android", "Android"}, {"Windows", "Windows"}, {"Mac OS X", "macOS"},
		{"CrOS", "ChromeOS"}, {"Linux", "Linux"}})
	switch {
	case browser == "" && system == "":
		return "未知设备"
	case browser == "":
		return "未知浏览器 · " + system
	case system == "":
		return browser + " · 未知系统"
	}
	return browser + " · " + system
}
