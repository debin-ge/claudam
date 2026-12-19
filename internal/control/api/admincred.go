package api

import (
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

// The three routes of the web admin's login credential (03 §4.9). They
// take the admin token only (the allow-list), so only on a local Host
// name: through an SSH port forward. None of them puts the password, the
// secret or a code into the audit, a log, an event or an error.
func (s *Server) routesAdminCredential() {
	s.handle("GET /api/v1/system/admin-credential", s.getAdminCredential)
	s.handle("PUT /api/v1/system/admin-credential", s.putAdminCredential, readOnlyOK)
	s.handle("POST /api/v1/system/admin-credential/confirm", s.confirmAdminCredential, readOnlyOK)
}

func (s *Server) getAdminCredential(w http.ResponseWriter, r *http.Request) error {
	c, err := s.DB.GetAdminCredential(r.Context())
	if errors.Is(err, pg.ErrNotFound) {
		return OK(w, map[string]any{"set": false, "updatedAt": nil, "pending": false})
	}
	if err != nil {
		return err
	}
	var updated *time.Time
	if c.UpdatedAt != nil {
		u := c.UpdatedAt.UTC()
		updated = &u
	}
	return OK(w, map[string]any{"set": c.Set(), "updatedAt": updated, "pending": c.Pending()})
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
	hash, err := credential.Hash(req.Password, s.PasswordParams)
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
