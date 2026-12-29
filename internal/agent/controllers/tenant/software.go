package tenant

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	guestexec "claudam/internal/agent/executors/guest"
	"claudam/internal/core"
	"claudam/internal/faults"
	"claudam/internal/guest"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
)

// WorkSoftwareInstalled (04 §7.3a): the declared install items run one
// after another in the work VM, then the acceptance probe runs again. The
// step writes nothing to PVE; the lock and the state files in the VM make
// it crash-safe, and work_install (05 §3.2) keeps the progress. One pass
// moves a little and returns InProgress; the engine comes back in 5 s.

// checkRow is the work_install row of the check after the last item.
const checkRow = ""

func installKey(item string, rev int64) string { return fmt.Sprintf("%s.%d", item, rev) }

func installDueKey(t *tn, item string, rev int64) string {
	return fmt.Sprintf("%s/%d/%s/%d", t.name, t.spec.Work.Incarnation, item, rev)
}

// dropInstallDeadlines forgets a tenant's deadlines; c.mu is held.
func (c *Controller) dropInstallDeadlines(name string) {
	for k := range c.installDue {
		if strings.HasPrefix(k, name+"/") {
			delete(c.installDue, k)
		}
	}
}

func (c *Controller) installRows(ctx context.Context, name string) ([]sqlite.WorkInstall, error) {
	var rows []sqlite.WorkInstall
	err := c.A.DB.View(ctx, func(tx *sqlite.Tx) error {
		var err error
		rows, err = tx.ListWorkInstall(name)
		return err
	})
	return rows, err
}

// checkSoftware observes, read-only: nothing to install, or this
// incarnation was delivered (01 §5.5: it is never entered again), or
// every declared item is Done and the check after them passed.
func (c *Controller) checkSoftware(ctx context.Context, t *tn) (bool, error) {
	if len(t.spec.Work.Software) == 0 || c.delivered(ctx, t) {
		return true, nil
	}
	rows, err := c.installRows(ctx, t.name)
	if err != nil {
		return false, err
	}
	done := map[string]bool{}
	for _, r := range rows {
		if r.Incarnation == t.spec.Work.Incarnation && r.State == resources.SoftwareDone {
			done[installKey(r.Item, r.Revision)] = true
		}
	}
	if !done[installKey(checkRow, 0)] {
		return false, nil
	}
	for _, it := range t.spec.Work.Software {
		if !done[installKey(it.Name, it.Revision)] {
			return false, nil
		}
	}
	return true, nil
}

// syncInstall brings work_install in line with the declaration (04 §7.3a,
// the list changing during the install): rows of another incarnation and
// items no longer declared go, new items come in Pending, an item Done
// with the same name and revision stays. The check is due again whenever
// an item is not Done. It returns the items in order, then the check row.
func (c *Controller) syncInstall(ctx context.Context, t *tn) ([]sqlite.WorkInstall, error) {
	inc := t.spec.Work.Incarnation
	var out []sqlite.WorkInstall
	err := c.A.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		out = nil
		rows, err := tx.ListWorkInstall(t.name)
		if err != nil {
			return err
		}
		declared := map[string]bool{installKey(checkRow, 0): true}
		for _, it := range t.spec.Work.Software {
			declared[installKey(it.Name, it.Revision)] = true
		}
		have := map[string]sqlite.WorkInstall{}
		for _, r := range rows {
			k := installKey(r.Item, r.Revision)
			if r.Incarnation != inc || !declared[k] {
				if err := tx.DeleteWorkInstallRow(t.name, r.Item, r.Revision); err != nil {
					return err
				}
				continue
			}
			have[k] = r
		}
		allDone := true
		for i, it := range t.spec.Work.Software {
			r, ok := have[installKey(it.Name, it.Revision)]
			if !ok {
				r = sqlite.WorkInstall{Tenant: t.name, Item: it.Name, Revision: it.Revision, Incarnation: inc,
					ScriptSHA256: resources.SoftwareScriptSHA256(it.Script), State: resources.SoftwarePending, Position: i}
				if err := tx.PutWorkInstall(r); err != nil {
					return err
				}
			}
			allDone = allDone && r.State == resources.SoftwareDone
			out = append(out, r)
		}
		chk, ok := have[installKey(checkRow, 0)]
		if !ok || (!allDone && chk.State == resources.SoftwareDone) {
			if !ok {
				chk = sqlite.WorkInstall{Tenant: t.name, Item: checkRow, Revision: 0, Incarnation: inc}
			}
			chk.State = resources.SoftwarePending
			if err := tx.PutWorkInstall(chk); err != nil {
				return err
			}
		}
		out = append(out, chk)
		return nil
	})
	return out, err
}

