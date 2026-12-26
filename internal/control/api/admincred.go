package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"claudam/internal/control/credential"
	"claudam/internal/control/secrets"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// The name the authenticator secret is sealed under. The pending secret
// and the one in use share it, so confirming moves the bytes as they are
// (05 §2.5).
const (
	adminCredTable  = "admin_credential"
	adminCredRow    = "singleton"
	adminCredColumn = "totp_secret"
)

// The routes of the web admin's login credential (03 §4.9). Setting the
// password and the authenticator takes the admin token only (the
// allow-list), so only on a local Host name: through an SSH port forward.
// Since 2026-12-20 sessions read the state, turn the one-time code on or
// off (tier 3) and read the authenticator link (tier 2, reauthenticated).
// None of them puts the password, the secret or a code into the audit, a
// log, an event or an error.
func (s *Server) routesAdminCredential() {
	s.handle("GET /api/v1/system/admin-credential", s.getAdminCredential)
	s.handle("PUT /api/v1/system/admin-credential", s.putAdminCredential, readOnlyOK)
	s.handle("POST /api/v1/system/admin-credential/confirm", s.confirmAdminCredential, readOnlyOK)
	s.handle("PUT /api/v1/system/admin-credential/otp", s.putOTPRequired, readOnlyOK)
	s.handle("GET /api/v1/system/admin-credential/otpauth", s.getOTPAuth)
}

// otpRequired reports whether the login and the reauthentication want a
// one-time code (05 §2.5 otp_required). Before anything is set, and when
// the row cannot be read, it is on: a failure never drops the second
// factor.
func (s *Server) otpRequired(ctx context.Context) bool {
	c, err := s.DB.GetAdminCredential(ctx)
	if err != nil {
		if !errors.Is(err, pg.ErrNotFound) {
			s.Log.Error("admin credential read failed; one-time codes stay required", "err", err)
		}
		return true
	}
	return c.OTPRequired
}

func (s *Server) getAdminCredential(w http.ResponseWriter, r *http.Request) error {
	c, err := s.DB.GetAdminCredential(r.Context())
	if errors.Is(err, pg.ErrNotFound) {
		return OK(w, map[string]any{"set": false, "updatedAt": nil, "pending": false, "otpRequired": true})
	}
	if err != nil {
		return err
	}
	var updated *time.Time
	if c.UpdatedAt != nil {
		u := c.UpdatedAt.UTC()
		updated = &u
	}
	return OK(w, map[string]any{"set": c.Set(), "updatedAt": updated, "pending": c.Pending(), "otpRequired": c.OTPRequired})
}

type putAdminCredentialReq struct {
	Password string `json:"password"`
}

// putAdminCredential stores a new password and a new authenticator secret
// as pending and answers the otpauth link, once. The pair in use keeps
// working until the confirmation.
func (s *Server) putAdminCredential(w http.ResponseWriter, r *http.Request) error {
	ri := info(r)
	ri.summary = map[string]any{"result": "invalid"}
	Target(r, "AdminCredential", "admin")
	var req putAdminCredentialReq
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	if err := credential.CheckPassword(req.Password); err != nil {
		return invalid("password", "%s", err.Error())
	}
	ri.summary = map[string]any{"result": "error"}
	var hash string
	var err error
	if gateErr := s.hashing.Do(r.Context(), func() { hash, err = credential.Hash(req.Password, s.PasswordParams) }); errors.Is(gateErr, credential.ErrBusy) {
		ri.summary = map[string]any{"result": "busy"}
		return hashingBusy(w)
	} else if gateErr != nil {
		return gateErr
	}
	if err != nil {
		return err
	}
	secret, err := credential.NewSecret()
	if err != nil {
		return err
	}
	ct, nonce, kid, err := secrets.SealField(s.Keys.Master, adminCredTable, adminCredRow, adminCredColumn, secret)
	if err != nil {
		return err
	}
	if err := s.DB.SetPendingAdminCredential(r.Context(), hash, ct, nonce, kid, s.Now()); err != nil {
		return err
	}
	ri.summary = map[string]any{"result": "pending"}
	return OK(w, map[string]any{"otpauthUri": credential.OTPAuthURI(secret)})
}

type confirmAdminCredentialReq struct {
	Code string `json:"code"`
}

// confirmAdminCredential puts the pending pair into use when the code is
// right for its secret, records the code's time step and revokes every
// session (08 rule 8.9).
func (s *Server) confirmAdminCredential(w http.ResponseWriter, r *http.Request) error {
	ri := info(r)
	ri.summary = map[string]any{"result": "invalid"}
	Target(r, "AdminCredential", "admin")
	var req confirmAdminCredentialReq
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	now := s.Now()
	var revoked []string
	err := s.DB.Tx(r.Context(), func(tx pgx.Tx) error {
		c, err := pg.LockAdminCredential(r.Context(), tx)
		if errors.Is(err, pg.ErrNotFound) || (err == nil && !c.Pending()) {
			ri.summary = map[string]any{"result": "nothingPending"}
			return Errorf(http.StatusConflict, resources.CodeConflict, "no password and authenticator wait for a confirmation; PUT /api/v1/system/admin-credential first")
		}
		if err != nil {
			return err
		}
		secret, err := secrets.OpenField(s.Keys.Master, adminCredTable, adminCredRow, adminCredColumn, c.PendingTOTPCT, c.PendingTOTPNonce, *c.PendingKeyID)
		if err != nil {
			return err
		}
		step, ok := credential.Match(secret, req.Code, now, 0)
		if !ok {
			ri.summary = map[string]any{"result": "wrongCode"}
			return invalid("code", "the code does not match the pending authenticator; the pending one stays")
		}
		if err := pg.ConfirmAdminCredential(r.Context(), tx, step, now); err != nil {
			return err
		}
		revoked, err = pg.RevokeAllSessions(r.Context(), tx, now)
		return err
	})
	if err != nil {
		return err
	}
	s.forgetAllSessions()
	s.Log.Info("web admin credential confirmed; sessions revoked", "count", len(revoked))
	ri.summary = map[string]any{"result": "ok"}
	return OK(w, map[string]any{"set": true, "updatedAt": now.UTC()})
}

