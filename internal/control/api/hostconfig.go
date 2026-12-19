package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/oklog/ulid/v2"

	"claudam/internal/control/enroll"
	"claudam/internal/control/fwconfirm"
	"claudam/internal/resources"
	"claudam/internal/store/pg"
)

// Host configuration and host actions (03 §4.3, M3).

func init() { extraRoutes = append(extraRoutes, (*Server).routesHostConfig) }

func (s *Server) routesHostConfig() {
	s.handle("PATCH /api/v1/hosts/{h}/config", s.patchHostConfig)
	s.handle("POST /api/v1/hosts/{h}/actions/firewall-apply", s.firewallApply)
	s.handle("POST /api/v1/hosts/{h}/actions/run-checks", s.hostAction(resources.ActionRunChecks, nil))
	s.handle("POST /api/v1/hosts/{h}/actions/resume", s.hostAction(resources.ActionResume, nil))
	s.handle("POST /api/v1/hosts/{h}/actions/retry", s.hostAction(resources.ActionRetry, func() any { return &resources.RetryParams{} }))
	s.handle("POST /api/v1/hosts/{h}/actions/pause", s.hostAction(resources.ActionPause, func() any { return &resources.PauseParams{} }))
	s.handle("POST /api/v1/hosts/{h}/actions/reboot", s.bootAction(resources.ActionReboot))
	s.handle("POST /api/v1/hosts/{h}/actions/upgrade-packages", s.bootAction(resources.ActionUpgradePackages))
	s.handle("POST /api/v1/hosts/{h}/actions/allow-bulk-delete", s.allowBulkDelete)
}

// bootAction sends Reboot or UpgradePackages bound to the boot id the
// agent last reported (02 §6.2); the request carries {confirm: <host>}.
func (s *Server) bootAction(kind string) func(w http.ResponseWriter, r *http.Request) error {
	return func(w http.ResponseWriter, r *http.Request) error {
		ctx := r.Context()
		name := r.PathValue("h")
		Target(r, resources.KindHostConfig, name)
		var req struct {
			Confirm string `json:"confirm"`
		}
		if err := DecodeJSON(r, &req); err != nil {
			return err
		}
		if err := RequireConfirm(req.Confirm, name); err != nil {
			return err
		}
		if _, err := s.loadHost(ctx, name); err != nil {
			return err
		}
		ag, err := s.DB.GetAgent(ctx, name)
		if err != nil {
			return err
		}
		if ag.BootID == "" {
			return Errorf(http.StatusConflict, resources.CodeConflict, "host %s has not reported its boot id yet", name)
		}
		id, err := s.InsertAction(ctx, name, kind, resources.KindHostConfig, name, resources.BootPre{BootID: ag.BootID}, resources.Empty{})
		if err != nil {
			return err
		}
		return Accepted(w, map[string]any{"actionId": id})
	}
}

// allowBulkDelete sends AllowBulkDelete: {count, validSeconds, confirm}.
func (s *Server) allowBulkDelete(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	name := r.PathValue("h")
	Target(r, resources.KindHostConfig, name)
	var req struct {
		Count        int    `json:"count"`
		ValidSeconds int    `json:"validSeconds"`
		Confirm      string `json:"confirm"`
	}
	if err := DecodeJSON(r, &req); err != nil {
		return err
	}
	if err := RequireConfirm(req.Confirm, name); err != nil {
		return err
	}
	// The agent's limits (02 §6.3).
	if req.Count < 1 || req.Count > 240 {
		return invalid("count", "count must be 1 to 240")
	}
	if req.ValidSeconds < 1 || req.ValidSeconds > 3600 {
		return invalid("validSeconds", "validSeconds must be 1 to 3600")
	}
	if _, err := s.loadHost(ctx, name); err != nil {
		return err
	}
	id, err := s.InsertAction(ctx, name, resources.ActionAllowBulkDelete, resources.KindHostConfig, name, map[string]any{},
		resources.AllowBulkDeleteParams{Count: req.Count, ValidSeconds: req.ValidSeconds})
	if err != nil {
		return err
	}
	return Accepted(w, map[string]any{"actionId": id})
}

// MergePatch applies an RFC 7396 JSON Merge Patch to doc.
func MergePatch(doc, patch []byte) ([]byte, error) {
	var d, p any
	ddec := json.NewDecoder(bytes.NewReader(doc))
	ddec.UseNumber()
	if err := ddec.Decode(&d); err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(patch))
	dec.UseNumber()
	if err := dec.Decode(&p); err != nil {
		return nil, err
	}
	return json.Marshal(mergeValue(d, p))
}

func mergeValue(target, patch any) any {
	pm, ok := patch.(map[string]any)
	if !ok {
		return patch
	}
	tm, ok := target.(map[string]any)
	if !ok {
		tm = map[string]any{}
	}
	for k, v := range pm {
		if v == nil {
			delete(tm, k)
			continue
		}
		tm[k] = mergeValue(tm[k], v)
	}
	return tm
}

