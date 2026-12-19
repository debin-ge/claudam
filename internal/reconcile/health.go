package reconcile

import (
	"context"
	"time"

	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
)

// Auto-correction with flapping protection (01 §6.5): an item corrected
// more than policies.flapLimitPerHour times within FlapWindow stops being corrected
// (reason Flapping) and is only observed; after FlapQuietToRecover without
// drift, or a Retry with scope Flapping, correction resumes. The window is
// not a safety timeout, so wall-clock timestamps are kept (they survive
// restarts).

// HealthResult is the outcome of one observation of an item.
type HealthResult struct {
	Drift     bool // the item was off when observed
	Corrected bool // fix ran and succeeded
	Flapping  bool // correction is suspended for this item
}

// Correct records an observation of item and, when drift is true and the
// item is not flapping, runs fix. fix runs outside any store transaction;
// a fix error is returned and does not count as a correction.
func (e *Engine) Correct(ctx context.Context, kind, name, item string, drift bool, fix func(ctx context.Context) error) (HealthResult, error) {
	var h sqlite.HealthState
	if err := e.DB.View(ctx, func(tx *sqlite.Tx) error {
		var err error
		h, err = tx.GetHealth(kind, name, item)
		return err
	}); err != nil {
		return HealthResult{}, err
	}
	// TODO(owner): the flap window is kept in wall time so it survives
	// restarts; a clock set back only keeps Flapping longer (TODO-owner.md M6).
	now := e.Clock.Now().UTC()
	stamp := now.Format(time.RFC3339)
	// Keep only corrections inside the window.
	var recent []string
	for _, c := range h.Corrections {
		if t, err := time.Parse(time.RFC3339, c); err == nil && now.Sub(t) < resources.FlapWindow {
			recent = append(recent, c)
		}
	}
	unchanged := h.OK && h.BadStreak == 0 && len(recent) == len(h.Corrections)
	h.Corrections = recent
	res := HealthResult{Drift: drift, Flapping: h.FlappingSince != ""}
	var ev *[2]string
	if !drift {
		h.OK, h.BadStreak = true, 0
		if res.Flapping {
			last, err := time.Parse(time.RFC3339, h.LastDriftAt)
			if err != nil || now.Sub(last) >= resources.FlapQuietToRecover {
				h.FlappingSince, h.Corrections = "", nil
				res.Flapping = false
				ev = &[2]string{resources.EvDriftFlappingCleared, "correction resumed: " + item}
			}
		}
	} else {
		h.OK = false
		h.BadStreak++
		h.LastDriftAt = stamp
		switch {
		case res.Flapping:
		case len(h.Corrections) >= e.FlapLimit(ctx):
			h.FlappingSince = stamp
			res.Flapping = true
			ev = &[2]string{resources.EvDriftFlapping, "correction stopped: " + item + " drifted again too often"}
		case fix != nil:
			if err := fix(ctx); err != nil {
				_ = e.DB.Tx(ctx, func(tx *sqlite.Tx) error { return tx.PutHealth(h) })
				return res, err
			}
			res.Corrected = true
			h.Corrections = append(h.Corrections, stamp)
			// Other kinds report corrections with their own event codes.
			if kind == resources.KindHostConfig {
				ev = &[2]string{resources.EvHostDriftCorrected, "corrected: " + item}
			}
		}
	}
	// A healthy item that stays healthy is not written again.
	if unchanged && !drift && ev == nil && h.FlappingSince == "" {
		return res, nil
	}
	err := e.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		if err := tx.PutHealth(h); err != nil {
			return err
		}
		if ev != nil {
			return AppendEvent(tx, ev[0], kind, name, ev[1], map[string]any{"item": item})
		}
		return nil
	})
	return res, err
}
