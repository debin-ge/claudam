package enroll

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"claudam/internal/agent/config"
	"claudam/internal/resources"
)

func (v *env) writeTrial(rep map[string]any) {
	v.t.Helper()
	b, _ := json.Marshal(rep)
	if err := os.WriteFile(filepath.Join(v.host.Fake, "trial.json"), b, 0o644); err != nil {
		v.t.Fatal(err)
	}
}

func (v *env) enrolled() {
	v.t.Helper()
	if err := v.e.Enroll(context.Background(), "pve01", []byte(testPassword), false); err != nil {
		v.t.Fatal(err)
	}
}

func (v *env) eventDetails(code string) string {
	v.t.Helper()
	var d string
	if err := v.db.Pool.QueryRow(context.Background(), `SELECT details::text FROM events WHERE code = $1 ORDER BY id DESC LIMIT 1`, code).Scan(&d); err != nil {
		v.t.Fatalf("%s: %v", code, err)
	}
	return d
}

var goodTrial = map[string]any{"node": "pve01", "generatedAt": "2026-12-09T00:00:00Z", "completed": true, "items": []map[string]any{
	{"item": 10, "result": "Pass"}, {"item": 9, "result": "Info"}, {"item": 2, "result": "Pass"}, {"item": 8, "result": "Info"}}}

// 03 §4.3 probe-trial: the trial runs over SSH with the control-plane key,
// its report lands in CP_PROBE_TRIAL_DONE, and its recordings are fetched
// redacted into a "-trial" directory.
func TestProbeTrialOverSSH(t *testing.T) {
	v := setup(t)
	v.enrolled()
	dir := t.TempDir()
	v.e.o.RecordDir = dir
	rec, _ := json.Marshal(map[string]any{"path": "/version", "status": 200,
		"body": map[string]any{"data": map[string]any{"version": "9.3.1", "ticket": "PVE:secret-ticket"}}})
	_ = os.WriteFile(filepath.Join(v.host.Fake, "record.json"), rec, 0o644)
	v.writeTrial(goodTrial)
	callsBefore := v.calls()
	if err := v.e.ProbeTrial(context.Background(), "pve01"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(v.calls(), "claudam-agent probe --trial") {
		t.Fatalf("calls: %s", v.calls())
	}
	if h := v.hostRow(); h.Phase != PhaseConverging || h.EnrollStep != "ProbeTrial/"+StepDone || h.EnrollError != "" {
		t.Fatalf("host after trial: %+v", h)
	}
	if d := v.eventDetails(resources.EvCPProbeTrialDone); !strings.Contains(d, `"completed": true`) || !strings.Contains(d, `"item": 8`) {
		t.Fatalf("event details %s", d)
	}
	files, _ := filepath.Glob(filepath.Join(dir, "pve01", "*-trial", "*.json"))
	if len(files) != 1 {
		t.Fatalf("recordings %v", files)
	}
	if b, _ := os.ReadFile(files[0]); strings.Contains(string(b), "secret-ticket") {
		t.Fatal("recording not redacted")
	}
	if _, err := os.Stat(filepath.Join(v.host.Root, trialRecordTmp(config.Paths{}))); !os.IsNotExist(err) {
		t.Fatal("remote trial recording directory left behind")
	}
	// The trial never touches the installed agent or its service.
	if trialCalls := strings.TrimPrefix(v.calls(), callsBefore); strings.Contains(trialCalls, "systemctl") {
		t.Fatalf("trial calls: %s", trialCalls)
	}
}

// A trial that stops or leaves objects behind is reported as failed, with
// the report; one that ran fine but found a PVE behaviour (an item Fail)
// is not.
func TestProbeTrialOutcomes(t *testing.T) {
	for _, c := range []struct {
		name string
		rep  map[string]any
		ok   bool
	}{
		{"item fail is a finding", map[string]any{"node": "pve01", "completed": true, "items": []map[string]any{{"item": 10, "result": "Fail"}}}, true},
		{"stopped", map[string]any{"node": "pve01", "completed": false, "error": "SDN is locked by someone else", "leftovers": []string{}}, false},
		{"leftovers", map[string]any{"node": "pve01", "completed": false, "leftovers": []string{"vm/1999"}}, false},
		{"other node", map[string]any{"node": "other", "completed": true}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			v := setup(t)
			v.enrolled()
			v.writeTrial(c.rep)
			err := v.e.ProbeTrial(context.Background(), "pve01")
			if (err == nil) != c.ok {
				t.Fatalf("err %v", err)
			}
			h := v.hostRow()
			if c.ok {
				if v.countEvents(resources.EvCPProbeTrialDone) != 1 || h.EnrollError != "" {
					t.Fatalf("host %+v", h)
				}
				return
			}
			if v.countEvents(resources.EvCPProbeTrialFailed) != 1 || h.EnrollStep != "ProbeTrial/"+StepTrial || h.EnrollError == "" || h.Phase != PhaseConverging {
				t.Fatalf("host %+v", h)
			}
			if c.name != "other node" && !strings.Contains(v.eventDetails(resources.EvCPProbeTrialFailed), `"report"`) {
				t.Fatal("report not kept")
			}
		})
	}
}

// The SSH connection drops at every command of the trial: the failure is
// recorded and a rerun completes (the agent side cleans up an interrupted
// trial first, 04 §10.3).
func TestProbeTrialInterruptedAtEveryCommand(t *testing.T) {
	ref := setup(t)
	ref.enrolled()
	ref.e.o.RecordDir = t.TempDir()
	ref.writeTrial(goodTrial)
	before := len(strings.Split(ref.host.Commands(), "\n"))
	if err := ref.e.ProbeTrial(context.Background(), "pve01"); err != nil {
		t.Fatal(err)
	}
	total := len(strings.Split(ref.host.Commands(), "\n")) - before
	if total < 3 {
		t.Fatalf("only %d trial commands", total)
	}
	for i := 1; i <= total; i++ {
		t.Run(fmt.Sprintf("cmd%02d", i), func(t *testing.T) {
			v := setup(t)
			v.enrolled()
			v.e.o.RecordDir = t.TempDir()
			v.writeTrial(goodTrial)
			n, dropped := 0, ""
			v.host.DropOn(func(cmd string) bool {
				n++
				if n == i {
					dropped = cmd
				}
				return n == i
			})
			err := v.e.ProbeTrial(context.Background(), "pve01")
			v.host.DropOn(nil)
			// Fetching the recordings is best effort: a drop there does not
			// fail a trial that finished.
			fetch := strings.HasPrefix(dropped, "tar ") || strings.HasPrefix(dropped, "rm -rf ")
			if err == nil && !fetch {
				t.Fatalf("drop at command %d (%s) went unnoticed", i, dropped)
			}
			if err != nil && v.countEvents(resources.EvCPProbeTrialFailed) != 1 {
				t.Fatal("no failure event")
			}
			if err := v.e.ProbeTrial(context.Background(), "pve01"); err != nil {
				t.Fatalf("rerun: %v", err)
			}
			if h := v.hostRow(); h.EnrollStep != "ProbeTrial/"+StepDone || h.EnrollError != "" {
				t.Fatalf("host %+v", h)
			}
		})
	}
}

func TestProbeTrialWaitsForOtherSSHJobs(t *testing.T) {
	v := setup(t)
	v.enrolled()
	if !v.e.lock("pve01") {
		t.Fatal("lock")
	}
	if err := v.e.ProbeTrial(context.Background(), "pve01"); !errors.Is(err, ErrBusy) {
		t.Fatalf("got %v", err)
	}
}
