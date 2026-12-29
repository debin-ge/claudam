package guest

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"claudam/internal/resources"
)

// The install shell (04 §7.3a): what the agent sends on stdin of
// ["/bin/sh","-s"] for work-install-start and work-install-status. start
// writes one item's script into the work VM and runs it detached under a
// lock and timeout(1); status reads the state file it leaves. All state
// is in the VM, so the agent can die at any point and ask again.

//go:embed files/install/*.sh
var installFS embed.FS

func installPart(name string) string {
	b, err := installFS.ReadFile("files/install/" + name)
	if err != nil {
		panic(err) // embedded at build time
	}
	return string(b)
}

var (
	installCommon = installPart("common.sh")
	installStart  = installPart("start.sh")
	installRunner = installPart("runner.sh")
	installStatus = installPart("status.sh")
)

// MaxInstallInput bounds one call's stdin: input-data takes at most
// 64 KiB (07 §2.21), and an item's script at most 16 KiB.
const MaxInstallInput = 60 * 1024

// delimiterBase starts every here-document delimiter; the rest is chosen
// so that the delimiter appears nowhere in the item.
const delimiterBase = "CLAUDAM_INSTALL_EOF_"

func heredocDelimiter(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return pickDelimiter(delimiterBase+hex.EncodeToString(h.Sum(nil))[:12], append(parts, installRunner)...)
}

// pickDelimiter returns d, or d with the first suffix _1, _2, … that
// appears in none of parts.
func pickDelimiter(d string, parts ...string) string {
	for i := 0; ; i++ {
		c := d
		if i > 0 {
			c = d + "_" + strconv.Itoa(i)
		}
		clash := false
		for _, p := range parts {
			if strings.Contains(p, c) {
				clash = true
				break
			}
		}
		if !clash {
			return c
		}
	}
}

func installHeader(name string, rev int64, timeout int) string {
	h := fmt.Sprintf("NAME=%s\nREV=%d\n", name, rev)
	if timeout > 0 {
		h += fmt.Sprintf("TIMEOUT=%d\n", timeout)
	}
	return h
}

// InstallStart returns the stdin of a work-install-start call for one
// item. The item is validated again here (02 §4.3): only names made of
// [a-z0-9-] and integers are put into the shell unquoted, and the script
// and verify command go into quoted here-documents, never through shell
// expansion. Trailing newlines of the script are dropped; the file in the
// VM ends with exactly one.
func InstallStart(it resources.SoftwareItem) ([]byte, error) {
	if err := resources.ValidateSoftwareItem("", it); err != nil {
		return nil, err
	}
	if resources.NeedsMeridianKey([]resources.SoftwareItem{it}) {
		return nil, errors.New("missing Meridian installation credential")
	}
	return installStartScript(it.Name, it.Revision, it.TimeoutSeconds, it.Script, it.Verify)
}

// InstallMeridianStart writes the credential after taking the install
// lock and before the runner starts. The value is only in guest stdin,
// never in the persisted script, command line or install log.
func InstallMeridianStart(it resources.SoftwareItem, port int, key resources.MeridianKeyData) ([]byte, error) {
	if err := resources.ValidateSoftwareItem("", it); err != nil {
		return nil, err
	}
	if _, ok := resources.MeridianItem([]resources.SoftwareItem{it}, port); port <= 0 || !ok || !key.ValidDelivery() {
		return nil, errors.New("invalid Meridian installation credential")
	}
	setup := `install -d -m 0700 /etc/meridian
(umask 077
 tmp=$(mktemp /etc/meridian/.key.XXXXXXXX)
 cat >"$tmp" <<'CLAUDAM_KEY_END'
` + key.Key + `
CLAUDAM_KEY_END
 mv -f "$tmp" /etc/meridian/instance.key)
`
	// Encode PEMs so none of the credential data is interpreted as shell.
	for _, f := range []struct{ name, value string }{{"tls.key", key.PrivateKey}, {"tls.crt", key.Cert}, {"ca.crt", key.CA}, {"server.name", key.Name}} {
		setup += fmt.Sprintf(`(umask 077
 tmp=$(mktemp /etc/meridian/.tls.XXXXXXXX)
 base64 -d >"$tmp" <<'CLAUDAM_FILE_END'
%s
CLAUDAM_FILE_END
 mv -f "$tmp" /etc/meridian/%s)
`, base64.StdEncoding.EncodeToString([]byte(f.value)), f.name)
	}
	return installEnvelope(it.Name, it.Revision, it.TimeoutSeconds, it.Script, it.Verify, setup)
}

// installStartScript builds the call without the range checks on the
// timeout, so the container test can use a short one.
func installStartScript(name string, rev int64, timeout int, script, verify string) ([]byte, error) {
	return installEnvelope(name, rev, timeout, script, verify, "")
}

func installEnvelope(name string, rev int64, timeout int, script, verify, credential string) ([]byte, error) {
	if !resources.ValidSoftwareName(name) || rev < 1 || timeout < 1 {
		return nil, errors.New("install start: bad name, revision or timeout")
	}
	script = strings.TrimRight(script, "\n")
	if script == "" || strings.ContainsAny(verify, "\n") {
		return nil, errors.New("install start: empty script or multi-line verify")
	}
	d := heredocDelimiter(script, verify)
	body := strings.NewReplacer("@CREDENTIAL@\n", credential, "@DELIM@", d, "@SCRIPT@", script, "@VERIFY@", verify,
		"@RUNNER@", strings.TrimRight(installRunner, "\n")).Replace(installStart)
	out := installHeader(name, rev, timeout) + installCommon + body
	if len(out) > MaxInstallInput {
		return nil, fmt.Errorf("install start is %d bytes, over %d", len(out), MaxInstallInput)
	}
	return []byte(out), nil
}

