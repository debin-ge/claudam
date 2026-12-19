package resources

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
)

// Install items (02 §4.3): what the agent installs in a work VM before
// delivery. The same checks run in the control plane (when an item is
// stored and when a list is copied into a declaration) and in the agent
// (when a declaration is accepted).

// Limits of one item and of one tenant's list (02 §4.3, §9).
const (
	SoftwareNameMaxLen        = 32
	SoftwareScriptMaxBytes    = 16 * 1024
	SoftwareVerifyMaxBytes    = 512
	SoftwareTimeoutMinSeconds = 60
	SoftwareTimeoutMaxSeconds = 1800
	// SoftwareTimeoutDefaultSeconds is filled in by the control plane only;
	// a declaration always carries the value.
	SoftwareTimeoutDefaultSeconds = 600
	SoftwareMaxItems              = 16
	SoftwareScriptsMaxBytes       = 64 * 1024
	SoftwareTimeoutsMaxSeconds    = 3600
	// SoftwareDescriptionMaxBytes bounds the description, which never
	// leaves the control plane.
	SoftwareDescriptionMaxBytes = 200
)

var softwareNameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// ValidSoftwareName reports whether name is 1 to 32 lowercase letters,
// digits and hyphens starting with a letter. Names end up in file names in
// the work VM (04 §7.3a), so nothing else is allowed.
func ValidSoftwareName(name string) bool { return softwareNameRe.MatchString(name) }

// plainASCII reports whether s holds only printable ASCII, tabs and, if
// newlines is true, line feeds. input-data mangles anything else on the
// way into the VM (07 §2.1).
func plainASCII(s string, newlines bool) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 0x20 && c <= 0x7e, c == '\t':
		case c == '\n' && newlines:
		default:
			return false
		}
	}
	return true
}

// ValidateSoftwareItem checks one item's fields. field prefixes the
// reported field names (for example "work.software[1]"; "" for an item on
// its own).
func ValidateSoftwareItem(field string, it SoftwareItem) error {
	f := func(name string) string {
		if field == "" {
			return name
		}
		return field + "." + name
	}
	if !ValidSoftwareName(it.Name) {
		return invalid(f("name"), "must be 1 to %d lowercase letters, digits or hyphens, starting with a letter", SoftwareNameMaxLen)
	}
	if it.Revision < 1 {
		return invalid(f("revision"), "must be positive")
	}
	if err := ValidateSoftwareText(f("script"), it.Script, SoftwareScriptMaxBytes, true); err != nil {
		return err
	}
	if err := ValidateSoftwareText(f("verify"), it.Verify, SoftwareVerifyMaxBytes, false); err != nil {
		return err
	}
	return rangeInt(f("timeoutSeconds"), int64(it.TimeoutSeconds), SoftwareTimeoutMinSeconds, SoftwareTimeoutMaxSeconds)
}

// ValidateSoftwareText checks a script (newlines allowed) or a verify
// command (one line): not empty, at most max bytes, plain ASCII. The
// message never repeats the text.
func ValidateSoftwareText(field, s string, max int, newlines bool) error {
	if s == "" {
		return invalid(field, "must not be empty")
	}
	if len(s) > max {
		return invalid(field, "must be at most %d bytes, got %d", max, len(s))
	}
	if !plainASCII(s, newlines) {
		if newlines {
			return invalid(field, "must be printable ASCII, tabs and newlines only")
		}
		return invalid(field, "must be one line of printable ASCII and tabs")
	}
	return nil
}

// ValidateSoftware checks a tenant's list (02 §4.3): each item, distinct
// names, and the limits of the list as a whole. A nil list means nothing
// to install; an empty non-nil list is rejected because the control plane
// never sends one.
func ValidateSoftware(field string, items []SoftwareItem) error {
	if items == nil {
		return nil
	}
	if len(items) == 0 {
		return invalid(field, "must be left out rather than empty")
	}
	if len(items) > SoftwareMaxItems {
		return invalid(field, "must have at most %d items, got %d", SoftwareMaxItems, len(items))
	}
	seen := map[string]bool{}
	scripts, timeouts := 0, 0
	for i, it := range items {
		f := fmt.Sprintf("%s[%d]", field, i)
		if err := ValidateSoftwareItem(f, it); err != nil {
			return err
		}
		if seen[it.Name] {
			return invalid(f+".name", "%q appears more than once", it.Name)
		}
		seen[it.Name] = true
		scripts += len(it.Script)
		timeouts += it.TimeoutSeconds
	}
	if scripts > SoftwareScriptsMaxBytes {
		return invalid(field, "scripts must add up to at most %d bytes, got %d", SoftwareScriptsMaxBytes, scripts)
	}
	if timeouts > SoftwareTimeoutsMaxSeconds {
		return invalid(field, "timeouts must add up to at most %d seconds, got %d", SoftwareTimeoutsMaxSeconds, timeouts)
	}
	return nil
}

// SoftwareScriptSHA256 is what logs, events, the audit log and the
// tenant view show instead of a script (02 §4.3): lowercase hex.
func SoftwareScriptSHA256(script string) string {
	sum := sha256.Sum256([]byte(script))
	return hex.EncodeToString(sum[:])
}
