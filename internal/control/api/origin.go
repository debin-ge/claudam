package api

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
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
)

// DefaultLocalHosts are the local names when CLAUDAM_LOCAL_HOSTS is unset.
var DefaultLocalHosts = []string{"127.0.0.1:7080", "localhost:7080"}

func (s *Server) classify(host string) hostClass {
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
// name; on a public name the last X-Forwarded-For entry when the peer is
// the loopback (Caddy on the same host writes it from the real peer),
// else the peer itself (the web container of the Compose deployment).
func source(r *http.Request, class hostClass) string {
	if class == hostLocal {
		return SourceLocal
	}
	peer := peerAddr(r.RemoteAddr)
	if !peer.IsValid() {
		return ""
	}
	if peer.IsLoopback() {
		if xff := lastForwarded(r.Header.Values("X-Forwarded-For")); xff.IsValid() {
			return xff.String()
		}
	}
	return peer.String()
}

func peerAddr(remote string) netip.Addr {
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		host = remote
	}
	a, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}
	}
	return a.Unmap().WithZone("")
}

// lastForwarded is the last entry of the X-Forwarded-For headers: the one
// the proxy next to claudam-control added. Anything that is not a plain
// address is ignored.
func lastForwarded(values []string) netip.Addr {
	if len(values) == 0 {
		return netip.Addr{}
	}
	parts := strings.Split(values[len(values)-1], ",")
	a, err := netip.ParseAddr(strings.TrimSpace(parts[len(parts)-1]))
	if err != nil {
		return netip.Addr{}
	}
	return a.Unmap().WithZone("")
}

// limitKey is the source the rate limits count: an IPv6 address by its
// /64 (03 §4.9), anything else as it is.
func limitKey(src string) string {
	a, err := netip.ParseAddr(src)
	if err != nil || !a.Is6() {
		return src
	}
	p, err := a.Prefix(64)
	if err != nil {
		return src
	}
	return p.String()
}
