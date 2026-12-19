package enroll

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"

	"golang.org/x/crypto/ssh"

	"claudam/internal/agent/config"
	"claudam/internal/resources"
)

// trialRecordTmp is where the trial's recordings are written on the host.
func trialRecordTmp(l config.Paths) string { return l.Tmp() + "/probe-trial-record" }

// TrialReport is the part of `claudam-agent probe --trial`'s report the control
// plane looks at (04 §10.3); the whole report goes into the event.
type TrialReport struct {
	Node      string   `json:"node"`
	Completed bool     `json:"completed"`
	Leftovers []string `json:"leftovers"`
	Error     string   `json:"error"`
}

// ProbeTrial runs the trial-write probe over SSH (03 §4.3 probe-trial,
// 04 §10.3). It holds the host's enrollment lock, so it never overlaps an
// enrollment or reinstall. The outcome is the event CP_PROBE_TRIAL_DONE
// or CP_PROBE_TRIAL_FAILED with the report.
func (e *Enroller) ProbeTrial(ctx context.Context, host string) error {
	if !e.lock(host) {
		return ErrBusy
	}
	defer e.unlock(host)
	return e.probeTrial(ctx, host)
}

// StartProbeTrial takes the host's lock now and runs ProbeTrial in the
// background with it held (see StartReinstall).
func (e *Enroller) StartProbeTrial(ctx context.Context, host string) error {
	if !e.lock(host) {
		return ErrBusy
	}
	go func() {
		defer e.unlock(host)
		_ = e.probeTrial(ctx, host)
	}()
	return nil
}

func (e *Enroller) probeTrial(ctx context.Context, host string) (err error) {
	h, err := e.o.DB.GetHost(ctx, host)
	if err != nil {
		return err
	}
	x := &run{e: e, h: h, setter: func(step string) {
		_ = e.o.DB.SetEnrollment(context.WithoutCancel(ctx), host, h.Phase, "ProbeTrial/"+step, "")
	}}
	defer func() {
		if x.r != nil {
			_ = x.r.Close()
		}
		bg := context.WithoutCancel(ctx)
		if err != nil {
			_ = e.o.DB.SetEnrollment(bg, host, h.Phase, "ProbeTrial/"+x.step, err.Error())
			_ = e.o.DB.AddEvent(bg, &host, resources.LevelWarning, resources.EvCPProbeTrialFailed, resources.KindHostConfig, host,
				"trial-write probe failed at "+x.step+": "+err.Error(), map[string]any{"step": x.step, "error": err.Error(), "report": x.report})
			e.o.Log.Warn("trial-write probe failed", "host", host, "step", x.step, "err", err)
			return
		}
		_ = e.o.DB.SetEnrollment(bg, host, h.Phase, "ProbeTrial/"+StepDone, "")
		_ = e.o.DB.AddEvent(bg, &host, resources.LevelInfo, resources.EvCPProbeTrialDone, resources.KindHostConfig, host,
			"trial-write probe completed", map[string]any{"report": x.report})
		e.o.Log.Info("trial-write probe completed", "host", host)
	}()
	x.at(StepKeyLogin)
	x.r, err = Dial(ctx, net.JoinHostPort(h.Address, strconv.Itoa(h.SSHPort)), ssh.PublicKeys(e.o.Keys.SSHSigner), h.SSHHostKeyFPs, e.o.DialTimeout)
	if err != nil {
		return err
	}
	if x.l, err = x.layout(ctx); err != nil {
		return err
	}
	x.at(StepTrial)
	sub := "probe"
	if e.o.RecordDir != "" {
		if _, err := x.r.Run(ctx, "set -e; rm -rf "+x.p(trialRecordTmp(x.l))+"; mkdir -p "+x.p(trialRecordTmp(x.l)), nil); err != nil {
			return err
		}
		sub += " --record " + x.p(trialRecordTmp(x.l))
	}
	out, err := x.r.Run(ctx, x.agentCmd(sub+" --trial"), nil)
	if err != nil {
		return err
	}
	if e.o.RecordDir != "" {
		// A failed fetch does not fail the trial; the report is what counts.
		if err := x.fetchRecordingsFrom(ctx, trialRecordTmp(x.l), "-trial"); err != nil {
			e.o.Log.Warn("fetching trial recordings", "host", host, "err", err)
		}
	}
	var rep TrialReport
	if err := json.Unmarshal(out, &rep); err != nil {
		return errors.New("claudam-agent probe --trial: unexpected output")
	}
	x.report = json.RawMessage(bytes.TrimSpace(out))
	switch {
	case rep.Node != h.Name:
		return fmt.Errorf("trial ran for node %q, registered as %q", rep.Node, h.Name)
	case rep.Error != "":
		return fmt.Errorf("trial stopped: %s (leftovers: %v)", rep.Error, rep.Leftovers)
	case !rep.Completed || len(rep.Leftovers) > 0:
		return fmt.Errorf("trial did not finish cleanly (leftovers: %v)", rep.Leftovers)
	}
	return nil
}
