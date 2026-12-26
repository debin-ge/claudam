package api

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base32"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"claudam/internal/control/credential"
	"claudam/internal/control/reqmeta"
	"claudam/internal/control/secrets"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// Session limits (11 §3.2, 03 §5, 08 rule 8.11).
const (
	// DefaultSessionIdle and DefaultSessionMax limit the operate sessions
	// of the password login.
	DefaultSessionIdle = 30 * time.Minute
	DefaultSessionMax  = 12 * time.Hour
	// DefaultReadSessionIdle and DefaultReadSessionMax limit the read
	// sessions the admin token gives (the dev environment).
	DefaultReadSessionIdle = 168 * time.Hour
	DefaultReadSessionMax  = 720 * time.Hour
	// ReauthWindow is how long a one-time code opens the routes that want
	// reauthentication (03 §4.9 step 4).
	ReauthWindow = 5 * time.Minute
	// SessionTokenPrefix starts every session token.
	SessionTokenPrefix = "cls_"
	// SessionRetention keeps dead sessions this long (05 §2.5).
	SessionRetention = 30 * 24 * time.Hour

	sessionScopeOperate = "operate"
	sessionScopeRead    = "read"
	sessionActorAdmin   = "admin"
	maxLoginBody        = 4 << 10
	maxSessionLabel     = 40
	adminTokenFPInput   = "claudam-session-v1"
)

// principal is who a request authenticated as.
type principal struct {
	via     string      // "token" or "session"
	session *pg.Session // nil via the admin token
}

// actor is the audit_log.actor value (05 §2.5).
func (p *principal) actor() string {
	if p == nil {
		return ""
	}
	if p.session != nil {
		return "session:" + p.session.ID
	}
	return "token"
}

// sessionState is the in-memory half of the session checks: the
// monotonic deadlines of the sessions this process has seen (11 §3.5).
type sessionState struct {
	mu   sync.Mutex
	seen map[string]monoDeadlines
}

// monoDeadlines are a session's limits on the monotonic clock: idle and
// maximum lifetime, and the end of its reauthentication window.
type monoDeadlines struct {
	idle, max, reauth time.Duration
}

// tokenEqual compares two tokens in constant time, length included.
func tokenEqual(a, b string) bool {
	ha, hb := sha256.Sum256([]byte(a)), sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(ha[:], hb[:]) == 1
}

// adminTokenFP is the fingerprint of the admin token a read session was
// issued under (05 §2.5, 08 rule 8.9): an HMAC keyed by the token, so the
// database alone does not let anyone check a guessed token offline.
func adminTokenFP(token string) []byte {
	m := hmac.New(sha256.New, []byte(token))
	m.Write([]byte(adminTokenFPInput))
	return m.Sum(nil)
}

func bearer(r *http.Request) (string, bool) {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return strings.TrimSpace(tok), ok
}

// errAdminTokenOnPublicHost: the admin token on a public Host name (03
// §4.9 step 1). The request is refused with 401 and audited.
var errAdminTokenOnPublicHost = errors.New("admin token on a public host name")

