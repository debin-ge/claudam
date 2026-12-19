package sync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"claudam/internal/control/agentclient"
	"claudam/internal/resources"
)

// Upgrade failure reasons (03 §3.4).
const (
	UpgradeRolledBack = "RolledBack"
	UpgradeNoAnswer   = "NoAnswer"
)

// UpgradeWait is how long the upgrade waits for the new version: the trial
// period plus a minute (03 §3.4).
var UpgradeWait = 660 * time.Second

// UpgradeBackoff is the reconnect schedule; the last value repeats.
var UpgradeBackoff = []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second}

// Release is what an upgrade sends.
type Release struct {
	Version   string
	SHA256    string
	Signature string
	Path      string // the program file
	Force     bool
}

// releaser is the part of the agent client an upgrade uses (tests
// substitute it).
type releaser interface {
	Info(ctx context.Context) (agentclient.Info, error)
	PutArtifact(ctx context.Context, sha256hex string, r io.Reader) error
	PutRelease(ctx context.Context, rel any) (json.RawMessage, error)
	// ReleaseSchema is the AgentRelease schema the agent is sent, known
	// after Info (08 rule 3.5).
	ReleaseSchema() string
	GetRelease(ctx context.Context) (agentclient.ReleaseState, error)
	ConfirmRelease(ctx context.Context, version, sha string) error
	Close()
}

// UpgradeError is a failed upgrade with its reason.
type UpgradeError struct {
	Reason string
	Err    error
}

func (e *UpgradeError) Error() string { return e.Reason + ": " + e.Err.Error() }

// UpgradeAgent runs 03 §3.4 against host: upload, stage, wait for the new
// version, confirm. The result is recorded as an event; a rollback or a
// KnownBad refusal goes into failed_releases.
func (s *Syncer) UpgradeAgent(ctx context.Context, host string, rel Release) error {
	dial := func(ctx context.Context) (releaser, error) {
		c, err := s.Client(ctx, host)
		if err != nil {
			return nil, err
		}
		return c, nil
	}
	return s.upgradeWith(ctx, host, rel, dial, time.Sleep)
}

func (s *Syncer) upgradeWith(ctx context.Context, host string, rel Release, dial func(context.Context) (releaser, error),
	sleep func(time.Duration)) error {
	err := upgradeAgent(ctx, dial, rel, sleep)
	db := s.cfg.DB
	h := host
	details := map[string]any{"version": rel.Version, "sha256": rel.SHA256}
	if err == nil {
		// Who saw the new version answer (03 §3.4): with external checks
		// off it was this host's own connection, which a new version that
		// broke only its outside listener would pass too.
		details["confirmedBy"] = "external"
		if s.cfg.LocalConfirm {
			details["confirmedBy"] = "local"
		}
		_ = db.AddEvent(ctx, &h, resources.LevelInfo, resources.EvCPAgentUpgraded, resources.KindHostConfig, host,
			"agent upgraded to "+rel.Version, details)
		// The session may have survived the agent restart; record the
		// version and reconnect so /v1/info is read again (03 §3.4).
		if _, err := db.Pool.Exec(ctx, `UPDATE agents SET version = $2 WHERE host = $1`, host, rel.Version); err != nil {
			s.cfg.Log.Warn("agent version not recorded", "host", host, "err", err)
		}
		s.restartHost(host)
		return nil
	}
	reason := "Error"
	var ue *UpgradeError
	if errors.As(err, &ue) {
		reason = ue.Reason
	}
	details["reason"], details["error"] = reason, err.Error()
	if reason == UpgradeRolledBack || reason == "KnownBad" {
		_, _ = db.Pool.Exec(ctx, `INSERT INTO failed_releases (host, sha256, version, reason) VALUES ($1, $2, $3, $4)
			ON CONFLICT (host, sha256) DO UPDATE SET reason = $4, at = now()`, host, rel.SHA256, rel.Version, reason)
	}
	_ = db.AddEvent(ctx, &h, resources.LevelCritical, resources.EvCPAgentUpgradeFailed, resources.KindHostConfig, host,
		"agent upgrade to "+rel.Version+" failed: "+reason, details)
	return err
}