// putInstall writes a row; resetStep also resets the step's own failure
// count, in the same transaction (one unit of progress: the step's count
// is for consecutive short-call timeouts, not for failures spread over
// items; 04 §7.3a).
func (c *Controller) putInstall(ctx context.Context, r sqlite.WorkInstall, resetStep bool) error {
	return c.A.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		if err := tx.PutWorkInstall(r); err != nil {
			return err
		}
		if !resetStep {
			return nil
		}
		return reconcile.ResetStepStreak(tx, kind, r.Tenant, resources.CondWorkSoftwareInstalled)
	})
}

func (c *Controller) applySoftware(ctx context.Context, t *tn) error {
	w := t.spec.Work
	if _, own, _, err := c.classify(ctx, t, w.VMID, core.MarkerRoleWork, w.Incarnation); err != nil {
		return err
	} else if own != vmOurs {
		return reconcile.InProgress("work VM %d is not there yet", w.VMID)
	}
	inf, err := c.loadInfo(ctx, t.name)
	if err != nil {
		return err
	}
	rows, err := c.syncInstall(ctx, t)
	if err != nil {
		return err
	}
	items := map[string]resources.SoftwareItem{}
	for _, it := range w.Software {
		items[installKey(it.Name, it.Revision)] = it
	}
	in := installer{c: c, t: t, delivered: inf.WorkDeliveredInc >= w.Incarnation, total: len(w.Software)}
	for i := range rows {
		r := &rows[i]
		if r.State == resources.SoftwareDone {
			continue
		}
		if c.A.Engine.Paused != nil && c.A.Engine.Paused() {
			// No new item and no call (04 §7.3a); a running one runs on.
			return reconcile.ErrPaused
		}
		if r.Item == checkRow {
			return in.recheck(ctx, inf, r)
		}
		done, err := in.step(ctx, r, items[installKey(r.Item, r.Revision)], i+1)
		if !done {
			return err
		}
	}
	return nil
}

// installer advances one tenant's install in one pass.
type installer struct {
	c         *Controller
	t         *tn
	delivered bool
	total     int
}

// call runs one short install call and parses its answer. A call that
// times out is GuestAgentTimeout; an answer the shell does not give is
// guest.ErrInstallOutput.
func (in installer) call(ctx context.Context, kind string, which guest.InstallCall, stdin []byte) (guest.InstallState, error) {
	res, err := in.c.G.Run(ctx, guestexec.Call{VMID: in.t.spec.Work.VMID, Kind: kind, Argv: []string{"/bin/sh", "-s"},
		Stdin: stdin, DeliveredWork: in.delivered})
	if err != nil {
		return guest.InstallState{}, guestTimeout(err)
	}
	if res.Truncated || res.ExitCode != 0 {
		return guest.InstallState{}, guest.ErrInstallOutput
	}
	return guest.ParseInstall(which, res.Stdout)
}

func secondsPtr(s int64) *int64 {
	if s < 0 {
		return nil
	}
	return &s
}

