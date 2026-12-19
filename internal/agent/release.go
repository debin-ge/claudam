package agent

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"claudam/internal/agent/config"
	"claudam/internal/agent/server"
	"claudam/internal/pki"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
	"claudam/internal/version"
)

var sha256Re = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Upgrader runs the Draining → Trial → confirm/rollback part of an agent
// upgrade (04 §11). The runtime handles artifacts and staging; the upgrader
// is plugged in by cmd/claudam-agent (M7).
type Upgrader interface {
	// Start begins switching to a staged release.
	Start(ctx context.Context, rel resources.AgentRelease) error
	// Confirm ends a trial.
	Confirm(ctx context.Context, version, sha string) error
	// Trial reports the current trial, if any.
	Trial() (target string, remaining time.Duration, ok bool)
}

// FailedRelease is one entry of upgrade/failed.json.
type FailedRelease struct {
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
	Reason  string `json:"reason"`
	At      string `json:"at"`
}

type releaseState struct {
	mu      sync.Mutex
	staged  *resources.AgentRelease
	upgr    Upgrader
	failure *FailedRelease
}

// SetUpgrader installs the upgrader.
func (a *Agent) SetUpgrader(u Upgrader) {
	a.rel.mu.Lock()
	a.rel.upgr = u
	a.rel.mu.Unlock()
}

// AgentState returns HostConfig.status.agent.state.
func (a *Agent) AgentState() string {
	a.rel.mu.Lock()
	defer a.rel.mu.Unlock()
	if a.rel.upgr != nil {
		if _, _, ok := a.rel.upgr.Trial(); ok {
			return resources.AgentTrial
		}
	}
	if a.rel.staged != nil {
		return resources.AgentStaged
	}
	return resources.AgentRunning
}

func (a *Agent) artifactPath(sha string) string { return filepath.Join(a.opt.Paths.Artifacts(), sha) }

// PutArtifact implements PUT /v1/artifacts/{sha256}: the digest is computed
// while receiving; a mismatch discards the file.
func (a *Agent) PutArtifact(ctx context.Context, sha string, r io.Reader) (bool, error) {
	if !sha256Re.MatchString(sha) {
		return false, resources.Errf(resources.CodeSchemaInvalidValue, "sha256 must be 64 lowercase hex characters").WithDetail("field", "sha256")
	}
	final := a.artifactPath(sha)
	if _, err := os.Stat(final); err == nil {
		_, _ = io.Copy(io.Discard, r)
		return true, nil
	}
	tmp, err := os.CreateTemp(a.opt.Paths.Tmp(), "artifact-*")
	if err != nil {
		return false, err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), r)
	if err != nil {
		_ = tmp.Close()
		return false, err
	}
	if n > server.MaxArtifactBytes {
		_ = tmp.Close()
		return false, &server.HTTPError{Status: 413, Err: resources.Errf(resources.CodeSchemaInvalidValue, "artifact larger than %d bytes", server.MaxArtifactBytes)}
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return false, err
	}
	if err := tmp.Close(); err != nil {
		return false, err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != sha {
		return false, resources.Errf(resources.CodeSchemaInvalidValue, "artifact digest mismatch").WithDetail("field", "body").WithDetail("computed", got)
	}
	if err := os.Chmod(tmp.Name(), 0o600); err != nil {
		return false, err
	}
	if err := os.Rename(tmp.Name(), final); err != nil {
		return false, err
	}
	a.pruneArtifacts(sha)
	return false, nil
}

// pruneArtifacts keeps the running, last confirmed and most recently
// uploaded artifacts (03 §2.7).
func (a *Agent) pruneArtifacts(latest string) {
	keep := map[string]bool{latest: true}
	for _, link := range []string{a.opt.Paths.Current(), a.opt.Paths.LastConfirmed()} {
		if sha, err := releaseSHA(a.opt.Paths, link); err == nil {
			keep[sha] = true
		}
	}
	a.rel.mu.Lock()
	if a.rel.staged != nil {
		keep[a.rel.staged.SHA256] = true
	}
	a.rel.mu.Unlock()
	entries, _ := os.ReadDir(a.opt.Paths.Artifacts())
	for _, e := range entries {
		if sha256Re.MatchString(e.Name()) && !keep[e.Name()] {
			_ = os.Remove(filepath.Join(a.opt.Paths.Artifacts(), e.Name()))
		}
	}
}

// releaseSHA reads the digest of the program a release link points at.
func releaseSHA(p config.Paths, link string) (string, error) {
	b, err := os.ReadFile(filepath.Join(link, p.Program()))
	if err != nil {
		return "", err
	}
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:]), nil
}

