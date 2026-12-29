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
	s.handle("PUT /api/v1/tenants/{id}/meridian/frozen", s.putMeridianFrozen)
	// Not through handle: no authentication, no audit, no log, and not in
	// the public OpenAPI file.
	s.mux.HandleFunc("GET /internal/service-route", s.serviceRoute)
	s.mux.HandleFunc("GET /internal/service-key", s.serviceKey)
}

type putServicesReq struct {
	Ports []putServicePort `json:"ports"`
}

type putServicePort struct {
	Port      int     `json:"port"`
	Protocol  *string `json:"protocol" claudam:"optional"`
	PlainHTTP bool    `json:"plainHttp" claudam:"optional"`
	Note      string  `json:"note" claudam:"optional"`
	Meridian  *bool   `json:"meridian" claudam:"optional"`
	Held      *bool   `json:"held" claudam:"optional"`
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
	list := make([]tenants.PortSetting, 0, len(req.Ports))
	for _, p := range req.Ports {
		sp := tenants.PortSetting{Port: p.Port, Protocol: tenants.ProtocolHTTP, PlainHTTP: p.PlainHTTP, Note: p.Note, Meridian: p.Meridian, Held: p.Held}
		if p.Protocol != nil {
			sp.Protocol = *p.Protocol
		}
		list = append(list, sp)
	}
	gen, err := s.Tenants.SetServicePorts(r.Context(), t.ID, list)
	if err != nil {
		return err
	}
	sv, err := s.servicesNow(r, t.ID)
	if err != nil {
		return err
	}
	out := map[string]any{"generation": nil, "services": sv}
	if gen > 0 {
		out["generation"] = gen
	}
	return OK(w, out)
}

// servicesNow is the services object of a tenant after a change.
func (s *Server) servicesNow(r *http.Request, id string) (tenants.ServicesView, error) {
	t, err := tenants.Get(r.Context(), s.DB.Pool, id)
	if err != nil {
		return tenants.ServicesView{}, err
	}
	return s.Tenants.ServicesView(r.Context(), s.DB.Pool, t)
}

type putMeridianFrozenReq struct {
	Frozen bool `json:"frozen"`
}

// putMeridianFrozen is PUT /api/v1/tenants/{id}/meridian/frozen. It does not
// ask whether the host takes writes: nothing is sent to it, and this is what
// stops a key that got out (docs/13 §5).
func (s *Server) putMeridianFrozen(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	Target(r, resources.KindTenant, id)
	var req putMeridianFrozenReq
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	if err := s.Tenants.FreezeMeridian(r.Context(), id, req.Frozen); err != nil {
		return err
	}
	sv, err := s.servicesNow(r, id)
	if err != nil {
		return err
	}
	return OK(w, map[string]any{"services": sv})
}

