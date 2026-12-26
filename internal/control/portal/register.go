package portal

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"claudam/internal/control/mailer"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// Registration and password reset by mail (12 §3.3). Both forms answer the
// same, and set off the same number of mails, whether or not the address
// has an account.

func (s *Server) routesRegister() {
	s.handle(route{pattern: "POST /registrations", run: s.register, public: true})
	s.handle(route{pattern: "POST /registrations/complete", run: s.completeRegistration, public: true})
	s.handle(route{pattern: "POST /password-resets", run: s.requestReset, public: true})
	s.handle(route{pattern: "POST /password-resets/complete", run: s.completeReset, public: true})
	s.handle(route{pattern: "PUT /me/password", run: s.putPassword, verify: true})
	s.handle(route{pattern: "POST /reauth/code", run: s.sendReauthCode, readOnlyOK: true})
}

// registration is what a registration link stands for.
type registration struct{ email, termsVersion string }

// reset is what a password reset link stands for.
type reset struct{ userID, emailKey string }

const maxPilotEmails = 200

// ParsePilotEmails reads CLAUDAM_USER_PILOT_EMAILS_FILE (09 §16.3): one
// address on each line, empty lines aside. Errors name lines, not what is
// on them.
func ParsePilotEmails(b []byte) ([]string, error) {
	if !utf8.Valid(b) {
		return nil, errors.New("not text")
	}
	var out []string
	sc := bufio.NewScanner(bytes.NewReader(b))
	for n := 1; sc.Scan(); n++ {
		l := strings.TrimSpace(sc.Text())
		if l == "" {
			continue
		}
		a, ok := mailer.ParseAddress(l)
		if !ok {
			return nil, fmt.Errorf("line %d is not one plain address", n)
		}
		out = append(out, a)
	}
	switch {
	case sc.Err() != nil:
		return nil, errors.New("a line is too long")
	case len(out) == 0:
		return nil, errors.New("no address in it")
	case len(out) > maxPilotEmails:
		return nil, fmt.Errorf("more than %d addresses", maxPilotEmails)
	}
	return out, nil
}

func (s *Server) inPilot(email string) bool { return s.pilot[pg.EmailKey(email)] }

// canRegister reports whether anybody can make an account now. The
// transaction that makes one checks again.
func (s *Server) canRegister(st pg.PortalState) bool {
	if s.PilotOnly {
		return len(s.pilot) > 0
	}
	return st.RegistrationOpen
}

var (
	errRegistrationClosed = conflict("RegistrationClosed", "no new accounts at the moment")
	errMailOff            = conflict("NotAvailable", "mail is not available")
	errBadLink            = invalid("token", "the link is wrong, was used, or is too old")
)

// mailWithSecret decides on a mail with a link or a code (12 §5) and queues
// it. life is how long what is in it works. write makes the secret and is
// only called when the mail goes out; a nil write sends nothing. The error is the 429; everything else is
// accepted without a word about what became of it.
func (s *Server) mailWithSecret(c *call, email string, class mailClass, life time.Duration, write func() (mailer.Mail, error)) error {
	mono := s.Mono()
	send, wait, reached := s.mails.admit(c.limitKey, pg.EmailKey(email), class, write != nil, mono)
	if wait > 0 {
		return c.limited(wait)
	}
	for _, r := range reached {
		s.event(c.ctx(), resources.EvCPMailLimitReached, "the mails with a link or a code reached the limit for a day",
			map[string]any{"limit": r.name, "count": r.count})
	}
	if !send {
		if write != nil {
			c.result("addressLimited")
		}
		return nil
	}
	m, err := write()
	if err != nil {
		return err
	}
	s.letters.add(&letter{mail: m, next: mono, until: mono + life})
	return nil
}

type registerReq struct {
	Email        string `json:"email"`
	TermsVersion string `json:"termsVersion"`
}

