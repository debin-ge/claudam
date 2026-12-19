package accesspoint

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"claudam/internal/agent/executors/host"
	"claudam/internal/agent/executors/pve"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
)

// stepDelete is the bookkeeping row of the delete flow's failures.
const stepDelete = "Delete"

// remove runs the delete steps of 04 §14.5. Each observes first and skips
// what is already gone, so the flow can be redone from anywhere. Deleting
// the access point takes nothing from the delete quota.
func (c *Controller) remove(ctx context.Context, p *ap, prev *resources.AccessPointStatus, inf *info) (reconcile.Result, error) {
	err := c.deleteSteps(ctx, p)
	st := resources.AccessPointStatus{}
	st.ObservedGeneration = p.gen
	st.EverReady = inf.EverReady
	st.Conditions = []resources.Condition{}
	st.Accounts = []resources.AccessAccountState{}
	in := resources.AccessPointPhaseInput{Absent: true, DeleteDone: err == nil}
	res := reconcile.Result{}
	switch {
	case err == nil:
	case reconcile.ClassOf(err) == reconcile.ClassBlocked:
		in.Blocked = true
		reason := reconcile.ReasonOf(err)
		st.Blocked = &resources.BlockedInfo{Reason: reason, Step: stepDelete, Since: c.now()}
		if prev.Blocked != nil && prev.Blocked.Reason == reason {
			st.Blocked.Since = prev.Blocked.Since
		}
		res.RequeueAfter = resources.ResyncTenant
	case reconcile.ClassOf(err) == reconcile.ClassInProgress, reconcile.ClassOf(err) == reconcile.ClassPaused,
		reconcile.ClassOf(err) == reconcile.ClassGlobal:
		res.RequeueAfter = 5 * time.Second
		if b, ok := reconcile.BusyOf(err); ok {
			st.Waiting = c.waitingFor(prev, resources.WaitingDelete, &b)
		}
	default:
		failed, ferr := c.deleteFailure(ctx, p, err)
		if ferr != nil {
			return res, ferr
		}
		in.Failed = failed != nil
		res.RequeueAfter = 10 * time.Second
		if failed != nil {
			res.RequeueAfter = resources.ResyncTenant
			failed.Since = c.now()
			if prev.Failed != nil {
				failed.Since = prev.Failed.Since
			}
			st.Failed = failed
		}
	}
	if err == nil {
		c.clearDeleteFailures(ctx, p)
		c.mu.Lock()
		delete(c.due, p.name)
		delete(c.backoff, p.name)
		c.mu.Unlock()
	}
	st.Phase = resources.AccessPointPhase(in)
	if perr := c.publish(ctx, p, prev, inf, st); perr != nil {
		return res, perr
	}
	if err != nil && reconcile.ClassOf(err) != reconcile.ClassBlocked {
		c.A.Log().Info("access point delete not finished", "accessPoint", p.name, "err", err)
	}
	return res, nil
}

func (c *Controller) budget(ctx context.Context) int {
	if c.Budget > 0 {
		return c.Budget
	}
	return c.A.Engine.RetryBudget(ctx)
}

// errDeleteExhausted: the delete flow is out of retries; it stays Failed
// until Retry (scope Steps) clears the streak.
var errDeleteExhausted = errors.New("delete failed")