// authenticate checks the Authorization header (03 §4.9): the admin token
// (on a local name only), else a session token. A nil principal and nil
// error mean 401.
func (s *Server) authenticate(ctx context.Context, r *http.Request, class hostClass) (*principal, error) {
	tok, ok := bearer(r)
	if !ok || tok == "" {
		return nil, nil
	}
	if tokenEqual(tok, s.Keys.Token) {
		if class != hostLocal {
			return nil, errAdminTokenOnPublicHost
		}
		return &principal{via: "token"}, nil
	}
	if !strings.HasPrefix(tok, SessionTokenPrefix) {
		return nil, nil
	}
	sum := sha256.Sum256([]byte(tok))
	sess, err := s.DB.SessionByHash(ctx, sum[:])
	if errors.Is(err, pg.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	now := s.Now()
	valid, monoEnded := s.sessionValid(&sess, now)
	if monoEnded {
		// The wall clock says it lives on: it was set back. The session
		// ends for good, or the next request would start it over from
		// the wall clock (11 §3.5).
		if _, err := s.DB.RevokeSession(context.WithoutCancel(ctx), sess.ID, now); err != nil {
			s.Log.Warn("session ended by the monotonic clock not revoked", "session", sess.ID, "err", err)
		}
	}
	if !valid {
		return nil, nil
	}
	touched, err := s.DB.TouchSession(ctx, sess.ID, now)
	if err != nil {
		s.Log.Warn("session last use not recorded", "session", sess.ID, "err", err)
	} else if touched {
		sess.LastUsedAt = now
	}
	return &principal{via: "session", session: &sess}, nil
}

// idleOf is a session's idle limit: the read sessions of the admin token
// live longer than the operate sessions of the password login.
func (s *Server) idleOf(sess *pg.Session) time.Duration {
	if sess.Scope == sessionScopeRead {
		return s.ReadSessionIdle
	}
	return s.SessionIdle
}

// sessionKindValid is 03 §4.9 step 2 beyond the deadlines: a password
// session is an operate session; a token session is a read session issued
// under the current admin token (the operate sessions the admin token gave
// before M12 no longer authenticate).
func (s *Server) sessionKindValid(sess *pg.Session) bool {
	switch sess.Auth {
	case pg.SessionAuthPassword:
		return sess.Scope == sessionScopeOperate
	case pg.SessionAuthToken:
		return sess.Scope == sessionScopeRead && hmac.Equal(sess.AdminTokenFP, adminTokenFP(s.Keys.Token))
	}
	return false
}

// sessionValid applies every check of 03 §4.9 step 2: not revoked, the
// right kind, idle and maximum lifetime on the wall clock and, while this
// process lives, on the monotonic clock as well (11 §3.5). A valid
// session's idle deadline restarts. monoEnded reports a session only the
// monotonic clock ended.
func (s *Server) sessionValid(sess *pg.Session, now time.Time) (valid, monoEnded bool) {
	if sess.RevokedAt != nil || !s.sessionKindValid(sess) {
		s.forgetSession(sess.ID)
		return false, false
	}
	idle := s.idleOf(sess)
	idleEnd := sess.LastUsedAt.Add(idle)
	if !now.Before(sess.ExpiresAt) || !now.Before(idleEnd) {
		s.forgetSession(sess.ID)
		return false, false
	}
	mono := s.Mono()
	s.sess.mu.Lock()
	defer s.sess.mu.Unlock()
	d, ok := s.sess.seen[sess.ID]
	if !ok {
		d = monoDeadlines{idle: mono + idleEnd.Sub(now), max: mono + sess.ExpiresAt.Sub(now)}
		if sess.ReauthAt != nil {
			d.reauth = mono + sess.ReauthAt.Add(ReauthWindow).Sub(now)
		}
	}
	if mono >= d.idle || mono >= d.max {
		delete(s.sess.seen, sess.ID)
		return false, true
	}
	d.idle = mono + idle
	s.sess.seen[sess.ID] = d
	return true, false
}

// reauthFresh reports whether the session entered a one-time code within
// the last 5 minutes, on the wall clock and on the monotonic clock (03
// §4.9 step 4, 11 §3.5).
func (s *Server) reauthFresh(sess *pg.Session) bool {
	if sess.ReauthAt == nil || !s.Now().Before(sess.ReauthAt.Add(ReauthWindow)) {
		return false
	}
	mono := s.Mono()
	s.sess.mu.Lock()
	defer s.sess.mu.Unlock()
	d, ok := s.sess.seen[sess.ID]
	return ok && mono < d.reauth
}

// markReauth starts a session's reauthentication window on the monotonic
// clock.
func (s *Server) markReauth(id string) {
	mono := s.Mono()
	s.sess.mu.Lock()
	d := s.sess.seen[id]
	d.reauth = mono + ReauthWindow
	if d.idle == 0 {
		d.idle, d.max = mono+s.SessionIdle, mono+s.SessionMax
	}
	s.sess.seen[id] = d
	s.sess.mu.Unlock()
}

func (s *Server) forgetSession(id string) {
	s.sess.mu.Lock()
	delete(s.sess.seen, id)
	s.sess.mu.Unlock()
}

func (s *Server) forgetAllSessions() {
	s.sess.mu.Lock()
	clear(s.sess.seen)
	s.sess.mu.Unlock()
}

// PruneSessions deletes the sessions dead for SessionRetention (05 §2.5)
// and drops the monotonic deadlines that have passed. claudam-control runs it
// with the minute jobs.
func (s *Server) PruneSessions(ctx context.Context) error {
	mono := s.Mono()
	s.sess.mu.Lock()
	for id, d := range s.sess.seen {
		if mono >= d.idle || mono >= d.max {
			delete(s.sess.seen, id)
		}
	}
	s.sess.mu.Unlock()
	n, err := s.DB.PruneSessions(ctx, s.Now().Add(-SessionRetention), s.SessionIdle, s.ReadSessionIdle)
	if err == nil && n > 0 {
		s.Log.Info("pruned dead sessions", "count", n)
	}
	return err
}

// ---------- routes ----------

func (s *Server) routesSession() {
	s.handle("POST /api/v1/session", s.login, readOnlyOK, public, ownBody, publicHostOnly)
	s.handle("GET /api/v1/session/login-options", s.loginOptions, public)
	s.handle("POST /api/v1/session/read", s.loginRead, readOnlyOK)
	s.handle("POST /api/v1/session/reauth", s.reauth, readOnlyOK, ownBody)
	s.handle("GET /api/v1/session", s.whoami)
	s.handle("DELETE /api/v1/session", s.logout, readOnlyOK)
}

type sessionJSON struct {
	ID            string     `json:"id"`
	Actor         string     `json:"actor"`
	Scope         string     `json:"scope"`
	Auth          string     `json:"auth"`
	Label         string     `json:"label"`
	CreatedAt     time.Time  `json:"createdAt"`
	ExpiresAt     time.Time  `json:"expiresAt"`
	IdleExpiresAt time.Time  `json:"idleExpiresAt"`
	ReauthUntil   *time.Time `json:"reauthUntil"`
}

func (s *Server) sessionView(sess *pg.Session) *sessionJSON {
	v := &sessionJSON{ID: sess.ID, Actor: sess.Actor, Scope: sess.Scope, Auth: sess.Auth, Label: sess.Label,
		CreatedAt: sess.CreatedAt.UTC(), ExpiresAt: sess.ExpiresAt.UTC(), IdleExpiresAt: sess.LastUsedAt.Add(s.idleOf(sess)).UTC()}
	if sess.ReauthAt != nil {
		u := sess.ReauthAt.Add(ReauthWindow).UTC()
		v.ReauthUntil = &u
	}
	return v
}

// readLoginBody applies the body rules of the login and the
// reauthentication (03 §4.9, 11 §3.3): application/json only, at most
// 4 KiB.
func readLoginBody(r *http.Request) ([]byte, error) {
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		return nil, &HTTPError{Status: http.StatusBadRequest,
			Err: resources.Errf(resources.CodeSchemaInvalidValue, "Content-Type must be application/json").WithDetail("field", "Content-Type")}
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxLoginBody+1))
	if err != nil || len(body) > maxLoginBody {
		return nil, Errorf(http.StatusBadRequest, resources.CodeSchemaInvalidValue, "request body too large or unreadable")
	}
	return body, nil
}

