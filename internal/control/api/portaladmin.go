package api

import (
	"net/http"

	"claudam/internal/control/portalcfg"
	"claudam/internal/resources"
)

// The operator's side of the user portal (03 §4.13). These work while the
// portal is off, so it can be set up before it opens.

func (s *Server) routesPortalAdmin() {
	s.handle("GET /api/v1/system/mail", s.getMail)
	s.handle("PUT /api/v1/system/mail", s.putMail)
	s.handle("DELETE /api/v1/system/mail", s.deleteMail)
	s.handle("POST /api/v1/system/mail/test", s.testMail)
	s.handle("GET /api/v1/system/google-login", s.getGoogleLogin)
	s.handle("PUT /api/v1/system/google-login", s.putGoogleLogin)
	s.handle("DELETE /api/v1/system/google-login", s.deleteGoogleLogin)
	s.handle("GET /api/v1/system/registration", s.getRegistration)
	s.handle("PUT /api/v1/system/registration", s.putRegistration)
}

func (s *Server) getMail(w http.ResponseWriter, r *http.Request) error {
	m, err := s.PortalSettings.Mail(r.Context())
	if err != nil {
		return err
	}
	return OK(w, m)
}

// putMail stores the SMTP account. The audit summary drops the password by
// name; no answer carries it.
func (s *Server) putMail(w http.ResponseWriter, r *http.Request) error {
	var in portalcfg.MailInput
	if err := DecodeJSON(r, &in); err != nil {
		return err
	}
	m, err := s.PortalSettings.SaveMail(r.Context(), in)
	if err != nil {
		return err
	}
	return OK(w, m)
}

func (s *Server) deleteMail(w http.ResponseWriter, r *http.Request) error {
	if err := RequireConfirm(r.URL.Query().Get("confirm"), "mail"); err != nil {
		return err
	}
	found, err := s.PortalSettings.DeleteMail(r.Context())
	if err != nil {
		return err
	}
	if !found {
		return Errorf(http.StatusNotFound, resources.CodeNotFound, "no SMTP account is configured")
	}
	return OK(w, map[string]any{"deleted": true})
}

// testMail sends one mail with the settings in the request and stores
// nothing. A failure on the server's side is a 200 with the result.
func (s *Server) testMail(w http.ResponseWriter, r *http.Request) error {
	var in portalcfg.MailTest
	if err := DecodeJSON(r, &in); err != nil {
		return err
	}
	res, err := s.PortalSettings.TestMail(r.Context(), in)
	if err != nil {
		return err
	}
	return OK(w, res)
}

// getGoogleLogin answers also while nothing is configured: the callback
// address has to be registered with Google first.
func (s *Server) getGoogleLogin(w http.ResponseWriter, r *http.Request) error {
	g, err := s.PortalSettings.GoogleLogin(r.Context())
	if err != nil {
		return err
	}
	return OK(w, g)
}

func (s *Server) putGoogleLogin(w http.ResponseWriter, r *http.Request) error {
	var in portalcfg.GoogleInput
	if err := DecodeJSON(r, &in); err != nil {
		return err
	}
	g, err := s.PortalSettings.SaveGoogle(r.Context(), in)
	if err != nil {
		return err
	}
	return OK(w, g)
}

func (s *Server) deleteGoogleLogin(w http.ResponseWriter, r *http.Request) error {
	if err := RequireConfirm(r.URL.Query().Get("confirm"), "google-login"); err != nil {
		return err
	}
	found, err := s.PortalSettings.DeleteGoogle(r.Context())
	if err != nil {
		return err
	}
	if !found {
		return Errorf(http.StatusNotFound, resources.CodeNotFound, "Google sign-in is not configured")
	}
	return OK(w, map[string]any{"deleted": true})
}

func (s *Server) getRegistration(w http.ResponseWriter, r *http.Request) error {
	g, err := s.PortalSettings.Registration(r.Context())
	if err != nil {
		return err
	}
	return OK(w, g)
}

func (s *Server) putRegistration(w http.ResponseWriter, r *http.Request) error {
	var in struct {
		Open bool `json:"open"`
	}
	if err := DecodeJSON(r, &in); err != nil {
		return err
	}
	g, err := s.PortalSettings.SetRegistration(r.Context(), in.Open)
	if err != nil {
		return err
	}
	return OK(w, g)
}