func (s *Server) register(c *call) error {
	c.result("invalid")
	var req registerReq
	if err := c.decode(&req); err != nil {
		return err
	}
	email, ok := mailer.ParseAddress(req.Email)
	if !ok {
		return invalid("email", "email must be one plain address")
	}
	if err := checkTerms(req.TermsVersion); err != nil {
		return err
	}
	st, err := s.DB.PortalState(c.ctx())
	if err != nil {
		return err
	}
	if !s.canRegister(st) {
		c.result("closed")
		return errRegistrationClosed
	}
	if !st.Mail {
		c.result("mailOff")
		return errMailOff
	}
	_, err = s.DB.UserByEmail(c.ctx(), email)
	if err != nil && !errors.Is(err, pg.ErrNotFound) {
		return err
	}
	var write func() (mailer.Mail, error)
	switch {
	case err == nil:
		c.result("hasAccount")
		write = func() (mailer.Mail, error) { return s.hasAccountMail(email), nil }
	case s.PilotOnly && !s.inPilot(email):
		c.result("notListed")
	default:
		c.result("sent")
		write = func() (mailer.Mail, error) {
			token, err := randomToken("")
			if err != nil {
				return mailer.Mail{}, err
			}
			s.registrations.put(token, registration{email: email, termsVersion: req.TermsVersion}, c.limitKey, s.Mono())
			return s.registerMail(email, token), nil
		}
	}
	if err := s.mailWithSecret(c, email, mailForm, linkLife, write); err != nil {
		return err
	}
	return c.empty(http.StatusAccepted)
}

type completeReq struct {
	Token    string `json:"token"`
	Password string `json:"password"`
}

// completeRegistration makes the account and logs in. The link is used up
// only once the password can be stored: a password that is too short, or a
// busy moment, leaves it working.
func (s *Server) completeRegistration(c *call) error {
	c.result("invalid")
	var req completeReq
	if err := c.decode(&req); err != nil {
		return err
	}
	if r, ok := s.registrations.peek(req.Token, s.Mono()); !ok || r.termsVersion != TermsVersion {
		return errBadLink
	}
	hash, err := s.hashPassword(c, req.Password)
	if err != nil {
		return err
	}
	r, ok := s.registrations.take(req.Token, s.Mono())
	if !ok {
		return errBadLink
	}
	switch err := s.createAccount(c, http.StatusCreated, newAccount{email: r.email, termsVersion: r.termsVersion, passwordHash: &hash}); {
	case errors.Is(err, pg.ErrRegistrationClosed):
		return errRegistrationClosed
	case errors.Is(err, pg.ErrEmailTaken):
		return errBadLink
	case err != nil:
		return err
	}
	return c.json(http.StatusCreated, map[string]any{"user": me(c.user, c.session)})
}

// newAccount is an account about to be made: the address is proven.
type newAccount struct {
	email, termsVersion string
	passwordHash        *string
	googleSubject       string
}

// createAccount makes the account and logs in; c.user and c.session are the
// new ones. Refusals are the errors of pg.CreateUser.
func (s *Server) createAccount(c *call, status int, n newAccount) error {
	id, err := randomID("usr_")
	if err != nil {
		return err
	}
	tok, sess, err := s.newSession(c, id)
	if err != nil {
		return err
	}
	u := pg.NewUser{User: pg.User{ID: id, Email: n.email, PasswordHash: n.passwordHash, TermsVersion: n.termsVersion, CreatedAt: sess.CreatedAt},
		GoogleSubject: n.googleSubject, Session: sess, PilotOnly: s.PilotOnly, InPilot: s.inPilot(n.email)}
	if old := c.cookie(sessionCookie); old != "" {
		u.Replaces = digest(old)
	}
	c.actAs(id)
	c.target("User", id)
	c.result("ok")
	u.Audit = c.auditRecord(status)
	if err := s.DB.CreateUser(c.ctx(), u); err != nil {
		c.actor, c.targetKind, c.targetName = "", "", ""
		c.result("refused")
		if errors.Is(err, pg.ErrRegistrationClosed) {
			c.result("closed")
		}
		return err
	}
	c.audited = true
	s.startSession(c, tok, sess)
	c.user, err = s.DB.UserByID(c.ctx(), id)
	return err
}

type resetReq struct {
	Email string `json:"email"`
}