// rateLimited answers 429 with Retry-After for a source that may not try
// now; nothing is compared (03 §4.9).
func (s *Server) rateLimited(w http.ResponseWriter, key string) error {
	wait := s.limits.wait(key, s.Mono())
	if wait <= 0 {
		return nil
	}
	w.Header().Set("Retry-After", strconv.FormatInt(int64(math.Ceil(wait.Seconds())), 10))
	return Errorf(http.StatusTooManyRequests, resources.CodeRateLimited, "too many failed logins; try again later")
}

type loginReq struct {
	Password string `json:"password"`
	// Code is left out when the one-time code is off (03 §4.9); when it
	// is on, a missing code is a wrong one.
	Code  *string `json:"code" claudam:"optional"`
	Label *string `json:"label" claudam:"optional"`
}

// loginOptions is GET /api/v1/session/login-options (03 §4.9): whether the
// login page asks for a one-time code. No authentication, not audited.
func (s *Server) loginOptions(w http.ResponseWriter, r *http.Request) error {
	return OK(w, map[string]any{"otpRequired": s.otpRequired(r.Context())})
}

var errWrongCredential = Errorf(http.StatusUnauthorized, resources.CodeUnauthorized, "wrong password or one-time code")

// login is POST /api/v1/session (03 §4.9, 11 §3.2, §3.6): the password
// and a one-time code give an operate session. The checks run in the
// order of 11 §3.6: Host (the middleware), content type and size, the
// rate limit, the comparison, the count. The audit record is a fixed
// summary, never the body.
func (s *Server) login(w http.ResponseWriter, r *http.Request) error {
	ri := info(r)
	ri.summary = map[string]any{"result": "invalid"}
	body, err := readLoginBody(r)
	if err != nil {
		return err
	}
	// The admin token login of M9 is refused plainly, before the fields
	// it lacks are (03 §4.9).
	var legacy struct {
		Token json.RawMessage `json:"token"`
		Scope json.RawMessage `json:"scope"`
	}
	if json.Unmarshal(body, &legacy) == nil && (legacy.Token != nil || legacy.Scope != nil) {
		field := "token"
		if legacy.Token == nil {
			field = "scope"
		}
		return invalid(field, "the web admin logs in with the password and a one-time code (03 §4.9); read sessions come from POST /api/v1/session/read")
	}
	var req loginReq
	if err := resources.DecodeStrict(body, &req); err != nil {
		return err
	}
	label := ""
	if req.Label != nil {
		label = *req.Label
	}
	if !validLabel(label) {
		return invalid("label", "label must be at most 40 characters without control characters")
	}
	if err := s.rateLimited(w, ri.limitKey); err != nil {
		ri.summary = map[string]any{"result": "limited", "label": label}
		return err
	}
	ri.summary = map[string]any{"result": "error", "label": label}
	code := ""
	if req.Code != nil {
		code = *req.Code
	}
	ok, err := s.checkCredential(r.Context(), req.Password, code)
	if errors.Is(err, credential.ErrBusy) {
		ri.summary = map[string]any{"result": "busy", "label": label}
		return hashingBusy(w)
	}
	if err != nil {
		return err
	}
	if !ok {
		s.limitFailed(r.Context(), ri.limitKey)
		ri.summary = map[string]any{"result": "wrongCredential", "label": label}
		return errWrongCredential
	}
	s.limits.succeed(ri.limitKey)

	now := s.Now()
	sess := pg.Session{Scope: sessionScopeOperate, Auth: pg.SessionAuthPassword, Label: label, Actor: sessionActorAdmin,
		CreatedAt: now, LastUsedAt: now, ExpiresAt: now.Add(s.SessionMax), ReauthAt: &now, UserAgent: reqmeta.UserAgent(r), Host: r.Host}
	tok, err := s.createSession(r, &sess, true)
	if err != nil {
		return err
	}
	s.markReauth(sess.ID)
	ri.summary = map[string]any{"result": "ok", "label": label}
	ri.actor = "session:" + sess.ID
	Target(r, "Session", sess.ID)
	return OK(w, map[string]any{"sessionToken": tok, "session": s.sessionView(&sess)})
}

