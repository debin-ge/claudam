package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	gosync "sync"
	"time"

	"github.com/jackc/pgx/v5"

	"claudam/internal/control/keys"
	ccsync "claudam/internal/control/sync"
	"claudam/internal/control/tenants"
	"claudam/internal/faults"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// TakeoverInProgress is the read-only reason while a takeover runs.
const TakeoverInProgress = "takeover in progress"

// TakeoverHostTimeout bounds the work on one host during a takeover.
var TakeoverHostTimeout = 2 * time.Minute

var takeoverMu gosync.Mutex

func (s *Server) routesTakeover() {
	s.handle("POST /api/v1/system/takeover", s.postTakeover, readOnlyOK)
	s.handle("POST /api/v1/hosts/{h}/resources/{kind}/{name}/held", s.postHeld)
}

// TakeoverResult is the answer of POST /api/v1/system/takeover.
type TakeoverResult struct {
	Epoch      int64                 `json:"epoch"`
	EpochLabel string                `json:"epochLabel"`
	Hosts      []ccsync.HostTakeover `json:"hosts"`
}

// postTakeover runs a takeover (03 §3.7, 05 §2.6): the epoch after the
// largest of the key directory, the database and what agents refused us
// with, carrying a random suffix; written to the key directory first, then
// the database; every host is taken over; writes resume once each host was
// tried.
func (s *Server) postTakeover(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var req struct {
		Confirm string `json:"confirm"`
		Reason  string `json:"reason" claudam:"optional"`
	}
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	if err := RequireConfirm(req.Confirm, "takeover"); err != nil {
		return err
	}
	if s.Sync == nil {
		return Errorf(http.StatusServiceUnavailable, resources.CodeInternal, "no syncer")
	}
	takeoverMu.Lock()
	defer takeoverMu.Unlock()
	in, err := s.DB.GetInstance(ctx)
	if err != nil {
		return err
	}
	inst := s.Keys.Inst()
	if in.ControllerID != inst.ControllerID {
		return Errorf(http.StatusConflict, resources.CodeConflict,
			"the key directory belongs to controller %s, the database to %s; restore the matching key directory", inst.ControllerID, in.ControllerID)
	}
	epoch := keys.NextEpoch(in.Epoch, inst.Epoch, in.AgentEpoch)
	faults.Point("takeover:pre-keys")
	if err := s.Keys.SetEpoch(epoch); err != nil {
		return err
	}
	faults.Point("takeover:keys-written")
	pending := fmt.Sprintf("%s: epoch %s", ccsync.TakeoverPendingPrefix, keys.EpochLabel(epoch))
	var hosts []string
	err = s.DB.Tx(ctx, func(tx pgx.Tx) error {
		ro := TakeoverInProgress
		if _, err := tx.Exec(ctx, `UPDATE instance SET epoch = $1, read_only_reason = $2`, epoch, ro); err != nil {
			return err
		}
		// Every web admin session ends with the takeover (03 §3.7).
		if _, err := pg.DeleteAllSessions(ctx, tx); err != nil {
			return err
		}
		if err := tenants.DistrustEntrances(ctx, tx); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `UPDATE agents a SET write_blocked_reason = $1 FROM hosts h
			WHERE h.name = a.host AND h.phase <> 'Removed' AND a.cert_spki_fp <> '' RETURNING a.host`, pending)
		if err != nil {
			return err
		}
		hosts, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	if err != nil {
		return err
	}
	faults.Point("takeover:db-committed")
	if s.Tenants != nil {
		if err := s.Tenants.Routes.Reload(ctx); err != nil {
			s.Tenants.Routes.Forget() // what it holds is not to be trusted any more
			s.Log.Error("service routes: reading them for a takeover failed; no port is reachable until the next read, within a minute", "err", err)
		}
	}
	reason := req.Reason
	if reason == "" {
		reason = "takeover"
	}
	res := TakeoverResult{Epoch: epoch, EpochLabel: keys.EpochLabel(epoch), Hosts: []ccsync.HostTakeover{}}
	critical := false
	slices.Sort(hosts)
	for _, h := range hosts {
		hctx, cancel := context.WithTimeout(ctx, TakeoverHostTimeout)
		hr := s.Sync.TakeoverHost(hctx, h, reason)
		cancel()
		res.Hosts = append(res.Hosts, hr)
		critical = critical || hr.State != ccsync.TakeoverDone || len(hr.Held) > 0 || len(hr.Conflicts) > 0
	}
	if err := s.DB.SetReadOnly(ctx, nil); err != nil {
		return err
	}
	level := resources.LevelWarning
	if critical {
		level = resources.LevelCritical
	}
	_ = s.DB.AddEvent(ctx, nil, level, resources.EvCPTakeoverDone, "", "", fmt.Sprintf("takeover to epoch %d done", epoch), res)
	return OK(w, res)
}

// postHeld decides about a resource a takeover held back (03 §3.7).
func (s *Server) postHeld(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	host, kind, name := r.PathValue("h"), r.PathValue("kind"), r.PathValue("name")
	Target(r, kind, name)
	var req struct {
		Decision string `json:"decision"`
		Confirm  string `json:"confirm"`
	}
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	if err := RequireConfirm(req.Confirm, name); err != nil {
		return err
	}
	res, err := s.DB.GetResource(ctx, host, kind, name)
	if errors.Is(err, pg.ErrNotFound) {
		return Errorf(http.StatusNotFound, resources.CodeNotFound, "no %s %s on %s", kind, name, host)
	}
	if err != nil {
		return err
	}
	if res.HeldReason == nil {
		return Errorf(http.StatusConflict, resources.CodeConflict, "%s %s is not held", kind, name)
	}
	switch req.Decision {
	case "resend":
		if _, err := s.DB.Pool.Exec(ctx, `UPDATE resources SET held_reason = NULL, delivered_generation = 0
			WHERE host = $1 AND kind = $2 AND name = $3`, host, kind, name); err != nil {
			return err
		}
	case "drop":
		if _, err := s.DB.Pool.Exec(ctx, `UPDATE resources SET held_reason = NULL, deleted_at = now()
			WHERE host = $1 AND kind = $2 AND name = $3`, host, kind, name); err != nil {
			return err
		}
		if s.Status != nil {
			if err := s.Status.OnPurged(ctx, host, kind, name); err != nil {
				return err
			}
		}
	default:
		return Errorf(http.StatusBadRequest, resources.CodeSchemaInvalidValue, `decision must be "resend" or "drop"`)
	}
	if s.Sync != nil {
		s.Sync.Kick(host)
	}
	return OK(w, map[string]any{"host": host, "kind": kind, "name": name, "decision": req.Decision})
}