// ListArtifacts implements GET /v1/artifacts.
func (a *Agent) ListArtifacts(ctx context.Context) (any, error) {
	type art struct {
		SHA256    string `json:"sha256"`
		SizeBytes int64  `json:"sizeBytes"`
		StoredAt  string `json:"storedAt"`
	}
	out := []art{}
	entries, err := os.ReadDir(a.opt.Paths.Artifacts())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	for _, e := range entries {
		if !sha256Re.MatchString(e.Name()) {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		out = append(out, art{e.Name(), fi.Size(), fi.ModTime().UTC().Format(time.RFC3339)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].StoredAt < out[j].StoredAt })
	return out, nil
}

// failedReleases reads failed.json: one JSON object per line, appended by
// the rollback script (04 §11).
func (a *Agent) failedReleases() []FailedRelease {
	var l []FailedRelease
	b, err := os.ReadFile(filepath.Join(a.opt.Paths.Upgrade(), "failed.json"))
	if err != nil {
		return nil
	}
	for _, line := range strings.Split(string(b), "\n") {
		var f FailedRelease
		if strings.TrimSpace(line) != "" && json.Unmarshal([]byte(line), &f) == nil {
			l = append(l, f)
		}
	}
	return l
}

// metaUpgradeFailedReported counts the failed.json lines already reported
// (05 §3.1).
const metaUpgradeFailedReported = "upgrade_failed_reported"

// reportRollbacks records AGENT_UPGRADE_ROLLED_BACK for every failed.json
// line not reported yet (02 §8): the rollback script appends one line per
// rollback and cannot write the agent's store. A file shorter than the
// count was removed or emptied; it is reported again from its first line.
func (a *Agent) reportRollbacks(ctx context.Context) {
	failed := a.failedReleases()
	err := a.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		done, err := tx.MetaInt(metaUpgradeFailedReported)
		if err != nil {
			return err
		}
		if done > int64(len(failed)) {
			done = 0
		}
		for _, f := range failed[done:] {
			details := map[string]any{"version": f.Version, "sha256": f.SHA256, "at": f.At}
			if f.Reason != "" {
				details["reason"] = f.Reason
			}
			if err := reconcile.AppendEvent(tx, resources.EvAgentUpgradeRolledBack, "", "", "agent upgrade to "+f.Version+" rolled back", details); err != nil {
				return err
			}
		}
		if done == int64(len(failed)) {
			return nil
		}
		return tx.SetMeta(metaUpgradeFailedReported, strconv.Itoa(len(failed)))
	})
	if err != nil {
		a.log.Warn("reporting rolled-back upgrades", "err", err)
	}
}

func releaseRejected(reason, format string, args ...any) error {
	return resources.Errf(resources.CodeReleaseRejected, format, args...).WithDetail("reason", reason)
}

// loadReleaseKey reads release.pub (PEM "PUBLIC KEY" or raw base64 ed25519).
func loadReleaseKey(path string) (ed25519.PublicKey, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if blk, _ := pem.Decode(b); blk != nil {
		k, err := pki.ParseEd25519Public(blk.Bytes)
		if err != nil {
			return nil, err
		}
		return k, nil
	}
	raw, err := base64.StdEncoding.DecodeString(string(trimSpace(b)))
	if err != nil || len(raw) != ed25519.PublicKeySize {
		return nil, errors.New("release.pub is not an ed25519 public key")
	}
	return ed25519.PublicKey(raw), nil
}

func trimSpace(b []byte) []byte {
	for len(b) > 0 && (b[len(b)-1] == '\n' || b[len(b)-1] == '\r' || b[len(b)-1] == ' ') {
		b = b[:len(b)-1]
	}
	return b
}