type putOTPReq struct {
	Required *bool  `json:"required"`
	Confirm  string `json:"confirm"`
}

// putOTPRequired turns the login's one-time code on or off (03 §4.9, 08
// rule 8.11). A change ends every other session (the one asking stays)
// and records CP_LOGIN_OTP_CHANGED; the authenticator secret stays either
// way, so turning it back on uses the same entry on the phone.
func (s *Server) putOTPRequired(w http.ResponseWriter, r *http.Request) error {
	ri := info(r)
	ri.summary = map[string]any{"result": "invalid"}
	Target(r, "AdminCredential", "admin")
	var req putOTPReq
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	if req.Required == nil {
		return invalid("required", "required must be true or false")
	}
	if err := RequireConfirm(req.Confirm, "otp"); err != nil {
		return err
	}
	want := *req.Required
	ri.summary = map[string]any{"result": "error", "required": want}
	keep := ""
	if p := ri.principal; p != nil && p.session != nil {
		keep = p.session.ID
	}
	now := s.Now()
	var revoked []string
	changed := false
	err := s.DB.Tx(r.Context(), func(tx pgx.Tx) error {
		c, err := pg.LockAdminCredential(r.Context(), tx)
		if errors.Is(err, pg.ErrNotFound) || (err == nil && !c.Set()) {
			ri.summary = map[string]any{"result": "notSet", "required": want}
			return Errorf(http.StatusConflict, resources.CodeConflict, "no password and authenticator are set yet (09 §13.2)")
		}
		if err != nil {
			return err
		}
		if c.OTPRequired == want {
			return nil
		}
		changed = true
		if err := pg.SetOTPRequired(r.Context(), tx, want); err != nil {
			return err
		}
		revoked, err = pg.RevokeSessionsExcept(r.Context(), tx, keep, now)
		return err
	})
	if err != nil {
		return err
	}
	if !changed {
		ri.summary = map[string]any{"result": "unchanged", "required": want}
		return OK(w, map[string]any{"otpRequired": want, "revokedSessions": 0})
	}
	for _, id := range revoked {
		s.forgetSession(id)
	}
	msg := "the web admin login wants a one-time code again"
	if !want {
		msg = "the web admin login no longer wants a one-time code: the password alone logs in"
	}
	if err := s.DB.AddEvent(context.WithoutCancel(r.Context()), nil, resources.LevelWarning, resources.EvCPLoginOTPChanged, "", "", msg,
		map[string]any{"required": want, "source": ri.source}); err != nil {
		s.Log.Error("event write failed", "code", resources.EvCPLoginOTPChanged, "err", err)
	}
	s.Log.Info("web admin one-time code changed; other sessions revoked", "required", want, "count", len(revoked))
	ri.summary = map[string]any{"result": "ok", "required": want}
	return OK(w, map[string]any{"otpRequired": want, "revokedSessions": len(revoked)})
}

// getOTPAuth answers the otpauth:// link of the authenticator in use, for
// a new phone or a second device (03 §4.9). It is a read of a secret, so
// it is audited here, without the link.
func (s *Server) getOTPAuth(w http.ResponseWriter, r *http.Request) error {
	status := http.StatusOK
	var code *string
	defer func() {
		ri := info(r)
		s.addAudit(pg.Audit{Method: r.Method, Path: r.URL.Path, TargetKind: "AdminCredential", TargetName: "admin",
			RequestSummary: json.RawMessage(`{"otpauth":"read"}`), ResultStatus: status, ErrorCode: code, Actor: ri.actor, Source: ri.source})
	}()
	fail := func(st int, c string, err error) error {
		status, code = st, &c
		return err
	}
	c, err := s.DB.GetAdminCredential(r.Context())
	if errors.Is(err, pg.ErrNotFound) || (err == nil && !c.Set()) {
		return fail(http.StatusConflict, resources.CodeConflict,
			Errorf(http.StatusConflict, resources.CodeConflict, "no password and authenticator are set yet (09 §13.2)"))
	}
	if err != nil {
		return fail(http.StatusInternalServerError, resources.CodeInternal, err)
	}
	if !c.OTPRequired {
		return fail(http.StatusConflict, resources.CodeConflict,
			Errorf(http.StatusConflict, resources.CodeConflict, "the login does not use one-time codes now; turn them on first"))
	}
	secret, err := secrets.OpenField(s.Keys.Master, adminCredTable, adminCredRow, adminCredColumn, c.TOTPCT, c.TOTPNonce, *c.KeyID)
	if err != nil {
		return fail(http.StatusInternalServerError, resources.CodeInternal, err)
	}
	return OK(w, map[string]any{"otpauthUri": credential.OTPAuthURI(secret)})
}
