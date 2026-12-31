// Package api is claudam-control's API for the operator (03 §4): bearer
// token, Host header check, no CORS, read-only mode, audit of every
// mutating request with secrets removed.
package api

import (
	"bytes"
	"claudam/internal/control/commerce"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"claudam/internal/control/accesspoint"
	"claudam/internal/control/backup"
	"claudam/internal/control/credential"
	"claudam/internal/control/enroll"
	"claudam/internal/control/fwconfirm"
	"claudam/internal/control/keys"
	"claudam/internal/control/mailer"
	"claudam/internal/control/portalcfg"
	"claudam/internal/control/proxies"
	"claudam/internal/control/reqmeta"
	"claudam/internal/control/scheduler"
	"claudam/internal/control/status"
	"claudam/internal/control/stripepay"
	ccsync "claudam/internal/control/sync"
	"claudam/internal/control/tenants"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// MaxBody bounds request bodies (proxy CSV imports are the largest).
const MaxBody = 8 << 20

// Server is the public API.
type Server struct {
	Commerce *commerce.Service
	// Stripe keeps the keys of the payment provider (14 §5.1).
	Stripe *stripepay.Settings
	DB     *pg.DB
	Keys   *keys.Dir
	Sync   *ccsync.Syncer
	Enroll *enroll.Enroller
	// Firewall runs firewall transactions (03 §3.3).
	Firewall *fwconfirm.Confirmer
	// Sched, Tenants and Status run the tenant lifecycle (M5).
	Sched   *scheduler.Scheduler
	Tenants *tenants.Service
	Status  *status.Deriver
	// AccessPoints changes access points (M8-06); nil builds one from DB
	// and Keys.
	AccessPoints *accesspoint.Service
	// DeleteGrace is the default delete grace period (03 §4.6).
	DeleteGrace time.Duration
	// Backups makes backups on demand (03 §4.7).
	Backups *backup.Backups
	// PortalSettings are the user portal's (03 §4.13).
	PortalSettings *portalcfg.Settings
	// Resolve looks up proxy domain names (tests override it).
	Resolve proxies.Resolver
	// Jobs is the context of background work started by a request
	// (enrollment, reinstall); it outlives the request.
	Jobs    context.Context
	Log     *slog.Logger
	Version string
	// LocalHosts and PublicHosts are the two classes of Host names (03
	// §4.1): CLAUDAM_LOCAL_HOSTS take the admin token and sessions,
	// CLAUDAM_PUBLIC_HOSTS sessions only.
	LocalHosts, PublicHosts []string
	// Portal answers everything on PortalHost, the host name of
	// CLAUDAM_USER_ORIGIN (12 §2.2); nil: the user portal is off.
	Portal     http.Handler
	PortalHost string
	// PortalForget tells the portal that a user was disabled or deleted.
	PortalForget func(userID string)
	// Now is the wall clock (tests override it).
	Now func() time.Time
	// Fetch reads a public URL (the Ubuntu SHA256SUMS; tests override it).
	Fetch func(ctx context.Context, url string) ([]byte, error)
	// SessionIdle and SessionMax limit the operate sessions of the
	// password login (CLAUDAM_SESSION_IDLE, CLAUDAM_SESSION_MAX);
	// ReadSessionIdle and ReadSessionMax the read sessions of the admin
	// token (CLAUDAM_READ_SESSION_*; 11 §3.2).
	SessionIdle, SessionMax         time.Duration
	ReadSessionIdle, ReadSessionMax time.Duration
	// PasswordParams hash new passwords (credential.Default; tests use
	// cheaper ones).
	PasswordParams credential.Params
	// Mono is the monotonic clock (tests override it).
	Mono func() time.Duration

	mux *http.ServeMux
	// patterns lists the registered routes, for the OpenAPI check.
	patterns []string
	sess     *sessionState
	limits   *limiter
	// openTiers are the allow-list tiers open to sessions.
	openTiers map[Tier]bool
	// dummy is a hash compared when no password is set (03 §4.9).
	dummyOnce sync.Once
	dummy     string
	// hashHook runs before every password comparison (tests count them).
	hashHook func()
	// metricsAgentHook replaces the connection to an agent for the work VM
	// metrics (tests).
	metricsAgentHook func(ctx context.Context, host string) (workMetricsAgent, error)
	// hashing bounds the password computations at a time (03 §4.9).
	hashing *credential.Gate
}

// New builds the server and registers every route.
func New(s *Server) *Server {
	if s.Log == nil {
		s.Log = slog.Default()
	}
	if s.Now == nil {
		s.Now = time.Now
	}
	if s.Jobs == nil {
		s.Jobs = context.Background()
	}
	if len(s.LocalHosts) == 0 {
		s.LocalHosts = DefaultLocalHosts
	}
	if s.SessionIdle <= 0 {
		s.SessionIdle = DefaultSessionIdle
	}
	if s.SessionMax <= 0 {
		s.SessionMax = DefaultSessionMax
	}
	if s.ReadSessionIdle <= 0 {
		s.ReadSessionIdle = DefaultReadSessionIdle
	}
	if s.ReadSessionMax <= 0 {
		s.ReadSessionMax = DefaultReadSessionMax
	}
	if s.PasswordParams == (credential.Params{}) {
		s.PasswordParams = credential.Default
	}
	if s.Mono == nil {
		start := time.Now()
		s.Mono = func() time.Duration { return time.Since(start) }
	}
	if s.PortalSettings == nil && s.Keys != nil {
		s.PortalSettings = &portalcfg.Settings{DB: s.DB, Vault: s.Keys.Master, Sender: &mailer.Sender{}}
	}
	s.sess = &sessionState{seen: map[string]monoDeadlines{}}
	s.limits = newLimiter()
	s.hashing = credential.NewGate()
	s.openTiers = map[Tier]bool{}
	for t, open := range sessionOpenTiers {
		s.openTiers[t] = open
	}
	s.mux = http.NewServeMux()
	s.routesSession()
	s.routesAdminCredential()
	s.routesSystem()
	s.routesTakeover()
	s.routesPortalAdmin()
	s.routesPortalUsers()
	if s.Stripe == nil && s.Keys != nil {
		s.Stripe = &stripepay.Settings{DB: s.DB, Vault: s.Keys.Master, Now: s.Now}
	}
	if s.Commerce == nil {
		s.Commerce = &commerce.Service{DB: s.DB, Sched: s.Sched, Tenants: s.Tenants, Now: s.Now}
		if s.Stripe != nil {
			s.Commerce.Providers = s.Stripe
		}
	}
	s.Commerce.ReadOnly = s.ReadOnly
	if s.Commerce.Log == nil {
		s.Commerce.Log = s.Log
	}
	s.routesCommerce()
	for _, r := range extraRoutes {
		r(s)
	}
	return s
}

// extraRoutes lets later milestones add route groups from their own files.
var extraRoutes []func(*Server)

// Handler returns the root handler. Every answer, unknown routes
// included, is kept out of caches and not sniffed (03 §4.9). The Host
// header decides first which API a request can reach at all: the user
// portal's name and the web admin's have separate route tables and
// separate credentials (12 §2.2).
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		switch s.classify(r.Host) {
		case hostNone:
			writeJSON(w, http.StatusForbidden, map[string]any{"error": resources.Errf(resources.CodeForbidden, "Host header not allowed")})
		case hostUser:
			s.Portal.ServeHTTP(w, r)
		default:
			s.mux.ServeHTTP(w, r)
		}
	})
}

