package hostconfig

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"claudam/internal/agent"
	"claudam/internal/agent/actions"
	"claudam/internal/agent/executors/host"
	"claudam/internal/agent/invariants"
	"claudam/internal/agent/observers"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
)

// Host actions Reboot and UpgradePackages (02 §6.2, 04 §4.8).

const (
	// RebootWaitDefault is how long Reboot waits for the process to be
	// stopped before it reports RebootDidNotHappen.
	RebootWaitDefault = 15 * time.Minute
	// UpgradePollDefault is the interval of `systemctl show` on the
	// upgrade unit.
	UpgradePollDefault = 10 * time.Second
	// ReasonRebootDidNotHappen: the boot id did not change in time.
	ReasonRebootDidNotHappen = "RebootDidNotHappen"
	// ReasonUpgradeFailed: the upgrade unit ended with a failure.
	ReasonUpgradeFailed = "UpgradeFailed"
)

func metaHostActionLast(kind string) string { return "host_action_last:" + kind }

// lastStart is when a host action of one kind last started: the process
// that recorded it and its monotonic time.
type lastStart struct {
	Proc string `json:"proc"`
	Mono int64  `json:"mono"`
}

// hostActionCP is the checkpoint of a host action.
type hostActionCP struct {
	BootID string            `json:"bootId,omitempty"`
	Unit   string            `json:"unit,omitempty"`
	Before map[string]string `json:"before,omitempty"`
}

// UpgradeResult is the result of UpgradePackages (02 §6.2).
type UpgradeResult struct {
	Before         map[string]string `json:"before"`
	After          map[string]string `json:"after"`
	RebootRequired bool              `json:"rebootRequired"`
	PVEVersion     string            `json:"pveVersion"`
	Tested         bool              `json:"tested"`
}

func newProcToken() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// registerHostActions installs Reboot and UpgradePackages.
func (c *Controller) registerHostActions() {
	a := c.A
	if c.proc == "" {
		c.proc = newProcToken()
	}
	check := func(ctx context.Context, act resources.Action) (string, error) {
		var pre resources.BootPre
		if err := errors.Join(actions.DecodeStrictRaw(act.Preconditions, &pre), actions.DecodeStrictRaw(act.Params, &resources.Empty{})); err != nil {
			return "", err
		}
		boot, err := c.Settings.Host.BootID()
		if err != nil {
			return "", err
		}
		if pre.BootID != boot {
			return "bootId: the host has rebooted since", nil
		}
		if err := c.hostActionAllowed(ctx, act); err != nil {
			return err.Error(), nil
		}
		if act.Kind == resources.ActionUpgradePackages {
			if why, err := c.aptReady(ctx); err != nil || why != "" {
				return why, err
			}
		}
		return "", nil
	}
	a.Actions.Register(resources.ActionReboot, agent.FuncHandler{
		CheckFn: check,
		RunFn: func(ctx context.Context, act resources.Action, cp func(any) error) (any, error) {
			return c.runReboot(ctx, act, cp)
		},
		RecoverFn: func(ctx context.Context, act resources.Action, raw json.RawMessage) (string, string, any) {
			return c.recoverReboot(ctx, act, raw)
		},
	})
	a.Actions.Register(resources.ActionUpgradePackages, agent.FuncHandler{
		CheckFn: check,
		RunFn: func(ctx context.Context, act resources.Action, cp func(any) error) (any, error) {
			return c.runUpgrade(ctx, act, cp)
		},
		RecoverFn: func(ctx context.Context, act resources.Action, raw json.RawMessage) (string, string, any) {
			return c.recoverUpgrade(ctx, act, raw)
		},
	})
}

// hostActionAllowed checks invariant 11 for act (04 §4.8: at acceptance
// and again when it starts).
func (c *Controller) hostActionAllowed(ctx context.Context, act resources.Action) error {
	busy, last, err := c.hostBusy(ctx, act)
	if err != nil {
		return err
	}
	since := time.Duration(-1)
	if last != nil {
		now := c.A.Clock().Mono()
		since = now // recorded by an earlier process: only this one's uptime counts
		if last.Proc == c.proc && time.Duration(last.Mono) <= now {
			since = now - time.Duration(last.Mono)
		}
	}
	return invariants.Inv11HostAction(act.Kind, since, busy)
}