func upgradeAgent(ctx context.Context, dial func(context.Context) (releaser, error), rel Release, sleep func(time.Duration)) error {
	c, err := dial(ctx)
	if err != nil {
		return err
	}
	// Info tells which release schema the running agent reads.
	if _, err := c.Info(ctx); err != nil {
		c.Close()
		return err
	}
	f, err := os.Open(rel.Path)
	if err != nil {
		c.Close()
		return err
	}
	err = c.PutArtifact(ctx, rel.SHA256, f)
	_ = f.Close()
	if err != nil {
		c.Close()
		return fmt.Errorf("uploading: %w", err)
	}
	_, err = c.PutRelease(ctx, resources.AgentRelease{Schema: c.ReleaseSchema(), Version: rel.Version, SHA256: rel.SHA256,
		Signature: rel.Signature, Force: rel.Force})
	c.Close()
	if err != nil {
		var ae *agentclient.Error
		if errors.As(err, &ae) && ae.Code == resources.CodeReleaseRejected {
			reason, _ := ae.Details["reason"].(string)
			if reason == "" {
				reason = resources.CodeReleaseRejected
			}
			return &UpgradeError{Reason: reason, Err: err}
		}
		return fmt.Errorf("staging: %w", err)
	}

	// The agent restarts; reconnect with a fresh connection each time.
	// The wait is counted in the pauses between tries (a monotonic
	// duration, not wall-clock times).
	var last error
	var waited time.Duration
	for i := 0; waited < UpgradeWait; i++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		d := UpgradeBackoff[min(i, len(UpgradeBackoff)-1)]
		sleep(d)
		waited += d
		done, err := checkUpgrade(ctx, dial, rel)
		if done {
			return err
		}
		last = err
	}
	if last == nil {
		last = errors.New("the new version did not answer")
	}
	return &UpgradeError{Reason: UpgradeNoAnswer, Err: last}
}

// checkUpgrade looks at the agent once. done is true with the final
// result; false means try again later.
func checkUpgrade(ctx context.Context, dial func(context.Context) (releaser, error), rel Release) (done bool, err error) {
	c, err := dial(ctx)
	if err != nil {
		return false, err
	}
	defer c.Close()
	info, err := c.Info(ctx)
	if err != nil {
		return false, err
	}
	st, err := c.GetRelease(ctx)
	if err != nil {
		return false, err
	}
	if info.Version == rel.Version {
		switch st.State {
		case resources.AgentTrial:
			if err := c.ConfirmRelease(ctx, rel.Version, rel.SHA256); err != nil {
				return false, err
			}
			return true, nil
		case resources.AgentRunning:
			return true, nil
		}
		return false, fmt.Errorf("new version in state %s", st.State)
	}
	var lf struct {
		SHA256 string `json:"sha256"`
	}
	if len(st.LastFailure) > 0 && json.Unmarshal(st.LastFailure, &lf) == nil && lf.SHA256 == rel.SHA256 {
		return true, &UpgradeError{Reason: UpgradeRolledBack, Err: fmt.Errorf("the agent rolled back to %s", info.Version)}
	}
	return false, fmt.Errorf("agent still runs %s (state %s)", info.Version, st.State)
}

// BeginUpgrade marks an upgrade of host to version as running; false if
// one already is.
func (s *Syncer) BeginUpgrade(host, version string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.upgrading == nil {
		s.upgrading = map[string]string{}
	}
	if _, busy := s.upgrading[host]; busy {
		return false
	}
	s.upgrading[host] = version
	return true
}

// EndUpgrade clears the mark of BeginUpgrade.
func (s *Syncer) EndUpgrade(host string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.upgrading, host)
}

// Upgrading reports whether an agent upgrade of host runs in this process
// and to which version (03 §4.9).
func (s *Syncer) Upgrading(host string) (bool, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.upgrading[host]
	return ok, v
}
