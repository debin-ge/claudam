package agent

import (
	"bytes"
	"claudam/internal/guest"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"claudam/internal/agent/invariants"
	"claudam/internal/agent/server"
	"claudam/internal/faults"
	"claudam/internal/reconcile"
	"claudam/internal/resources"
	"claudam/internal/store/sqlite"
)

// PutResourceResult is the PUT /v1/resources response (03 §2.2).
type PutResourceResult struct {
	Generation         int64  `json:"generation"`
	SpecDigest         string `json:"specDigest"`
	ObservedGeneration int64  `json:"observedGeneration"`
	Accepted           bool   `json:"accepted"`
}

// PutResource adopts a declaration (01 §6.2, 02 §1.3).
func (a *Agent) PutResource(ctx context.Context, kind, name, digest string, body []byte) (any, error) {
	res, err := a.putResource(ctx, kind, name, digest, body)
	if err != nil {
		if e, ok := resources.AsError(err); ok {
			a.Engine.Event(ctx, resources.EvResourceRejected, kind, name, "declaration rejected: "+e.Code,
				map[string]any{"code": e.Code, "message": e.Message})
			if e.Code == resources.CodeInvariantViolation {
				details := map[string]any{"message": e.Message}
				if n, ok := e.Details["invariant"]; ok {
					details["invariant"] = n
				}
				a.Engine.Event(ctx, resources.EvInvariantViolation, kind, name, "declaration violates an invariant", details)
			}
		}
		return nil, err
	}
	return res, nil
}

func (a *Agent) putResource(ctx context.Context, kind, name, digest string, body []byte) (*PutResourceResult, error) {
	p, err := resources.ParseEnvelope(body)
	if err != nil {
		return nil, err
	}
	if p.Kind != kind || p.Metadata.Name != name {
		return nil, resources.Errf(resources.CodeSchemaInvalidValue, "envelope %s/%s does not match path %s/%s", p.Kind, p.Metadata.Name, kind, name).WithDetail("field", "metadata.name")
	}
	if digest != p.SpecDigest {
		return nil, resources.Errf(resources.CodeSchemaInvalidValue, resources.HeaderSpecDigest+" does not match the spec bytes").
			WithDetail("field", "spec").WithDetail("computed", p.SpecDigest)
	}
	a.acceptMu.Lock()
	defer a.acceptMu.Unlock()

	var (
		out      PutResourceResult
		accepted bool
	)
	err = a.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		if _, err := tx.GetTombstone(kind, name); err == nil {
			return resources.Errf(resources.CodeTombstoned, "%s/%s was deleted", kind, name)
		} else if !errors.Is(err, sqlite.ErrNotFound) {
			return err
		}
		old, err := tx.GetResource(kind, name)
		exists := err == nil
		if err != nil && !errors.Is(err, sqlite.ErrNotFound) {
			return err
		}
		if exists {
			switch {
			case p.Metadata.Generation < old.Generation:
				return resources.Errf(resources.CodeStaleGeneration, "generation %d is older than %d", p.Metadata.Generation, old.Generation).
					WithDetail("generation", old.Generation).WithDetail("specDigest", old.SpecDigest)
			case p.Metadata.Generation == old.Generation:
				if old.SpecDigest != p.SpecDigest {
					return resources.Errf(resources.CodeGenerationConflict, "generation %d already holds a different spec", old.Generation).
						WithDetail("generation", old.Generation).WithDetail("specDigest", old.SpecDigest)
				}
				st, _ := tx.GetStatus(kind, name)
				out = PutResourceResult{Generation: old.Generation, SpecDigest: old.SpecDigest, ObservedGeneration: st.ObservedGeneration}
				return nil
			}
		}
		var oldSpec []byte
		if exists {
			oldSpec = old.SpecBytes
		}
		peers, err := a.peers(tx, kind)
		if err != nil {
			return err
		}
		if err := invariants.CheckDeclaration(a.Identity(), p, oldSpec, peers); err != nil {
			return err
		}
		if kind == resources.KindTemplate && p.Template.State == resources.StatePresent && !guest.SupportedRecipe(p.Template.Role, p.Template.Recipe.Version) {
			// 02 §3.1: a recipe version this agent does not carry is refused.
			return resources.Errf(resources.CodeSchemaInvalidValue, "recipe version %d is not carried by this agent", p.Template.Recipe.Version).
				WithDetail("field", "spec.recipe.version")
		}
		if kind == resources.KindTemplate && p.Template.State == resources.StateAbsent {
			if user, err := templateUser(tx, name); err != nil {
				return err
			} else if user != "" {
				return resources.Errf(resources.CodeTemplateInUse, "template %s is used by tenant %s", name, user).WithDetail("tenant", user)
			}
		}
		if err := tx.PutResource(sqlite.Resource{Kind: kind, Name: name, Generation: p.Metadata.Generation,
			SpecBytes: p.Spec, SpecDigest: p.SpecDigest, AcceptedAt: tx.Now()}); err != nil {
			return err
		}
		if err := a.adoptStatus(tx, p, oldSpec); err != nil {
			return err
		}
		faults.Point("accept:pre-commit")
		accepted = true
		out = PutResourceResult{Generation: p.Metadata.Generation, SpecDigest: p.SpecDigest, ObservedGeneration: p.Metadata.Generation, Accepted: true}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if accepted {
		faults.Point("accept:post-commit")
		if kind == resources.KindHostConfig && a.waitingSeed.Load() {
			a.waitingSeed.Store(false)
			a.EnqueueAll(ctx)
		}
		a.Enqueue(kind, name)
	}
	return &out, nil
}

