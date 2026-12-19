package probe

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

// Recorder stores every read-only PVE response the probe makes, redacted,
// for calibrating the fake PVE (06 M2, testdata/pve-<version>/).
type Recorder struct {
	Dir string

	mu   sync.Mutex
	errs []error
}

// Recording is one stored response.
type Recording struct {
	Path   string          `json:"path"`
	Status int             `json:"status"`
	Body   json.RawMessage `json:"body"`
}

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// FileName maps a request path to a file name.
func FileName(path string) string {
	n := strings.Trim(unsafeName.ReplaceAllString(path, "_"), "_")
	if n == "" {
		n = "root"
	}
	return n + ".json"
}

// Record is the pve.Config.Record hook.
func (r *Recorder) Record(path string, status int, body []byte) {
	rec := Recording{Path: path, Status: status, Body: Redact(body)}
	b, err := json.MarshalIndent(rec, "", "  ")
	if err == nil {
		err = os.WriteFile(filepath.Join(r.Dir, FileName(path)), append(b, '\n'), 0o600)
	}
	if err != nil {
		r.mu.Lock()
		r.errs = append(r.errs, err)
		r.mu.Unlock()
	}
}

// Errors returns the write failures.
func (r *Recorder) Errors() []error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]error(nil), r.errs...)
}

// secretKey matches object keys whose values must not reach the repository:
// tokens, tickets, passwords, keys (CLAUDE.md rule 6, 10 M2 notes).
var secretKey = regexp.MustCompile(`(?i)(ticket|token|secret|password|passwd|privkey|private|csrf|^value$|^key$|sshkeys|cipassword)`)

// Redacted replaces a secret value.
const Redacted = "<redacted>"

// Redact returns body with secret-looking values replaced. Bodies that are
// not JSON are dropped entirely rather than stored unchecked.
func Redact(body []byte) json.RawMessage {
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		b, _ := json.Marshal(map[string]string{"unparsed": Redacted})
		return b
	}
	v = redact(v)
	b, _ := json.Marshal(v)
	return b
}

func redact(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, x := range t {
			if secretKey.MatchString(k) {
				if x != nil && x != "" {
					t[k] = Redacted
				}
				continue
			}
			t[k] = redact(x)
		}
	case []any:
		for i := range t {
			t[i] = redact(t[i])
		}
	}
	return v
}