// checkCredential compares the password and the one-time code with the
// credential in use, and on a match takes the code's time step so it
// never works again. Whatever is wrong, or when nothing is set yet, it
// still computes one argon2 hash and one set of codes (03 §4.9). With the
// one-time code off (08 rule 8.11) only the password counts and code is
// not looked at.
func (s *Server) checkCredential(ctx context.Context, password, code string) (bool, error) {
	c, err := s.DB.GetAdminCredential(ctx)
	if err != nil && !errors.Is(err, pg.ErrNotFound) {
		return false, err
	}
	hash, secret := "", []byte(nil)
	if err == nil && c.Set() {
		hash = *c.PasswordHash
		if secret, err = secrets.OpenField(s.Keys.Master, adminCredTable, adminCredRow, adminCredColumn, c.TOTPCT, c.TOTPNonce, *c.KeyID); err != nil {
			return false, err
		}
	}
	set := hash != ""
	if !set {
		secret = make([]byte, credential.SecretLen)
	}
	pwOK, err := s.verifyPassword(ctx, hash, password)
	if err != nil {
		return false, err
	}
	if set && !c.OTPRequired {
		return pwOK, nil
	}
	step, codeOK := credential.Match(secret, code, s.Now(), c.TOTPLastStep)
	if !set || !pwOK || !codeOK {
		return false, nil
	}
	var taken bool
	err = s.DB.Tx(ctx, func(tx pgx.Tx) error {
		taken, err = pg.UseTOTPStep(ctx, tx, step)
		return err
	})
	return taken, err
}