// peers returns the other declarations a new one is checked against: the
// tenants for a Tenant, the access points not yet purged for an
// AccessPoint (invariant 14: one per host).
func (a *Agent) peers(tx *sqlite.Tx, kind string) ([]invariants.Peer, error) {
	if kind != resources.KindTenant && kind != resources.KindAccessPoint {
		return nil, nil
	}
	l, err := tx.ListResources(kind)
	if err != nil {
		return nil, err
	}
	out := make([]invariants.Peer, 0, len(l))
	for _, r := range l {
		p := invariants.Peer{Name: r.Name}
		if kind == resources.KindTenant {
			p.Spec = &resources.TenantSpec{}
			if err := json.Unmarshal(r.SpecBytes, p.Spec); err != nil {
				return nil, err
			}
		} else {
			p.AccessPoint = &resources.AccessPointSpec{}
			if err := json.Unmarshal(r.SpecBytes, p.AccessPoint); err != nil {
				return nil, err
			}
		}
		out = append(out, p)
	}
	return out, nil
}

// templateUser returns a Present tenant that references the template.
func templateUser(tx *sqlite.Tx, template string) (string, error) {
	l, err := tx.ListResources(resources.KindTenant)
	if err != nil {
		return "", err
	}
	for _, r := range l {
		var s resources.TenantSpec
		if err := json.Unmarshal(r.SpecBytes, &s); err != nil {
			return "", err
		}
		if s.State == resources.StatePresent && (s.Templates.Gateway == template || s.Templates.Work == template) {
			return r.Name, nil
		}
	}
	return "", nil
}