func (s *Server) requestReset(c *call) error {
	c.result("invalid")
	var req resetReq
	if err := c.decode(&req); err != nil {
		return err
	}
	email, ok := mailer.ParseAddress(req.Email)
	if !ok {
		return invalid("email", "email must be one plain address")
	}
	st, err := s.DB.PortalState(c.ctx())
	if err != nil {
		return err
	}
	if !st.Mail {
		c.result("mailOff")
		return errMailOff
	}
	u, err := s.DB.UserByEmail(c.ctx(), email)
	if err != nil && !errors.Is(err, pg.ErrNotFound) {
		return err
	}
	class := mailAccount
	var write func() (mailer.Mail, error)
	switch {
	case err != nil:
		c.result("noAccount")
		class = mailStranger
		write = func() (mailer.Mail, error) { return s.noAccountMail(email), nil }
	case u.DisabledAt != nil:
		c.target("User", u.ID)
		c.result("disabled")
		write = func() (mailer.Mail, error) { return s.disabledMail(u.Email), nil }
	default:
		c.target("User", u.ID)
		c.result("sent")
		write = func() (mailer.Mail, error) {
			token, err := randomToken("")
			if err != nil {
				return mailer.Mail{}, err
			}
			s.resets.put(token, reset{userID: u.ID, emailKey: pg.EmailKey(u.Email)}, c.limitKey, s.Mono())
			return s.resetMail(u.Email, token), nil
		}
	}
	if err := s.mailWithSecret(c, email, class, linkLife, write); err != nil {
		return err
	}
	return c.empty(http.StatusAccepted)
}

// completeReset stores the new password and ends every session of the
// account. It does not log in.
func (s *Server) completeReset(c *call) error {
	c.result("invalid")
	var req completeReq
	if err := c.decode(&req); err != nil {
		return err
	}
	if _, ok := s.resets.peek(req.Token, s.Mono()); !ok {
		return errBadLink
	}
	hash, err := s.hashPassword(c, req.Password)
	if err != nil {
		return err
	}
	r, ok := s.resets.take(req.Token, s.Mono())
	if !ok {
		return errBadLink
	}
	c.target("User", r.userID)
	if err := s.setPassword(c, r.userID, "", hash, http.StatusNoContent); err != nil {
		switch {
		case errors.Is(err, pg.ErrUserDisabled):
			c.result("disabled")
			return errAccountDisabled
		case errors.Is(err, pg.ErrNotFound):
			return errBadLink
		}
		return err
	}
	// Whoever was guessing the old password no longer keeps the user out.
	s.accounts.clear(r.emailKey)
	return c.empty(http.StatusNoContent)
}

// setPassword stores a password and writes the audit record with it. Links
// to reset the old one stop working.
func (s *Server) setPassword(c *call, userID, keepSession, hash string, status int) error {
	was := c.actor
	c.actAs(userID)
	c.result("ok")
	if err := s.DB.SetUserPassword(c.ctx(), pg.PasswordChange{UserID: userID, Hash: hash, KeepSession: keepSession, At: s.Now(),
		Audit: c.auditRecord(status)}); err != nil {
		c.actor = was
		c.result("refused")
		return err
	}
	c.audited = true
	s.resets.drop(func(r reset) bool { return r.userID == userID })
	return nil
}

type passwordReq struct {
	Password string `json:"password"`
}

// putPassword sets or changes the password; other devices are logged out.
func (s *Server) putPassword(c *call) error {
	c.target("User", c.user.ID)
	c.result("invalid")
	var req passwordReq
	if err := c.decode(&req); err != nil {
		return err
	}
	hash, err := s.hashPassword(c, req.Password)
	if err != nil {
		return err
	}
	switch err := s.setPassword(c, c.user.ID, c.session.ID, hash, http.StatusOK); {
	case errors.Is(err, pg.ErrSessionEnded), errors.Is(err, pg.ErrUserDisabled), errors.Is(err, pg.ErrNotFound):
		return errUnauthorized
	case err != nil:
		return err
	}
	c.user.PasswordHash = &hash
	return c.ok(me(c.user, c.session))
}

// reauthKey is what a code to reauthenticate is bound to: the session that
// asked for it, and with it the account.
func reauthKey(session string) string { return "reauth:" + session }

// sendReauthCode mails a code to an account without a password (12 §3.6).
func (s *Server) sendReauthCode(c *call) error {
	c.target("UserSession", c.session.ID)
	if err := c.noBody(); err != nil {
		return err
	}
	st, err := s.DB.PortalState(c.ctx())
	if err != nil {
		return err
	}
	if c.user.PasswordHash != nil || !st.Mail {
		return conflict("NotAvailable", "a code is for accounts without a password, and needs mail")
	}
	c.result("sent")
	if err := s.mailWithSecret(c, c.user.Email, mailAccount, codeLife, func() (mailer.Mail, error) {
		code, err := s.codes.issue(reauthKey(c.session.ID), codeLife, s.Mono())
		return s.codeMail(c.user.Email, code), err
	}); err != nil {
		return err
	}
	return c.empty(http.StatusAccepted)
}