// normalizeHostConfig sorts the fields 02 §2.1 defines as sorted sets, so
// a patch does not have to.
func normalizeHostConfig(s *resources.HostConfigSpec) {
	sort.Strings(s.Storage.Local.Content)
	sort.Strings(s.Pools)
	for i := range s.Storage.DataDisks {
		sort.Strings(s.Storage.DataDisks[i].Content)
	}
}

func (s *Server) loadHost(ctx context.Context, name string) (pg.Host, error) {
	h, err := s.DB.GetHost(ctx, name)
	if errors.Is(err, pg.ErrNotFound) {
		return h, Errorf(http.StatusNotFound, resources.CodeNotFound, "no host %s", name)
	}
	if err != nil {
		return h, err
	}
	return h, s.CheckHostWritable(ctx, name)
}

// patchHostConfig applies a merge patch to HostConfig.spec, validates the
// result as the agent would (strict decode, rules, mutability) and stores
// it as the next generation. Firewall rule changes need firewall-apply.
func (s *Server) patchHostConfig(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	name := r.PathValue("h")
	Target(r, resources.KindHostConfig, name)
	h, err := s.loadHost(ctx, name)
	if err != nil {
		return err
	}
	want, conditional, err := ifMatch(r)
	if err != nil {
		return err
	}
	base, err := s.DB.GetResource(ctx, name, resources.KindHostConfig, name)
	first := errors.Is(err, pg.ErrNotFound)
	if (err == nil || first) && conditional && base.Generation != want {
		return preconditionFailed(base.Generation)
	}
	switch {
	case first:
		// The first PATCH starts the host's configuration from the
		// initial values (02 §2.3); enrollment does not declare it.
		switch h.Phase {
		case enroll.PhaseRegistered, enroll.PhaseEnrolling, enroll.PhaseEnrollFailed:
			return Errorf(http.StatusConflict, resources.CodeConflict, "host %s is %s; enroll it first", name, h.Phase)
		}
		init := resources.InitialHostConfig(h.Name, h.HostNumber, h.WANBridge, h.Address)
		if base.SpecBytes, err = resources.Canonicalize(init); err != nil {
			return err
		}
	case err != nil:
		return err
	}
	cur := base
	merged, err := MergePatch(cur.SpecBytes, Body(r))
	if err != nil {
		return invalid("", "not a JSON merge patch: %v", err)
	}
	var spec resources.HostConfigSpec
	if err := resources.DecodeStrict(merged, &spec); err != nil {
		return err
	}
	normalizeHostConfig(&spec)
	if err := resources.ValidateHostConfig(name, &spec); err != nil {
		return err
	}
	b, err := resources.Canonicalize(spec)
	if err != nil {
		return err
	}
	if !first {
		// The naming family changes only through migrate-objects (02
		// §2.1), which checks the agent and the host first.
		var old resources.HostConfigSpec
		if err := json.Unmarshal(cur.SpecBytes, &old); err != nil {
			return err
		}
		if old.SDN.Zone != spec.SDN.Zone {
			return resources.Errf(resources.CodeImmutableFieldChanged, "sdn.zone: the naming family changes only through migrate-objects").WithDetail("field", "sdn.zone")
		}
		if err := resources.CheckMutability(resources.KindHostConfig, cur.SpecBytes, b); err != nil {
			return err
		}
	}
	var gen int64
	if err := s.DB.Tx(ctx, func(tx pgx.Tx) error {
		if conditional {
			// Checked again under the row lock: another change may have
			// landed since the read above (08 rule 7.21).
			var now int64
			err := tx.QueryRow(ctx, `SELECT generation FROM resources WHERE host = $1 AND kind = $2 AND name = $3 FOR UPDATE`,
				name, resources.KindHostConfig, name).Scan(&now)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if now != want {
				return preconditionFailed(now)
			}
		}
		var err error
		gen, _, err = pg.PutResource(ctx, tx, name, resources.KindHostConfig, name, b, nil)
		return err
	}); err != nil {
		return err
	}
	w.Header().Set("ETag", etag(gen))
	if s.Sync != nil {
		s.Sync.Kick(name)
	}
	firewallChanged := first || resources.FirewallDigest(&spec) != firewallDigestOf(cur.SpecBytes)
	return OK(w, map[string]any{"generation": gen, "spec": json.RawMessage(b), "firewallApplyNeeded": firewallChanged})
}

func firewallDigestOf(spec []byte) string {
	var s resources.HostConfigSpec
	if json.Unmarshal(spec, &s) != nil {
		return ""
	}
	return resources.FirewallDigest(&s)
}

