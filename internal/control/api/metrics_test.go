package api

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"claudam/internal/control/agentclient"
	"claudam/internal/resources"
)

// fakeMetricsAgent answers WorkMetrics from a function and records calls.
type fakeMetricsAgent struct {
	mu     sync.Mutex
	calls  []string
	closed int
	answer func(name, rng string) (json.RawMessage, error)
}

func (f *fakeMetricsAgent) WorkMetrics(_ context.Context, name, rng string) (json.RawMessage, error) {
	f.mu.Lock()
	f.calls = append(f.calls, name+" "+rng)
	f.mu.Unlock()
	return f.answer(name, rng)
}

func (f *fakeMetricsAgent) Close() { f.mu.Lock(); f.closed++; f.mu.Unlock() }

// GET /api/v1/tenants/{id}/metrics/work (03 §4.6): the agent's answer goes
// out unchanged; each failure has its code and reason; a read session may
// look; nothing is audited.
func TestWorkMetricsRoute(t *testing.T) {
	x := newSessEnv(t)
	id := x.svcTenant()
	tok := x.e.Keys.Token
	path := "/api/v1/tenants/" + id + "/metrics/work"
	body := `{"vmid":11001,"range":"1h","stepSeconds":60,"collectedAt":"2026-12-28T12:00:00Z","points":[{"t":1767000000,"cpu":0.5,"cpuMax":null,"mem":1,"netIn":2,"netOut":3,"diskRead":4,"diskWrite":5,"psiCpu":0,"psiIo":0,"psiMem":0}]}`
	f := &fakeMetricsAgent{answer: func(string, string) (json.RawMessage, error) { return json.RawMessage(body), nil }}
	var hostAsked string
	connected := true
	x.s.metricsAgentHook = func(_ context.Context, host string) (workMetricsAgent, error) {
		hostAsked = host
		if !connected {
			return nil, errHostDisconnected
		}
		return f, nil
	}
	audits := x.count(`SELECT count(*) FROM audit_log`)

	r := x.do("GET", path, tok, "", nil)
	if r.code != 200 || r.raw != body || hostAsked != "metal-a" || f.calls[0] != id+" 1h" || f.closed != 1 {
		t.Fatalf("%d %s host %s calls %v closed %d", r.code, r.raw, hostAsked, f.calls, f.closed)
	}
	for _, rng := range []string{"30m", "24h", "3d", "7d"} {
		if r := x.do("GET", path+"?range="+rng, tok, "", nil); r.code != 200 {
			t.Fatalf("%s: %d %s", rng, r.code, r.raw)
		}
	}
	if got := f.calls[len(f.calls)-1]; got != id+" 7d" {
		t.Fatalf("last call %s", got)
	}
	if r := x.do("GET", path+"?range=2h", tok, "", nil); r.code != 400 || r.field() != "range" {
		t.Fatalf("bad range: %d %s", r.code, r.raw)
	}
	read := x.loginOK("read")
	if r := x.do("GET", path, read, "", nil); r.code != 200 {
		t.Fatalf("read session: %d %s", r.code, r.raw)
	}

	cases := []struct {
		name   string
		err    error
		code   int
		reason string
	}{
		{"old agent", &agentclient.Error{Status: 404}, 409, "AgentTooOld"},
		{"old agent 405", &agentclient.Error{Status: 405}, 409, "AgentTooOld"},
		{"no work VM", &agentclient.Error{Status: 404, Code: resources.CodeNotFound, Details: map[string]any{"reason": "NoWorkVM"}}, 404, "NoWorkVM"},
		{"tenant unknown to the agent", &agentclient.Error{Status: 404, Code: resources.CodeNotFound}, 404, ""},
		{"PVE failed", &agentclient.Error{Status: 500, Code: resources.CodeInternal, Message: "pve said secret-ish things"}, 503, "MetricsUnavailable"},
		{"starting", &agentclient.Error{Status: 503, Code: resources.CodeUnavailable}, 503, "MetricsUnavailable"},
		{"network", errors.New("dial tcp: connection refused"), 503, "HostDisconnected"},
	}
	for _, c := range cases {
		f.answer = func(string, string) (json.RawMessage, error) { return nil, c.err }
		r := x.do("GET", path, tok, "", nil)
		if r.code != c.code || r.reason() != c.reason {
			t.Fatalf("%s: %d %q %s", c.name, r.code, r.reason(), r.raw)
		}
		if strings.Contains(r.raw, "secret-ish") {
			t.Fatalf("%s: the agent's message is in the answer: %s", c.name, r.raw)
		}
	}
	connected = false
	if r := x.do("GET", path, tok, "", nil); r.code != 503 || r.reason() != "HostDisconnected" {
		t.Fatalf("disconnected: %d %s", r.code, r.raw)
	}
	connected = true

	if r := x.do("GET", "/api/v1/tenants/Nope99/metrics/work", tok, "", nil); r.code != 404 {
		t.Fatalf("unknown tenant: %d %s", r.code, r.raw)
	}
	x.exec(`UPDATE tenants SET phase = 'Purged' WHERE id = $1`, id)
	calls := len(f.calls)
	if r := x.do("GET", path, tok, "", nil); r.code != 404 || r.reason() != "NoWorkVM" || len(f.calls) != calls {
		t.Fatalf("purged: %d %s", r.code, r.raw)
	}
	if n := x.count(`SELECT count(*) FROM audit_log`); n != audits+1 { // the read session's login only
		t.Fatalf("audit rows %d -> %d", audits, n)
	}
}