// ReadOnly reports whether the control plane is read-only (03 §4.1), for
// the user portal.
func (s *Server) ReadOnly(ctx context.Context) (bool, error) {
	err := s.checkWritable(ctx)
	var he *HTTPError
	if errors.As(err, &he) && he.Err.Code == resources.CodeReadOnly {
		return true, nil
	}
	return false, err
}

// ---------- request context ----------

type reqInfo struct {
	body       []byte
	bodyRead   bool
	targetKind string
	targetName string
	summary    any // audit summary override (already redacted)
	errCode    string
	principal  *principal
	actor      string // audit_log.actor
	// source is audit_log.source and limitKey what the rate limits count
	// (03 §4.9 "来源地址").
	source   string
	limitKey string
}

type ctxKey struct{}

func info(r *http.Request) *reqInfo {
	ri, _ := r.Context().Value(ctxKey{}).(*reqInfo)
	if ri == nil {
		ri = &reqInfo{}
	}
	return ri
}

// Target records the audited object.
func Target(r *http.Request, kind, name string) {
	ri := info(r)
	ri.targetKind, ri.targetName = kind, name
}

// AuditSummary replaces the audited request summary (e.g. for CSV bodies).
func AuditSummary(r *http.Request, v any) { info(r).summary = v }

// Body returns the request body read by the middleware.
func Body(r *http.Request) []byte { return info(r).body }

