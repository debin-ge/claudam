package api

import (
	"fmt"
	"net/http"
	"strings"

	"claudam/internal/control/tenants"
	"claudam/internal/core"
	"claudam/internal/resources"
)

// Service ports of a tenant (03 §4.6) and the answers Caddy asks for before
// it forwards a request to one (03 §4.11).

func init() { extraRoutes = append(extraRoutes, (*Server).routesServices) }

func (s *Server) routesServices() {
	s.handle("PUT /api/v1/tenants/{id}/services", s.putServices)
	// Not through handle: no authentication, no audit, no log, and not in
	// the public OpenAPI file.
	s.mux.HandleFunc("GET /internal/service-route", s.serviceRoute)
}

type putServicesReq struct {
	Ports []putServicePort `json:"ports"`
}

type putServicePort struct {
	Port      int     `json:"port"`
	Protocol  *string `json:"protocol" claudam:"optional"`
	PlainHTTP bool    `json:"plainHttp" claudam:"optional"`
	Note      string  `json:"note" claudam:"optional"`
}

// putServices is PUT /api/v1/tenants/{id}/services: the whole list.
func (s *Server) putServices(w http.ResponseWriter, r *http.Request) error {
	t, err := s.loadTenant(r)
	if err != nil {
		return err
	}
	var req putServicesReq
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	list := make([]tenants.ServicePort, 0, len(req.Ports))
	for _, p := range req.Ports {
		sp := tenants.ServicePort{Port: p.Port, Protocol: tenants.ProtocolHTTP, PlainHTTP: p.PlainHTTP, Note: p.Note}
		if p.Protocol != nil {
			sp.Protocol = *p.Protocol
		}
		list = append(list, sp)
	}
	gen, err := s.Tenants.SetServicePorts(r.Context(), t.ID, list)
	if err != nil {
		return err
	}
	if t, err = tenants.Get(r.Context(), s.DB.Pool, t.ID); err != nil {
		return err
	}
	sv, err := s.Tenants.ServicesView(r.Context(), s.DB.Pool, t)
	if err != nil {
		return err
	}
	out := map[string]any{"generation": nil, "services": sv}
	if gen > 0 {
		out["generation"] = gen
	}
	return OK(w, out)
}

// Headers of the internal interface and of the platform's own errors.
const (
	hdrServiceHost   = "X-Claudam-Service-Host"
	hdrServiceScheme = "X-Claudam-Service-Scheme"
	hdrUpstream      = "X-Claudam-Upstream"
	hdrProto         = "X-Claudam-Proto"
	hdrError         = "X-Claudam-Error"
)

// serviceError answers with the platform's error format (03 §4.11). It
// reaches the tenant's callers, so it says the same thing whatever the
// cause.
func serviceError(w http.ResponseWriter, status int, code, message string) {
	h := w.Header()
	h.Set(hdrError, code)
	h.Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`{"error":{"type":"claudam","code":"` + code + `","message":"` + message + `"}}`))
}

func serviceNotFound(w http.ResponseWriter) {
	serviceError(w, http.StatusNotFound, "not_found", "No service at this address.")
}

// serviceRoute is GET /internal/service-route: where Caddy sends a request
// for a service name. It answers from memory, read-only or not.
func (s *Server) serviceRoute(w http.ResponseWriter, r *http.Request) {
	switch s.classify(r.Host) {
	case hostLocal:
	case hostPublic:
		http.NotFound(w, r)
		return
	default:
		writeJSON(w, http.StatusForbidden, map[string]any{"error": resources.Errf(resources.CodeForbidden, "Host header not allowed")})
		return
	}
	domain := s.Tenants.ServiceDomain
	if domain != "" && !s.Tenants.Routes.Loaded() {
		// Caddy keeps this one to itself and answers route_unavailable.
		serviceError(w, http.StatusServiceUnavailable, "route_unavailable", "The platform cannot route this request right now.")
		return
	}
	scheme := r.Header.Get(hdrServiceScheme)
	key, port, ok := core.ParseServiceHost(r.Header.Get(hdrServiceHost), domain)
	if !ok || (scheme != "https" && scheme != "http") {
		serviceNotFound(w)
		return
	}
	upstream, p, ok := s.Tenants.Routes.Lookup(key, port)
	if !ok {
		serviceNotFound(w)
		return
	}
	if scheme == "http" && !p.PlainHTTP {
		w.Header().Set("Location", "https://"+core.ServiceHost(key, port, domain)+redirectPath(r.Header.Get("X-Forwarded-Uri")))
		w.WriteHeader(http.StatusPermanentRedirect)
		return
	}
	w.Header().Set(hdrUpstream, upstream.String())
	w.Header().Set(hdrProto, p.Protocol)
	w.WriteHeader(http.StatusOK)
}

// redirectPath is the path and query a redirect keeps: only what follows a
// single slash, so that nothing in it can name another host, and nothing a
// header must not carry.
func redirectPath(uri string) string {
	if !strings.HasPrefix(uri, "/") || strings.HasPrefix(uri, "//") || strings.HasPrefix(uri, `/\`) {
		return "/"
	}
	var b strings.Builder
	for i := 0; i < len(uri); i++ {
		switch c := uri[i]; {
		case c <= ' ' || c == 0x7f:
			return "/"
		case c >= 0x80:
			fmt.Fprintf(&b, "%%%02X", c)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}
