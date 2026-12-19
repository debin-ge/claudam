package agent

import (
	"context"
	"time"

	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
)

// Prune drops what is past its retention in the local store (02 §9,
// 05 §3.4): events after EventRetention, the execution log after
// JournalRetention, finished actions after ActionRetention. The cut-offs
// are wall-clock: a clock set ahead only drops old rows early and touches
// no safety decision (the host action minimum interval is kept in meta,
// not read from actions). Events the control plane has not pulled yet show
// up as truncatedBefore (03 §2.3).
func Prune(ctx context.Context, db *sqlite.DB, now time.Time) error {
	return db.Tx(ctx, func(tx *sqlite.Tx) error {
		if err := tx.PruneEvents(now.Add(-resources.EventRetention)); err != nil {
			return err
		}
		if err := tx.PruneJournal(now.Add(-resources.JournalRetention)); err != nil {
			return err
		}
		return tx.PruneActions(now.Add(-resources.ActionRetention))
	})
}

// retentionLoop prunes at start and then every RetentionInterval on the
// monotonic clock.
func (a *Agent) retentionLoop(ctx context.Context) {
	for {
		if err := Prune(ctx, a.DB, a.clock.Now()); err != nil && ctx.Err() == nil {
			a.log.Warn("retention pruning failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-a.clock.After(resources.RetentionInterval):
		}
	}
}