func (c *Controller) hostBusy(ctx context.Context, act resources.Action) (invariants.HostBusy, *lastStart, error) {
	var busy invariants.HostBusy
	var last *lastStart
	err := c.A.DB.View(ctx, func(tx *sqlite.Tx) error {
		phases := func(kind string, want ...string) ([]string, error) {
			rs, err := tx.ListResources(kind)
			if err != nil {
				return nil, err
			}
			var out []string
			for _, r := range rs {
				st, err := tx.GetStatus(kind, r.Name)
				if errors.Is(err, sqlite.ErrNotFound) {
					continue
				}
				if err != nil {
					return nil, err
				}
				if slices.Contains(want, st.Phase) {
					out = append(out, r.Name)
				}
			}
			return out, nil
		}
		var err error
		if busy.Tenants, err = phases(resources.KindTenant, resources.TenantProvisioning, resources.TenantUpdating, resources.TenantDeleting); err != nil {
			return err
		}
		if busy.Templates, err = phases(resources.KindTemplate, resources.TemplateDownloading, resources.TemplateBuilding); err != nil {
			return err
		}
		for _, st := range []string{resources.ActionAccepted, resources.ActionRunning} {
			rows, err := tx.ListActions(st, "")
			if err != nil {
				return err
			}
			for _, r := range rows {
				if r.ID != act.ID && resources.ActionKinds[r.Kind].HostExclusive {
					busy.OtherAction = r.Kind + " " + r.ID
				}
			}
		}
		raw, err := tx.Meta(metaHostActionLast(act.Kind))
		if err != nil || raw == "" {
			return err
		}
		last = &lastStart{}
		return json.Unmarshal([]byte(raw), last)
	})
	if err != nil {
		return busy, nil, err
	}
	if v, err := c.FW.Transaction(ctx); err != nil {
		return busy, nil, err
	} else if v != nil {
		busy.FirewallTx = v.ID
	}
	return busy, last, nil
}

// aptReady: the enterprise repository is off and no-subscription is on.
func (c *Controller) aptReady(ctx context.Context) (string, error) {
	repos, err := c.A.PVE.AptRepositories(ctx)
	if err != nil {
		return "", err
	}
	enterprise, noSub := false, false
	for _, r := range repos {
		enterprise = enterprise || (r.Enabled && slices.Contains(r.Components, "pve-enterprise"))
		noSub = noSub || (r.Enabled && slices.Contains(r.Components, "pve-no-subscription"))
	}
	switch {
	case enterprise:
		return "apt: the enterprise repository is enabled", nil
	case !noSub:
		return "apt: the no-subscription repository is not enabled", nil
	}
	return "", nil
}

// begin re-checks invariant 11 and enters maintenance: the action id is
// recorded and the start time of this kind is kept for the interval.
func (c *Controller) begin(ctx context.Context, act resources.Action) error {
	if err := c.hostActionAllowed(ctx, act); err != nil {
		return actions.Reject("%s", err.Error())
	}
	b, _ := json.Marshal(lastStart{Proc: c.proc, Mono: int64(c.A.Clock().Mono())})
	err := c.A.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		if err := tx.SetMeta(sqlite.MetaMaintenanceAction, act.ID); err != nil {
			return err
		}
		return tx.SetMeta(metaHostActionLast(act.Kind), string(b))
	})
	c.A.Enqueue(resources.KindHostConfig, act.Target.Name)
	return err
}

