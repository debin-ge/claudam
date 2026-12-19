package sync

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	gosync "sync"
	"testing"
	"time"

	"claudam/internal/control/agentclient"
	"claudam/internal/control/ctltest"
	"claudam/internal/resources"
)

// fakeReleaser plays the agent of an upgrade: answers come from a script
// indexed by the number of dials after staging.
type fakeReleaser struct {
	mu        gosync.Mutex
	dials     int
	staged    bool
	uploaded  []byte
	rejectWhy string
	confirmed []string
	// after staging, look(n) gives the agent seen at the n-th reconnect;
	// ok=false means unreachable.
	look func(n int) (version, state, lastFailureSHA string, ok bool)
}

type fakeConn struct{ f *fakeReleaser }

func (f *fakeReleaser) dial(context.Context) (releaser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.staged {
		f.dials++
		if _, _, _, ok := f.look(f.dials); !ok {
			return nil, errors.New("connection refused")
		}
	}
	return fakeConn{f}, nil
}

func (c fakeConn) Close() {}

func (c fakeConn) ReleaseSchema() string { return resources.AgentReleaseSchema }

func (c fakeConn) cur() (string, string, string) {
	if !c.f.staged {
		return "1.0.0", resources.AgentRunning, ""
	}
	v, s, lf, _ := c.f.look(c.f.dials)
	return v, s, lf
}

func (c fakeConn) Info(context.Context) (agentclient.Info, error) {
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	v, _, _ := c.cur()
	return agentclient.Info{Version: v}, nil
}

func (c fakeConn) PutArtifact(_ context.Context, _ string, r io.Reader) error {
	b, err := io.ReadAll(r)
	c.f.mu.Lock()
	c.f.uploaded = b
	c.f.mu.Unlock()
	return err
}

func (c fakeConn) PutRelease(_ context.Context, rel any) (json.RawMessage, error) {
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	if c.f.rejectWhy != "" {
		return nil, &agentclient.Error{Status: 422, Code: resources.CodeReleaseRejected, Details: map[string]any{"reason": c.f.rejectWhy}}
	}
	c.f.staged = true
	return json.RawMessage(`{"state":"Staged"}`), nil
}

func (c fakeConn) GetRelease(context.Context) (agentclient.ReleaseState, error) {
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	_, s, lf := c.cur()
	st := agentclient.ReleaseState{State: s}
	if lf != "" {
		st.LastFailure, _ = json.Marshal(map[string]string{"sha256": lf})
	}
	return st, nil
}

func (c fakeConn) ConfirmRelease(_ context.Context, version, sha string) error {
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	c.f.confirmed = append(c.f.confirmed, version+"/"+sha)
	return nil
}

func upgradeSetup(t *testing.T) (*ctltest.Env, *Syncer, Release) {
	e := ctltest.New(t, 3, 4)
	e.AddHost("metal-a", 1, ctltest.Capacity{Cores: 10, MemMiB: 10000, DiskGiB: 100})
	p := filepath.Join(t.TempDir(), "claudam-agent")
	if err := os.WriteFile(p, []byte("new agent"), 0o755); err != nil {
		t.Fatal(err)
	}
	s := New(Config{DB: e.DB, Keys: e.Keys})
	return e, s, Release{Version: "1.1.0", SHA256: "aa11", Signature: "sig", Path: p}
}

func failedRelease(t *testing.T, e *ctltest.Env) string {
	t.Helper()
	var reason string
	_ = e.DB.Pool.QueryRow(e.Ctx, `SELECT reason FROM failed_releases WHERE host = 'metal-a' AND sha256 = 'aa11'`).Scan(&reason)
	return reason
}

// 03 §3.4: upload, stage, reconnect at 2, 4, 8 s, confirm the new version
// in Trial.
func TestUpgradeGood(t *testing.T) {
	e, s, rel := upgradeSetup(t)
	f := &fakeReleaser{look: func(n int) (string, string, string, bool) {
		if n < 3 {
			return "", "", "", false // restarting
		}
		return "1.1.0", resources.AgentTrial, "", true
	}}
	var sleeps []time.Duration
	err := s.upgradeWith(e.Ctx, "metal-a", rel, f.dial, func(d time.Duration) { sleeps = append(sleeps, d) })
	if err != nil {
		t.Fatal(err)
	}
	if string(f.uploaded) != "new agent" || len(f.confirmed) != 1 || f.confirmed[0] != "1.1.0/aa11" {
		t.Fatalf("uploaded %q confirmed %v", f.uploaded, f.confirmed)
	}
	if len(sleeps) != 3 || sleeps[0] != 2*time.Second || sleeps[1] != 4*time.Second || sleeps[2] != 8*time.Second {
		t.Fatalf("backoff %v", sleeps)
	}
	if e.Events(resources.EvCPAgentUpgraded) != 1 || failedRelease(t, e) != "" {
		t.Fatal("result not recorded")
	}
	if a, err := e.DB.GetAgent(e.Ctx, "metal-a"); err != nil || a.Version != "1.1.0" {
		t.Fatalf("recorded version %q (%v)", a.Version, err)
	}
	if by := upgradedBy(t, e); by != "external" {
		t.Fatalf("confirmedBy %q", by)
	}
}