// Headers of the internal interface and of the platform's own errors.
const (
	hdrServiceHost   = "X-Claudam-Service-Host"
	hdrServiceScheme = "X-Claudam-Service-Scheme"
	hdrUpstream      = "X-Claudam-Upstream"
	hdrProto         = "X-Claudam-Proto"
	hdrAuth          = "X-Claudam-Auth"
	hdrOrigin        = "X-Claudam-Origin"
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

// meridianPaths are the paths of a Meridian that can be reached from outside
// (docs/13 §3). They are compared letter by letter: Meridian resolves
// "/v1/messages/../../profiles/list", so no prefix is safe.
var meridianPaths = map[string]bool{"/v1/messages": true, "/v1/messages/count_tokens": true, "/v1/chat/completions": true, "/v1/responses": true, "/v1/models": true}

func serviceNotFound(w http.ResponseWriter) {
	serviceError(w, http.StatusNotFound, "not_found", "No service at this address.")
}

// fromCaddy reads which port a question of Caddy's is about. When it reports
// false, the answer is written: the questions are only taken on a local name,
// and once the table is read.
func (s *Server) fromCaddy(w http.ResponseWriter, r *http.Request) (idKey string, port int, ok bool) {
	switch s.classify(r.Host) {
	case hostLocal:
	case hostPublic:
		http.NotFound(w, r)
		return "", 0, false
	default:
		writeJSON(w, http.StatusForbidden, map[string]any{"error": resources.Errf(resources.CodeForbidden, "Host header not allowed")})
		return "", 0, false
	}
	domain := s.Tenants.ServiceDomain
	if domain != "" && !s.Tenants.Routes.Loaded() {
		// Caddy keeps this one to itself and answers route_unavailable.
		serviceError(w, http.StatusServiceUnavailable, "route_unavailable", "The platform cannot route this request right now.")
		return "", 0, false
	}
	if idKey, port, ok = core.ParseServiceHost(r.Header.Get(hdrServiceHost), domain); !ok {
		serviceNotFound(w)
	}
	return idKey, port, ok
}

// serviceRoute is GET /internal/service-route: where Caddy sends a request
// for a service name. It answers from memory, read-only or not.
func (s *Server) serviceRoute(w http.ResponseWriter, r *http.Request) {
	key, port, ok := s.fromCaddy(w, r)
	if !ok {
		return
	}
	scheme := r.Header.Get(hdrServiceScheme)
	if scheme != "https" && scheme != "http" {
		serviceNotFound(w)
		return
	}
	upstream, p, tag, ok := s.Tenants.Routes.LookupRoute(key, port)
	if !ok {
		serviceNotFound(w)
		return
	}
	if scheme == "http" && !p.PlainHTTP {
		w.Header().Set("Location", "https://"+core.ServiceHost(key, port, s.Tenants.ServiceDomain)+redirectPath(r.Header.Get("X-Forwarded-Uri")))
		w.WriteHeader(http.StatusPermanentRedirect)
		return
	}
	if p.Meridian {
		if path, _, _ := strings.Cut(r.Header.Get("X-Forwarded-Uri"), "?"); !meridianPaths[path] {
			serviceError(w, http.StatusNotFound, "path_not_open", "This path cannot be reached from outside.")
			return
		}
		if tag != "" {
			if !modelMethod(r) {
				serviceNotFound(w)
				return
			}
			w.Header().Set(hdrOrigin, tag)
		}
		w.Header().Set(hdrAuth, "meridian")
	}
	w.Header().Set(hdrUpstream, upstream.String())
	w.Header().Set(hdrProto, p.Protocol)
	w.WriteHeader(http.StatusOK)
}

// serviceKey is GET /internal/service-key: whether a request for a Meridian
// port brings one of the tenant's keys. Caddy asks it only for these ports,
// so what callers show to other services never gets here. Like
// serviceRoute it answers from memory, and nothing of the request is logged.
func (s *Server) serviceKey(w http.ResponseWriter, r *http.Request) {
	s.checkServiceKey(w, r, "")
}

func modelMethod(r *http.Request) bool {
	path, _, _ := strings.Cut(r.Header.Get("X-Forwarded-Uri"), "?")
	method := r.Header.Get("X-Forwarded-Method")
	if path == "/v1/models" {
		return method == http.MethodGet
	}
	return meridianPaths[path] && method == http.MethodPost
}

// OriginAuth is served exclusively on the restricted Caddy socket. Never
// mount it on the public API or on the loopback HTTP listener.
func (s *Server) OriginAuth(w http.ResponseWriter, r *http.Request) {
	tag := r.Header.Get(hdrOrigin)
	if r.Method != "GET" || r.URL.Path != "/internal/origin" || tag == "" || !modelMethod(r) {
		serviceNotFound(w)
		return
	}
	s.checkServiceKey(w, r, tag)
}

func (s *Server) checkServiceKey(w http.ResponseWriter, r *http.Request, tag string) {
	idKey, port, ok := s.fromCaddy(w, r)
	if !ok {
		return
	}
	keys := []string{r.Header.Get("X-Api-Key")}
	if scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " "); ok && strings.EqualFold(scheme, "Bearer") {
		keys = append(keys, strings.TrimSpace(token))
	}
	origin, found, fits := s.Tenants.Routes.Authorize(idKey, port, tag, keys...)
	switch {
	case !found:
		serviceNotFound(w)
	case !fits:
		// Anthropic's own format, which the callers know (docs/13 §3).
		h := w.Header()
		h.Set(hdrError, "invalid_key")
		h.Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`))
	default:
		if tag != "" {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Authorization", "Bearer "+origin.Key)
		}
		w.WriteHeader(http.StatusOK)
	}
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