// ---------- errors ----------

// HTTPError carries an explicit status.
type HTTPError struct {
	Status int
	Err    *resources.Error
}

func (e *HTTPError) Error() string { return e.Err.Error() }

// Errorf builds an HTTPError.
func Errorf(status int, code, format string, args ...any) *HTTPError {
	return &HTTPError{Status: status, Err: resources.Errf(code, format, args...)}
}

// WithDetail adds one detail entry and returns e.
func (e *HTTPError) WithDetail(k string, v any) *HTTPError {
	e.Err = e.Err.WithDetail(k, v)
	return e
}

func statusFor(code string) int {
	switch code {
	case resources.CodeSchemaUnknownField, resources.CodeSchemaMissingField, resources.CodeSchemaInvalidValue,
		resources.CodeConfirmationRequired:
		return http.StatusBadRequest
	case resources.CodeUnauthorized:
		return http.StatusUnauthorized
	case resources.CodeForbidden:
		return http.StatusForbidden
	case resources.CodeNotFound:
		return http.StatusNotFound
	case resources.CodeHostWriteBlocked, resources.CodeIdempotencyKeyReused, resources.CodeConflict, resources.CodeUniquenessConflict,
		resources.CodeTemplateInUse:
		return http.StatusConflict
	case resources.CodeImmutableFieldChanged, resources.CodeInvariantViolation, resources.CodeActionNotAllowed:
		return http.StatusUnprocessableEntity
	case resources.CodeReadOnly:
		return http.StatusServiceUnavailable
	case resources.CodeRateLimited:
		return http.StatusTooManyRequests
	case resources.CodePreconditionFailed:
		return http.StatusPreconditionFailed
	}
	return http.StatusInternalServerError
}