// VerifyRelease checks an AgentRelease against the artifact store, the
// failed list and the release key.
func (a *Agent) VerifyRelease(rel resources.AgentRelease) error {
	if rel.Schema != resources.AgentReleaseSchema && rel.Schema != resources.LegacyAgentReleaseSchema {
		return resources.Errf(resources.CodeSchemaInvalidValue, "schema must be %s or %s", resources.AgentReleaseSchema,
			resources.LegacyAgentReleaseSchema).WithDetail("field", "schema")
	}
	if !sha256Re.MatchString(rel.SHA256) {
		return resources.Errf(resources.CodeSchemaInvalidValue, "sha256 must be 64 lowercase hex characters").WithDetail("field", "sha256")
	}
	if !regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.+-]{0,63}$`).MatchString(rel.Version) {
		return resources.Errf(resources.CodeSchemaInvalidValue, "version is malformed").WithDetail("field", "version")
	}
	if !rel.Force {
		for _, f := range a.failedReleases() {
			if f.SHA256 == rel.SHA256 {
				return releaseRejected("KnownBad", "release %s failed before", rel.Version)
			}
		}
	}
	key, err := loadReleaseKey(a.opt.Paths.ReleasePub())
	if err != nil {
		return err
	}
	sig, err := base64.StdEncoding.DecodeString(rel.Signature)
	if err != nil || !ed25519.Verify(key, []byte(rel.SHA256), sig) {
		return releaseRejected("SignatureInvalid", "release signature does not verify")
	}
	f, err := os.Open(a.artifactPath(rel.SHA256))
	if err != nil {
		return releaseRejected("ArtifactMissing", "artifact %s is not stored", rel.SHA256)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != rel.SHA256 {
		return releaseRejected("DigestMismatch", "stored artifact digest differs")
	}
	// A version directory is a rollback target, found by its name
	// (last-confirmed, trial.json): a version already here never gets
	// another program (04 §11). force does not skip this.
	sum, err := fileSHA256(filepath.Join(a.opt.Paths.Releases(), rel.Version, a.opt.Paths.Program()))
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return err
	case sum != rel.SHA256:
		return releaseRejected("VersionReused", "version %s is already installed with another program (sha256 %s)", rel.Version, sum)
	}
	return nil
}

// fileSHA256 returns the lowercase hex sha256 of a file.
func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// PutRelease implements PUT /v1/agent/release: verify, copy into
// releases/<version>/ and enter Staged.
func (a *Agent) PutRelease(ctx context.Context, body []byte) (any, error) {
	var rel resources.AgentRelease
	if err := resources.DecodeStrict(body, &rel); err != nil {
		return nil, err
	}
	if err := a.VerifyRelease(rel); err != nil {
		return nil, err
	}
	dir := filepath.Join(a.opt.Paths.Releases(), rel.Version)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(a.artifactPath(rel.SHA256))
	if err != nil {
		return nil, err
	}
	if err := pki.WriteFileAtomic(filepath.Join(dir, a.opt.Paths.Program()), data, 0o755); err != nil {
		return nil, err
	}
	if err := pki.WriteFileAtomic(filepath.Join(dir, a.opt.Paths.Program()+".sig"), []byte(rel.Signature+"\n"), 0o644); err != nil {
		return nil, err
	}
	a.rel.mu.Lock()
	a.rel.staged = &rel
	u := a.rel.upgr
	a.rel.mu.Unlock()
	_ = a.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		return reconcile.AppendEvent(tx, resources.EvAgentUpgradeStaged, "", "", "agent release staged",
			map[string]any{"version": rel.Version, "sha256": rel.SHA256})
	})
	a.Enqueue(resources.KindHostConfig, a.opt.Identity.Node)
	if u != nil {
		go func() {
			if err := u.Start(context.WithoutCancel(ctx), rel); err != nil {
				a.log.Error("agent upgrade failed to start", "version", rel.Version, "err", err)
				a.rel.mu.Lock()
				a.rel.staged = nil
				a.rel.failure = &FailedRelease{Version: rel.Version, SHA256: rel.SHA256, Reason: err.Error(), At: a.clock.Now().UTC().Format(time.RFC3339)}
				a.rel.mu.Unlock()
			}
		}()
	}
	return map[string]any{"state": resources.AgentStaged}, nil
}

// GetRelease implements GET /v1/agent/release.
func (a *Agent) GetRelease(ctx context.Context) (any, error) {
	lastConfirmed := ""
	if t, err := os.Readlink(a.opt.Paths.LastConfirmed()); err == nil {
		lastConfirmed = filepath.Base(t)
	}
	out := map[string]any{"running": version.Version, "lastConfirmed": lastConfirmed, "target": nil,
		"state": a.AgentState(), "trialRemainingSeconds": nil, "lastFailure": nil}
	a.rel.mu.Lock()
	defer a.rel.mu.Unlock()
	if a.rel.staged != nil {
		out["target"] = a.rel.staged.Version
	}
	if a.rel.upgr != nil {
		if t, rem, ok := a.rel.upgr.Trial(); ok {
			out["target"] = t
			out["trialRemainingSeconds"] = int(rem.Seconds())
		}
	}
	if a.rel.failure != nil {
		out["lastFailure"] = a.rel.failure
	} else if l := a.failedReleases(); len(l) > 0 {
		out["lastFailure"] = l[len(l)-1]
	}
	return out, nil
}

// ConfirmRelease implements POST /v1/agent/release/confirm.
func (a *Agent) ConfirmRelease(ctx context.Context, body []byte) (any, error) {
	var req struct {
		Version string `json:"version"`
		SHA256  string `json:"sha256"`
	}
	if err := resources.DecodeStrict(body, &req); err != nil {
		return nil, err
	}
	a.rel.mu.Lock()
	u := a.rel.upgr
	a.rel.mu.Unlock()
	if u == nil {
		return nil, &server.HTTPError{Status: 409, Err: resources.Errf(resources.CodeNotInTrial, "no trial in progress")}
	}
	if err := u.Confirm(ctx, req.Version, req.SHA256); err != nil {
		return nil, &server.HTTPError{Status: 409, Err: resources.Errf(resources.CodeNotInTrial, "%v", err)}
	}
	_ = a.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		return reconcile.AppendEvent(tx, resources.EvAgentUpgradeConfirmed, "", "", "agent release confirmed",
			map[string]any{"version": req.Version, "sha256": req.SHA256})
	})
	return map[string]any{"state": resources.AgentRunning}, nil
}

// FirewallTransaction implements GET /v1/firewall/transaction.
func (a *Agent) FirewallTransaction(ctx context.Context) (any, error) {
	if a.FirewallTx == nil {
		return nil, server.NotFound("no firewall transaction")
	}
	v, err := a.FirewallTx(ctx)
	if err != nil {
		return nil, err
	}
	if v == nil {
		return nil, server.NotFound("no firewall transaction")
	}
	return v, nil
}
