package resources

import (
	"net/http"
	"strings"
)

// Protocol headers (03 §1.2). Each is sent under both its name and its
// legacy name and read under either: agents of schema revision 3 and
// below know only the CC- names from before the rename to claudam
// (08 rule 3.5).
const (
	HeaderController = "Claudam-Controller"
	HeaderRequestID  = "Claudam-Request-Id"
	HeaderSpecDigest = "Claudam-Spec-Digest"
	HeaderStore      = "Claudam-Store"
)

// LegacyHeader is a header's name from before the rename.
func LegacyHeader(name string) string { return "CC-" + strings.TrimPrefix(name, "Claudam-") }

// GetHeader reads a header under its name, else under its legacy name.
func GetHeader(h http.Header, name string) string {
	if v := h.Get(name); v != "" {
		return v
	}
	return h.Get(LegacyHeader(name))
}

// SetHeader sets a header under both names.
func SetHeader(h http.Header, name, value string) {
	h.Set(name, value)
	h.Set(LegacyHeader(name), value)
}
