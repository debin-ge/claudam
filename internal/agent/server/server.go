// Package server is the agent's HTTPS API on 9443 (03 §1–§2): routing,
// controller header checks (invariant 13), the Claudam-Store response header,
// the error model and size limits. Business logic lives behind Backend.
package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"claudam/internal/agent/invariants"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
)

// Size limits (03 §1.1).
const (
	MaxResourceBytes = 256 << 10
	MaxSecretBytes   = 4 << 10
	MaxArtifactBytes = 64 << 20
	maxSmallBody     = 64 << 10
)

// Backend is implemented by the agent runtime.
type Backend interface {
	Controller() invariants.Controller
	StoreHeader(ctx context.Context) string
	// Unavailable returns a non-zero Retry-After while starting or switching.
	Unavailable() time.Duration

	Info(ctx context.Context) (any, error)
	Facts(ctx context.Context) (any, error)
	Inventory(ctx context.Context) (any, error)
	// WorkMetrics is the work VM history of one tenant (03 §2.1, read-only).
	WorkMetrics(ctx context.Context, name, rng string) (any, error)

	PutResource(ctx context.Context, kind, name, digest string, body []byte) (any, error)
	GetResource(ctx context.Context, kind, name string) (any, error)
	ListResources(ctx context.Context, kind string) (any, error)
	DeleteResource(ctx context.Context, kind, name string) error
	Manifest(ctx context.Context) (any, error)
	StatusChanges(ctx context.Context, store string, since int64, wait time.Duration) (any, error)
	Events(ctx context.Context, after int64, limit int) (any, error)

	PutSecret(ctx context.Context, name string, version int64, body []byte) (bool, error)
	ListSecrets(ctx context.Context) (any, error)
	DeleteSecret(ctx context.Context, name string, version int64) error

	SubmitAction(ctx context.Context, body []byte) (rec any, final bool, err error) // final: answer 200 (repeat or Rejected)
	GetAction(ctx context.Context, id string) (any, error)
	ListActions(ctx context.Context, state, target string) (any, error)

	FirewallTransaction(ctx context.Context) (any, error)

	PutArtifact(ctx context.Context, sha256 string, r io.Reader) (existed bool, err error)
	ListArtifacts(ctx context.Context) (any, error)
	PutRelease(ctx context.Context, body []byte) (any, error)
	GetRelease(ctx context.Context) (any, error)
	ConfirmRelease(ctx context.Context, body []byte) (any, error)

	PKICSR(ctx context.Context) (string, error)
	PKICertificate(ctx context.Context, certPEM string) error
	PKIControllerPins(ctx context.Context, pins []string, currentPin string) error
	Takeover(ctx context.Context, controllerID string, epoch int64, reason string) (any, error)

	// ControllerRejected is told about every write refused by invariant 13
	// (02 §8); code is StaleController or UnknownController.
	ControllerRejected(ctx context.Context, code, controllerID string, epoch int64, endpoint string)
}

// Server is the HTTP handler.
type Server struct {
	B   Backend
	Log *slog.Logger
	mux *http.ServeMux
}

// New builds the handler.
func New(b Backend, log *slog.Logger) *Server {
	if log == nil {
		log = slog.Default()
	}
	s := &Server{B: b, Log: log, mux: http.NewServeMux()}
	s.routes()
	return s
}

type ctxKey int

const keyPin ctxKey = 1

// ClientPin is set by the TLS layer: the SPKI pin of the client certificate
// on this connection. Used by controller-pins to require the current pin.
func ClientPin(ctx context.Context) string {
	s, _ := ctx.Value(keyPin).(string)
	return s
}

// WithClientPin stores the connection's client pin in the context.
func WithClientPin(ctx context.Context, pin string) context.Context {
	return context.WithValue(ctx, keyPin, pin)
}

// ErrNotFound is returned by backends for missing objects.
var ErrNotFound = errors.New("not found")

// HTTPError lets a backend choose the HTTP status explicitly.
type HTTPError struct {
	Status int
	Err    *resources.Error
}

func (e *HTTPError) Error() string { return e.Err.Error() }

func statusFor(code string) int {
	switch code {
	case resources.CodeSchemaUnknownField, resources.CodeSchemaMissingField, resources.CodeSchemaInvalidValue:
		return http.StatusBadRequest
	case resources.CodeStaleController, resources.CodeUnknownController, resources.CodeWrongHost:
		return http.StatusForbidden
	case resources.CodeStaleGeneration, resources.CodeGenerationConflict, resources.CodeTombstoned, resources.CodeUniquenessConflict,
		resources.CodeSecretVersionConflict, resources.CodeSecretInUse, resources.CodeActionInProgress, resources.CodeTemplateInUse,
		resources.CodeStoreChanged:
		return http.StatusConflict
	case resources.CodeImmutableFieldChanged, resources.CodeInvariantViolation, resources.CodeActionNotAllowed, resources.CodeReleaseRejected:
		return http.StatusUnprocessableEntity
	}
	return http.StatusInternalServerError
}