// InstallStatus returns the stdin of a work-install-status call.
func InstallStatus(name string, rev int64) ([]byte, error) {
	if !resources.ValidSoftwareName(name) || rev < 1 {
		return nil, errors.New("install status: bad name or revision")
	}
	body := strings.NewReplacer("@DELIM@", heredocDelimiter(name), "@TAIL@", strconv.Itoa(resources.InstallLogTailBytes)).Replace(installStatus)
	return []byte(installHeader(name, rev, 0) + installCommon + body), nil
}

// States the shell reports (04 §7.3a).
const (
	InstallStarted = "started"
	InstallRunning = "running"
	InstallDone    = "done"
	InstallFailed  = "failed"
	InstallTimeout = "timeout"
	InstallAbsent  = "absent"
)

// InstallCall says which call produced an output; each allows its own
// states.
type InstallCall int

const (
	CallInstallStart InstallCall = iota
	CallInstallStatus
)

var installStates = map[InstallCall]map[string]bool{
	CallInstallStart:  {InstallStarted: true, InstallRunning: true, InstallDone: true},
	CallInstallStatus: {InstallRunning: true, InstallDone: true, InstallFailed: true, InstallTimeout: true, InstallAbsent: true},
}

// InstallState is one call's answer, parsed as untrusted data.
type InstallState struct {
	State string
	// Stage is script or verify; set on done, failed and timeout.
	Stage string
	// Exit is the exit status of the stage; meaningful on done, failed
	// and timeout.
	Exit int
	// Seconds is how long the item ran; -1 when not reported.
	Seconds int64
	// Tail is the end of the item's log, on failed and timeout only:
	// printable ASCII and newlines, at most InstallLogTailBytes.
	Tail string
}

// ErrInstallOutput: the answer is not one the shell gives. The agent
// counts it as InstallFailed with stage output (02 §7.2). The error never
// quotes the answer.
var ErrInstallOutput = errors.New("install: unexpected output")

// maxInstallSeconds bounds a reported duration (a week).
const maxInstallSeconds = 7 * 24 * 3600

// ParseInstall parses one call's output (04 §7.3a). The VM has run
// third-party installers by then: only the known fields and values are
// accepted, numbers are bounded, the tail is cut and filtered again.
func ParseInstall(call InstallCall, out []byte) (InstallState, error) {
	bad := func(why string) (InstallState, error) {
		return InstallState{}, fmt.Errorf("%w: %s", ErrInstallOutput, why)
	}
	if len(out) > 64*1024 {
		return bad("too large")
	}
	// Field names match exactly (encoding/json alone would take "State"
	// for "state"), no floats, nothing after the object. The decoder's
	// message is dropped: it can quote the output.
	var r struct {
		Schema  int     `json:"schema"`
		State   string  `json:"state"`
		Stage   *string `json:"stage" claudam:"optional"`
		Exit    *int    `json:"exit" claudam:"optional"`
		Seconds *int64  `json:"seconds" claudam:"optional"`
		Tail    *string `json:"tail" claudam:"optional"`
	}
	if err := resources.DecodeStrict(bytes.TrimSpace(out), &r); err != nil {
		return bad("not the expected JSON object")
	}
	if r.Schema != 1 {
		return bad("schema is not 1")
	}
	if !installStates[call][r.State] {
		return bad("unknown state")
	}
	s := InstallState{State: r.State, Seconds: -1}
	if r.Stage != nil {
		if *r.Stage != "script" && *r.Stage != "verify" {
			return bad("unknown stage")
		}
		s.Stage = *r.Stage
	}
	if r.Exit != nil {
		if *r.Exit < 0 || *r.Exit > 255 {
			return bad("exit status out of range")
		}
		s.Exit = *r.Exit
	}
	if r.Seconds != nil {
		if *r.Seconds < 0 || *r.Seconds > maxInstallSeconds {
			return bad("seconds out of range")
		}
		s.Seconds = *r.Seconds
	}
	if r.Tail != nil {
		if s.State != InstallFailed && s.State != InstallTimeout {
			return bad("tail on a state that has none")
		}
		if len(*r.Tail) > resources.InstallLogTailBytes {
			return bad("tail too long")
		}
		s.Tail = cleanTail(*r.Tail)
	}
	switch s.State {
	case InstallDone:
		if r.Exit != nil && s.Exit != 0 {
			return bad("done with a non-zero exit status")
		}
	case InstallFailed:
		if s.Stage == "" || r.Exit == nil || s.Exit == 0 {
			return bad("failed without a stage or a non-zero exit status")
		}
	case InstallTimeout:
		if s.Stage == "" || r.Exit == nil || (s.Exit != 124 && s.Exit != 137) {
			return bad("timeout without a stage or a timeout exit status")
		}
	}
	return s, nil
}

// cleanTail keeps printable ASCII and newlines; anything else becomes '?'.
func cleanTail(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 0x20 && c < 0x7f) || c == '\n' {
			b.WriteByte(c)
		} else {
			b.WriteByte('?')
		}
	}
	return b.String()
}