// deleteFailure counts consecutive delete failures against the retry
// budget; past it the access point is Failed until Retry (scope Steps) and
// the returned status.failed says why (02 §10.2). The row keeps the reason
// in LastErrorClass ("class:reason") and the scrubbed first line.
func (c *Controller) deleteFailure(ctx context.Context, p *ap, cause error) (*resources.FailedInfo, error) {
	budget := c.budget(ctx)
	secrets := c.accountSecrets(ctx, p)
	var row sqlite.StepState
	err := c.A.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		st, err := tx.GetStep(kind, p.name, stepDelete)
		if err != nil {
			return err
		}
		st.Kind, st.Name, st.Step = kind, p.name, stepDelete
		if errors.Is(cause, errDeleteExhausted) {
			// Already over the budget: the streak and the first error
			// that exhausted it stay as they are.
			row = st
			return nil
		}
		reason := reconcile.ReasonOf(cause)
		if reason == "" {
			reason = resources.ReasonDeleteFailed
		}
		st.FailStreak++
		st.LastErrorClass = string(reconcile.ClassOf(cause)) + ":" + reason
		st.LastError = resources.FailedMessage(cause.Error(), secrets...)
		row = st
		return tx.PutStep(st)
	})
	if err != nil || row.FailStreak < budget {
		return nil, err
	}
	_, reason, _ := strings.Cut(row.LastErrorClass, ":")
	if reason == "" {
		reason = resources.ReasonDeleteFailed // a row from before the reason was kept
	}
	return &resources.FailedInfo{Step: stepDelete, Reason: reason, Message: resources.FailedMessage(row.LastError, secrets...)}, nil
}

// accountSecrets are the private keys of the access point's accounts,
// which must not show in status.failed.message. A key that cannot be read
// has nothing to replace.
func (c *Controller) accountSecrets(ctx context.Context, p *ap) []string {
	var out []string
	for _, acc := range p.spec.Accounts {
		for _, ref := range []resources.SecretRef{acc.PlatformKey, acc.HostKey} {
			var k resources.SSHPrivateKeyData
			if c.A.SecretData(ctx, ref, &k) == nil {
				out = append(out, k.PrivateKey)
			}
		}
	}
	return out
}

func (c *Controller) clearDeleteFailures(ctx context.Context, p *ap) {
	_ = c.A.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		st, err := tx.GetStep(kind, p.name, stepDelete)
		if err != nil || st.FailStreak == 0 {
			return err
		}
		st.FailStreak, st.LastErrorClass, st.LastError = 0, "", ""
		return tx.PutStep(st)
	})
}

// deleteSteps: 1 the port forward, 2–5 the VM (stop, destroy, no volume
// left, the firewall file). A VM on the VMID without the access point's
// marker is someone else's and is left alone (invariant 8).
func (c *Controller) deleteSteps(ctx context.Context, p *ap) error {
	a := c.A
	var ds sqlite.StepState
	if err := a.DB.View(ctx, func(tx *sqlite.Tx) error {
		var err error
		ds, err = tx.GetStep(kind, p.name, stepDelete)
		return err
	}); err != nil {
		return err
	}
	if ds.FailStreak >= c.budget(ctx) {
		return fmt.Errorf("%w %d times: %s", errDeleteExhausted, ds.FailStreak, ds.LastError)
	}
	// Step 1: the chain and its hook, of either naming family.
	for _, n := range p.names.Families() {
		nat, err := host.ReadNAT(ctx, c.Run, n)
		if err != nil {
			return err
		}
		if nat.Present() {
			if err := a.Engine.Do(ctx, reconcile.Op{Name: opDelDNAT, Owner: p.owner, ObjectType: "host", ObjectID: "nat/" + n.AccessNATChain(),
				Send: func(ctx context.Context) (string, error) { return "", host.RemoveForward(ctx, c.Run, n) }}); err != nil {
				return err
			}
		}
	}
	// Steps 2–5.
	vmid := p.spec.VMID
	cfg, ok, err := a.PVE.VMConfig(ctx, vmid)
	if err != nil {
		return err
	}
	if ok {
		if b, err := a.PVE.Busy(ctx, vmid, cfg); err != nil {
			return err
		} else if b != nil {
			return pve.BusyError(b)
		}
		m, mine := apMarker(cfg)
		if !mine {
			return nil // not ours: never touched
		}
		return c.destroy(ctx, p, m, true)
	}
	if err := c.noVolumes(ctx, p); err != nil {
		return err
	}
	return c.removeFWFile(ctx, p)
}