func (s *Server) writeErr(w http.ResponseWriter, r *http.Request, err error) {
	ri := info(r)
	var he *HTTPError
	var re *resources.Error
	switch {
	case errors.As(err, &he):
		ri.errCode = he.Err.Code
		writeJSON(w, he.Status, map[string]any{"error": he.Err})
	case errors.Is(err, pg.ErrNotFound):
		ri.errCode = resources.CodeNotFound
		writeJSON(w, http.StatusNotFound, map[string]any{"error": resources.Errf(resources.CodeNotFound, "not found")})
	case errors.As(err, &re):
		ri.errCode = re.Code
		writeJSON(w, statusFor(re.Code), map[string]any{"error": re})
	default:
		ri.errCode = resources.CodeInternal
		s.Log.Error("request failed", "method", r.Method, "path", r.URL.Path, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": resources.Errf(resources.CodeInternal, "internal error")})
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// OK writes a 200 JSON answer.
func OK(w http.ResponseWriter, v any) error { writeJSON(w, http.StatusOK, v); return nil }

// Created writes a 201 JSON answer.
func Created(w http.ResponseWriter, v any) error { writeJSON(w, http.StatusCreated, v); return nil }

// Accepted writes a 202 JSON answer.
func Accepted(w http.ResponseWriter, v any) error { writeJSON(w, http.StatusAccepted, v); return nil }

type recorder struct {
	http.ResponseWriter
	status int
}

func (r *recorder) WriteHeader(s int) {
	if r.status == 0 {
		r.status = s
	}
	r.ResponseWriter.WriteHeader(s)
}

func (r *recorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(b)
}

// ---------- middleware ----------

// Route options.
type routeOpt int

const (
	readOnlyOK     routeOpt = iota // mutating route that still works while read-only (takeover)
	public                         // no authentication (login)
	ownBody                        // the handler reads the body itself (login: 4 KiB)
	publicHostOnly                 // only on a public Host name (login, 03 §4.9)
)

// handle registers a route. The checks run in the order of 03 §4.9: Host
// header, authentication, the session allow-list, reauthentication,
// read-only, then the body is read and the handler runs. Mutating methods
// are audited, and so is the admin token shown on a public Host name.
func (s *Server) handle(pattern string, fn func(w http.ResponseWriter, r *http.Request) error, opts ...routeOpt) {
	method, _, _ := strings.Cut(pattern, " ")
	s.patterns = append(s.patterns, pattern)
	mutating := method != http.MethodGet && method != http.MethodHead
	var allowRO, isPublic, own, publicOnly bool
	for _, o := range opts {
		switch o {
		case readOnlyOK:
			allowRO = true
		case public:
			isPublic = true
		case ownBody:
			own = true
		case publicHostOnly:
			publicOnly = true
		}
	}
	row, listed := allowList[pattern]
	s.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		ri := &reqInfo{}
		r = r.WithContext(context.WithValue(r.Context(), ctxKey{}, ri))
		rec := &recorder{ResponseWriter: w}
		class := s.classify(r.Host)
		if class == hostNone {
			ri.errCode = resources.CodeForbidden
			writeJSON(rec, http.StatusForbidden, map[string]any{"error": resources.Errf(resources.CodeForbidden, "Host header not allowed")})
			return
		}
		ri.source = source(r, class)
		ri.limitKey = reqmeta.LimitKey(ri.source)
		if publicOnly && class != hostPublic {
			s.writeErr(rec, r, sessionRefused("PublicHostOnly", "log in on the web admin's address; on a local name use POST /api/v1/session/read with the admin token"))
			return
		}
		if !isPublic {
			p, err := s.authenticate(r.Context(), r, class)
			if errors.Is(err, errAdminTokenOnPublicHost) {
				ri.errCode = resources.CodeUnauthorized
				writeJSON(rec, http.StatusUnauthorized, map[string]any{"error": resources.Errf(resources.CodeUnauthorized,
					"the admin token is not taken on this host name; use it through the SSH port forward on 127.0.0.1:7080")})
				ri.summary = map[string]any{"result": "adminTokenOnPublicHost"}
				s.audit(r, ri, rec)
				return
			}
			if err != nil {
				s.writeErr(rec, r, err)
				return
			}
			if p == nil {
				ri.errCode = resources.CodeUnauthorized
				writeJSON(rec, http.StatusUnauthorized, map[string]any{"error": resources.Errf(resources.CodeUnauthorized, "missing, wrong or expired token")})
				return
			}
			ri.principal, ri.actor = p, p.actor()
		}
		if mutating {
			defer s.audit(r, ri, rec)
		}
		readBody := func() ([]byte, error) {
			if ri.bodyRead || own || r.Body == nil {
				return ri.body, nil
			}
			ri.bodyRead = true
			b, err := io.ReadAll(io.LimitReader(r.Body, MaxBody+1))
			if err != nil || len(b) > MaxBody {
				return nil, Errorf(http.StatusBadRequest, resources.CodeSchemaInvalidValue, "request body too large or unreadable")
			}
			ri.body = b
			return b, nil
		}
		if p := ri.principal; p != nil && p.session != nil {
			tier, err := s.allowSession(p.session, row, listed, readBody)
			if err == nil && row.wantsReauth(tier) && !s.reauthFresh(p.session) && s.otpRequired(r.Context()) {
				err = sessionRefused("ReauthRequired", "enter a one-time code again: POST /api/v1/session/reauth")
			}
			if err != nil {
				s.writeErr(rec, r, err)
				return
			}
		}
		if mutating && !allowRO {
			if err := s.checkWritable(r.Context()); err != nil {
				s.writeErr(rec, r, err)
				return
			}
		}
		if _, err := readBody(); err != nil {
			s.writeErr(rec, r, err)
			return
		}
		if err := fn(rec, r); err != nil {
			s.writeErr(rec, r, err)
		}
	})
}

// checkWritable refuses writes while the epoch does not match (03 §4.1).
func (s *Server) checkWritable(ctx context.Context) error {
	in, err := s.DB.GetInstance(ctx)
	if err != nil {
		return err
	}
	if in.ReadOnlyReason != nil {
		e := Errorf(http.StatusServiceUnavailable, resources.CodeReadOnly, "the control plane is read-only")
		e.Err = e.Err.WithDetail("reason", *in.ReadOnlyReason).WithDetail("remedy", "POST /api/v1/system/takeover")
		return e
	}
	if in.Epoch != s.Keys.Inst().Epoch || in.ControllerID != s.Keys.Inst().ControllerID {
		e := Errorf(http.StatusServiceUnavailable, resources.CodeReadOnly, "epoch in the key directory does not match the database")
		e.Err = e.Err.WithDetail("keysEpoch", s.Keys.Inst().Epoch).WithDetail("databaseEpoch", in.Epoch).
			WithDetail("keysEpochLabel", keys.EpochLabel(s.Keys.Inst().Epoch)).WithDetail("databaseEpochLabel", keys.EpochLabel(in.Epoch)).
			WithDetail("remedy", "POST /api/v1/system/takeover")
		return e
	}
	return nil
}

// CheckHostWritable refuses writes to a host stopped after a
// reconciliation conflict.
func (s *Server) CheckHostWritable(ctx context.Context, host string) error {
	a, err := s.DB.GetAgent(ctx, host)
	if errors.Is(err, pg.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if a.WriteBlockedReason != nil {
		e := Errorf(http.StatusConflict, resources.CodeHostWriteBlocked, "writes to host %s are stopped", host)
		e.Err = e.Err.WithDetail("reason", *a.WriteBlockedReason).WithDetail("remedy", "POST /api/v1/system/takeover")
		return e
	}
	return nil
}

// ---------- audit ----------

// redactKeys are removed from audited bodies (03 §4.1). Matching is by
// substring, case-insensitive.
var redactKeys = []string{"password", "secret", "privatekey", "token", "apikey"}

// redactExactKeys are removed by whole name, case-insensitive: an install
// item's script (03 §4.10), wherever a body is audited without a handler's
// own summary. A substring match would also catch "description".
var redactExactKeys = []string{"script"}

func redact(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			lk := strings.ToLower(k)
			hit := slices.Contains(redactExactKeys, lk)
			for _, rk := range redactKeys {
				if strings.Contains(lk, rk) {
					hit = true
					break
				}
			}
			if hit {
				out[k] = "[redacted]"
			} else {
				out[k] = redact(x)
			}
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = redact(x)
		}
		return out
	}
	return v
}