// verifyPassword is credential.Verify behind the gate; without a hash it
// compares with the dummy one. credential.ErrBusy means nothing was
// computed. Tests count the calls.
func (s *Server) verifyPassword(ctx context.Context, hash, password string) (ok bool, err error) {
	gateErr := s.hashing.Do(ctx, func() {
		if s.hashHook != nil {
			s.hashHook()
		}
		if hash == "" {
			hash = s.dummyHash()
		}
		ok, err = credential.Verify(hash, password)
	})
	if gateErr != nil {
		return false, gateErr
	}
	return ok, err
}

// hashingBusy answers 503 when a password could not be computed now (03
// §4.9). It is not a failed login: nothing is counted.
func hashingBusy(w http.ResponseWriter) error {
	w.Header().Set("Retry-After", strconv.Itoa(int(credential.GateWait/time.Second)))
	return Errorf(http.StatusServiceUnavailable, resources.CodeUnavailable, "too many logins at the same time; try again in a few seconds")
}

// dummyHash is a hash of a random password with the parameters in use,
// made once.
func (s *Server) dummyHash() string {
	s.dummyOnce.Do(func() {
		h, err := credential.Dummy(s.PasswordParams)
		if err != nil {
			s.Log.Error("dummy password hash failed", "err", err)
		}
		s.dummy = h
	})
	return s.dummy
}

// createSession stores a new session with a fresh token and id. With
// revokeOld, a session token in the request's Authorization header is
// revoked in the same transaction (03 §4.9).
func (s *Server) createSession(r *http.Request, sess *pg.Session, revokeOld bool) (string, error) {
	tok, sum, err := newSessionToken()
	if err != nil {
		return "", err
	}
	id, err := newSessionID()
	if err != nil {
		return "", err
	}
	sess.ID, sess.TokenSHA256 = id, sum
	err = s.DB.Tx(r.Context(), func(tx pgx.Tx) error {
		if old, ok := bearer(r); ok && revokeOld && strings.HasPrefix(old, SessionTokenPrefix) {
			oldSum := sha256.Sum256([]byte(old))
			if oldID, err := pg.RevokeSessionHash(r.Context(), tx, oldSum[:], sess.CreatedAt); err != nil {
				return err
			} else if oldID != "" {
				s.forgetSession(oldID)
			}
		}
		return pg.CreateSession(r.Context(), tx, *sess)
	})
	if err != nil {
		return "", err
	}
	return tok, nil
}

type loginReadReq struct {
	Label *string `json:"label" claudam:"optional"`
}

// loginRead is POST /api/v1/session/read: the admin token gives a read
// session (the dev environment, 11 §8.1). Only the admin token reaches it
// (the allow-list), so only on a local Host name.
func (s *Server) loginRead(w http.ResponseWriter, r *http.Request) error {
	ri := info(r)
	ri.summary = map[string]any{"result": "invalid"}
	var req loginReadReq
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	label := ""
	if req.Label != nil {
		label = *req.Label
	}
	if !validLabel(label) {
		return invalid("label", "label must be at most 40 characters without control characters")
	}
	ri.summary = map[string]any{"result": "error", "label": label}
	now := s.Now()
	sess := pg.Session{AdminTokenFP: adminTokenFP(s.Keys.Token), Scope: sessionScopeRead, Auth: pg.SessionAuthToken, Label: label,
		Actor: sessionActorAdmin, CreatedAt: now, LastUsedAt: now, ExpiresAt: now.Add(s.ReadSessionMax), UserAgent: reqmeta.UserAgent(r)}
	tok, err := s.createSession(r, &sess, false)
	if err != nil {
		return err
	}
	ri.summary = map[string]any{"result": "ok", "label": label}
	Target(r, "Session", sess.ID)
	return OK(w, map[string]any{"sessionToken": tok, "session": s.sessionView(&sess)})
}

type reauthReq struct {
	Code string `json:"code"`
}