// step moves one item: start it, or ask how it is doing. done reports
// that the item is installed and the next one can go in this pass.
func (in installer) step(ctx context.Context, r *sqlite.WorkInstall, it resources.SoftwareItem, pos int) (bool, error) {
	c, t := in.c, in.t
	due := installDueKey(t, r.Item, r.Revision)
	running := r.State == resources.SoftwareRunning
	var stdin []byte
	var err error
	if running {
		stdin, err = guest.InstallStatus(r.Item, r.Revision)
	} else {
		if resources.NeedsMeridianKey([]resources.SoftwareItem{it}) {
			var key resources.MeridianKeyData
			m := t.spec.Work.Meridian
			if m == nil || c.A.SecretData(ctx, m.Key, &key) != nil || !key.Valid() ||
				key.Name != m.OriginName(t.name, t.spec.Gateway.EgressAddress, t.spec.Work.Incarnation) {
				return false, reconcile.Transient("WaitingForSecret", "Meridian instance credential unavailable")
			}
			stdin, err = guest.InstallMeridianStart(it, m.Port, key)
		} else {
			stdin, err = guest.InstallStart(it)
		}
	}
	if err != nil {
		// Validated on acceptance; failing here is a bug, not a retry.
		return false, reconcile.Final(resources.ReasonInstallFailed, "%v", err)
	}
	var st guest.InstallState
	if running {
		st, err = in.call(ctx, resources.GuestCallWorkInstallStatus, guest.CallInstallStatus, stdin)
	} else {
		st, err = in.call(ctx, resources.GuestCallWorkInstallStart, guest.CallInstallStart, stdin)
	}
	if errors.Is(err, guest.ErrInstallOutput) {
		return false, in.fail(ctx, r, resources.ReasonInstallFailed, map[string]any{"stage": "output"})
	}
	if err != nil {
		return false, err
	}
	switch st.State {
	case guest.InstallStarted, guest.InstallRunning:
		if st.State == guest.InstallStarted {
			faults.Point(opWorkInstall + ":started")
		}
		now := c.A.Clock().Mono()
		c.mu.Lock()
		deadline, ok := c.installDue[due]
		if !ok {
			limit := time.Duration(it.TimeoutSeconds)*time.Second + resources.InstallTimeoutSlack
			if c.InstallDeadline > 0 {
				limit = c.InstallDeadline
			}
			deadline = now + limit
			c.installDue[due] = deadline
		}
		c.mu.Unlock()
		if running && now >= deadline {
			// Still running past the agent's own deadline: a backstop,
			// the VM's timeout(1) normally ends it first.
			d := map[string]any{}
			if st.Seconds >= 0 {
				d["seconds"] = st.Seconds
			}
			return false, in.fail(ctx, r, resources.ReasonInstallTimeout, d)
		}
		r.State, r.Seconds = resources.SoftwareRunning, secondsPtr(st.Seconds)
		if err := c.putInstall(ctx, *r, false); err != nil {
			return false, err
		}
		if !running {
			c.A.Log().Info("install item started", "tenant", t.name, "item", r.Item, "revision", r.Revision,
				"sha256", r.ScriptSHA256, "state", st.State)
		}
		msg := fmt.Sprintf("installing %s (%d of %d)", r.Item, pos, in.total)
		if r.Seconds != nil {
			msg += fmt.Sprintf(", %d s", *r.Seconds)
		}
		return false, reconcile.InProgress("%s", msg)
	case guest.InstallDone:
		faults.Point(opWorkInstall + ":done-read")
		r.State, r.Seconds = resources.SoftwareDone, secondsPtr(st.Seconds)
		if err := c.putInstall(ctx, *r, true); err != nil {
			return false, err
		}
		c.mu.Lock()
		delete(c.installDue, due)
		c.mu.Unlock()
		c.A.Log().Info("install item done", "tenant", t.name, "item", r.Item, "revision", r.Revision,
			"sha256", r.ScriptSHA256, "seconds", st.Seconds)
		return true, nil
	case guest.InstallFailed:
		return false, in.fail(ctx, r, resources.ReasonInstallFailed,
			map[string]any{"stage": st.Stage, "exit": st.Exit, "logTail": st.Tail})
	case guest.InstallTimeout:
		d := map[string]any{"logTail": st.Tail}
		if st.Seconds >= 0 {
			d["seconds"] = st.Seconds
		}
		return false, in.fail(ctx, r, resources.ReasonInstallTimeout, d)
	}
	// absent: started, then gone with no result (the VM or the host
	// restarted). The item runs again from the start.
	return false, in.fail(ctx, r, resources.ReasonInstallFailed, map[string]any{"stage": "interrupted"})
}

// fail records one failure of an item: the item is Failed, its count goes
// up, and the third in a row stops the tenant (02 §7.2). The details carry
// the log tail; the message and the log never do.
func (in installer) fail(ctx context.Context, r *sqlite.WorkInstall, reason string, details map[string]any) error {
	c := in.c
	c.mu.Lock()
	delete(c.installDue, installDueKey(in.t, r.Item, r.Revision))
	c.mu.Unlock()
	r.State = resources.SoftwareFailed
	r.FailStreak++
	if err := c.putInstall(ctx, *r, false); err != nil {
		return err
	}
	// Do not publish output from a VM that has received a credential.
	if in.t.spec.Work.Meridian != nil {
		delete(details, "logTail")
	}
	details["item"], details["revision"] = r.Item, r.Revision
	msg := fmt.Sprintf("%s revision %d: %s", r.Item, r.Revision, reason)
	if s, ok := details["stage"].(string); ok {
		msg += " (stage " + s
		if x, ok := details["exit"].(int); ok {
			msg += fmt.Sprintf(", exit %d", x)
		}
		msg += ")"
	}
	c.A.Log().Warn("install item failed", "tenant", in.t.name, "item", r.Item, "revision", r.Revision,
		"sha256", r.ScriptSHA256, "reason", reason, "stage", details["stage"], "streak", r.FailStreak)
	return installFailure(r.FailStreak, reason, msg, details)
}