// end leaves maintenance when act holds it, optionally recording an event.
func (c *Controller) end(ctx context.Context, act resources.Action, code, msg string, details map[string]any) {
	err := c.A.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		cur, err := tx.Meta(sqlite.MetaMaintenanceAction)
		if err != nil {
			return err
		}
		if cur == act.ID {
			if err := tx.SetMeta(sqlite.MetaMaintenanceAction, ""); err != nil {
				return err
			}
		}
		if code == "" {
			return nil
		}
		return reconcile.AppendEvent(tx, code, resources.KindHostConfig, act.Target.Name, msg, details)
	})
	if err != nil {
		c.A.Log().Warn("host action: leave maintenance", "action", act.ID, "err", err)
	}
	c.A.EnqueueAll(ctx)
}

// ---------- Reboot ----------

func (c *Controller) runReboot(ctx context.Context, act resources.Action, cp func(any) error) (any, error) {
	boot, err := c.Settings.Host.BootID()
	if err != nil {
		return nil, err
	}
	if err := c.begin(ctx, act); err != nil {
		return nil, err
	}
	if err := cp(hostActionCP{BootID: boot}); err != nil {
		c.end(ctx, act, "", "", nil)
		return nil, err
	}
	if err := c.A.PVE.RebootNode(ctx); err != nil {
		c.end(ctx, act, "", "", nil)
		return nil, err
	}
	wait := c.RebootWait
	if wait <= 0 {
		wait = RebootWaitDefault
	}
	deadline := c.A.Clock().Mono() + wait
	for c.A.Clock().Mono() < deadline {
		if now, err := c.Settings.Host.BootID(); err == nil && now != boot {
			// Only in tests does the process outlive the reboot.
			c.end(ctx, act, resources.EvHostRebooted, "host rebooted", map[string]any{"action": act.ID, "bootId": now})
			return map[string]any{"newBootId": now}, nil
		}
		select {
		case <-ctx.Done():
			// The process is being stopped: the outcome is decided by
			// Recover after the reboot. Maintenance stays.
			return nil, ctx.Err()
		case <-c.A.Clock().After(c.pollEvery(time.Second)):
		}
	}
	c.end(ctx, act, "", "", nil)
	return nil, errors.New(ReasonRebootDidNotHappen)
}

func (c *Controller) recoverReboot(ctx context.Context, act resources.Action, raw json.RawMessage) (string, string, any) {
	var cp hostActionCP
	_ = json.Unmarshal(raw, &cp)
	now, err := c.Settings.Host.BootID()
	if cp.BootID != "" && err == nil && now != cp.BootID {
		c.end(ctx, act, resources.EvHostRebooted, "host rebooted", map[string]any{"action": act.ID, "bootId": now})
		return resources.ActionSucceeded, "", map[string]any{"newBootId": now}
	}
	c.end(ctx, act, "", "", nil)
	return resources.ActionFailed, actions.ReasonInterrupted, nil
}

// ---------- UpgradePackages ----------

func (c *Controller) upgradeUnit(id string) string {
	return c.A.Paths().UpgradePrefix() + strings.ToLower(id)
}

const upgradeScript = "apt-get update && apt-get -y -o Dpkg::Options::=--force-confdef -o Dpkg::Options::=--force-confold dist-upgrade"

func (c *Controller) runUpgrade(ctx context.Context, act resources.Action, cp func(any) error) (any, error) {
	run := c.Settings.Host.Run
	before, err := c.packages(ctx)
	if err != nil {
		return nil, err
	}
	if err := c.begin(ctx, act); err != nil {
		return nil, err
	}
	unit := c.upgradeUnit(act.ID)
	if err := cp(hostActionCP{Unit: unit, Before: before}); err != nil {
		c.end(ctx, act, "", "", nil)
		return nil, err
	}
	if _, err := run.Run(ctx, nil, "systemd-run", "--unit="+unit, "--property=Type=oneshot",
		"--setenv=DEBIAN_FRONTEND=noninteractive", "/bin/sh", "-c", upgradeScript); err != nil {
		c.end(ctx, act, "", "", nil)
		return nil, fmt.Errorf("start %s: %w", unit, err)
	}
	return c.trackUpgrade(ctx, act, unit, before)
}