// adoptStatus updates step_state and the status body in the adoption
// transaction: steps whose inputs changed (with cascades) are marked for
// redo and reported False/InProgress against the new generation; unchanged
// step conditions are carried to the new generation. Health conditions are
// left to the controller.
func (a *Agent) adoptStatus(tx *sqlite.Tx, p *resources.Parsed, oldSpec []byte) error {
	kind, name, gen := p.Kind, p.Metadata.Name, p.Metadata.Generation
	newDigests, err := resources.StepDigests(kind, p.Spec)
	if err != nil {
		return err
	}
	stepRows, err := tx.ListSteps(kind, name)
	if err != nil {
		return err
	}
	oldDigests := map[string]string{}
	for s, row := range stepRows {
		if row.Done {
			oldDigests[s] = row.InputsDigest
		}
	}
	redo, err := resources.StepsToRedo(kind, oldDigests, p.Spec)
	if err != nil {
		return err
	}
	for s := range redo {
		row := stepRows[s]
		row.Kind, row.Name, row.Step = kind, name, s
		row.Done = false
		row.FailStreak = 0
		row.NextAttemptAtMono = 0
		row.LastErrorClass, row.LastError, row.LastDetails = "", "", ""
		if err := tx.PutStep(row); err != nil {
			return err
		}
	}
	// Any new generation clears retry budgets: a new spec is an exit from
	// Failed (01 §6.4). The install items count their own (04 §7.3a).
	if _, err := tx.Exec(`UPDATE step_state SET fail_streak = 0, next_attempt_at_mono = 0 WHERE kind = ? AND name = ?`, kind, name); err != nil {
		return err
	}
	if kind == resources.KindTenant {
		if err := tx.ClearWorkInstallFailures(name); err != nil {
			return err
		}
	}

	st, err := tx.GetStatus(kind, name)
	var body map[string]any
	phase := ""
	if err == nil {
		dec := json.NewDecoder(bytes.NewReader(st.Body))
		dec.UseNumber()
		if err := dec.Decode(&body); err != nil {
			return err
		}
		phase = st.Phase
	} else if !errors.Is(err, sqlite.ErrNotFound) {
		return err
	}
	if body == nil {
		body = map[string]any{}
	}
	now := tx.Now()
	conds, _ := body["conditions"].([]any)
	byType := map[string]map[string]any{}
	for _, c := range conds {
		if m, ok := c.(map[string]any); ok {
			byType[fmt.Sprint(m["type"])] = m
		}
	}
	var outConds []any
	for _, def := range resources.ConditionsFor(kind) {
		c := byType[def.Type]
		if def.Class != resources.ClassStep {
			if c != nil {
				outConds = append(outConds, c)
			}
			continue
		}
		d := newDigests[def.Type]
		if c == nil || redo[def.Type] {
			prevStatus := ""
			if c != nil {
				prevStatus = fmt.Sprint(c["status"])
			}
			// Not reached yet: Unknown (02 §7); redone with new inputs: False.
			status, reason, msg := resources.CondUnknown, resources.ReasonNotEvaluated, "waiting for earlier steps"
			if redo[def.Type] {
				status, reason, msg = resources.CondFalse, resources.ReasonInProgress, "inputs changed in generation "+fmt.Sprint(gen)
			}
			nc := map[string]any{"type": def.Type, "class": def.Class, "status": status,
				"reason": reason, "message": msg, "observedGeneration": gen, "lastTransitionTime": now}
			if d != "" && redo[def.Type] {
				nc["inputsDigest"] = d
			}
			if prevStatus == status && c != nil {
				nc["lastTransitionTime"] = c["lastTransitionTime"]
			}
			outConds = append(outConds, nc)
			continue
		}
		c["observedGeneration"] = gen
		if _, had := c["inputsDigest"]; had && d != "" {
			c["inputsDigest"] = d
		}
		outConds = append(outConds, c)
	}
	body["conditions"] = outConds
	body["observedGeneration"] = gen

	switch kind {
	case resources.KindTenant:
		absent := p.Tenant.State == resources.StateAbsent
		switch {
		case absent && phase != resources.TenantDeleted:
			phase = resources.TenantDeleting
		case phase == "":
			phase = resources.TenantPending
		case len(redo) > 0 && (phase == resources.TenantReady || phase == resources.TenantDegraded):
			phase = resources.TenantUpdating
		case phase == resources.TenantFailed:
			phase = resources.TenantPending
		case phase == resources.TenantBlocked && blockedRedone(kind, body, redo):
			// What held it is redone with the new inputs (01 §4.2, §5.5):
			// keeping Blocked would report the previous proxy's verdict
			// against the new generation (R7).
			body["blocked"] = nil
			phase = resources.TenantPending
			if body["everReady"] == true {
				phase = resources.TenantUpdating
			}
		}
	case resources.KindHostConfig:
		if phase == "" || (len(redo) > 0 && phase != resources.HostPaused && phase != resources.HostMaintenance) {
			phase = resources.HostConverging
		}
	case resources.KindTemplate:
		if phase == "" {
			phase = resources.TemplatePending
		}
	default:
		// Only the test-only Fake kind lands here. Like a Tenant going
		// Ready -> Updating, a redo must not leave Ready published for the
		// new generation before the steps ran.
		switch {
		case phase == "":
			phase = "Pending"
		case len(redo) > 0 && phase == "Ready":
			phase = "Provisioning"
		}
	}
	body["phase"] = phase
	_, err = reconcile.Publish(tx, kind, name, gen, phase, body)
	return err
}

// blockedRedone reports whether the step a Blocked status waits at, or a
// step before it, is redone. Without a recorded step any redo counts.
func blockedRedone(kind string, body map[string]any, redo map[string]bool) bool {
	b, _ := body["blocked"].(map[string]any)
	step, _ := b["step"].(string)
	for _, def := range resources.ConditionsFor(kind) {
		if def.Class != resources.ClassStep {
			continue
		}
		if redo[def.Type] {
			return true
		}
		if def.Type == step {
			return false
		}
	}
	return false
}

// ResourceView is GET /v1/resources/{kind}/{name} (03 §2.2).
type ResourceView struct {
	Metadata   resources.Metadata `json:"metadata"`
	SpecDigest string             `json:"specDigest"`
	Spec       json.RawMessage    `json:"spec"`
	Status     json.RawMessage    `json:"status"`
	StatusSeq  int64              `json:"statusSeq"`
}

func (a *Agent) view(tx *sqlite.Tx, r sqlite.Resource) (ResourceView, error) {
	v := ResourceView{Metadata: resources.Metadata{Name: r.Name, Host: a.opt.Identity.Node, Generation: r.Generation},
		SpecDigest: r.SpecDigest, Spec: json.RawMessage(r.SpecBytes), Status: json.RawMessage(`{}`)}
	st, err := tx.GetStatus(r.Kind, r.Name)
	if err == nil {
		v.Status = json.RawMessage(st.Body)
		v.StatusSeq = st.StatusSeq
	} else if !errors.Is(err, sqlite.ErrNotFound) {
		return v, err
	}
	return v, nil
}

