package core

import (
	"strconv"
	"strings"
)

// Ownership markers (04 §5.4). The whole string must start with "cc:" or
// "claudam:" (the two naming families, Names); it is split on ";" into
// key=value pairs; unknown keys are ignored; ids compare case-sensitively.
// The builders are methods of Names.

const (
	MarkerRoleGateway = "gw"
	MarkerRoleWork    = "work"
	// MarkerRoleAccess is the access point template's role (04 §5.4).
	MarkerRoleAccess = "ap"
)

// Marker is a parsed ownership marker.
type Marker struct {
	Tenant      string
	Template    string
	Role        string
	Incarnation int64
	// Delivered is the work incarnation that was delivered (04 §7.4);
	// 0 when the marker does not say.
	Delivered int64
	Platform  bool
	// Family is the family whose prefix the marker carries.
	Family Names
	Raw    map[string]string
}

// ParseMarker parses a description or alias. ok is false when the text is
// not a platform marker at all.
func ParseMarker(s string) (Marker, bool) {
	s = strings.TrimSpace(s)
	var fam Names
	var body string
	found := false
	for _, f := range Claudam.Families() {
		if b, ok := strings.CutPrefix(s, f.Prefix()+":"); ok {
			fam, body, found = f, b, true
			break
		}
	}
	if !found {
		return Marker{}, false
	}
	if body == "platform" {
		return Marker{Platform: true, Family: fam, Raw: map[string]string{}}, true
	}
	m := Marker{Family: fam, Raw: map[string]string{}}
	for _, part := range strings.Split(body, ";") {
		k, v, found := strings.Cut(part, "=")
		if !found {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		m.Raw[k] = v
		switch k {
		case "tenant":
			m.Tenant = v
		case "template":
			m.Template = v
		case "platform":
			// "<p>:platform=ap;inc=<n>": the platform's own VM, its role
			// in the value (04 §5.4).
			m.Platform, m.Role = true, v
		case "role":
			m.Role = v
		case "inc":
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				return Marker{}, false
			}
			m.Incarnation = n
		case "delivered":
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				return Marker{}, false
			}
			m.Delivered = n
		}
	}
	if m.Tenant == "" && m.Template == "" && !m.Platform {
		return Marker{}, false
	}
	return m, true
}
