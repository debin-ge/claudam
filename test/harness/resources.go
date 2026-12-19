package harness

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"claudam/internal/resources"
	"claudam/internal/resources/fixture"
)

// FakeSpec mirrors fakekind.Spec (the harness does not import the
// build-tagged package).
type FakeSpec struct {
	State string `json:"state"`
	VMIDs []int  `json:"vmids"`
	Label string `json:"label"`
}

// Put sends a resource and returns the status code and body.
func (e *Env) Put(kind, name string, gen int64, spec any) (int, []byte) {
	env := fixture.Envelope(kind, name, gen, spec)
	st, b, _ := e.Do("PUT", "/v1/resources/"+kind+"/"+name, fixture.EnvelopeBytes(env),
		map[string]string{"Claudam-Spec-Digest": resources.Digest(env.Spec)})
	return st, b
}

// MustPut sends a resource and fails unless it is accepted.
func (e *Env) MustPut(kind, name string, gen int64, spec any) {
	e.T.Helper()
	st, b := e.Put(kind, name, gen, spec)
	if st != http.StatusOK {
		e.T.Fatalf("PUT %s/%s gen %d: %d %s", kind, name, gen, st, b)
	}
}

// SeedHost declares the HostConfig fixture so the agent leaves the
// waiting-for-seed state.
func (e *Env) SeedHost() {
	e.T.Helper()
	e.MustPut(resources.KindHostConfig, Node, 1, fixture.HostConfigSpec())
}

// Info returns /v1/info.
func (e *Env) Info() map[string]any {
	e.T.Helper()
	st, b, _ := e.Do("GET", "/v1/info", nil, nil)
	if st != 200 {
		e.T.Fatalf("info: %d %s", st, b)
	}
	var m map[string]any
	MustJSON(e.T, b, &m)
	return m
}

// StatusOf returns the current status of a resource (phase, observed
// generation, conditions).
type StatusOf struct {
	ObservedGeneration int64                 `json:"observedGeneration"`
	Phase              string                `json:"phase"`
	Conditions         []resources.Condition `json:"conditions"`
	LastAction         *resources.LastAction `json:"lastAction"`
}

// Resource reads one resource.
func (e *Env) Resource(kind, name string) (int, StatusOf, json.RawMessage) {
	st, b, _ := e.Do("GET", "/v1/resources/"+kind+"/"+name, nil, nil)
	var v struct {
		Status StatusOf        `json:"status"`
		Spec   json.RawMessage `json:"spec"`
	}
	if st == 200 {
		MustJSON(e.T, b, &v)
	}
	return st, v.Status, v.Spec
}

// WaitPhase waits (via the status long poll) until kind/name reaches phase
// for generation gen.
func (e *Env) WaitPhase(kind, name, phase string, gen int64, d time.Duration) StatusOf {
	e.T.Helper()
	deadline := time.Now().Add(d)
	var last StatusOf
	for time.Now().Before(deadline) {
		if e.Exited() {
			e.T.Fatalf("agent exited (code %d) while waiting for %s/%s %s:\n%s", e.ExitCode(), kind, name, phase, e.Logs())
		}
		st, s, _ := e.Resource(kind, name)
		if st == 200 {
			last = s
			if s.Phase == phase && s.ObservedGeneration == gen {
				return s
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	e.T.Fatalf("%s/%s did not reach %s at generation %d; last %+v\nlogs:\n%s", kind, name, phase, gen, last, tail(e.Logs(), 3000))
	return last
}

func tail(s string, n int) string {
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}

// ErrorCode extracts error.code from a response body.
func ErrorCode(b []byte) string {
	var v struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.Unmarshal(b, &v)
	return v.Error.Code
}

// StoreID returns the store id from a Claudam-Store header value.
func StoreID(h http.Header) string {
	v := h.Get("Claudam-Store")
	id, _, _ := strings.Cut(v, ";")
	return id
}

// ActionBody builds an action request.
func ActionBody(id, kind, targetKind, targetName string, ttl int, pre, params any) map[string]any {
	if pre == nil {
		pre = map[string]any{}
	}
	if params == nil {
		params = map[string]any{}
	}
	return map[string]any{"id": id, "kind": kind, "target": map[string]any{"kind": targetKind, "name": targetName},
		"ttlSeconds": ttl, "preconditions": pre, "params": params}
}

// WaitAction waits until an action reaches a final state.
func (e *Env) WaitAction(id string, d time.Duration) resources.ActionRecord {
	e.T.Helper()
	deadline := time.Now().Add(d)
	var rec resources.ActionRecord
	for time.Now().Before(deadline) {
		st, b, _ := e.Do("GET", "/v1/actions/"+id, nil, nil)
		if st == 200 {
			MustJSON(e.T, b, &rec)
			switch rec.Status.State {
			case resources.ActionSucceeded, resources.ActionFailed, resources.ActionRejected, resources.ActionExpired:
				return rec
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	e.T.Fatalf("action %s not final: %+v", id, rec)
	return rec
}

// Sprintf is fmt.Sprintf (keeps imports tidy in tests).
var Sprintf = fmt.Sprintf