// reauth is POST /api/v1/session/reauth (03 §4.9 step 4, 11 §3.7): a right
// one-time code opens the routes that want reauthentication for 5
// minutes. A wrong one counts like a failed login and keeps the session.
func (s *Server) reauth(w http.ResponseWriter, r *http.Request) error {
	ri := info(r)
	ri.summary = map[string]any{"result": "invalid"}
	p := ri.principal
	if p == nil || p.session == nil || p.session.Auth != pg.SessionAuthPassword {
		return sessionRefused("SessionOnly", "only a session from the password login can reauthenticate")
	}
	Target(r, "Session", p.session.ID)
	body, err := readLoginBody(r)
	if err != nil {
		return err
	}
	if !s.otpRequired(r.Context()) {
		ri.summary = map[string]any{"result": "otpOff"}
		return Errorf(http.StatusConflict, resources.CodeConflict, "the login does not use one-time codes now: nothing to reauthenticate")
	}
	var req reauthReq
	if err := resources.DecodeStrict(body, &req); err != nil {
		return err
	}
	if err := s.rateLimited(w, ri.limitKey); err != nil {
		ri.summary = map[string]any{"result": "limited"}
		return err
	}
	ri.summary = map[string]any{"result": "error"}
	ok, err := s.checkCode(r.Context(), req.Code)
	if err != nil {
		return err
	}
	if !ok {
		s.limitFailed(r.Context(), ri.limitKey)
		ri.summary = map[string]any{"result": "wrongCode"}
		return Errorf(http.StatusUnauthorized, resources.CodeUnauthorized, "wrong one-time code")
	}
	s.limits.succeed(ri.limitKey)
	now := s.Now()
	var live bool
	if err := s.DB.Tx(r.Context(), func(tx pgx.Tx) error {
		live, err = pg.SetSessionReauth(r.Context(), tx, p.session.ID, now)
		return err
	}); err != nil {
		return err
	}
	if !live {
		return Errorf(http.StatusUnauthorized, resources.CodeUnauthorized, "the session has ended")
	}
	s.markReauth(p.session.ID)
	sess := *p.session
	sess.ReauthAt = &now
	ri.summary = map[string]any{"result": "ok"}
	return OK(w, map[string]any{"session": s.sessionView(&sess)})
}

// checkCode compares a one-time code with the secret in use and takes its
// time step on a match. One set of codes is computed whatever is wrong.
func (s *Server) checkCode(ctx context.Context, code string) (bool, error) {
	c, err := s.DB.GetAdminCredential(ctx)
	if err != nil && !errors.Is(err, pg.ErrNotFound) {
		return false, err
	}
	secret := make([]byte, credential.SecretLen)
	set := err == nil && c.Set()
	if set {
		if secret, err = secrets.OpenField(s.Keys.Master, adminCredTable, adminCredRow, adminCredColumn, c.TOTPCT, c.TOTPNonce, *c.KeyID); err != nil {
			return false, err
		}
	}
	step, ok := credential.Match(secret, code, s.Now(), c.TOTPLastStep)
	if !set || !ok {
		return false, nil
	}
	var taken bool
	err = s.DB.Tx(ctx, func(tx pgx.Tx) error {
		taken, err = pg.UseTOTPStep(ctx, tx, step)
		return err
	})
	return taken, err
}

func (s *Server) whoami(w http.ResponseWriter, r *http.Request) error {
	p := info(r).principal
	out := map[string]any{"via": p.via, "session": nil}
	if p.session != nil {
		out["session"] = s.sessionView(p.session)
	}
	return OK(w, out)
}

// logout revokes the current session; via the admin token it does
// nothing. The revocation does not stop when the client hangs up part
// way: a session meant to end would otherwise stay live.
func (s *Server) logout(w http.ResponseWriter, r *http.Request) error {
	p := info(r).principal
	if p.session != nil {
		Target(r, "Session", p.session.ID)
		if _, err := s.DB.RevokeSession(context.WithoutCancel(r.Context()), p.session.ID, s.Now()); err != nil {
			return err
		}
		s.forgetSession(p.session.ID)
		w.Header().Set("Clear-Site-Data", `"cache", "storage"`)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func validLabel(l string) bool {
	if !utf8.ValidString(l) || utf8.RuneCountInString(l) > maxSessionLabel {
		return false
	}
	for _, c := range l {
		if unicode.IsControl(c) {
			return false
		}
	}
	return true
}

// newSessionToken returns a session token and its SHA-256.
func newSessionToken() (string, []byte, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", nil, err
	}
	tok := SessionTokenPrefix + base64.RawURLEncoding.EncodeToString(b)
	sum := sha256.Sum256([]byte(tok))
	return tok, sum[:], nil
}

// newSessionID returns a short random public id; it is not a credential.
func newSessionID() (string, error) {
	b := make([]byte, 10)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b)), nil
}