func (s *Server) writeErr(w http.ResponseWriter, r *http.Request, err error) {
	var he *HTTPError
	if errors.As(err, &he) {
		writeJSON(w, he.Status, map[string]any{"error": he.Err})
		return
	}
	if errors.Is(err, ErrNotFound) || errors.Is(err, sqlite.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": resources.Errf(resources.CodeNotFound, "not found")})
		return
	}
	if e, ok := resources.AsError(err); ok {
		writeJSON(w, statusFor(e.Code), map[string]any{"error": e})
		return
	}
	s.Log.Error("request failed", "path", r.URL.Path, "request", resources.GetHeader(r.Header, resources.HeaderRequestID), "err", err)
	writeJSON(w, http.StatusInternalServerError, map[string]any{"error": resources.Errf(resources.CodeInternal, "internal error")})
}

// writeJSON does not HTML-escape: the resource view embeds spec bytes,
// which must reach the control plane unchanged (02 §1.2; takeover imports
// them with their digest).
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

// ParseControllerHeader parses "Claudam-Controller: <id>;epoch=<n>".
func ParseControllerHeader(h string) (string, int64, error) {
	id, rest, ok := strings.Cut(h, ";")
	if !ok || id == "" {
		return "", 0, errors.New("malformed Claudam-Controller header")
	}
	ep, ok := strings.CutPrefix(strings.TrimSpace(rest), "epoch=")
	if !ok {
		return "", 0, errors.New("malformed Claudam-Controller header")
	}
	n, err := strconv.ParseInt(ep, 10, 64)
	if err != nil || n < 0 {
		return "", 0, errors.New("malformed Claudam-Controller epoch")
	}
	return strings.TrimSpace(id), n, nil
}

// stable marks stable-channel endpoints, served even while unavailable.
func (s *Server) handle(pattern string, write, stable bool, h func(w http.ResponseWriter, r *http.Request) error) {
	s.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		// Headers are read under either name and answered under both
		// (08 rule 3.5).
		rid := resources.GetHeader(r.Header, resources.HeaderRequestID)
		if rid == "" {
			b := make([]byte, 8)
			_, _ = rand.Read(b)
			rid = hex.EncodeToString(b)
		}
		r.Header.Set(resources.HeaderRequestID, rid)
		resources.SetHeader(w.Header(), resources.HeaderRequestID, rid)
		id, epoch, err := ParseControllerHeader(resources.GetHeader(r.Header, resources.HeaderController))
		if err != nil {
			rej := resources.Errf(resources.CodeUnknownController, "%v", err)
			if write {
				s.B.ControllerRejected(context.WithoutCancel(r.Context()), rej.Code, "", 0, pattern)
			}
			s.writeErr(w, r, rej)
			return
		}
		// Takeover introduces a higher epoch itself; it checks the id only.
		if err := invariants.Inv13Controller(s.B.Controller(), id, epoch, write && pattern != "POST /v1/controller/takeover"); err != nil {
			if e, ok := resources.AsError(err); ok && write {
				s.B.ControllerRejected(context.WithoutCancel(r.Context()), e.Code, id, epoch, pattern)
			}
			s.writeErr(w, r, err)
			return
		}
		if d := s.B.Unavailable(); d > 0 && !stable {
			w.Header().Set("Retry-After", strconv.Itoa(int(d.Seconds()+0.5)))
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": resources.Errf(resources.CodeUnavailable, "agent is starting or switching versions")})
			return
		}
		resources.SetHeader(w.Header(), resources.HeaderStore, s.B.StoreHeader(r.Context()))
		if err := h(w, r); err != nil {
			s.writeErr(w, r, err)
		}
	})
}

func readBody(r *http.Request, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, &HTTPError{Status: http.StatusRequestEntityTooLarge, Err: resources.Errf(resources.CodeSchemaInvalidValue, "body larger than %d bytes", limit)}
	}
	return b, nil
}

func ok(w http.ResponseWriter, v any) error {
	writeJSON(w, http.StatusOK, v)
	return nil
}

