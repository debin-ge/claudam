//go:build fakeresource

package m7

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"claudam/internal/resources"
	"claudam/test/harness"
)

// 06 M7 「启动即崩的版本」: a fingerprint in the agent's failed list is
// refused when sent again (KnownBad); force skips only that check.
func TestKnownBadReleaseRejected(t *testing.T) {
	e := harness.New(t)
	sha := strings.Repeat("ab", 32)
	if err := os.MkdirAll(e.Paths.Upgrade(), 0o700); err != nil {
		t.Fatal(err)
	}
	line := `{"version":"9.9.9","sha256":"` + sha + `","at":"2026-12-08T00:00:00Z"}` + "\n"
	if err := os.WriteFile(filepath.Join(e.Paths.Upgrade(), "failed.json"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	e.Start()
	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(e.PKI.ReleaseSK, []byte(sha)))
	rel := func(force bool) map[string]any {
		return map[string]any{"schema": resources.AgentReleaseSchema, "version": "9.9.9", "sha256": sha, "signature": sig, "force": force}
	}
	st, b, _ := e.Do("PUT", "/v1/agent/release", rel(false), nil)
	if harness.ErrorCode(b) != resources.CodeReleaseRejected || !strings.Contains(string(b), "KnownBad") {
		t.Fatalf("known bad release: %d %s", st, b)
	}
	// The schema from before the rename is read the same (08 rule 3.5);
	// any other is refused before the checks.
	old := rel(false)
	old["schema"] = resources.LegacyAgentReleaseSchema
	if st, b, _ := e.Do("PUT", "/v1/agent/release", old, nil); harness.ErrorCode(b) != resources.CodeReleaseRejected || !strings.Contains(string(b), "KnownBad") {
		t.Fatalf("legacy schema: %d %s", st, b)
	}
	old["schema"] = "other.agent-release/1"
	if st, b, _ := e.Do("PUT", "/v1/agent/release", old, nil); harness.ErrorCode(b) != resources.CodeSchemaInvalidValue {
		t.Fatalf("other schema: %d %s", st, b)
	}
	// Forced: the failed list is skipped; the missing artifact still stops it.
	st, b, _ = e.Do("PUT", "/v1/agent/release", rel(true), nil)
	if harness.ErrorCode(b) != resources.CodeReleaseRejected || !strings.Contains(string(b), "ArtifactMissing") {
		t.Fatalf("forced release: %d %s", st, b)
	}
}

// 04 §11 Staged: a version already installed with another program is
// refused (VersionReused), with or without force, and the installed
// program stays as it was: it is the rollback target found by its name.
func TestReusedVersionRejected(t *testing.T) {
	e := harness.New(t)
	dir := filepath.Join(e.Paths.Releases(), "9.9.9")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	old := []byte("the program confirmed as 9.9.9")
	if err := os.WriteFile(filepath.Join(dir, "claudam-agent"), old, 0o755); err != nil {
		t.Fatal(err)
	}
	e.Start()
	prog := []byte("another program called 9.9.9")
	sum := sha256.Sum256(prog)
	sha := hex.EncodeToString(sum[:])
	if st, b, _ := e.Do("PUT", "/v1/artifacts/"+sha, prog, nil); st/100 != 2 {
		t.Fatalf("upload: %d %s", st, b)
	}
	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(e.PKI.ReleaseSK, []byte(sha)))
	for _, force := range []bool{false, true} {
		rel := map[string]any{"schema": resources.AgentReleaseSchema, "version": "9.9.9", "sha256": sha, "signature": sig, "force": force}
		st, b, _ := e.Do("PUT", "/v1/agent/release", rel, nil)
		if harness.ErrorCode(b) != resources.CodeReleaseRejected || !strings.Contains(string(b), "VersionReused") {
			t.Fatalf("reused version (force %v): %d %s", force, st, b)
		}
	}
	if got, err := os.ReadFile(filepath.Join(dir, "claudam-agent")); err != nil || !bytes.Equal(got, old) {
		t.Fatalf("installed 9.9.9 changed: %q %v", got, err)
	}
}

// 02 §8: every rollback the script appended to failed.json is recorded as
// AGENT_UPGRADE_ROLLED_BACK once, at the next agent start; a file shorter
// than what was reported is reported again from its first line.
func TestRollbackReportedOnce(t *testing.T) {
	e := harness.New(t)
	if err := os.MkdirAll(e.Paths.Upgrade(), 0o700); err != nil {
		t.Fatal(err)
	}
	failed := filepath.Join(e.Paths.Upgrade(), "failed.json")
	line := func(v string) string {
		return `{"version":"` + v + `","sha256":"` + strings.Repeat("cd", 32) + `","at":"2026-12-08T00:00:00Z"}` + "\n"
	}
	if err := os.WriteFile(failed, []byte(line("9.9.1")), 0o600); err != nil {
		t.Fatal(err)
	}
	rolledBack := func() []string {
		t.Helper()
		_, b, _ := e.Do("GET", "/v1/events?after=0", nil, nil)
		var evs struct {
			Items []struct {
				Code    string         `json:"code"`
				Details map[string]any `json:"details"`
			} `json:"items"`
		}
		if err := json.Unmarshal(b, &evs); err != nil {
			t.Fatalf("events: %v %s", err, b)
		}
		var out []string
		for _, ev := range evs.Items {
			if ev.Code == resources.EvAgentUpgradeRolledBack {
				out = append(out, fmt.Sprint(ev.Details["version"]))
			}
		}
		return out
	}
	restart := func() {
		e.Stop()
		e.Start()
	}
	e.Start()
	if got := rolledBack(); !slices.Equal(got, []string{"9.9.1"}) {
		t.Fatalf("first start: %v", got)
	}
	restart()
	if got := rolledBack(); !slices.Equal(got, []string{"9.9.1"}) {
		t.Fatalf("restart without a new rollback: %v", got)
	}
	f, err := os.OpenFile(failed, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(line("9.9.2"))
	f.Close()
	restart()
	if got := rolledBack(); !slices.Equal(got, []string{"9.9.1", "9.9.2"}) {
		t.Fatalf("after a second rollback: %v", got)
	}
	// Emptied by hand, then one more rollback: that one is reported.
	if err := os.WriteFile(failed, []byte(line("9.9.3")), 0o600); err != nil {
		t.Fatal(err)
	}
	restart()
	if got := rolledBack(); !slices.Equal(got, []string{"9.9.1", "9.9.2", "9.9.3"}) {
		t.Fatalf("after the file was replaced: %v", got)
	}
}