// firewallApply starts the 03 §3.3 flow and returns the FirewallApply id.
func (s *Server) firewallApply(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	name := r.PathValue("h")
	Target(r, resources.KindHostConfig, name)
	if err := DecodeJSON(r, &resources.Empty{}); err != nil {
		return err
	}
	if _, err := s.loadHost(ctx, name); err != nil {
		return err
	}
	if s.Firewall == nil {
		return Errorf(http.StatusServiceUnavailable, resources.CodeUnavailable, "firewall transactions are not available")
	}
	if _, err := s.DB.GetResource(ctx, name, resources.KindHostConfig, name); errors.Is(err, pg.ErrNotFound) {
		return Errorf(http.StatusConflict, resources.CodeConflict, "host %s has no configuration yet", name)
	}
	// A layout migration moves the rollback scripts (04 §15.5). The host is
	// held until the transaction is running: a layout migration takes the
	// host before it looks at the firewall (migrateLayout), so the two never
	// start together.
	if s.Enroll != nil {
		release, ok := s.Enroll.Reserve(name)
		if !ok {
			return Errorf(http.StatusConflict, resources.CodeConflict, "%v", enroll.ErrBusy)
		}
		defer release()
	}
	id, err := s.Firewall.Start(ctx, s.Jobs, name, nil)
	if errors.Is(err, fwconfirm.ErrBusy) {
		return Errorf(http.StatusConflict, resources.CodeConflict, "%v", err)
	}
	if err != nil {
		return err
	}
	return Accepted(w, map[string]any{"actionId": id})
}

// hostAction stores a simple host action (no preconditions) for delivery.
func (s *Server) hostAction(kind string, params func() any) func(w http.ResponseWriter, r *http.Request) error {
	return func(w http.ResponseWriter, r *http.Request) error {
		ctx := r.Context()
		name := r.PathValue("h")
		Target(r, resources.KindHostConfig, name)
		var p any = &resources.Empty{}
		if params != nil {
			p = params()
		}
		if err := DecodeJSON(r, p); err != nil {
			return err
		}
		if err := validateHostActionParams(kind, p); err != nil {
			return err
		}
		if _, err := s.loadHost(ctx, name); err != nil {
			return err
		}
		var pre any = map[string]any{}
		if kind == resources.ActionRetry {
			// Retry is bound to the generation it was asked for (02 §6.2).
			r, err := s.DB.GetResource(ctx, name, resources.KindHostConfig, name)
			if err != nil {
				return err
			}
			pre = resources.GenerationPre{Generation: r.Generation}
		}
		id, err := s.InsertAction(ctx, name, kind, resources.KindHostConfig, name, pre, p)
		if err != nil {
			return err
		}
		return Accepted(w, map[string]any{"actionId": id})
	}
}

func validateHostActionParams(kind string, p any) error {
	switch v := p.(type) {
	case *resources.RetryParams:
		switch v.Scope {
		case resources.RetryScopeSteps, resources.RetryScopeFlapping, resources.RetryScopeDeleteQuota:
		default:
			return invalid("scope", "scope must be Steps, Flapping or DeleteQuota")
		}
	case *resources.PauseParams:
		if v.DurationSeconds < 1 || v.DurationSeconds > 86400 {
			return invalid("durationSeconds", "durationSeconds must be 1 to 86400")
		}
	}
	return nil
}

// InsertAction stores an action in state Pending with its kind's default
// TTL and wakes the host's sync.
func (s *Server) InsertAction(ctx context.Context, host, kind, targetKind, targetName string, pre, params any) (string, error) {
	spec, ok := resources.ActionKinds[kind]
	if !ok {
		return "", errors.New("unknown action kind " + kind)
	}
	id := ulid.Make().String()
	body, err := json.Marshal(map[string]any{"id": id, "kind": kind, "target": map[string]any{"kind": targetKind, "name": targetName},
		"ttlSeconds": spec.DefaultTTLSeconds, "preconditions": pre, "params": params})
	if err != nil {
		return "", err
	}
	a := pg.Action{ID: id, Host: host, Kind: kind, TargetKind: targetKind, TargetName: targetName, Body: body,
		ExpiresAt: s.Now().Add(time.Duration(spec.DefaultTTLSeconds) * time.Second)}
	if err := s.DB.Tx(ctx, func(tx pgx.Tx) error { return pg.InsertAction(ctx, tx, a, nil) }); err != nil {
		return "", err
	}
	if s.Sync != nil {
		s.Sync.Kick(host)
	}
	return id, nil
}

// ifMatch reads If-Match: "<generation>" (03 §4.9, 08 rule 7.21);
// conditional is false without the header. A HostConfig not declared yet
// has generation 0.
func ifMatch(r *http.Request) (gen int64, conditional bool, err error) {
	v := strings.TrimSpace(r.Header.Get("If-Match"))
	if v == "" {
		return 0, false, nil
	}
	if len(v) < 3 || v[0] != '"' || v[len(v)-1] != '"' {
		return 0, false, invalid("If-Match", `If-Match must be "<generation>"`)
	}
	n, err := strconv.ParseInt(v[1:len(v)-1], 10, 64)
	if err != nil || n < 0 {
		return 0, false, invalid("If-Match", `If-Match must be "<generation>"`)
	}
	return n, true, nil
}

// etag is the ETag of a generation.
func etag(gen int64) string { return `"` + strconv.FormatInt(gen, 10) + `"` }

func preconditionFailed(current int64) error {
	e := Errorf(http.StatusPreconditionFailed, resources.CodePreconditionFailed, "the configuration is at generation %d now; reload it", current)
	e.Err = e.Err.WithDetail("generation", current)
	return e
}
