package api

import (
	"net/http"
	"strings"

	"claudam/internal/control/reqmeta"
)

// hostClass is the class of a request's Host header (03 §4.1).
type hostClass int

const (
	// hostNone is neither class: refused with 403.
	hostNone hostClass = iota
	// hostLocal is reached on this computer or through an SSH port
	// forward: the admin token and sessions (CLAUDAM_LOCAL_HOSTS).
	hostLocal
	// hostPublic is the web admin's address: sessions only
	// (CLAUDAM_PUBLIC_HOSTS).
	hostPublic
	// hostUser is the user portal's address (CLAUDAM_USER_ORIGIN): only the
	// portal's own API, with its own accounts (12 §2.2).
	hostUser
)

// DefaultLocalHosts are the local names when CLAUDAM_LOCAL_HOSTS is unset.
var DefaultLocalHosts = []string{"127.0.0.1:7080", "localhost:7080"}

func (s *Server) classify(host string) hostClass {
	if s.Portal != nil && strings.EqualFold(host, s.PortalHost) {
		return hostUser
	}
	for _, h := range s.LocalHosts {
		if strings.EqualFold(host, h) {
			return hostLocal
		}
	}
	for _, h := range s.PublicHosts {
		if strings.EqualFold(host, h) {
			return hostPublic
		}
	}
	return hostNone
}

// SourceLocal is the source of a request on a local Host name.
const SourceLocal = "local"

// source is where a request comes from, for the rate limits and the audit
// only, never for authentication (03 §4.9 "来源地址"): "local" on a local
// name, else what reqmeta.Source finds.
func source(r *http.Request, class hostClass) string {
	if class == hostLocal {
		return SourceLocal
	}
	return reqmeta.Source(r)
}