// upgradedBy is details.confirmedBy of the last CP_AGENT_UPGRADED.
func upgradedBy(t *testing.T, e *ctltest.Env) string {
	t.Helper()
	var by string
	if err := e.DB.Pool.QueryRow(e.Ctx, `SELECT details->>'confirmedBy' FROM events WHERE code = $1 ORDER BY id DESC LIMIT 1`,
		resources.EvCPAgentUpgraded).Scan(&by); err != nil {
		t.Fatal(err)
	}
	return by
}

// With CLAUDAM_EXTERNAL_CHECKS=off the confirmation is the host's own
// connection, and the event says so (03 §3.4, 06 M12 "外部确认的开关").
func TestUpgradeConfirmedLocally(t *testing.T) {
	e, _, rel := upgradeSetup(t)
	s := New(Config{DB: e.DB, Keys: e.Keys, LocalConfirm: true})
	f := &fakeReleaser{look: func(int) (string, string, string, bool) { return "1.1.0", resources.AgentTrial, "", true }}
	if err := s.upgradeWith(e.Ctx, "metal-a", rel, f.dial, func(time.Duration) {}); err != nil || len(f.confirmed) != 1 {
		t.Fatalf("%v %v", err, f.confirmed)
	}
	if by := upgradedBy(t, e); by != "local" {
		t.Fatalf("confirmedBy %q", by)
	}
}

// The new version is already Running (confirmed by an earlier attempt).
func TestUpgradeAlreadyConfirmed(t *testing.T) {
	e, s, rel := upgradeSetup(t)
	f := &fakeReleaser{look: func(int) (string, string, string, bool) { return "1.1.0", resources.AgentRunning, "", true }}
	if err := s.upgradeWith(e.Ctx, "metal-a", rel, f.dial, func(time.Duration) {}); err != nil || len(f.confirmed) != 0 {
		t.Fatalf("%v %v", err, f.confirmed)
	}
}

// The old version answers with this release as lastFailure: rolled back,
// recorded in the failed list, not retried.
func TestUpgradeRolledBack(t *testing.T) {
	e, s, rel := upgradeSetup(t)
	f := &fakeReleaser{look: func(n int) (string, string, string, bool) {
		if n == 1 {
			return "1.1.0", resources.AgentStaged, "", true // not yet in trial
		}
		return "1.0.0", resources.AgentRunning, "aa11", true
	}}
	err := s.upgradeWith(e.Ctx, "metal-a", rel, f.dial, func(time.Duration) {})
	var ue *UpgradeError
	if !errors.As(err, &ue) || ue.Reason != UpgradeRolledBack {
		t.Fatalf("err %v", err)
	}
	if failedRelease(t, e) != UpgradeRolledBack || e.Events(resources.EvCPAgentUpgradeFailed) != 1 || len(f.confirmed) != 0 {
		t.Fatal("rollback not recorded")
	}
}

// A refused release: KnownBad goes into the failed list.
func TestUpgradeRejected(t *testing.T) {
	e, s, rel := upgradeSetup(t)
	f := &fakeReleaser{rejectWhy: "KnownBad"}
	err := s.upgradeWith(e.Ctx, "metal-a", rel, f.dial, func(time.Duration) {})
	var ue *UpgradeError
	if !errors.As(err, &ue) || ue.Reason != "KnownBad" || failedRelease(t, e) != "KnownBad" {
		t.Fatalf("err %v failed %q", err, failedRelease(t, e))
	}
	// A signature problem is reported but not listed.
	e2, s2, rel2 := upgradeSetup(t)
	f2 := &fakeReleaser{rejectWhy: "SignatureInvalid"}
	if err := s2.upgradeWith(e2.Ctx, "metal-a", rel2, f2.dial, func(time.Duration) {}); err == nil || failedRelease(t, e2) != "" {
		t.Fatalf("signature: %v %q", err, failedRelease(t, e2))
	}
}

// Nothing answers until the trial period plus a minute is over: NoAnswer,
// not listed (the agent's timer rolls back on its own).
func TestUpgradeNoAnswer(t *testing.T) {
	e, s, rel := upgradeSetup(t)
	f := &fakeReleaser{look: func(int) (string, string, string, bool) { return "", "", "", false }}
	var waited time.Duration
	err := s.upgradeWith(e.Ctx, "metal-a", rel, f.dial, func(d time.Duration) { waited += d })
	var ue *UpgradeError
	if !errors.As(err, &ue) || ue.Reason != UpgradeNoAnswer || failedRelease(t, e) != "" {
		t.Fatalf("err %v", err)
	}
	if waited < UpgradeWait || waited > UpgradeWait+8*time.Second {
		t.Fatalf("waited %v", waited)
	}
}
