package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"claudam/internal/agent/invariants"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
	"claudam/internal/version"
)

// notifyStatus wakes long-poll waiters after a status change commits.
func (a *Agent) notifyStatus() {
	a.statusMu.Lock()
	close(a.statusWake)
	a.statusWake = make(chan struct{})
	a.statusMu.Unlock()
}

func (a *Agent) statusChan() <-chan struct{} {
	a.statusMu.Lock()
	defer a.statusMu.Unlock()
	return a.statusWake
}

// Controller implements server.Backend (invariant 13 registry).
func (a *Agent) Controller() invariants.Controller {
	c := a.ctl.Get()
	return invariants.Controller{ID: c.ControllerID, MaxEpoch: c.Epoch}
}

// StoreHeader implements server.Backend: "<storeId>;seq=<statusSeq>".
func (a *Agent) StoreHeader(ctx context.Context) string {
	seq, _, _ := a.DB.Seqs(ctx)
	return fmt.Sprintf("%s;seq=%d", a.DB.StoreID(), seq)
}

// StatusItem is one entry of a status change list.
type StatusItem struct {
	Kind       string          `json:"kind"`
	Name       string          `json:"name"`
	Generation int64           `json:"generation"`
	StatusSeq  int64           `json:"statusSeq"`
	Status     json.RawMessage `json:"status"`
}

// StatusChanges implements GET /v1/status/changes (03 §2.3).
func (a *Agent) StatusChanges(ctx context.Context, store string, since int64, wait time.Duration) (any, error) {
	if store != a.DB.StoreID() {
		return nil, resources.Errf(resources.CodeStoreChanged, "agent store changed").WithDetail("storeId", a.DB.StoreID())
	}
	var timer <-chan time.Time
	if wait > 0 {
		t := time.NewTimer(wait)
		defer t.Stop()
		timer = t.C
	}
	for {
		ch := a.statusChan()
		var (
			items []StatusItem
			seq   int64
		)
		err := a.DB.View(ctx, func(tx *sqlite.Tx) error {
			var err error
			if seq, err = tx.MetaInt(sqlite.MetaStatusSeq); err != nil {
				return err
			}
			l, err := tx.StatusSince(since)
			if err != nil {
				return err
			}
			for _, s := range l {
				gen := int64(0)
				if r, err := tx.GetResource(s.Kind, s.Name); err == nil {
					gen = r.Generation
				}
				items = append(items, StatusItem{Kind: s.Kind, Name: s.Name, Generation: gen, StatusSeq: s.StatusSeq, Status: json.RawMessage(s.Body)})
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		if len(items) > 0 || timer == nil {
			if items == nil {
				items = []StatusItem{}
			}
			return map[string]any{"storeId": a.DB.StoreID(), "seq": seq, "items": items}, nil
		}
		select {
		case <-ch:
		case <-timer:
			timer = nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// Events implements GET /v1/events.
func (a *Agent) Events(ctx context.Context, after int64, limit int) (any, error) {
	var (
		rows []sqlite.EventRow
		min  int64
		last int64
	)
	err := a.DB.View(ctx, func(tx *sqlite.Tx) error {
		var err error
		rows, min, err = tx.EventsAfter(after, limit)
		if err != nil {
			return err
		}
		last, err = tx.MetaInt(sqlite.MetaEventSeq)
		return err
	})
	if err != nil {
		return nil, err
	}
	items := make([]resources.Event, 0, len(rows))
	for _, r := range rows {
		e := resources.Event{Seq: r.Seq, Time: r.Time, Level: r.Level, Code: r.Code, Message: r.Message}
		if r.ResourceKind != "" {
			e.Resource = &resources.EventResource{Kind: r.ResourceKind, Name: r.ResourceName}
		}
		if len(r.Details) > 0 {
			_ = json.Unmarshal(r.Details, &e.Details)
		}
		items = append(items, e)
		last = max(last, r.Seq)
	}
	if len(rows) > 0 {
		last = rows[len(rows)-1].Seq
	}
	out := map[string]any{"items": items, "lastSeq": last, "truncatedBefore": nil}
	if min > 0 && after+1 < min {
		out["truncatedBefore"] = min
	}
	return out, nil
}

// Info implements GET /v1/info (03 §2.1, stable channel).
func (a *Agent) Info(ctx context.Context) (any, error) {
	statusSeq, eventSeq, err := a.DB.Seqs(ctx)
	if err != nil {
		return nil, err
	}
	counts := map[string]int{resources.KindHostConfig: 0, resources.KindTemplate: 0, resources.KindTenant: 0, resources.KindAccessPoint: 0}
	_ = a.DB.View(ctx, func(tx *sqlite.Tx) error {
		l, err := tx.ListResources("")
		for _, r := range l {
			counts[r.Kind]++
		}
		return err
	})
	boot := ""
	if a.Host != nil {
		boot, _ = a.Host.BootID()
	}
	y := a.opt.Identity
	return map[string]any{
		"version": version.Version, "schemaRevision": version.SchemaRevision, "apiVersions": resources.APIVersions(),
		"storeId": a.DB.StoreID(), "statusSeq": statusSeq, "eventSeq": eventSeq, "bootId": boot,
		"startedAt": a.startedAt.UTC().Format(time.RFC3339), "state": a.AgentState(),
		"node": y.Node, "hostNumber": y.HostNumber, "counts": counts,
		// The layout this agent was started in (03 §2.1): the control
		// plane checks it after a layout migration (04 §15.5).
		"layout": a.opt.Paths.Name(),
	}, nil
}