// trackUpgrade polls the unit until it ends, then reports and leaves
// maintenance. A cancelled ctx (the process stops) leaves both to the
// next process.
func (c *Controller) trackUpgrade(ctx context.Context, act resources.Action, unit string, before map[string]string) (any, error) {
	for {
		state, result, err := c.unitState(ctx, unit)
		if err == nil && state != "active" && state != "activating" && state != "deactivating" && state != "reloading" {
			return c.finishUpgrade(ctx, act, unit, before, result)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-c.A.Clock().After(c.pollEvery(UpgradePollDefault)):
		}
	}
}

func (c *Controller) finishUpgrade(ctx context.Context, act resources.Action, unit string, before map[string]string, result string) (any, error) {
	if result != "success" {
		c.end(ctx, act, "", "", nil)
		return nil, fmt.Errorf("%s: unit %s ended with result %q", ReasonUpgradeFailed, unit, result)
	}
	after, err := c.packages(ctx)
	if err != nil {
		c.end(ctx, act, "", "", nil)
		return nil, err
	}
	res := UpgradeResult{Before: before, After: after}
	_, statErr := os.Stat(c.A.Paths().Abs("/var/run/reboot-required"))
	res.RebootRequired = statErr == nil
	if v, err := c.A.PVE.Version(ctx); err == nil {
		res.PVEVersion = v
		res.Tested = strings.HasPrefix(v, observers.TestedPVEPrefix)
	}
	c.end(ctx, act, resources.EvHostPackagesUpgraded, "host packages upgraded",
		map[string]any{"action": act.ID, "rebootRequired": res.RebootRequired, "pveVersion": res.PVEVersion, "tested": res.Tested})
	return res, nil
}

// recoverUpgrade keeps tracking the same unit after a restart; it is
// never started a second time.
func (c *Controller) recoverUpgrade(ctx context.Context, act resources.Action, raw json.RawMessage) (string, string, any) {
	var cp hostActionCP
	_ = json.Unmarshal(raw, &cp)
	if cp.Unit == "" {
		// Stopped before the unit was started.
		c.end(ctx, act, "", "", nil)
		return resources.ActionFailed, actions.ReasonInterrupted, nil
	}
	c.A.OnRun(func(ctx context.Context) {
		res, err := c.trackUpgrade(ctx, act, cp.Unit, cp.Before)
		if ctx.Err() != nil {
			return
		}
		state, reason := resources.ActionSucceeded, ""
		if err != nil {
			state, reason = resources.ActionFailed, err.Error()
		}
		if err := c.A.Actions.Complete(context.WithoutCancel(ctx), act.ID, state, reason, res); err != nil {
			c.A.Log().Warn("upgrade: complete action", "action", act.ID, "err", err)
		}
	})
	return resources.ActionRunning, "", nil
}

// unitState reads ActiveState and Result of a unit.
func (c *Controller) unitState(ctx context.Context, unit string) (string, string, error) {
	out, err := c.Settings.Host.Run.Run(ctx, nil, "systemctl", "show", "-p", "ActiveState", "-p", "Result", unit+".service")
	if err != nil {
		return "", "", err
	}
	state, result := "", ""
	for _, line := range strings.Split(string(out), "\n") {
		k, v, _ := strings.Cut(strings.TrimSpace(line), "=")
		switch k {
		case "ActiveState":
			state = v
		case "Result":
			result = v
		}
	}
	if state == "" {
		return "", "", fmt.Errorf("systemctl show %s: no ActiveState", unit)
	}
	return state, result, nil
}

func (c *Controller) packages(ctx context.Context) (map[string]string, error) {
	out, err := c.Settings.Host.Run.Run(ctx, nil, "pveversion", "-v")
	if err != nil {
		return nil, err
	}
	return host.ParsePackages(string(out)), nil
}

func (c *Controller) pollEvery(d time.Duration) time.Duration {
	if c.HostActionPoll > 0 {
		return c.HostActionPoll
	}
	return d
}