// installFailure is a counted failure; the third in a row is final.
func installFailure(streak int, reason, msg string, details map[string]any) error {
	var e *reconcile.Error
	if streak >= resources.InstallFailLimit {
		e = reconcile.Final(resources.ReasonRetryBudgetExhausted, "%s; %d times in a row", msg, streak)
	} else {
		e = reconcile.Transient(reason, "%s", msg)
	}
	e.Details = details
	return e
}

// recheck runs the acceptance probe again once every item is in (04
// §7.3a step 4): the checks still pass and the ed25519 host key is the one
// WorkVerified read, which the access point pins.
func (in installer) recheck(ctx context.Context, inf *info, r *sqlite.WorkInstall) error {
	c, t := in.c, in.t
	p, ok, err := c.probeWork(ctx, t, inf, opWorkReprobe, in.delivered)
	if err != nil && !errors.Is(err, errProbeOutput) {
		// The probe call itself timing out is not counted (02 §7.2).
		return guestTimeout(err)
	}
	var failed []string
	if err != nil {
		failed = []string{"output"}
	} else {
		failed = probeFailures(p)
		if !sameEd25519(inf.SSHHostKeys, p.SSHHostKeys) {
			failed = append(failed, "hostKeyChanged")
		}
		if !ok && len(failed) == 0 {
			failed = []string{"output"}
		}
	}
	if len(failed) == 0 {
		r.State, r.FailStreak = resources.SoftwareDone, 0
		if err := c.putInstall(ctx, *r, true); err != nil {
			return err
		}
		c.A.Log().Info("work software installed and probed", "tenant", t.name, "items", in.total)
		return nil
	}
	r.State = resources.SoftwareFailed
	r.FailStreak++
	if err := c.putInstall(ctx, *r, false); err != nil {
		return err
	}
	c.A.Log().Warn("probe after install failed", "tenant", t.name, "failed", failed, "streak", r.FailStreak)
	return installFailure(r.FailStreak, resources.ReasonPostInstallCheckFailed,
		"probe after install failed: "+strings.Join(failed, ", "), map[string]any{"failed": failed})
}

// sameEd25519 reports whether the probe read the ed25519 key WorkVerified
// recorded ("type key" strings).
func sameEd25519(recorded []string, now []guest.WorkProbeKey) bool {
	var want string
	for _, k := range recorded {
		if strings.HasPrefix(k, "ssh-ed25519 ") {
			want = k
		}
	}
	return want != "" && slices.ContainsFunc(now, func(k guest.WorkProbeKey) bool { return k.Type+" "+k.Key == want })
}

// softwareStatus is status.work.software (02 §4.2): before delivery the
// declared items in order with what work_install says (Pending without a
// row yet); after delivery the rows as they were, never the declaration,
// which may have changed since.
func (c *Controller) softwareStatus(ctx context.Context, t *tn, inf *info) []resources.SoftwareProgress {
	rows, err := c.installRows(ctx, t.name)
	if err != nil {
		return nil
	}
	inc := t.spec.Work.Incarnation
	have := map[string]sqlite.WorkInstall{}
	var out []resources.SoftwareProgress
	delivered, checked := inf.WorkDeliveredInc >= inc, false
	for _, r := range rows {
		if r.Incarnation != inc {
			continue
		}
		if r.Item == checkRow {
			checked = r.State == resources.SoftwareDone
			continue
		}
		have[installKey(r.Item, r.Revision)] = r
		if delivered {
			out = append(out, resources.SoftwareProgress{Name: r.Item, Revision: r.Revision, State: r.State, Seconds: r.Seconds})
		}
	}
	if delivered {
		// Rows of an install that did not finish (the list was emptied
		// before delivery) are not what was delivered.
		if !checked {
			return nil
		}
		return out
	}
	for _, it := range t.spec.Work.Software {
		p := resources.SoftwareProgress{Name: it.Name, Revision: it.Revision, State: resources.SoftwarePending}
		if r, ok := have[installKey(it.Name, it.Revision)]; ok && r.State != resources.SoftwarePending {
			p.State, p.Seconds = r.State, r.Seconds
		}
		out = append(out, p)
	}
	return out
}