// GetResource implements GET /v1/resources/{kind}/{name}.
func (a *Agent) GetResource(ctx context.Context, kind, name string) (any, error) {
	var v ResourceView
	err := a.DB.View(ctx, func(tx *sqlite.Tx) error {
		r, err := tx.GetResource(kind, name)
		if err != nil {
			return err
		}
		v, err = a.view(tx, r)
		return err
	})
	if errors.Is(err, sqlite.ErrNotFound) {
		return nil, server.NotFound("%s/%s", kind, name)
	}
	return v, err
}

// ListResources implements GET /v1/resources?kind=.
func (a *Agent) ListResources(ctx context.Context, kind string) (any, error) {
	out := []ResourceView{}
	err := a.DB.View(ctx, func(tx *sqlite.Tx) error {
		l, err := tx.ListResources(kind)
		if err != nil {
			return err
		}
		for _, r := range l {
			v, err := a.view(tx, r)
			if err != nil {
				return err
			}
			out = append(out, v)
		}
		return nil
	})
	return out, err
}

// DeleteResource implements DELETE /v1/resources/{kind}/{name}: only
// finished deletions (Tenant and AccessPoint Deleted, Template Retired;
// 03 §2.2) leave a tombstone.
func (a *Agent) DeleteResource(ctx context.Context, kind, name string) error {
	a.acceptMu.Lock()
	defer a.acceptMu.Unlock()
	err := a.DB.Tx(ctx, func(tx *sqlite.Tx) error {
		r, err := tx.GetResource(kind, name)
		if err != nil {
			return err
		}
		st, err := tx.GetStatus(kind, name)
		if err != nil && !errors.Is(err, sqlite.ErrNotFound) {
			return err
		}
		final := false
		switch kind {
		case resources.KindTenant:
			final = st.Phase == resources.TenantDeleted
		case resources.KindTemplate:
			final = st.Phase == resources.TemplateRetired
		case resources.KindAccessPoint:
			// AccessPoint phases are spelled like the Tenant ones (02 §10.4).
			final = st.Phase == resources.TenantDeleted
		default:
			if _, ok := resources.Extra(kind); ok {
				final = st.Phase == "Deleted"
			}
		}
		if !final {
			return &server.HTTPError{Status: 409, Err: resources.Errf(resources.CodeNotDeletable, "%s/%s is in phase %q; only finished deletions can be removed", kind, name, st.Phase)}
		}
		if err := tx.PutTombstone(kind, name, r.Generation); err != nil {
			return err
		}
		return tx.DeleteResource(kind, name)
	})
	if errors.Is(err, sqlite.ErrNotFound) {
		return server.NotFound("%s/%s", kind, name)
	}
	return err
}

// Manifest implements GET /v1/manifest.
func (a *Agent) Manifest(ctx context.Context) (any, error) {
	type mRes struct {
		Kind       string `json:"kind"`
		Name       string `json:"name"`
		Generation int64  `json:"generation"`
		SpecDigest string `json:"specDigest"`
		Phase      string `json:"phase"`
	}
	type mTomb struct {
		Kind           string `json:"kind"`
		Name           string `json:"name"`
		LastGeneration int64  `json:"lastGeneration"`
	}
	out := struct {
		StoreID    string                 `json:"storeId"`
		StatusSeq  int64                  `json:"statusSeq"`
		Resources  []mRes                 `json:"resources"`
		Tombstones []mTomb                `json:"tombstones"`
		Secrets    []resources.SecretInfo `json:"secrets"`
	}{StoreID: a.DB.StoreID(), Resources: []mRes{}, Tombstones: []mTomb{}, Secrets: []resources.SecretInfo{}}
	err := a.DB.View(ctx, func(tx *sqlite.Tx) error {
		var err error
		if out.StatusSeq, err = tx.MetaInt(sqlite.MetaStatusSeq); err != nil {
			return err
		}
		l, err := tx.ListResources("")
		if err != nil {
			return err
		}
		for _, r := range l {
			st, _ := tx.GetStatus(r.Kind, r.Name)
			out.Resources = append(out.Resources, mRes{r.Kind, r.Name, r.Generation, r.SpecDigest, st.Phase})
		}
		ts, err := tx.ListTombstones()
		if err != nil {
			return err
		}
		for _, t := range ts {
			out.Tombstones = append(out.Tombstones, mTomb{t.Kind, t.Name, t.LastGeneration})
		}
		out.Secrets, err = secretInfos(tx)
		return err
	})
	return out, err
}

// Unavailable implements server.Backend.
func (a *Agent) Unavailable() time.Duration {
	if !a.ready.Load() {
		return 5 * time.Second
	}
	return 0
}