func (s *Server) routes() {
	b := s.B
	s.handle("GET /v1/info", false, true, func(w http.ResponseWriter, r *http.Request) error {
		v, err := b.Info(r.Context())
		if err != nil {
			return err
		}
		return ok(w, v)
	})
	s.handle("GET /v1/facts", false, false, func(w http.ResponseWriter, r *http.Request) error {
		v, err := b.Facts(r.Context())
		if err != nil {
			return err
		}
		return ok(w, v)
	})
	s.handle("GET /v1/inventory", false, false, func(w http.ResponseWriter, r *http.Request) error {
		v, err := b.Inventory(r.Context())
		if err != nil {
			return err
		}
		return ok(w, v)
	})
	s.handle("GET /v1/metrics/tenants/{name}/work", false, false, func(w http.ResponseWriter, r *http.Request) error {
		v, err := b.WorkMetrics(r.Context(), r.PathValue("name"), r.URL.Query().Get("range"))
		if err != nil {
			return err
		}
		return ok(w, v)
	})
	s.handle("PUT /v1/resources/{kind}/{name}", true, false, func(w http.ResponseWriter, r *http.Request) error {
		body, err := readBody(r, MaxResourceBytes)
		if err != nil {
			return err
		}
		v, err := b.PutResource(r.Context(), r.PathValue("kind"), r.PathValue("name"), resources.GetHeader(r.Header, resources.HeaderSpecDigest), body)
		if err != nil {
			return err
		}
		return ok(w, v)
	})
	s.handle("GET /v1/resources/{kind}/{name}", false, false, func(w http.ResponseWriter, r *http.Request) error {
		v, err := b.GetResource(r.Context(), r.PathValue("kind"), r.PathValue("name"))
		if err != nil {
			return err
		}
		return ok(w, v)
	})
	s.handle("GET /v1/resources", false, false, func(w http.ResponseWriter, r *http.Request) error {
		v, err := b.ListResources(r.Context(), r.URL.Query().Get("kind"))
		if err != nil {
			return err
		}
		return ok(w, v)
	})
	s.handle("DELETE /v1/resources/{kind}/{name}", true, false, func(w http.ResponseWriter, r *http.Request) error {
		if err := b.DeleteResource(r.Context(), r.PathValue("kind"), r.PathValue("name")); err != nil {
			return err
		}
		return ok(w, map[string]any{"deleted": true})
	})
	s.handle("GET /v1/manifest", false, false, func(w http.ResponseWriter, r *http.Request) error {
		v, err := b.Manifest(r.Context())
		if err != nil {
			return err
		}
		return ok(w, v)
	})
	s.handle("GET /v1/status/changes", false, false, func(w http.ResponseWriter, r *http.Request) error {
		q := r.URL.Query()
		since, _ := strconv.ParseInt(q.Get("since"), 10, 64)
		wait, _ := strconv.Atoi(q.Get("wait"))
		if wait > 60 {
			wait = 60
		}
		if wait < 0 {
			wait = 0
		}
		v, err := b.StatusChanges(r.Context(), q.Get("store"), since, time.Duration(wait)*time.Second)
		if err != nil {
			return err
		}
		return ok(w, v)
	})
	s.handle("GET /v1/events", false, false, func(w http.ResponseWriter, r *http.Request) error {
		q := r.URL.Query()
		after, _ := strconv.ParseInt(q.Get("after"), 10, 64)
		limit, _ := strconv.Atoi(q.Get("limit"))
		if limit <= 0 || limit > 1000 {
			limit = 500
		}
		v, err := b.Events(r.Context(), after, limit)
		if err != nil {
			return err
		}
		return ok(w, v)
	})
	s.handle("PUT /v1/secrets/{name}/{version}", true, false, func(w http.ResponseWriter, r *http.Request) error {
		ver, err := strconv.ParseInt(r.PathValue("version"), 10, 64)
		if err != nil || ver < 1 {
			return resources.Errf(resources.CodeSchemaInvalidValue, "version must be a positive integer").WithDetail("field", "version")
		}
		body, err := readBody(r, MaxSecretBytes)
		if err != nil {
			return err
		}
		stored, err := b.PutSecret(r.Context(), r.PathValue("name"), ver, body)
		if err != nil {
			return err
		}
		return ok(w, map[string]any{"stored": stored})
	})
	s.handle("GET /v1/secrets", false, false, func(w http.ResponseWriter, r *http.Request) error {
		v, err := b.ListSecrets(r.Context())
		if err != nil {
			return err
		}
		return ok(w, v)
	})
	s.handle("DELETE /v1/secrets/{name}/{version}", true, false, func(w http.ResponseWriter, r *http.Request) error {
		ver, err := strconv.ParseInt(r.PathValue("version"), 10, 64)
		if err != nil {
			return resources.Errf(resources.CodeSchemaInvalidValue, "bad version")
		}
		if err := b.DeleteSecret(r.Context(), r.PathValue("name"), ver); err != nil {
			return err
		}
		return ok(w, map[string]any{"deleted": true})
	})
	s.handle("POST /v1/actions", true, false, func(w http.ResponseWriter, r *http.Request) error {
		body, err := readBody(r, maxSmallBody)
		if err != nil {
			return err
		}
		rec, existed, err := b.SubmitAction(r.Context(), body)
		if err != nil {
			return err
		}
		if existed {
			return ok(w, rec)
		}
		writeJSON(w, http.StatusAccepted, rec)
		return nil
	})
	s.handle("GET /v1/actions/{id}", false, false, func(w http.ResponseWriter, r *http.Request) error {
		v, err := b.GetAction(r.Context(), r.PathValue("id"))
		if err != nil {
			return err
		}
		return ok(w, v)
	})
	s.handle("GET /v1/actions", false, false, func(w http.ResponseWriter, r *http.Request) error {
		v, err := b.ListActions(r.Context(), r.URL.Query().Get("state"), r.URL.Query().Get("target"))
		if err != nil {
			return err
		}
		return ok(w, v)
	})
	s.handle("GET /v1/firewall/transaction", false, false, func(w http.ResponseWriter, r *http.Request) error {
		v, err := b.FirewallTransaction(r.Context())
		if err != nil {
			return err
		}
		return ok(w, v)
	})
	s.handle("PUT /v1/artifacts/{sha256}", true, true, func(w http.ResponseWriter, r *http.Request) error {
		existed, err := b.PutArtifact(r.Context(), r.PathValue("sha256"), io.LimitReader(r.Body, MaxArtifactBytes+1))
		if err != nil {
			return err
		}
		return ok(w, map[string]any{"stored": !existed})
	})
	s.handle("GET /v1/artifacts", false, true, func(w http.ResponseWriter, r *http.Request) error {
		v, err := b.ListArtifacts(r.Context())
		if err != nil {
			return err
		}
		return ok(w, v)
	})
	s.handle("PUT /v1/agent/release", true, true, func(w http.ResponseWriter, r *http.Request) error {
		body, err := readBody(r, maxSmallBody)
		if err != nil {
			return err
		}
		v, err := b.PutRelease(r.Context(), body)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusAccepted, v)
		return nil
	})
	s.handle("GET /v1/agent/release", false, true, func(w http.ResponseWriter, r *http.Request) error {
		v, err := b.GetRelease(r.Context())
		if err != nil {
			return err
		}
		return ok(w, v)
	})
	s.handle("POST /v1/agent/release/confirm", true, true, func(w http.ResponseWriter, r *http.Request) error {
		body, err := readBody(r, maxSmallBody)
		if err != nil {
			return err
		}
		v, err := b.ConfirmRelease(r.Context(), body)
		if err != nil {
			return err
		}
		return ok(w, v)
	})
	s.handle("POST /v1/pki/csr", true, true, func(w http.ResponseWriter, r *http.Request) error {
		csr, err := b.PKICSR(r.Context())
		if err != nil {
			return err
		}
		return ok(w, map[string]any{"csr": csr})
	})
	s.handle("PUT /v1/pki/certificate", true, true, func(w http.ResponseWriter, r *http.Request) error {
		var req struct {
			Certificate string `json:"certificate"`
		}
		body, err := readBody(r, maxSmallBody)
		if err != nil {
			return err
		}
		if err := resources.DecodeStrict(body, &req); err != nil {
			return err
		}
		if err := b.PKICertificate(r.Context(), req.Certificate); err != nil {
			return err
		}
		return ok(w, map[string]any{"installed": true})
	})
	s.handle("PUT /v1/pki/controller-pins", true, true, func(w http.ResponseWriter, r *http.Request) error {
		var req struct {
			Pins []string `json:"pins"`
		}
		body, err := readBody(r, maxSmallBody)
		if err != nil {
			return err
		}
		if err := resources.DecodeStrict(body, &req); err != nil {
			return err
		}
		if err := b.PKIControllerPins(r.Context(), req.Pins, ClientPin(r.Context())); err != nil {
			return err
		}
		return ok(w, map[string]any{"pins": req.Pins})
	})
	s.handle("POST /v1/controller/takeover", true, true, func(w http.ResponseWriter, r *http.Request) error {
		var req struct {
			ControllerID string `json:"controllerId"`
			Epoch        int64  `json:"epoch"`
			Reason       string `json:"reason"`
		}
		body, err := readBody(r, maxSmallBody)
		if err != nil {
			return err
		}
		if err := resources.DecodeStrict(body, &req); err != nil {
			return err
		}
		v, err := b.Takeover(r.Context(), req.ControllerID, req.Epoch, req.Reason)
		if err != nil {
			return err
		}
		return ok(w, v)
	})
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.TLS != nil && len(r.TLS.PeerCertificates) > 0 {
		r = r.WithContext(WithClientPin(r.Context(), pinOf(r.TLS.PeerCertificates[0].RawSubjectPublicKeyInfo)))
	}
	s.mux.ServeHTTP(w, r)
}

// NotFound returns a 404 error for a named object.
func NotFound(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrNotFound, fmt.Sprintf(format, args...))
}
