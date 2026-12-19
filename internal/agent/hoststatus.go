package agent

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
	"claudam/internal/version"
)

// Parts of HostConfig.status that the runtime, not a section, owns
// (02 §2.2): agent, boot, paused, deleteQuota and maintenance.

// AgentStatusView renders status.agent.
func (a *Agent) AgentStatusView() resources.AgentStatus {
	st := resources.AgentStatus{Version: version.Version, SchemaRevision: version.SchemaRevision, State: a.AgentState()}
	if t, err := os.Readlink(a.opt.Paths.LastConfirmed()); err == nil {
		st.LastConfirmed = filepath.Base(t)
	}
	a.rel.mu.Lock()
	if a.rel.staged != nil {
		st.Target = a.rel.staged.Version
	}
	if a.rel.upgr != nil {
		if t, _, ok := a.rel.upgr.Trial(); ok {
			st.Target = t
		}
	}
	f := a.rel.failure
	a.rel.mu.Unlock()
	if f == nil {
		if l := a.failedReleases(); len(l) > 0 {
			f = &l[len(l)-1]
		}
	}
	if f != nil {
		st.LastFailure = &resources.AgentFailure{Version: f.Version, SHA256: f.SHA256, Reason: f.Reason}
	}
	return st
}

// BootStatusView renders status.boot: the kernel boot id and boot time.
func (a *Agent) BootStatusView() resources.BootStatus {
	var b resources.BootStatus
	if a.Host != nil {
		b.ID, _ = a.Host.BootID()
	}
	if n, ok := a.BootEpoch(); ok {
		b.Time = time.Unix(n, 0).UTC().Format(time.RFC3339)
	}
	return b
}

// BootEpoch is the host's boot time in Unix seconds (btime in /proc/stat).
func (a *Agent) BootEpoch() (int64, bool) {
	raw, err := os.ReadFile(a.opt.Paths.Abs("/proc/stat"))
	if err != nil {
		return 0, false
	}
	for _, l := range strings.Split(string(raw), "\n") {
		if v, ok := strings.CutPrefix(l, "btime "); ok {
			if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil {
				return n, true
			}
		}
	}
	return 0, false
}

// HostUptime is how long the host has run (/proc/uptime, a monotonic
// clock that keeps counting across suspend).
func (a *Agent) HostUptime() (time.Duration, bool) {
	raw, err := os.ReadFile(a.opt.Paths.Abs("/proc/uptime"))
	if err != nil {
		return 0, false
	}
	f := strings.Fields(string(raw))
	if len(f) == 0 {
		return 0, false
	}
	sec, err := strconv.ParseFloat(f[0], 64)
	if err != nil {
		return 0, false
	}
	return time.Duration(sec * float64(time.Second)), true
}

// PausedStatusView renders status.paused from the pause file (01 §6.6).
func (a *Agent) PausedStatusView() resources.PausedStatus {
	p := resources.PausedStatus{Active: a.Paused()}
	if !p.Active {
		return p
	}
	if b, err := os.ReadFile(a.opt.Paths.Pause()); err == nil {
		if v, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "until="); ok {
			u := strings.TrimSpace(v)
			p.Until = &u
			p.Source = "action"
		} else {
			p.Source = "file"
		}
	}
	return p
}

// DeleteQuotaView renders status.deleteQuota. Grants count with the
// monotonic clock (01 §6.3); usedInWindow is filled by the deletion
// accounting of the Tenant controller.
func (a *Agent) DeleteQuotaView(ctx context.Context) resources.DeleteQuota {
	var q resources.DeleteQuota
	_ = a.DB.View(ctx, func(tx *sqlite.Tx) error {
		gs, err := tx.ListDeleteGrants()
		for _, g := range gs {
			if DeleteGrantValid(g, a.clock) {
				q.GrantRemaining += int(g.Remaining)
			}
		}
		if err != nil {
			return err
		}
		q.UsedInWindow, err = DeleteQuotaUsed(tx, a.clock)
		return err
	})
	return q
}

// PruneDeleteGuard drops rows outside the window on both clocks, with an
// hour's margin on the wall clock (05 §3.4).
func PruneDeleteGuard(tx *sqlite.Tx, clk reconcile.Clock) error {
	cutoff := clk.Now().Add(-2 * resources.DeleteQuotaWindow).UTC().Format(time.RFC3339)
	since := max(clk.Mono()-resources.DeleteQuotaWindow, 0)
	return tx.PruneDeleteGuardOutside(cutoff, clk.Run(), int64(since))
}

// DeleteQuotaUsed counts the destructive operations started within the
// quota window (01 §6.3). A row counts when either clock puts it in the
// window: the monotonic time only for rows taken on this run's clock,
// and the wall-clock time keeps the count conservative after a restart.
func DeleteQuotaUsed(tx *sqlite.Tx, clk reconcile.Clock) (int, error) {
	rows, err := tx.ListDeleteGuard()
	if err != nil {
		return 0, err
	}
	now, wall, run := clk.Mono(), clk.Now(), clk.Run()
	n := 0
	for _, r := range rows {
		mono := time.Duration(r.AtMono)
		// A monotonic stamp means something only on the clock it was
		// taken on (05 §3.4); other rows count by wall time alone.
		inMono := r.Run != "" && r.Run == run && mono <= now && now-mono < resources.DeleteQuotaWindow
		at, err := time.Parse(time.RFC3339, r.At)
		inWall := err == nil && wall.Sub(at) < resources.DeleteQuotaWindow
		if inMono || inWall {
			n++
		}
	}
	return n, nil
}

// InMaintenance reports whether a Reboot or UpgradePackages action holds
// the host in maintenance (meta maintenance_action).
func (a *Agent) InMaintenance(ctx context.Context) bool {
	v := ""
	_ = a.DB.View(ctx, func(tx *sqlite.Tx) error {
		var err error
		v, err = tx.Meta(sqlite.MetaMaintenanceAction)
		return err
	})
	return v != ""
}

// DeleteGrantValid reports whether a delete grant is still valid: both
// clocks must agree (05 §3.4). After a restart the monotonic time of an
// earlier grant means nothing, so earlier grants lapse.
func DeleteGrantValid(g sqlite.DeleteGrantRow, clk reconcile.Clock) bool {
	if g.Run == "" || g.Run != clk.Run() {
		return false
	}
	valid := time.Duration(g.ValidSeconds) * time.Second
	now := clk.Mono()
	mono := time.Duration(g.GrantedAtMono)
	if mono > now || now-mono >= valid {
		return false
	}
	at, err := time.Parse(time.RFC3339, g.GrantedAt)
	return err == nil && clk.Now().Sub(at) < valid
}

// NewDeleteGrant is a grant made now on both clocks.
func NewDeleteGrant(clk reconcile.Clock, validSeconds, count int64, tenant string) sqlite.DeleteGrantRow {
	return sqlite.DeleteGrantRow{GrantedAtMono: int64(clk.Mono()), GrantedAt: clk.Now().UTC().Format(time.RFC3339),
		ValidSeconds: validSeconds, Remaining: count, Tenant: tenant, Run: clk.Run()}
}
