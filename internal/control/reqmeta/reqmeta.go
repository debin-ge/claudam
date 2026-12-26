// Package reqmeta reads who sent a request, for the rate limits, the audit
// and display, never for authentication. The web admin's API and the user
// portal share it.
package reqmeta

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
	"unicode"
)

const maxUserAgent = 200

// Source is where a request on a public Host name comes from (03 §4.9
// "来源地址"): the last X-Forwarded-For entry when the peer is the loopback
// (Caddy on the same host writes it from the real peer), else the peer
// itself (the web container of the Compose deployment). It is empty when
// the peer has no address.
func Source(r *http.Request) string {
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

// LimitKey is the source the rate limits count: an IPv6 address by its /64
// (03 §4.9), anything else as it is.
func LimitKey(src string) string {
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

// UserAgent keeps the browser identification for display: valid UTF-8, no
// control characters, at most 200 characters (05 §2.5).
func UserAgent(r *http.Request) string {
	ua := strings.ToValidUTF8(r.UserAgent(), "\uFFFD")
	var b strings.Builder
	n := 0
	for _, c := range ua {
		if n == maxUserAgent {
			break
		}
		if unicode.IsControl(c) {
			c = ' '
		}
		b.WriteRune(c)
		n++
	}
	return b.String()
}