// Redacted returns the audit form of a JSON body (nil if not JSON).
func Redacted(body []byte) json.RawMessage {
	if len(bytes.TrimSpace(body)) == 0 {
		return nil
	}
	var v any
	if json.Unmarshal(body, &v) != nil {
		return json.RawMessage(`{"nonJSONBodyBytes":` + fmt.Sprint(len(body)) + `}`)
	}
	b, _ := json.Marshal(redact(v))
	if len(b) > 16<<10 {
		return json.RawMessage(`{"truncatedBytes":` + fmt.Sprint(len(b)) + `}`)
	}
	return b
}

func (s *Server) audit(r *http.Request, ri *reqInfo, rec *recorder) {
	var summary json.RawMessage
	if ri.summary != nil {
		summary, _ = json.Marshal(ri.summary)
	} else {
		summary = Redacted(ri.body)
	}
	digest := ""
	if summary != nil {
		d := sha256.Sum256(summary)
		digest = "sha256:" + hex.EncodeToString(d[:])
	}
	a := pg.Audit{Method: r.Method, Path: r.URL.Path, TargetKind: ri.targetKind, TargetName: ri.targetName,
		RequestDigest: digest, RequestSummary: summary, ResultStatus: rec.status, Actor: ri.actor, Source: ri.source}
	if ri.errCode != "" {
		code := ri.errCode
		a.ErrorCode = &code
	}
	s.addAudit(a)
}

// addAudit writes an audit row on a deadline of its own, so a client that
// hangs up does not keep the row out; a failure is logged (05 §2.5).
func (s *Server) addAudit(a pg.Audit) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := s.DB.AddAudit(ctx, a); err != nil {
		s.Log.Error("audit write failed", "path", a.Path, "err", err)
	}
}

// DecodeJSON strictly decodes the request body into v.
func DecodeJSON(r *http.Request, v any) error {
	b := Body(r)
	if len(bytes.TrimSpace(b)) == 0 {
		b = []byte("{}")
	}
	return resources.DecodeStrict(b, v)
}

// RequireConfirm checks a destructive request's confirm value.
func RequireConfirm(got, want string) error {
	if got != want {
		return Errorf(http.StatusBadRequest, resources.CodeConfirmationRequired, "confirm must be %q", want)
	}
	return nil
}
